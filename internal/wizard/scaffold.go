// Package wizard scaffolds a trial (`ajx init`): the same trial.toml and
// task-prompt.md as the Python CLI, optionally filled in from flags or from
// an interactive form (huh) that asks for the product, the task, materials,
// harness, model, reporter, success check, limits, fixture and environment.
package wizard

import (
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/royosherove/ajx/internal/environments"
	"github.com/royosherove/ajx/internal/modelcatalog"
	"github.com/royosherove/ajx/internal/plugin"
	"github.com/royosherove/ajx/internal/spec"
	"github.com/royosherove/ajx/internal/util"
)

// Options are everything `ajx init` can write. Zero values keep the Python
// scaffold's defaults and placeholders.
type Options struct {
	Dir, Product, ID           string
	Harness, Reporter          string
	Model, ReporterModel       string
	Task                       string
	TaskVerbatim               bool   // an explicit task input is already the complete worker prompt
	TaskFile                   string // source label; Task holds its bytes read once before the wizard
	Materials                  []string
	MaterialsAsked             bool     // the form asked for them: a verbatim --task gets those that it does not name
	Checks                     []string // shell command, "file:GLOB", "http:URL", "shell:CMD"
	CheckNames                 []string // optional names paired with Checks in order
	ProductVersionCmd          string
	Timeout, Repetitions       int
	MaxBudgetUSD               *float64
	TimeoutSet, RepetitionsSet bool   // distinguish omitted CLI flags from explicit zero
	Fixture                    string // as given (relative to the working directory or absolute)
	Environment, Image         string // "" | "local" | "container"
	Force                      bool
	KeepTrial                  bool   // the wizard's answer: go on with the trial that is in Dir (Keep), write nothing
	KeepPrompt                 bool   // the wizard's answer: Task is the task-prompt.md that is in Dir
	Template                   string // "" or a name from TemplateNames: a task shape with blanks and a check
}

// DefaultTimeout is the worker time limit the scaffold writes, in seconds.
// The small bundled examples (jq-smoke, console-demo, environment-profiles)
// use 300 and the example report's runs took under two minutes; 900 leaves
// room for a slower first task. Larger tasks (examples/trial.toml 1800,
// aws-cloud 3600) pass --timeout.
const DefaultTimeout = 900

// DefaultBudgetUSD is the worker spend cap the scaffold writes for a harness
// that enforces one (the value examples/trial.toml and headless.md use).
const DefaultBudgetUSD = 5

// EnforcesBudget reports whether the harness stops a worker at
// [trial] max_budget_usd.
// shortcut: only claude-code forwards it (builtin/claude_code.go Execute);
// make it a harness capability when a second harness enforces one.
func EnforcesBudget(harness string) bool { return harness == "claude-code" }

// budgetNote says what happens to max_budget_usd with this harness. A plugin
// harness may forward the cap or not, so nothing is claimed for it.
func budgetNote(harness string) string {
	source := plugin.Source("harness", harness)
	// A plugin chooses its harness name; escaped, it cannot end the comment line.
	quoted := tomlString(harness)
	harness = quoted[1 : len(quoted)-1]
	switch {
	case EnforcesBudget(harness):
		return "worker spend cap per run in USD, enforced by " + harness + "; narration and reporter calls are extra"
	case source == "builtin":
		return "not enforced by " + harness + ": timeout_seconds is what limits a run"
	}
	return "ajx cannot tell whether " + harness + " enforces this: count on timeout_seconds to limit a run"
}

// budgetLine is the scaffold's max_budget_usd line: written for a harness
// that enforces it or when asked for, otherwise left as a labeled comment.
func budgetLine(harness string, budget *float64) string {
	value, prefix := float64(DefaultBudgetUSD), ""
	if !EnforcesBudget(harness) {
		prefix = "# "
	}
	if budget != nil {
		prefix, value = "", *budget
	}
	return fmt.Sprintf("%-33s # %s", prefix+"max_budget_usd = "+strconv.FormatFloat(value, 'g', -1, 64), budgetNote(harness))
}

// Check is one parsed success check.
type Check struct {
	Type, Name, Value string
}

// ParseCheck reads a --check value.
func ParseCheck(raw string) (Check, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return Check{}, errors.New("empty --check")
	}
	kind, rest, ok := strings.Cut(raw, ":")
	switch {
	case ok && kind == "file":
		rest = strings.TrimSpace(rest)
		if rest == "" || filepath.IsAbs(rest) || strings.Contains("/"+rest+"/", "/../") {
			return Check{}, fmt.Errorf("--check file:%s must be a glob beneath the workspace, without '..'", rest)
		}
		return Check{"file_exists", rest + " exists", rest}, nil
	case ok && kind == "http":
		url := raw
		if strings.HasPrefix(rest, "http") { // "http:https://..." form
			url = rest
		}
		if err := spec.ValidateHTTPURL(url); err != nil {
			return Check{}, fmt.Errorf("--check %s: %w", raw, err)
		}
		return Check{"http", "responds at " + url, url}, nil
	case ok && kind == "https":
		if err := spec.ValidateHTTPURL(raw); err != nil {
			return Check{}, fmt.Errorf("--check %s: %w", raw, err)
		}
		return Check{"http", "responds at " + raw, raw}, nil
	case ok && kind == "shell":
		raw = strings.TrimSpace(rest)
		if raw == "" {
			return Check{}, errors.New("empty --check shell: command")
		}
	}
	name := raw
	if r := []rune(name); len(r) > 60 {
		name = string(r[:60])
	}
	return Check{"shell", name, raw}, nil
}

// HarnessInfo describes a registered harness for the form and errors.
type HarnessInfo struct {
	Name      string
	Installed bool
	Version   string
	CanReport bool
	Verified  bool
}

// Harnesses lists the registered harnesses (versions only when probe is set).
func Harnesses(probe bool) []HarnessInfo {
	var out []HarnessInfo
	for _, name := range plugin.Names("harness") {
		h, err := plugin.NewHarness(name)
		if err != nil {
			continue
		}
		b := h.Base()
		info := HarnessInfo{Name: name, CanReport: b.CanReport, Verified: b.VerifiedLive}
		if probe {
			info.Installed = h.Available()
			if info.Installed {
				info.Version = h.Version()
			}
		}
		out = append(out, info)
	}
	return out
}

func canReport(name string) (bool, bool) {
	h, err := plugin.NewHarness(name)
	if err != nil {
		return false, false
	}
	return true, h.Base().CanReport
}

// checksProblem says what is wrong with the --check and --check-name flags.
func checksProblem(checks, names []string) error {
	for _, c := range checks {
		if _, err := ParseCheck(c); err != nil {
			return spec.Errorf("%s", err.Error())
		}
	}
	if len(names) > 0 && len(names) != len(checks) {
		return spec.Errorf("provide one --check-name for every --check, in the same order, or omit all check names")
	}
	for _, name := range names {
		if strings.TrimSpace(name) == "" {
			return spec.Errorf("--check-name must not be empty")
		}
	}
	return nil
}

// Resolve checks the options and fills derived values (reporter, id).
// Errors are spec.Error so the CLI exits 2, like the Python CLI.
func Resolve(o *Options) error {
	if o.Harness == "" {
		o.Harness = "claude-code"
	}
	if ok, _ := canReport(o.Harness); !ok {
		return spec.Errorf("unknown harness %s; run `ajx plugins`", pyRepr(o.Harness))
	}
	if o.Reporter == "" {
		if _, cr := canReport(o.Harness); cr {
			o.Reporter = o.Harness
		} else {
			o.Reporter = "claude-code"
		}
	}
	if ok, cr := canReport(o.Reporter); !ok || !cr {
		return spec.Errorf("%s has no restricted reporter adapter", pyRepr(o.Reporter))
	}
	if err := checksProblem(o.Checks, o.CheckNames); err != nil {
		return err
	}
	if o.TaskVerbatim && strings.TrimSpace(o.Task) == "" {
		return spec.Errorf("--task must not be empty")
	}
	if o.Template != "" {
		if _, ok := findTemplate(o.Template); !ok {
			return spec.Errorf("unknown template %s; choose %s", pyRepr(o.Template), strings.Join(TemplateNames(), ", "))
		}
		if strings.TrimSpace(o.Task) != "" {
			return spec.Errorf("--template writes the task; replace its <...> block in task-prompt.md instead of passing a task")
		}
	}
	if b := o.MaxBudgetUSD; b != nil && (math.IsNaN(*b) || math.IsInf(*b, 0) || *b <= 0) {
		return spec.Errorf("--max-budget-usd must be a finite positive number")
	}
	switch o.Environment {
	case "", "local":
	case "container":
		if strings.TrimSpace(o.Image) == "" {
			return spec.Errorf("--environment container needs --image: an immutable local image id (sha256:...) or name@sha256:digest")
		}
		if _, err := environments.NormalizeProfiles(util.M{"container": util.M{
			"backend": "container", "image": o.Image,
		}}, "."); err != nil {
			return spec.Errorf("%s", err)
		}
	default:
		return spec.Errorf("unknown environment %s; choose local or container", pyRepr(o.Environment))
	}
	o.Product = strings.TrimSpace(o.Product)
	if o.Product == "" {
		return spec.Errorf("--product must not be empty")
	}
	// TOML and the task prompt are UTF-8: other bytes would be written as something else.
	// (The image has its own stricter check above.)
	texts := append([]string{o.Product, o.Task, o.ProductVersionCmd, o.Fixture, o.Model, o.ReporterModel}, o.Materials...)
	for _, text := range append(append(texts, o.Checks...), o.CheckNames...) {
		if !utf8.ValidString(text) {
			return spec.Errorf("init values must be valid UTF-8 text")
		}
	}
	if problem := spec.ProductFolderProblem(o.Product); problem != "" {
		return spec.Errorf("--product %s", problem)
	}
	if o.ID != "" && !trialSlug.MatchString(o.ID) {
		return spec.Errorf("--id must be a short lowercase slug")
	}
	for _, m := range []string{o.Model, o.ReporterModel} {
		if err := ModelName(m); err != nil {
			return spec.Errorf("%s", err.Error())
		}
	}
	o.Model, o.ReporterModel = strings.TrimSpace(o.Model), strings.TrimSpace(o.ReporterModel)
	for _, choice := range []struct {
		harness string
		model   *string
	}{{o.Harness, &o.Model}, {o.Reporter, &o.ReporterModel}} {
		resolved, err := modelcatalog.Resolve(choice.harness, *choice.model)
		if err != nil {
			return spec.Errorf("%s", err)
		}
		*choice.model = resolved
	}
	if o.Timeout < 0 || o.Repetitions < 0 || (o.TimeoutSet && o.Timeout == 0) || (o.RepetitionsSet && o.Repetitions == 0) {
		return spec.Errorf("--timeout and --repetitions must be positive")
	}
	return nil
}

func pyRepr(s string) string {
	if strings.Contains(s, "'") && !strings.Contains(s, `"`) {
		return `"` + s + `"`
	}
	return "'" + strings.ReplaceAll(s, "'", `\'`) + "'"
}

var trialSlug = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,47}$`)

// TrialID is the default trial id for a directory: its name lowercased with
// spaces as dashes (as the Python CLI does) when that is a valid trial id,
// else Slug(name), so the scaffold always loads.
func TrialID(dir string) string {
	if id := strings.ReplaceAll(strings.ToLower(filepath.Base(dir)), " ", "-"); trialSlug.MatchString(id) {
		return id
	}
	return Slug(filepath.Base(dir))
}

// Slug turns any text into a valid trial id: lowercase letters, digits and
// . _ -, starting with a letter or digit, at most 48 characters (cut at a
// dash when possible), "my-trial" when nothing is left.
func Slug(s string) string {
	var b strings.Builder
	dash := false
	for _, r := range strings.ToLower(strings.TrimSpace(s)) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '.', r == '_':
			b.WriteRune(r)
			dash = false
		default:
			if !dash {
				b.WriteByte('-')
				dash = true
			}
		}
	}
	out := strings.TrimLeft(b.String(), "-._")
	if len(out) > 48 {
		out = out[:48]
		if i := strings.LastIndexByte(out, '-'); i >= 24 {
			out = out[:i]
		}
	}
	out = strings.TrimRight(out, "-._")
	if out == "" {
		return "my-trial"
	}
	return out
}

// ModelName refuses what no agent CLI accepts as a model (same rule as the
// console's editor).
func ModelName(v string) error {
	name := strings.TrimSpace(v)
	if name == "" {
		return nil
	}
	if strings.ContainsAny(name, " \t\n\r") || strings.HasPrefix(name, "-") || len(name) > 200 {
		return fmt.Errorf("%s is not a model name an agent CLI accepts: use an alias such as sonnet, or the "+
			"provider's model id (no spaces)", pyRepr(name))
	}
	return nil
}

// TrivialCheck reports a shell check that passes whatever the worker did
// (echo, true, :), so it cannot show whether the task succeeded.
func TrivialCheck(cmd string) bool {
	c := strings.TrimSpace(cmd)
	if strings.ContainsAny(c, "|&;><$`") {
		return false
	}
	first := strings.Fields(c + " ")[0]
	return first == "echo" || first == "true" || first == ":" || first == "printf"
}

// Warnings are reasons a scaffold may not test what the user wants.
func Warnings(o Options) []string {
	var out []string
	for _, raw := range o.Checks {
		if c, err := ParseCheck(raw); err == nil && c.Type == "shell" && TrivialCheck(c.Value) {
			out = append(out, fmt.Sprintf("the check %s always passes, so it cannot show whether the task succeeded; "+
				"check the outcome instead (for example a file the task creates, or a command that tests it)", pyRepr(c.Value)))
		}
	}
	return out
}

// tomlString quotes a TOML basic string, so a value can never end its own
// string or start a new line. The Python CLI's _toml_string writes the same bytes.
func tomlString(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		case '\n':
			b.WriteString(`\n`)
		case '\t':
			b.WriteString(`\t`)
		case '\r':
			b.WriteString(`\r`)
		default:
			if r < 0x20 || r == 0x7f {
				fmt.Fprintf(&b, `\u%04X`, r)
			} else {
				b.WriteRune(r)
			}
		}
	}
	b.WriteByte('"')
	return b.String()
}

func tomlArray(items []string) string {
	q := make([]string, len(items))
	for i, s := range items {
		q[i] = tomlString(s)
	}
	return "[" + strings.Join(q, ", ") + "]"
}

// replaceLine swaps the first line starting with prefix (after trimming the
// leading spaces) for repl, keeping its trailing comment when keepComment.
func replaceLine(text, prefix, repl string, keepComment bool) string {
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		if strings.HasPrefix(strings.TrimLeft(line, " "), prefix) {
			if keepComment {
				if j := strings.Index(line, "  #"); j >= 0 {
					comment := strings.TrimLeft(line[j:], " ")
					pad := j + 2 - len(repl)
					if pad < 1 {
						pad = 1
					}
					repl = repl + strings.Repeat(" ", pad) + comment
				}
			}
			lines[i] = repl
			return strings.Join(lines, "\n")
		}
	}
	return text
}

// Render returns trial.toml and task-prompt.md for resolved options.
func Render(o Options, trialDir string) (string, string, error) {
	id := o.ID
	if id == "" {
		id = TrialID(trialDir)
	}
	product := o.Product
	quote := tomlString
	t := strings.NewReplacer("\"{id}\"", quote(id), "\"{product}\"", quote(product),
		"\"{harness}-default\"", quote(o.Harness+"-default"), "\"{harness}\"", quote(o.Harness),
		"\"{reporter}\"", quote(o.Reporter), "{budget_line}", budgetLine(o.Harness, o.MaxBudgetUSD)).Replace(trialTemplate)
	if o.Repetitions > 0 {
		t = replaceLine(t, "repetitions = ", "repetitions = "+strconv.Itoa(o.Repetitions), false)
	}
	if o.Timeout > 0 {
		t = replaceLine(t, "timeout_seconds = ", "timeout_seconds = "+strconv.Itoa(o.Timeout), true)
	}
	if o.ProductVersionCmd != "" {
		t = replaceLine(t, "product_version_cmd = ", "product_version_cmd = "+tomlString(o.ProductVersionCmd), true)
	}
	if len(o.Materials) > 0 {
		t = replaceLine(t, "materials = []", "materials = "+tomlArray(o.Materials), true)
	}
	if o.Fixture != "" {
		rel, err := fixturePath(o.Fixture, trialDir)
		if err != nil {
			return "", "", err
		}
		// Never write a trial that `ajx run` refuses: the template's workspace root and the temp folder.
		fixture := rel
		if !filepath.IsAbs(fixture) {
			fixture = filepath.Join(trialDir, rel)
		}
		if problem := spec.FixtureCopyProblem(util.M{"task": util.M{"fixture_dir": fixture},
			"trial": util.M{"workspace_root": "/tmp", "output_dir": filepath.Join(trialDir, "ajx-reports")}}); problem != "" {
			return "", "", spec.Errorf("--fixture: %s", problem)
		}
		t = replaceLine(t, "# fixture_dir = ", "fixture_dir = "+tomlString(rel), true)
	}
	checks, checkNames, mark := o.Checks, o.CheckNames, ""
	if tpl, ok := findTemplate(o.Template); ok && len(checks) == 0 {
		// The mark sits inside the table, so an editor that rewrites the check drops it.
		checks, checkNames, mark = []string{tpl.Check}, []string{tpl.CheckName}, CheckBlank+"\n"
	}
	if len(checks) > 0 {
		var blocks []string
		for i, raw := range checks {
			c, err := ParseCheck(raw)
			if err != nil {
				return "", "", spec.Errorf("%s", err.Error())
			}
			if len(checkNames) > 0 {
				c.Name = checkNames[i]
			}
			b := "[[verify]]\n" + mark + "name = " + tomlString(c.Name) + "\ntype = " + tomlString(c.Type) + "\n"
			switch c.Type {
			case "file_exists":
				b += "path = " + tomlString(c.Value) + "\n"
			case "http":
				b += "url = " + tomlString(c.Value) + "\n"
			default:
				b += "run = " + tomlString(c.Value) + "\n"
			}
			blocks = append(blocks, b)
		}
		// The markers are matched at the start of a line: a value is one escaped
		// line after its key, so it can never be taken for one.
		marker := "\n# [[teardown]]"
		t = strings.Replace(t, marker, "\n"+strings.Join(blocks, "\n")+marker, 1)
	}
	if o.ReporterModel != "" {
		t = strings.Replace(t, "# model = \"your-model\"\n", "model = "+tomlString(o.ReporterModel)+"\n", 1)
	}
	if o.Model != "" {
		t = replaceLine(t, "# model = \"your-model\"            # or models", "model = "+tomlString(o.Model), false)
	}
	if o.Environment == "container" {
		t = replaceLine(t, "# environment = \"developer\"", "environment = \"container\"            # [environments.container] above", false)
		block := containerProfile(o.Image, o.Timeout)
		t = strings.Replace(t, "\n[reporter]", "\n"+block+"\n[reporter]", 1)
	}
	return t, renderPrompt(o), nil
}

func containerProfile(image string, timeout int) string {
	lifetime := min(max(3600, timeout+1800), 86400) // checks, cleanup and narration come after the worker's limit
	return "[environments.container]          # the worker runs in a local Docker container (see references/environments.md)\n" +
		"backend = \"container\"\n" +
		"image = " + tomlString(image) + "\n" +
		"network = \"bridge\"\n" +
		"required = [\"filesystem_isolation\", \"non_root\", \"resource_limits\", \"lifetime\"]\n" +
		"permissions = { filesystem = \"isolated\", root = \"forbid\", package_install = \"user\" }\n" +
		"limits = { cpus = 1, memory_mb = 1024, pids = 256, tmpfs_mb = 64, lifetime_seconds = " + strconv.Itoa(lifetime) + " }\n"
}

func renderPrompt(o Options) string {
	if o.TaskVerbatim {
		text := o.Task
		if left := o.materialsLeft(); o.MaterialsAsked && o.TaskFile == "" && len(left) > 0 {
			text = strings.TrimRight(text, "\r\n") + "\n" + materialsBlock(left)
		}
		return text
	}
	if tpl, ok := findTemplate(o.Template); ok {
		return "I want to try " + o.Product + ".\n\n" + strings.ReplaceAll(tpl.Prompt, "{product}", o.Product) +
			"\n\n" + placeholderBlock()
	}
	if strings.TrimSpace(o.Task) == "" {
		return strings.ReplaceAll(promptTemplate, "{product}", o.Product)
	}
	var b strings.Builder
	b.WriteString("I want to try " + o.Product + ".\n\n")
	b.WriteString(strings.TrimSpace(o.Task) + "\n")
	if len(o.Materials) > 0 {
		b.WriteString(materialsBlock(o.Materials))
	}
	return b.String()
}

func materialsBlock(materials []string) string {
	return "\n" + materialsHead + "\n- " + strings.Join(materials, "\n- ") + "\n"
}

const materialsHead = "Materials you can use:"

// materialsLeft are the materials that the task text does not name itself. A
// longer address that begins with one does not name it.
func (o Options) materialsLeft() (left []string) {
	for _, m := range o.Materials {
		if !regexp.MustCompile("(?:^|[\\s\"'<(\\[`|*])" + regexp.QuoteMeta(m) + "[.,:;!?]*(?:$|[\\s\"'>)\\]`|*])").MatchString(o.Task) {
			left = append(left, m)
		}
	}
	return left
}

// fixturePath is the fixture_dir value. A relative path stays relative: it is
// rewritten from the working directory to the trial directory, which is where
// the loader reads it from, so the file holds no absolute path (a fixture in
// another tree is still reached by its folder names, after the ".." parts). An
// absolute path stays absolute, except inside the trial directory, where it
// is written relative so that it moves with the trial. The folder must exist.
func fixturePath(given, trialDir string) (string, error) {
	abs, err := filepath.Abs(given)
	if err != nil {
		return "", err
	}
	if st, err := os.Stat(abs); err != nil || !st.IsDir() {
		return "", spec.Errorf("fixture directory not found: %s", abs)
	}
	// Compare real folders (the trial directory is already resolved), but keep
	// the fixture's own name: a fixture that is a link stays that link.
	parent, err := ResolvePath(filepath.Dir(abs))
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(trialDir, filepath.Join(parent, filepath.Base(abs)))
	inside := err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
	if err == nil && (inside || !filepath.IsAbs(given)) {
		return filepath.ToSlash(rel), nil
	}
	return abs, nil
}

// ResolvePath is Python's Path.resolve(strict=False): absolute, with the
// symlinks of the longest existing prefix resolved (/tmp -> /private/tmp).
func ResolvePath(p string) (string, error) {
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	rest := ""
	cur := abs
	for {
		if real, err := filepath.EvalSymlinks(cur); err == nil {
			return filepath.Join(real, rest), nil
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return abs, nil
		}
		rest = filepath.Join(filepath.Base(cur), rest)
		cur = parent
	}
}

// Result says what Write did.
type Result struct {
	Dir, TrialFile, PromptFile string
	PromptSHA256               string
	Written, Kept              []string
	ID                         string
	Valid                      bool
	Problem                    string // why the written trial does not load, when !Valid
	Harness, Reporter          string // effective values loaded from trial.toml
	Harnesses                  []string
	TaskSet                    bool // the prompt holds no line of the scaffold's placeholder
	VerifyChecks               int
	CheckBlank                 bool // a template's check still carries its "make this stricter" mark
}

// Write renders and writes the files (existing files are kept unless Force).
func Write(o Options) (*Result, error) {
	if err := Resolve(&o); err != nil {
		return nil, err
	}
	if strings.TrimSpace(o.Dir) == "" {
		return nil, spec.Errorf("trial directory must not be empty")
	}
	dir, err := ResolvePath(o.Dir)
	if err != nil {
		return nil, err
	}
	trialText, promptText, err := Render(o, dir)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	res := &Result{Dir: dir, TrialFile: filepath.Join(dir, "trial.toml"), PromptFile: filepath.Join(dir, "task-prompt.md")}
	if o.Template != "" && !o.Force {
		// A template's check tests the file its own task asks for; it never mixes with kept files.
		for _, path := range []string{res.TrialFile, res.PromptFile} {
			if _, err := os.Lstat(path); err == nil {
				return nil, spec.Errorf("--template does not change an existing trial: %s exists; use a new folder or --force", path)
			}
		}
	}
	for _, f := range []struct{ path, text string }{{res.TrialFile, trialText}, {res.PromptFile, promptText}} {
		if _, err := os.Stat(f.path); err == nil && !o.Force {
			res.Kept = append(res.Kept, f.path)
			continue
		}
		if err := os.WriteFile(f.path, []byte(f.text), 0o644); err != nil {
			return nil, err
		}
		res.Written = append(res.Written, f.path)
	}
	return res, res.inspect()
}

// Keep is Write for the trial that is already in dir: nothing is written.
func Keep(dir string) (*Result, error) {
	dir, err := ResolvePath(dir)
	if err != nil {
		return nil, err
	}
	res := &Result{Dir: dir, TrialFile: filepath.Join(dir, "trial.toml"), PromptFile: filepath.Join(dir, "task-prompt.md")}
	for _, name := range existing(dir) {
		res.Kept = append(res.Kept, filepath.Join(dir, name))
	}
	return res, res.inspect()
}

// inspect fills in what the files that are there now say.
func (res *Result) inspect() (err error) {
	if util.Contains(append(res.Written, res.Kept...), res.PromptFile) {
		if res.PromptSHA256, err = util.Sha256File(res.PromptFile); err != nil {
			return err
		}
	}
	if sp, err := spec.Load(res.TrialFile, spec.LoadOpts{SkipReadiness: true}); err != nil {
		res.Problem = err.Error()
	} else {
		res.Valid = true
		res.ID = util.S(util.Get(sp, "trial", "id"))
		res.Reporter = util.S(util.Get(sp, "reporter", "harness"))
		for _, c := range util.Maps(sp["cells"]) {
			h := util.S(c["harness"])
			if !util.Contains(res.Harnesses, h) {
				res.Harnesses = append(res.Harnesses, h)
			}
		}
		if len(res.Harnesses) == 1 {
			res.Harness = res.Harnesses[0]
		}
		res.VerifyChecks = len(util.List(sp["verify"]))
		res.TaskSet = !HasPlaceholder(util.S(util.Get(sp, "task", "prompt_text")))
		if text, err := os.ReadFile(res.TrialFile); err == nil {
			for _, line := range strings.Split(string(text), "\n") {
				res.CheckBlank = res.CheckBlank || strings.TrimSpace(line) == CheckBlank
			}
		}
	}
	return nil
}

// Missing lists the required settings that are still empty (flag names).
func Missing(o Options) []string {
	var out []string
	if o.Dir == "" {
		out = append(out, "dir")
	}
	if o.Product == "" {
		out = append(out, "--product")
	}
	return out
}

// ReporterChoices are the harnesses that can report, sorted.
func ReporterChoices(all []HarnessInfo) []string {
	var out []string
	for _, h := range all {
		if h.CanReport {
			out = append(out, h.Name)
		}
	}
	sort.Strings(out)
	return out
}

const trialTemplate = `# AJX trial file. Everything the matrix needs, in one place. See examples/trial.toml.
[trial]
id = "{id}"
product = "{product}"
product_version_cmd = ""          # e.g. "mytool --version"; recorded before and after each run
workspace_root = "/tmp"           # fresh unnamed workspace per run is created here (outside the report dir)
repetitions = 1
parallel = 1                      # >1 makes wall-clock incomparable (recorded)
timeout_seconds = 900             # worker time limit per run, in seconds; a run that reaches it is stopped
narrate_timeout_seconds = 900     # for the resumed self-narration and reporter calls
{budget_line}
order_seed = 0
cache = "isolated"                # isolated | shared package caches
shell_startup = "inherit"         # skip: redirect ZDOTDIR and unset BASH_ENV/ENV (legacy local runs; not a file-read boundary)

[task]
prompt_file = "task-prompt.md"    # exact bytes are hashed; never edited by ajx
materials = []                    # URLs/docs the prompt points the agent to (recorded)
human = "unavailable"             # headless: a required human action is recorded as a Gate
# fixture_dir = "fixture"         # copied into every fresh workspace before setup
# identity_cmd = "aws sts get-caller-identity --profile my-sandbox"   # the account the worker acts in;
                                  # doctor runs it in the worker's own tool shell and fails if it errors

# [env]                           # worker env. Not for credentials the model also uses (Bedrock reads
# MY_VAR = "x"                    # AWS_*): doctor warns on collisions and on values the shell overrides

# [[preflight]]                   # must pass before each worker starts; same env as verify/teardown
# name = "task credentials work"
# run = "aws sts get-caller-identity --profile my-sandbox"

# [[setup]]                       # before the clock; recorded as preinstalled setup. It runs as you, like checks and teardown:
                                  # give a database its own name for each attempt, or yours is used
# run = "createdb shop_$AJX_RUN_TOKEN && sed -i.bak s/shop_dev/shop_$AJX_RUN_TOKEN/ .env"

# [[verify]]                      # deterministic checks run by ajx AFTER the agent stops
                                  # a shell check runs in the run's workspace (where the agent worked) on the machine running ajx,
                                  # or inside a declared [environments.*] environment with location = "environment";
                                  # $AJX_TRIAL_DIR is this file's host folder (not mounted in a container)
# name = "project created"
# type = "file_exists"            # shell | file_exists | http (plugins can add more)
# path = "*/package.json"

# [[teardown]]                    # always runs; delete here what the task text asked to tag with $AJX_RUN_TOKEN
# run = "dropdb --if-exists shop_$AJX_RUN_TOKEN"

[reporter]                        # fixed across cells so report quality is not a confounder
harness = "{reporter}"
# model = "your-model"
# auth = "inherit"

[[cells]]
id = "{harness}-default"
harness = "{harness}"
# model = "your-model"            # or models = ["model-a", "model-b"]: one cell per model
config = "clean"                  # request supported isolation; inspect doctor/report limits; user = normal config
# auth = "inherit"                # or a [auth.*] profile name, or an auth type (ajx plugins)
# environment = "developer"      # named [environments.developer] profile
# agent_configuration = "plain"  # named [agent_configurations.plain] profile
`

const promptTemplate = `I want to try {product}.

<Describe the real outcome you want, as a customer would. Name the materials the agent may use
(for example the GitHub README URL). State the boundaries (account/profile/region, spend limit,
what to clean up). Do not mention evaluation, AJX, or expected problems.>
`
