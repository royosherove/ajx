package wizard

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/royosherove/ajx/internal/spec"
	"github.com/royosherove/ajx/internal/testenv"
	"github.com/royosherove/ajx/internal/util"

	_ "github.com/royosherove/ajx/internal/builtin"
)

// lineReader hands out one line per Read, like a terminal in line mode (the
// accessible form opens a new scanner for every prompt).
type lineReader struct{ lines []string }

func (r *lineReader) Read(p []byte) (int, error) {
	if len(r.lines) == 0 {
		return 0, io.EOF
	}
	n := copy(p, r.lines[0]+"\n")
	r.lines = r.lines[1:]
	return n, nil
}

func TestAccessibleWizardKeepsTaskFileBytesAndBudget(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("PATH", testenv.SystemPath())
	codex := 0
	for i, h := range Harnesses(false) {
		if h.Name == "codex" {
			codex = i + 1
		}
	}
	budget := 2.5
	o := Options{Dir: filepath.Join(t.TempDir(), "trial"), TaskFile: "source.md",
		Task: "  Keep café.\r\n\r\n", TaskVerbatim: true, MaxBudgetUSD: &budget}
	in := &lineReader{lines: []string{
		"orders-cli",        // product
		"orders-cli --help", // materials (no task editor for --task-file)
		strconv.Itoa(codex), // worker
		"",                  // model
		"",                  // reporter
		"",                  // reporter model
		"1",                 // shell check
		"test -s result",    // check command
		"300",               // time limit
		"1",                 // attempts
		"",                  // fixture
		"1",                 // local
	}}
	var out bytes.Buffer
	if err := Ask(&o, IO{In: in, Out: &out, Accessible: true}); err != nil {
		t.Fatal(err)
	}
	res, err := Write(o)
	if err != nil || !res.Valid {
		t.Fatalf("write: %+v %v", res, err)
	}
	prompt, err := os.ReadFile(res.PromptFile)
	if err != nil || string(prompt) != "  Keep café.\r\n\r\n" {
		t.Fatalf("wizard changed task file bytes: %q, %v", prompt, err)
	}
	if !strings.Contains(Summary(o, false), "$2.5 per worker") {
		t.Fatalf("budget missing from review: %s", Summary(o, false))
	}
}

// A material that the form asked for reaches the worker with --task too, or the
// form says that it does not.
func TestWizardMaterialsReachTheWorker(t *testing.T) {
	const task, page = "Convert the orders, see https://a.example/docs.", "https://a.example/doc"
	block := "\n\nMaterials you can use:\n- "
	for _, c := range []struct {
		name               string
		o                  Options
		typed              string // "" keeps what the flags gave
		prompt, asks, says string
	}{
		{"typed", Options{Task: task}, page, task + block + page + "\n", "AJX adds these to the end of your task, unless it names them already.",
			"materials    added to the end of your task, under \"Materials you can use:\"\n             " + page + "\nworker"},
		{"several, one of them in the task", Options{Task: task}, "https://a.example/docs " + page, task + block + page + "\n", "", "added to the end of your task, under \"Materials you can use:\"\n             " + page + "\n             named in your task already: https://a.example/docs\nworker"},
		{"from the flags", Options{Task: task, Materials: []string{"x --help"}}, "", task + block + "x --help\n", "", "added to the end of your task, under \"Materials you can use:\"\n             x --help\nworker"},
		{"none", Options{Task: task}, "", task, "", "materials    none listed\n"},
		{"in the task already", Options{Task: task}, "https://a.example/docs", task, "", "materials    named in your task already: https://a.example/docs\nworker"},
		{"a task file", Options{Task: task, TaskFile: "t.md"}, page, task, "here AJX only records them.",
			"NOT given to the worker, only recorded. The task file does not name:\n             " + page + "\nworker"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			t.Setenv("PATH", testenv.SystemPath())
			o := c.o
			o.Dir, o.Product, o.TaskVerbatim = filepath.Join(t.TempDir(), "trial"), "demo", true
			answers := []string{"demo", c.typed, "", "", "", "", "1", "true", "", "", "", "", "1"}
			if o.TaskFile == "" {
				answers = slices.Insert(answers, 1, task) // the line-based form asks for it again
			}
			var out bytes.Buffer
			if err := Ask(&o, IO{In: &lineReader{lines: answers}, Out: &out, Accessible: true}); err != nil {
				t.Fatal(err, out.String())
			}
			said := Summary(o, false)
			res, err := Write(o)
			if err != nil {
				t.Fatal(err)
			}
			o.Task += "\r\n" // as --task "$(...; echo)"
			if text := renderPrompt(o); c.prompt == task && text != o.Task || c.prompt != task && text != c.prompt {
				t.Errorf("a new line at the end: %q", text)
			}
			if prompt, _ := os.ReadFile(res.PromptFile); string(prompt) != c.prompt {
				t.Errorf("prompt %q, not %q", prompt, c.prompt)
			}
			if !strings.Contains(said, c.says) || !strings.Contains(out.String(), c.asks) {
				t.Errorf("does not say it: %s\n%s", said, out.String())
			}
		})
	}
}

func TestAccessibleWizardWritesATrialThatLoads(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("PATH", testenv.SystemPath())
	dir := filepath.Join(t.TempDir(), "orders")
	codex := 0
	for i, h := range Harnesses(false) {
		if h.Name == "codex" {
			codex = i + 1
		}
	}
	in := &lineReader{lines: []string{
		"orders-cli", // product
		dir,          // folder
		"Export the orders to orders.csv and check the row count.", // task
		"orders-cli --help",  // materials
		strconv.Itoa(codex),  // worker
		"",                   // model: harness default
		"",                   // reporter: default (the worker's)
		"",                   // reporter model: harness default
		"1",                  // check: shell
		"test -s orders.csv", // command
		"300",                // time limit
		"2",                  // attempts
		"",                   // fixture
		"1",                  // local
		"y",                  // confirm
		"3",                  // next: exit
	}}
	var out bytes.Buffer
	x := IO{In: in, Out: &out, Accessible: true}
	o := Options{}
	if err := Ask(&o, x); err != nil {
		t.Fatal(err)
	}
	if err := Resolve(&o); err != nil {
		t.Fatal(err)
	}
	ok, err := Confirm(o, x)
	if err != nil || !ok {
		t.Fatalf("confirm: %v %v\n%s", ok, err, out.String())
	}
	res, err := Write(o)
	if err != nil || !res.Valid {
		t.Fatalf("write: %v %+v", err, res)
	}
	step, err := NextStep(x)
	if err != nil || step != NextExit {
		t.Fatalf("next: %q %v", step, err)
	}
	sp, err := spec.Load(res.TrialFile, spec.LoadOpts{})
	if err != nil {
		t.Fatal(err)
	}
	cell := util.Maps(sp["cells"])[0]
	if cell["harness"] != "codex" || util.Get(sp, "reporter", "harness") != "codex" {
		t.Fatalf("harness %v reporter %v\n%s", cell["harness"], util.Get(sp, "reporter", "harness"), out.String())
	}
	if util.Int(util.Get(sp, "trial", "timeout_seconds"), 0) != 300 || util.Int(util.Get(sp, "trial", "repetitions"), 0) != 2 {
		t.Fatalf("limits %v", sp["trial"])
	}
	if v := util.Maps(sp["verify"]); len(v) != 1 || v[0]["run"] != "test -s orders.csv" {
		t.Fatalf("verify %v", v)
	}
	prompt, _ := os.ReadFile(res.PromptFile)
	if !strings.Contains(string(prompt), "Export the orders") || !strings.Contains(string(prompt), "- orders-cli --help") {
		t.Fatalf("prompt %s", prompt)
	}
	if !strings.Contains(out.String(), "codex") || !strings.Contains(Summary(o, false), "test -s orders.csv") {
		t.Fatalf("summary/output:\n%s", out.String())
	}
}

func TestScaffoldSavesModelsForEachSelectedHarness(t *testing.T) {
	for _, tc := range []struct{ harness, model, want string }{
		{"kiro-cli", "opus", "claude-opus-5.5"},
		{"codex", "sol", "gpt-6.1-sol"},
		{"claude-code", "opus", "opus"},
	} {
		o := Options{Dir: filepath.Join(t.TempDir(), "trial"), Product: "orders-cli",
			Harness: tc.harness, Model: tc.model, Reporter: "codex", ReporterModel: "astra"}
		if err := Resolve(&o); err != nil {
			t.Fatal(err)
		}
		result, err := Write(o)
		if err != nil {
			t.Fatal(err)
		}
		sp, err := spec.Load(result.TrialFile, spec.LoadOpts{})
		if err != nil {
			t.Fatal(err)
		}
		if got := util.Maps(sp["cells"])[0]["model"]; got != tc.want {
			t.Fatalf("%s worker model: got %v, want %s", tc.harness, got, tc.want)
		}
		if got := util.Get(sp, "reporter", "model"); got != "gpt-6-astra" {
			t.Fatalf("reporter model: %v", got)
		}
	}
	o := Options{Product: "orders-cli", Harness: "codex", Model: "opus"}
	if err := Resolve(&o); err == nil || !strings.Contains(err.Error(), "not a model alias for codex") {
		t.Fatalf("cross-harness alias: %v", err)
	}
}

func TestRenderWithoutExtrasIsThePythonScaffold(t *testing.T) {
	o := Options{Product: "jq", Harness: "codex"}
	if err := Resolve(&o); err != nil {
		t.Fatal(err)
	}
	trial, prompt, err := Render(o, "/x/My Trial")
	if err != nil {
		t.Fatal(err)
	}
	want := strings.NewReplacer("{id}", "my-trial", "{product}", "jq", "{harness}", "codex", "{reporter}", "codex",
		"{budget_line}", budgetLine("codex", nil)).Replace(trialTemplate)
	if trial != want {
		t.Fatalf("trial differs")
	}
	if !strings.HasPrefix(prompt, "I want to try jq.\n\n<Describe the real outcome") {
		t.Fatalf("prompt %q", prompt)
	}
}

func TestParseCheck(t *testing.T) {
	for raw, want := range map[string]string{
		"test -f x":                 "shell test -f x",
		"shell:echo a:b":            "shell echo a:b",
		"file:out/*.csv":            "file_exists out/*.csv",
		"http://127.0.0.1:8000/":    "http http://127.0.0.1:8000/",
		"http:https://example.com/": "http https://example.com/",
	} {
		c, err := ParseCheck(raw)
		if err != nil || c.Type+" "+c.Value != want {
			t.Errorf("%q: %+v %v", raw, c, err)
		}
	}
	for _, bad := range []string{"", "file:/etc/passwd", "file:../x", "shell:"} {
		if _, err := ParseCheck(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

// What a user typed into the wizard once: a sentence as the product, a model
// with a space, two links on one line and a check that always passes.
func TestWizardInputsThatOnceProducedATrialThatDidNotLoad(t *testing.T) {
	product := "Vercel CLI and Supabase CLI - Set up a TODO app that allows creating and listing todo items. "
	id := Slug(product)
	if !trialSlug.MatchString(id) || len(id) > 48 || strings.HasSuffix(id, ".") {
		t.Fatalf("slug %q is not a valid trial id", id)
	}
	if got := TrialID("trials/" + strings.TrimSpace(product)); !trialSlug.MatchString(got) {
		t.Fatalf("TrialID %q is not a valid trial id", got)
	}
	if TrialID("trials/my-cli") != "my-cli" || TrialID("trials/My CLI") != "my-cli" {
		t.Fatal("valid names must keep the Python CLI's id")
	}
	if err := ModelName("sonnet 5.5"); err == nil || !strings.Contains(err.Error(), "not a model name") {
		t.Fatalf("model with a space accepted: %v", err)
	}
	if err := ModelName("us.anthropic.claude-sonnet-4-5"); err != nil {
		t.Fatal(err)
	}
	got := lines("https://vercel.com/docs/cli https://supabase.com/docs/guides/cli\nthe README at https://example.com/x")
	if len(got) != 3 || got[0] != "https://vercel.com/docs/cli" || got[2] != "the README at https://example.com/x" {
		t.Fatalf("materials %q", got)
	}
	for cmd, trivial := range map[string]bool{`echo "hello"`: true, "true": true, "test -s out.csv": false,
		`echo ok | grep ok`: false, `jq . out.json`: false} {
		if TrivialCheck(cmd) != trivial {
			t.Errorf("TrivialCheck(%q) = %v", cmd, !trivial)
		}
	}
	if err := productName(product); err == nil {
		t.Fatal("a sentence was accepted as the product name")
	}
	if len(Warnings(Options{Checks: []string{`echo "hello"`}})) != 1 {
		t.Fatal("no warning for a check that always passes")
	}
}

// The limits screen uses the console's words ("attempts per worker", never
// "cell") and says what "not a sandbox" means for the person's own files.
func TestLimitsAndReporterScreensUsePlainWords(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("PATH", testenv.SystemPath())
	in := &lineReader{lines: []string{"orders-cli", filepath.Join(t.TempDir(), "trial"), "Export the orders.", "",
		"", "", "", "", "4", "", "", "", "", "1"}}
	var out bytes.Buffer
	o := Options{}
	if err := Ask(&o, IO{In: in, Out: &out, Accessible: true}); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	// The line-based form prints titles and choices.
	for _, text := range []string{"Attempts per worker", "Time limit for the worker (seconds)",
		"This machine, in a fresh folder (not a sandbox)", "A container (a prepared local Docker image)"} {
		if !strings.Contains(out.String(), text) {
			t.Errorf("the screens lack %q:\n%s", text, out.String())
		}
	}
	// The sentences under the questions (the full-screen form shows them; the
	// line-based form does not, so the pictures are the check that they are on screen).
	for name, c := range map[string]struct{ text, want string }{
		"time limit": {timeLimitHelp, "900 seconds is 15 minutes"},
		"attempts":   {attemptsHelp, "fresh run of the same task"},
		"where":      {whereHelp, "the worker runs as you"},
		"container":  {whereHelp, "still has network access"},
		"reporter":   {reporterHelp, "every worker"},
	} {
		if !strings.Contains(c.text, c.want) {
			t.Errorf("%s: %q lacks %q", name, c.text, c.want)
		}
	}
	for _, text := range []string{out.String(), timeLimitHelp, attemptsHelp, whereHelp, reporterHelp} {
		for _, old := range []string{"cell", "no sandbox"} {
			if strings.Contains(text, old) {
				t.Errorf("still says %q: %s", old, text)
			}
		}
	}
	// Under a question about "the worker" the sentence says "worker" too, as the console does.
	for _, text := range []string{timeLimitHelp, attemptsHelp, whereHelp, reporterHelp} {
		if strings.Contains(text, "agent") {
			t.Errorf("says agent where the question says worker: %s", text)
		}
	}
	if DefaultTimeout != 900 {
		t.Errorf("the time limit sentence names 900 seconds, the default is %d", DefaultTimeout)
	}
	// Nothing about the answers changed: defaults, local, no check.
	if o.Timeout != 0 || o.Repetitions != 0 || o.Environment != "" || len(o.Checks) != 0 {
		t.Errorf("answers changed: %+v", o)
	}
}

// The wizard asks for the spend limit where the worker's harness enforces
// one, so a person meets the cost question before a paid run. It is not
// asked where nothing would enforce it: a cap that does nothing would look
// like protection.
func TestWizardAsksForASpendLimitWhereItIsEnforced(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("PATH", testenv.SystemPath())
	position := func(name string) string {
		for i, h := range Harnesses(false) {
			if h.Name == name {
				return strconv.Itoa(i + 1)
			}
		}
		t.Fatalf("no harness %s", name)
		return ""
	}
	ask := func(o Options, harness string, limits ...string) (Options, string) {
		t.Helper()
		lines := append([]string{"orders-cli", filepath.Join(t.TempDir(), "trial"), "Export the orders.", "",
			position(harness), "", "", "", "4"}, limits...)
		var out bytes.Buffer
		if err := Ask(&o, IO{In: &lineReader{lines: lines}, Out: &out, Accessible: true}); err != nil {
			t.Fatalf("%v\n%s", err, out.String())
		}
		return o, out.String()
	}
	const title = "Spend limit per worker run (USD)"
	// claude-code enforces it: asked; Enter keeps the default of 5.
	o, out := ask(Options{}, "claude-code", "", "", "", "", "1")
	// The line-based form prints titles only: the amount Enter keeps is in it.
	if !strings.Contains(out, title+". claude-code stops a worker that reaches it. Reporting calls cost extra. Enter keeps 5") {
		t.Errorf("the line-based form does not say what Enter keeps:\n%s", out)
	}
	if o.MaxBudgetUSD != nil || !strings.Contains(Summary(o, false), "$5 per worker run, enforced by claude-code") {
		t.Fatalf("default: %v\n%s\n%s", o.MaxBudgetUSD, Summary(o, false), out)
	}
	// A typed amount is written.
	o, _ = ask(Options{}, "claude-code", "", "", "2.5", "", "1")
	if o.MaxBudgetUSD == nil || *o.MaxBudgetUSD != 2.5 {
		t.Fatalf("typed 2.5: %v", o.MaxBudgetUSD)
	}
	text, _, err := Render(mustResolve(t, o), "/nowhere/trial")
	if err != nil || !strings.Contains(text, "\nmax_budget_usd = 2.5 ") {
		t.Fatalf("typed 2.5 was not written: %v\n%s", err, text)
	}
	// A wrong amount is refused with a plain sentence, then the next answer is taken.
	o, out = ask(Options{}, "claude-code", "", "", "free", "-1", "0", "NaN", "Inf", "3", "", "1")
	if o.MaxBudgetUSD == nil || *o.MaxBudgetUSD != 3 || strings.Count(out, "the spend limit must be a number above 0, for example 5") != 5 {
		t.Fatalf("after wrong amounts: %v\n%s", o.MaxBudgetUSD, out)
	}
	// A flag value is the default shown, and Enter keeps it.
	flag := 12.5
	o, out = ask(Options{MaxBudgetUSD: &flag}, "claude-code", "", "", "", "", "1")
	if o.MaxBudgetUSD == nil || *o.MaxBudgetUSD != 12.5 || !strings.Contains(out, "Enter keeps 12.5") {
		t.Fatalf("flag 12.5: %v\n%s", o.MaxBudgetUSD, out)
	}
	// A flag value that is not an amount is never turned into the default:
	// it stays as given, and Resolve refuses it.
	zero := 0.0
	o, out = ask(Options{MaxBudgetUSD: &zero}, "claude-code", "", "", "", "", "1")
	if o.MaxBudgetUSD == nil || *o.MaxBudgetUSD != 0 || strings.Contains(out, "Enter keeps") {
		t.Fatalf("flag 0 became %v\n%s", o.MaxBudgetUSD, out)
	}
	if err := Resolve(&o); err == nil || !strings.Contains(err.Error(), "--max-budget-usd must be a finite positive number") {
		t.Fatalf("flag 0 was not refused: %v", err)
	}
	// A large flag value is shown as a person writes it, not as 1e+06.
	million := 1000000.0
	if _, out = ask(Options{MaxBudgetUSD: &million}, "claude-code", "", "", "", "", "1"); !strings.Contains(out, "Enter keeps 1000000\x1b") && !strings.Contains(out, "Enter keeps 1000000 ") {
		t.Errorf("flag 1000000:\n%s", out)
	}
	// codex enforces none: not asked, and a flag value is kept as given.
	o, out = ask(Options{MaxBudgetUSD: &flag}, "codex", "", "", "", "1")
	if strings.Contains(out, title) || o.MaxBudgetUSD == nil || *o.MaxBudgetUSD != 12.5 {
		t.Fatalf("codex: %v\n%s", o.MaxBudgetUSD, out)
	}
}

func mustResolve(t *testing.T, o Options) Options {
	t.Helper()
	if err := Resolve(&o); err != nil {
		t.Fatal(err)
	}
	return o
}

// A first-time person must not meet a bare "Command" prompt: each check kind
// says what it is in plain words and shows an example to copy.
func TestCheckScreensSayWhatToType(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("PATH", testenv.SystemPath())
	for kind, c := range map[string]struct{ name, title, example, says string }{
		"1": {"shell", "Command to run", "test -s out.csv", "exits with code 0"},
		"2": {"file", "File to look for", "out.csv", "folder where the agent worked"},
		"3": {"http", "Web address to ask", "http://localhost:3000/health", "status 200"},
	} {
		in := &lineReader{lines: []string{"orders-cli", filepath.Join(t.TempDir(), "trial"), "Export the orders.", "",
			"", "", "", "", kind, c.example, "", "", "", "", "1"}}
		var out bytes.Buffer
		o := Options{}
		if err := Ask(&o, IO{In: in, Out: &out, Accessible: true}); err != nil {
			t.Fatalf("%s: %v\n%s", c.name, err, out.String())
		}
		// The line-based form prints titles and choices, so the title carries the sentence there.
		for _, text := range []string{c.title + ". ", c.says, "For example: " + c.example, "A command succeeds", "A file exists", "A web address answers", "No check yet"} {
			if !strings.Contains(out.String(), text) {
				t.Errorf("%s: the screens lack %q:\n%s", c.name, text, out.String())
			}
		}
		for _, old := range []string{"glob beneath the workspace", "[[verify]]", "exits 0"} {
			if strings.Contains(out.String(), old) {
				t.Errorf("%s: the screens still say %q", c.name, old)
			}
		}
		// The full-screen form also shows a sentence that ends in the example.
		title, description, example := checkPrompt(c.name)
		if title != c.title || example != c.example || !strings.Contains(description, c.says) ||
			!strings.HasSuffix(description, "\nFor example: "+c.example) {
			t.Errorf("%s: prompt %q, %q, example %q", c.name, title, description, example)
		}
		// The example is a real check of its kind, and only what was typed is kept.
		if _, err := ParseCheck(checkPrefix(c.name) + example); err != nil {
			t.Errorf("%s: the example is not a valid check: %v", c.name, err)
		}
		if len(o.Checks) != 1 || o.Checks[0] != checkPrefix(c.name)+c.example {
			t.Errorf("%s: checks %v", c.name, o.Checks)
		}
	}
}

func TestAProductThatLeadsOutOfTheReportFolderIsRefused(t *testing.T) {
	for _, product := range []string{"..", " ../x ", "/../x"} {
		if productName(product) == nil {
			t.Errorf("the form accepted %q", product)
		}
		_, err := Write(Options{Dir: filepath.Join(t.TempDir(), "trial"), Product: product, Task: "Do the task."})
		if err == nil || !strings.HasPrefix(err.Error(), "--product ") {
			t.Errorf("init %q: %v", product, err)
		}
	}
	for _, product := range []string{"@scope/tool", "/dev/tool", "..x"} {
		if err := productName(product); err != nil {
			t.Errorf("the form refused %q: %v", product, err)
		}
	}
}
