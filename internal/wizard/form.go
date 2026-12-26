package wizard

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/huh/v2"
	"charm.land/lipgloss/v2"
	"github.com/royosherove/ajx/internal/modelcatalog"
	"github.com/royosherove/ajx/internal/plugin"
	"github.com/royosherove/ajx/internal/spec"
	"github.com/royosherove/ajx/internal/util"
)

// ErrAborted is returned when the user leaves the form (Esc / Ctrl-C).
var ErrAborted = errors.New("init cancelled; nothing was written")

// ErrStopped is returned when a form ends with no answer of a person: a stop
// signal, a hang-up or the end of the input.
var ErrStopped = errors.New("stopped at a question that nobody answered; nothing more was done")

// Next steps offered after writing.
const (
	NextConsole = "console"
	NextDoctor  = "doctor"
	NextExit    = "exit"
)

// IO lets tests drive the form in accessible (line-based) mode.
type IO struct {
	In         io.Reader
	Out        io.Writer
	Accessible bool
	dropPaste  bool // the next lines of a paste are no answers to this form
}

// lineBased: huh asks line by line in a dumb terminal too.
func (x IO) lineBased() bool {
	return x.Accessible || os.Getenv("ACCESSIBLE") != "" || os.Getenv("TERM") == "dumb"
}

const onlyFirstLine = "only the first line of the check was taken. Press Ctrl-C and give the check with --check"

// apply sets the theme and IO. huh v2 (Bubble Tea v2) asks the terminal for
// its background only while a form runs and never blocks on the answer; the
// v1 libraries queried it in a package init on every start of the binary,
// which stalled each command 5 s in terminals that never reply.
func (x IO) apply(f *huh.Form) *huh.Form {
	keys := huh.NewDefaultKeyMap()
	keys.Text.NewLine.SetKeys("enter", "alt+enter", "ctrl+j")
	keys.Text.NewLine.SetHelp("enter", "new line")
	keys.Text.Next.SetKeys("tab")
	keys.Text.Next.SetHelp("tab", "next")
	keys.Text.Submit.SetKeys("tab")
	keys.Text.Submit.SetHelp("tab", "continue")
	if inCheck(f) { // mostly one line: Enter goes on, a paste may bring more lines
		keys.Text.NewLine.SetKeys("alt+enter", "ctrl+j")
		keys.Text.NewLine.SetHelp("ctrl+j", "new line")
		keys.Text.Submit.SetKeys("enter", "tab")
		keys.Text.Submit.SetHelp("enter", "continue")
		keys.Text.Editor.SetEnabled(false) // it would turn tabs into spaces
	}
	f = f.WithTheme(huh.ThemeFunc(huh.ThemeCharm)).WithKeyMap(keys)
	if x.lineBased() {
		f = f.WithAccessible(true)
	}
	if x.In != nil {
		f = f.WithInput(x.In)
	}
	if x.Out != nil {
		f = f.WithOutput(x.Out)
	}
	return f
}

// answers says when the input ends and hands on nothing after that: the
// line-based form would take the end for Enter.
type answers struct {
	io.Reader
	ended chan struct{}
}

func (a answers) Read(p []byte) (int, error) {
	n, err := a.Reader.Read(p)
	if n == 0 && err != nil {
		close(a.ended)
		select {} // run returns without the form
	}
	return n, nil
}

// run shows a form until a person answered it. Every form of ajx ends here:
// huh itself reports a SIGTERM or the end of the input as an answer, the preset one.
func (x IO) run(f *huh.Form) error {
	ended := make(chan struct{})
	lineBased := x.lineBased()
	if lineBased {
		if x.dropPaste && x.In == nil && !dropPasted() {
			return ErrStopped
		}
		x.In = answers{cmp.Or[io.Reader](x.In, os.Stdin), ended}
	}
	stops := make(chan os.Signal, 4)
	if !lineBased { // there a signal ends ajx by itself: no terminal to put back
		signal.Notify(stops, util.StopSignals...)
		defer signal.Stop(stops)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	// Ctrl-E in a text field opens an editor. A Ctrl-C typed there is for what
	// runs in it, but its signal reaches ajx too, on a busy machine only after
	// the editor ended. So SIGINT does not count from then on: in the form Ctrl-C
	// is a key. That key, typed while the editor opens, waits and would cancel the
	// form after it: it counts again half a second after the editor's text came.
	var editor atomic.Bool
	var deaf time.Time
	var check checkInput
	f = x.apply(f.WithProgramOptions(tea.WithOutput(os.Stderr), tea.WithoutSignalHandler(), tea.WithFilter(func(_ tea.Model, m tea.Msg) tea.Msg {
		if inCheck(f) {
			return check.filter(m)
		}
		if fmt.Sprintf("%T", m) == "huh.updateValueMsg" { // sent also when no editor could start
			deaf = time.Now().Add(500 * time.Millisecond)
		}
		if k, ok := m.(tea.KeyPressMsg); ok {
			if _, text := f.GetFocusedField().(*huh.Text); text && k.String() == "ctrl+e" {
				editor.Store(true)
				deaf = time.Now().Add(1000 * time.Hour)
			}
			if k.String() == "ctrl+c" && time.Now().Before(deaf) {
				return nil
			}
		}
		return m
	})))
	done := make(chan error, 1)
	go func() { done <- f.RunWithContext(ctx) }()
	var err error
wait:
	select {
	case err = <-done:
	case <-ended:
		fmt.Fprintln(cmp.Or[io.Writer](x.Out, os.Stdout)) // after the question's line
		return ErrStopped
	case sig := <-stops:
		if sig == syscall.SIGINT && editor.Load() {
			goto wait
		}
		util.NoteStop(sig)
		cancel()
		select { // the form puts the terminal back
		case <-done:
		case <-time.After(2 * time.Second):
		}
		return ErrStopped
	}
	signal.Stop(stops)   // from here on a signal ends ajx; one before it is in stops
	for len(stops) > 0 { // it came with the answer
		if sig := <-stops; sig != syscall.SIGINT || !editor.Load() {
			util.NoteStop(sig)
			return ErrStopped
		}
	}
	switch {
	case errors.Is(err, huh.ErrUserAborted):
		return ErrAborted
	case err == nil && !lineBased && f.State != huh.StateCompleted, errors.Is(err, io.EOF), errors.Is(err, syscall.EIO):
		return ErrStopped
	}
	return err
}

// noteText keeps _ * ` and \ in a note: the full-screen form reads them as styles.
func (x IO) noteText(s string) string {
	if x.lineBased() {
		return s
	}
	return strings.NewReplacer(`\`, `\\`, "_", `\_`, "*", `\*`, "`", "\\`").Replace(s)
}

func intValidator(label string, allowEmpty bool) func(string) error {
	return func(s string) error {
		s = strings.TrimSpace(s)
		if s == "" && allowEmpty {
			return nil
		}
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 {
			return fmt.Errorf("%s must be a whole number of at least 1", label)
		}
		return nil
	}
}

// productName keeps the product to a name; the task is asked separately.
func productName(s string) error {
	s = strings.TrimSpace(s)
	switch {
	case s == "":
		return errors.New("the product is required")
	case len([]rune(s)) > 60:
		return errors.New("keep this to the product's name (for example Vercel CLI); describe the task in the next step")
	case spec.ProductFolderProblem(s) != "":
		return errors.New("use a plain name: this one leads out of the report folder")
	}
	return nil
}

func lines(text string) []string {
	var out []string
	for _, l := range strings.Split(text, "\n") {
		l = strings.TrimSpace(l)
		if l == "" {
			continue
		}
		if strings.Contains(l, "://") {
			// Several links on one line are several materials; a line of prose with a link stays whole.
			parts := strings.FieldsFunc(l, func(r rune) bool { return r == ' ' || r == '\t' || r == ',' })
			allLinks := true
			for _, p := range parts {
				allLinks = allLinks && strings.Contains(p, "://")
			}
			if allLinks {
				out = append(out, parts...)
			} else {
				out = append(out, l)
			}
			continue
		}
		for _, p := range strings.Split(l, ",") {
			if p = strings.TrimSpace(p); p != "" {
				out = append(out, p)
			}
		}
	}
	return out
}

// What the form says under a question, in the words the console uses.
const (
	reporterHelp  = "Writes the report after the attempt. The same reporter serves every worker."
	timeLimitHelp = "AJX stops the worker when the time is up. 900 seconds is 15 minutes."
	attemptsHelp  = "Each attempt is a fresh run of the same task. 1 is enough for a first look."
	whereHelp     = "On this machine the worker runs as you, so it can use your files and network.\nA container keeps it apart from your files; it still has network access."
)

// agentHelp is the sentence under the worker agent list: what the list is,
// what the tags on its rows mean, and (when an agent is missing) that a
// missing one can still be chosen.
func agentHelp(missing bool) string {
	first := "The CLI that attempts the task."
	if missing {
		first += "\nOne that is not installed can still be chosen: ajx doctor says what a run needs."
	}
	return first + "\nverified live: tried as a worker in a real run. can report: it can also write the report."
}

// Ask fills o interactively. Values already set (from flags) are the
// defaults shown in the form. Each step is its own form, so steps that do
// not apply (a check value after "no check", an image for a local run) are
// skipped in both the full-screen and the accessible (line-based) mode.
func Ask(o *Options, x IO) error {
	all := Harnesses(true)
	if o.Harness == "" {
		o.Harness = "claude-code"
		for _, h := range all {
			if h.Installed && h.CanReport {
				o.Harness = h.Name
				break
			}
		}
	}
	harnessOpts := make([]huh.Option[string], 0, len(all))
	for _, h := range all {
		state := "not installed"
		if h.Installed {
			state = "installed"
			if h.Version != "" {
				state += " " + h.Version
			}
		}
		tags := []string{state}
		if h.Verified {
			tags = append(tags, "verified live")
		}
		if h.CanReport {
			tags = append(tags, "can report")
		}
		harnessOpts = append(harnessOpts, huh.NewOption(fmt.Sprintf("%-14s %s", h.Name, strings.Join(tags, ", ")), h.Name))
	}
	missing := false
	for _, h := range all {
		missing = missing || !h.Installed
	}
	workerTitle, workerHelp := "Worker agent", agentHelp(missing)
	if x.lineBased() {
		// The line-based form prints titles only: say it all there.
		workerTitle += ". " + strings.ReplaceAll(workerHelp, "\n", " ")
	}
	materials := strings.Join(o.Materials, "\n")
	checkKind, checkValue, checkHelp := "shell", "", "After the agent stops, AJX looks once to see whether the task worked."
	checkTitle, otherChecks := "How does AJX check success?", []string(nil)
	flagChecks := o.Checks
	if len(flagChecks) == 0 {
		flagChecks = []string{"true"} // stands for the one that is asked
	}
	if err := checksProblem(flagChecks, o.CheckNames); err != nil {
		return err // before the questions, not after them
	}
	if len(o.Checks) > 0 {
		c, _ := ParseCheck(o.Checks[0])
		checkValue = c.Value
		checkKind = map[string]string{"file_exists": "file", "http": "http"}[c.Type]
		if checkKind == "" {
			checkKind = "shell"
		}
		if otherChecks = o.Checks[1:]; len(otherChecks) > 0 {
			checkHelp = fmt.Sprintf("This is about the first of your %d checks. The others stay as they are.", len(o.Checks))
			if x.lineBased() {
				checkTitle += " " + checkHelp // the line-based form prints titles only
			}
		}
	}
	timeout, reps := "", ""
	if o.Timeout > 0 {
		timeout = strconv.Itoa(o.Timeout)
	}
	if o.Repetitions > 0 {
		reps = strconv.Itoa(o.Repetitions)
	}
	env := o.Environment
	if env == "" {
		env = "local"
	}
	required := func(label string) func(string) error {
		return func(s string) error {
			if strings.TrimSpace(s) == "" {
				return fmt.Errorf("%s is required", label)
			}
			return nil
		}
	}
	run := func(fields ...huh.Field) error {
		return x.run(huh.NewForm(huh.NewGroup(fields...)))
	}
	if err := run(
		huh.NewNote().Title("New AJX trial").
			Description("A fresh agent will attempt one real task with your product.\nAJX checks the result and reports what got in its way."),
		huh.NewInput().Title("Product").
			Description("The name of the CLI, SDK, API or project the agent will try, e.g. jq or Vercel CLI. The task comes next.").
			Value(&o.Product).Validate(productName),
	); err != nil {
		return err
	}
	if o.Dir == "" {
		def := filepath.Join("trials", slug(o.Product))
		if err := run(huh.NewInput().Title("Folder for this trial").
			Description("trial.toml and task-prompt.md are written here (default " + def + ")").Placeholder(def).Value(&o.Dir)); err != nil {
			return err
		}
		if strings.TrimSpace(o.Dir) == "" {
			o.Dir = def
		}
	}
	if err := askExisting(o, x, run); err != nil || o.KeepTrial {
		return err
	}
	var taskField huh.Field
	if o.TaskFile != "" {
		taskField = huh.NewNote().Title("Task file").
			Description(x.noteText(o.TaskFile) + "\nThe worker gets this text exactly as it is.")
	} else {
		taskField = huh.NewText().Title("What should the user accomplish?").
			Description("Write it as the customer would ask. Do not mention evaluation, AJX or expected problems.\nEnter: new line · Tab: continue").
			Lines(4).Value(&o.Task).Validate(required("the task"))
	}
	materialsTitle, reach := "Materials the worker may use", ""
	switch {
	case o.TaskFile != "":
		reach = "The worker gets only the task file. Name them there too: here AJX only records them."
	case o.TaskVerbatim:
		reach = "AJX adds these to the end of your task, unless it names them already."
	}
	if x.lineBased() && reach != "" {
		materialsTitle += ". " + reach // the line-based form prints titles only
	}
	if err := run(
		taskField,
		huh.NewText().Title(materialsTitle).
			Description(strings.TrimSpace(reach+"\nOne URL or document per line (optional). Paste a list or type it here.\nEnter: new line · Tab: continue")).Lines(3).Value(&materials),
	); err != nil {
		return err
	}
	if err := run(
		huh.NewSelect[string]().Title(workerTitle).Description(workerHelp).
			Options(harnessOpts...).Value(&o.Harness),
	); err != nil {
		return err
	}
	if err := askModel("Worker model", o.Harness, &o.Model, x); err != nil {
		return err
	}
	if o.Reporter == "" {
		o.Reporter = "claude-code"
		if _, cr := canReport(o.Harness); cr {
			o.Reporter = o.Harness
		}
	}
	var reporterOpts []huh.Option[string]
	for _, name := range ReporterChoices(all) {
		reporterOpts = append(reporterOpts, huh.NewOption(name, name))
	}
	if err := run(
		huh.NewSelect[string]().Title("Reporter").Description(reporterHelp).
			Options(reporterOpts...).Value(&o.Reporter),
	); err != nil {
		return err
	}
	if err := askModel("Reporter model", o.Reporter, &o.ReporterModel, x); err != nil {
		return err
	}
	if err := run(
		huh.NewSelect[string]().Title(checkTitle).Description(checkHelp).Options(
			huh.NewOption("A command succeeds (for example: test -s out.csv)", "shell"),
			huh.NewOption("A file exists (for example: out.csv)", "file"),
			huh.NewOption("A web address answers OK (for example: http://localhost:3000/health)", "http"),
			huh.NewOption("No check yet (add one to trial.toml later)", "none"),
		).Value(&checkKind),
	); err != nil {
		return err
	}
	if checkKind != "none" {
		title, description, _ := checkPrompt(checkKind)
		if x.lineBased() {
			// The line-based form prints titles only: say it all there.
			title += ". " + strings.ReplaceAll(description, "\n", " ")
			if checkKind == "shell" {
				title += ". Only one line can be typed here. Give a check of several lines with --check, or write it into trial.toml later."
			}
			if checkValue != "" {
				title = strings.TrimSuffix(title, ".") + ". Enter keeps what you gave with --check."
			}
		}
		given := strings.TrimSpace(checkValue)
		shown := showTabs(given)
		checkValue = shown
		valid := func(s string) error {
			if s == "" && x.lineBased() {
				s = shown
			}
			if s != shown && strings.Contains(s, oddSign) {
				return errors.New(oddSign + " stands for a character that this field cannot take; give the check with --check, or write it into trial.toml later")
			}
			if checkKind != "shell" && strings.Contains(strings.TrimSpace(s), "\n") {
				return errors.New("only one line fits here; give more checks with --check, or write them into trial.toml later")
			}
			if strings.TrimSpace(s) == "" {
				return errors.New("enter the check (or Esc and start again to choose no check)")
			}
			_, err := ParseCheck(checkPrefix(checkKind) + s)
			return err
		}
		if err := run(huh.NewText().Key(checkField).Title(title).Description(description).
			Lines(5).ExternalEditor(false).Value(&checkValue).Validate(valid)); err != nil {
			return err
		}
		if checkValue == shown {
			checkValue = given // nobody edited it
		} else if !x.lineBased() {
			checkValue = strings.ReplaceAll(checkValue, tabSign, "\t")
		}
	}
	number := intValidator
	if x.lineBased() && checkKind == "shell" {
		number = func(label string, allowEmpty bool) func(string) error { // the next lines of a pasted check land here
			return func(s string) error {
				if err := intValidator(label, allowEmpty)(s); err != nil {
					return fmt.Errorf("%w. If you pasted a check of several lines: %s", err, onlyFirstLine)
				}
				return nil
			}
		}
	}
	limits := []huh.Field{
		huh.NewInput().Title("Time limit for the worker (seconds)").Description(timeLimitHelp).Placeholder(strconv.Itoa(DefaultTimeout)).
			Value(&timeout).Validate(number("the time limit", true)),
		huh.NewInput().Title("Attempts per worker").Description(attemptsHelp).Placeholder("1").
			Value(&reps).Validate(number("attempts", true)),
	}
	budget := ""
	if o.MaxBudgetUSD != nil {
		budget = strconv.FormatFloat(*o.MaxBudgetUSD, 'f', -1, 64)
	}
	if EnforcesBudget(o.Harness) {
		// Asked only where it is enforced: a cap that does nothing would look like protection.
		title := "Spend limit per worker run (USD)"
		help := o.Harness + " stops a worker that reaches it. Reporting calls cost extra."
		if x.lineBased() {
			// The line-based form prints titles only: say it all there,
			// and what Enter keeps (unless that is a flag value init refuses).
			title += ". " + help
			if value, err := spendLimit(budget); err == nil {
				keeps := strconv.Itoa(DefaultBudgetUSD)
				if value != nil {
					keeps = budget
				}
				title += " Enter keeps " + keeps
			}
		}
		limits = append(limits, huh.NewInput().Title(title).Description(help).
			Placeholder(strconv.Itoa(DefaultBudgetUSD)).Value(&budget).Validate(func(s string) error {
			_, err := spendLimit(s)
			return err
		}))
	}
	limits = append(limits,
		huh.NewInput().Title("Starting files (optional)").Description("A folder copied into every fresh workspace").
			Value(&o.Fixture).Validate(func(s string) error {
			if strings.TrimSpace(s) == "" {
				return nil
			}
			if st, err := os.Stat(strings.TrimSpace(s)); err != nil || !st.IsDir() {
				return fmt.Errorf("%s is not a folder", s)
			}
			return nil
		}),
		huh.NewSelect[string]().Title("Where does the worker run?").Description(whereHelp).Options(
			huh.NewOption("This machine, in a fresh folder (not a sandbox)", "local"),
			huh.NewOption("A container (a prepared local Docker image)", "container"),
		).Value(&env),
	)
	x.dropPaste = checkKind != "none"
	err := run(limits...)
	x.dropPaste = false
	if err != nil {
		return err
	}
	if EnforcesBudget(o.Harness) {
		// A typed answer that is not an amount is refused on the spot. What
		// is left here is a flag value kept by Enter in the line-based form
		// (left for Resolve to refuse) or input that ended (the default).
		if value, err := spendLimit(budget); err == nil {
			o.MaxBudgetUSD = value
		}
	}
	if env == "container" {
		if err := run(huh.NewInput().Title("Container image").
			Description("An immutable local image id (sha256:...) or name@sha256:digest").
			Value(&o.Image).Validate(required("the image"))); err != nil {
			return err
		}
	}
	o.Materials, o.MaterialsAsked = lines(materials), true
	o.Checks = otherChecks
	if checkKind != "none" {
		o.Checks = append([]string{checkPrefix(checkKind) + strings.TrimSpace(checkValue)}, otherChecks...)
	} else if len(o.CheckNames) > 0 {
		o.CheckNames = o.CheckNames[1:]
	}
	o.Timeout, _ = strconv.Atoi(strings.TrimSpace(timeout))
	o.Repetitions, _ = strconv.Atoi(strings.TrimSpace(reps))
	o.Fixture = strings.TrimSpace(o.Fixture)
	o.Environment = env
	if env == "local" {
		o.Environment, o.Image = "", ""
	}
	return nil
}

func askModel(title, harness string, value *string, x IO) error {
	const custom = "__ajx_custom_model__"
	selected := strings.TrimSpace(*value)
	if resolved, err := modelcatalog.Resolve(harness, selected); err == nil {
		selected = resolved
	}
	options := []huh.Option[string]{huh.NewOption("Harness default (uses the agent's configured model)", "")}
	found := selected == ""
	for _, id := range modelcatalog.Models(harness) {
		options = append(options, huh.NewOption(id, id))
		found = found || id == selected
	}
	if !found {
		options = append(options, huh.NewOption("Keep current: "+selected, selected))
	}
	options = append(options, huh.NewOption("Custom model ID or alias…", custom))
	field := huh.NewSelect[string]().Title(title + " · " + harness).
		Description("Choose with ↑/↓, / to filter, Enter to continue. Suggestions depend on account access.\n" + modelcatalog.Hint(harness)).
		Height(12).Options(options...).Value(&selected).Validate(func(name string) error {
		if name == custom {
			return nil
		}
		if err := ModelName(name); err != nil {
			return err
		}
		_, err := modelcatalog.Resolve(harness, name)
		return err
	})
	if err := x.run(huh.NewForm(huh.NewGroup(field))); err != nil {
		return err
	}
	if selected == custom {
		field := huh.NewInput().Title(title + " · custom ID").
			Description(modelcatalog.Hint(harness)).Value(value).
			Validate(func(name string) error {
				if err := ModelName(name); err != nil {
					return err
				}
				_, err := modelcatalog.Resolve(harness, name)
				return err
			})
		if err := x.run(huh.NewForm(huh.NewGroup(field))); err != nil {
			return err
		}
		selected = *value
	}
	resolved, err := modelcatalog.Resolve(harness, selected)
	if err == nil {
		*value = resolved
	}
	return err
}

// spendLimit reads the spend limit answer: empty keeps the default (nil).
func spendLimit(s string) (*float64, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil, nil
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) || v <= 0 {
		return nil, errors.New("the spend limit must be a number above 0, for example 5")
	}
	return &v, nil
}

// checkPrompt is what the form asks for one kind of check: a title, and a
// sentence on what the check does that ends in an example. (The example is
// not a greyed placeholder: in this form a placeholder is a default that
// Enter accepts.)
func checkPrompt(kind string) (title, description, example string) {
	switch kind {
	case "file":
		title, description, example = "File to look for", "A file name or pattern, looked for in the folder where the agent worked.", "out.csv"
	case "http":
		title, description, example = "Web address to ask", "The check passes when the address answers with status 200 (OK).", "http://localhost:3000/health"
	default:
		title, description, example = "Command to run", "It runs in the folder where the agent worked. The check passes when it exits with code 0.", "test -s out.csv"
	}
	return title, description + "\nFor example: " + example, example
}

func checkPrefix(kind string) string {
	switch kind {
	case "file":
		return "file:"
	case "http":
		return "http:"
	}
	return "shell:"
}

func slug(s string) string { return Slug(s) }

// Confirm shows the summary and asks to write the files.
func Confirm(o Options, x IO) (bool, error) {
	ok := true
	title, yes := "Write trial.toml and task-prompt.md?", "Write"
	if dir, err := ResolvePath(o.Dir); err == nil && o.KeepPrompt {
		title = "Write trial.toml? task-prompt.md stays as it is."
	} else if there := existing(dir); err == nil && o.Force && len(there) > 0 {
		title, yes = "Replace "+strings.Join(there, " and ")+" in "+o.Dir+"? What is there now is lost.", "Replace"
	}
	form := huh.NewForm(huh.NewGroup(
		huh.NewNote().Title("Review").Description(x.noteText(Summary(o, false))),
		huh.NewConfirm().Title(title).Affirmative(yes).Negative("Cancel").Value(&ok),
	))
	if err := x.run(form); err != nil {
		if errors.Is(err, ErrAborted) {
			return false, nil
		}
		return false, err
	}
	return ok, nil
}

// NextStep asks what to do after writing.
func NextStep(x IO) (string, error) {
	choice := NextConsole
	form := huh.NewForm(huh.NewGroup(
		huh.NewSelect[string]().Title("Next").Options(
			huh.NewOption("Open the AJX Console to review and start it", NextConsole),
			huh.NewOption("Run ajx doctor (readiness check, no model calls)", NextDoctor),
			huh.NewOption("Exit", NextExit),
		).Value(&choice),
	))
	if err := x.run(form); err != nil {
		if errors.Is(err, ErrAborted) {
			return NextExit, nil
		}
		return "", err
	}
	return choice, nil
}

// Summary is the plan as aligned text (styled when color is true).
func Summary(o Options, color bool) string {
	key := lipgloss.NewStyle().Bold(true)
	if !color {
		key = lipgloss.NewStyle()
	}
	orDefault := func(v, def string) string {
		if strings.TrimSpace(v) == "" {
			return def
		}
		return v
	}
	checks := "none yet: add a [[verify]] check before running"
	if len(o.Checks) > 0 {
		var parts []string
		for i, raw := range o.Checks {
			c, err := ParseCheck(raw)
			if err == nil {
				part := c.Type + ": " + strings.ReplaceAll(showTabs(c.Value), "\n", "\n"+strings.Repeat(" ", 13))
				if i < len(o.CheckNames) {
					part += " (" + o.CheckNames[i] + ")"
				}
				if strings.Contains(c.Value, "\t") {
					part += " (" + tabSign + " is a tab)"
				}
				parts = append(parts, part)
			}
		}
		checks = strings.Join(parts, "\n"+strings.Repeat(" ", 13))
	}
	materials := orDefault(strings.Join(o.Materials, ", "), "none listed")
	if o.TaskVerbatim && len(o.Materials) > 0 { // what becomes of them stands first: a long list can leave the screen
		var parts []string
		left := o.materialsLeft()
		if len(left) > 0 && o.TaskFile != "" {
			parts = append(parts, "NOT given to the worker, only recorded. The task file does not name:", strings.Join(left, ", "))
		} else if len(left) > 0 {
			parts = append(parts, `added to the end of your task, under "`+materialsHead+`"`, strings.Join(left, ", "))
		}
		if named := slices.DeleteFunc(slices.Clone(o.Materials), func(m string) bool { return slices.Contains(left, m) }); len(named) > 0 {
			parts = append(parts, "named in your task already: "+strings.Join(named, ", "))
		}
		materials = strings.Join(parts, "\n"+strings.Repeat(" ", 13))
	}
	where := "local (fresh directory; not a sandbox)"
	if o.Environment == "container" {
		where = "container " + o.Image
	}
	rows := [][2]string{
		{"product", o.Product},
		{"folder", orDefault(o.Dir, filepath.Join("trials", slug(o.Product)))},
		{"task", orDefault(oneLine(o.Task, 70), "placeholder: describe it in task-prompt.md")},
		{"materials", materials},
		{"worker", o.Harness + " model=" + orDefault(o.Model, "harness default")},
		{"reporter", orDefault(o.Reporter, o.Harness) + " model=" + orDefault(o.ReporterModel, "harness default")},
		{"check", checks},
		{"time limit", orDefault(itoa(o.Timeout), strconv.Itoa(DefaultTimeout)) + "s"},
		{"attempts", orDefault(itoa(o.Repetitions), "1")},
		{"start files", orDefault(o.Fixture, "none")},
		{"runs in", where},
	}
	budget := o.MaxBudgetUSD
	if budget == nil && EnforcesBudget(o.Harness) {
		value := float64(DefaultBudgetUSD)
		budget = &value
	}
	amount := "none"
	if budget != nil {
		amount = "$" + strconv.FormatFloat(*budget, 'g', -1, 64) + " per worker run"
	}
	switch {
	case EnforcesBudget(o.Harness):
		amount += ", enforced by " + o.Harness + "; excludes reporting"
	case plugin.Source("harness", o.Harness) == "builtin" && budget != nil:
		amount += ", recorded only: not enforced by " + o.Harness
	case plugin.Source("harness", o.Harness) == "builtin":
		amount += ": not enforced by " + o.Harness + "; the time limit is what limits a run"
	default:
		amount += ": ajx cannot tell whether " + o.Harness + " enforces one; count on the time limit"
	}
	rows = append(rows, [2]string{"budget", amount})
	var b strings.Builder
	for _, r := range rows {
		b.WriteString(key.Render(fmt.Sprintf("%-12s", r[0])) + " " + r[1] + "\n")
	}
	return strings.TrimRight(b.String(), "\n")
}

func itoa(n int) string {
	if n <= 0 {
		return ""
	}
	return strconv.Itoa(n)
}

func oneLine(s string, limit int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > limit {
		return string(r[:limit-3]) + "..."
	}
	return s
}
