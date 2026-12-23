package advice

import (
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"

	_ "github.com/royosherove/ajx/internal/builtin"
	"github.com/royosherove/ajx/internal/spec"
)

func read(t *testing.T, path ...string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(append([]string{"..", ".."}, path...)...))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// The console page's coach and this package list the same items. The page
// script is not edited here, so this test is what keeps the two in step.
func TestItemsMatchTheConsolePage(t *testing.T) {
	js := read(t, "skills", "ajx", "assets", "console.js")
	start := strings.Index(js, "function items(m) {")
	if start < 0 {
		t.Fatal("console.js has no `function items(m)`: the coach moved; point this test at it")
	}
	body := js[start:]
	end := strings.Index(body, "return I;")
	if end < 0 {
		t.Fatal("the coach's item list has no end")
	}
	var page []string
	seen := map[string]bool{}
	for _, m := range regexp.MustCompile(`\bid\s*:\s*["'`+"`"+`]([^"'`+"`"+`]+)["'`+"`"+`]`).FindAllStringSubmatch(body[:end], -1) {
		if !seen[m[1]] {
			seen[m[1]] = true
			page = append(page, m[1])
		}
	}
	if !reflect.DeepEqual(page, IDs) {
		t.Fatalf("coach items drifted:\n  console.js: %d %v\n  advice.IDs: %d %v", len(page), page, len(IDs), IDs)
	}
	// An item can also arrive without a literal id (I.push(make(m))): the
	// page pushes its ten items in this many places.
	if pushes := strings.Count(body[:end], "I.push("); pushes != 19 {
		t.Fatalf("the coach now pushes items in %d places, not 19: check for a new or removed item, then update this count", pushes)
	}
}

func TestPromptLintMatchesTheConsole(t *testing.T) {
	src := read(t, "internal", "console", "paths.go")
	start := strings.Index(src, "var promptLint = ")
	if start < 0 {
		t.Fatal("internal/console has no promptLint: the lint list moved; point this test at it")
	}
	block := src[start:]
	end := strings.Index(block, "\n}\n")
	if end < 0 {
		t.Fatal("the console's promptLint list has no end")
	}
	block = block[:end]
	found := regexp.MustCompile("regexp\\.MustCompile\\(`([^`]+)`\\), \"([^\"]+)\"").FindAllStringSubmatch(block, -1)
	if len(found) != len(PromptLint) {
		t.Fatalf("console has %d lint rules, advice has %d", len(found), len(PromptLint))
	}
	for i, m := range found {
		if PromptLint[i].Re.String() != m[1] || PromptLint[i].Why != m[2] {
			t.Errorf("lint rule %d drifted: console %q %q, advice %q %q", i, m[1], m[2], PromptLint[i].Re, PromptLint[i].Why)
		}
	}
}

// consoleProblem is the pattern the console page uses to pick problem lines
// out of `ajx validate` output (internal/console check).
func consoleProblem(t *testing.T) *regexp.Regexp {
	t.Helper()
	m := regexp.MustCompile("var problemRe = regexp\\.MustCompile\\(`([^`]+)`\\)").FindStringSubmatch(read(t, "internal", "console", "journal.go"))
	if m == nil {
		t.Fatal("internal/console has no problemRe: the readiness check moved; point this test at it")
	}
	return regexp.MustCompile(m[1])
}

const scaffold = "[trial]\nid = \"t\"\nproduct = \"p\"\n%TRIAL%\n[task]\nprompt_file = \"task-prompt.md\"\n%TASK%\n"

const boxed = "[[cells]]\nid = \"a\"\nharness = \"codex\"\nauth = \"codex-chatgpt\"\nenvironment = \"box\"\n"

const oneCell = "[[cells]]\nid = \"a\"\nharness = \"claude-code\"\n"

func load(t *testing.T, trial, task, rest, prompt string) map[string]Item {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	if err := os.WriteFile(filepath.Join(dir, "task-prompt.md"), []byte(prompt), 0o644); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "trial.toml")
	text := strings.NewReplacer("%TRIAL%", trial, "%TASK%", task).Replace(scaffold) + rest
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	sp, err := spec.Load(path, spec.LoadOpts{SkipReadiness: true})
	if err != nil {
		t.Fatalf("%v\n%s", err, text)
	}
	items := For(sp)
	if len(items) != len(IDs) {
		t.Fatalf("want %d items, got %d", len(IDs), len(items))
	}
	out := map[string]Item{}
	for i, item := range items {
		if item.ID != IDs[i] || item.Title == "" || item.Text == "" {
			t.Fatalf("item %d: %+v", i, item)
		}
		if (item.State == Todo) != (item.Fix != nil) || (item.State != Todo && item.State != Done) {
			t.Fatalf("a todo item, and only a todo item, has a fix: %+v", item)
		}
		if item.Fix != nil && (item.Fix.Change == "" || !filepath.IsAbs(item.Fix.File)) {
			t.Fatalf("a fix names a file and a change: %+v", item)
		}
		if item.Fix != nil && (consoleProblem(t).MatchString(item.Line()) || strings.Contains(item.Line(), "\n")) {
			t.Fatalf("the console would read this line as a problem: %q", item.Line())
		}
		if len(item.Line()) > 200 {
			t.Fatalf("a plain line stays short: %q", item.Line())
		}
		out[item.ID] = item
	}
	return out
}

func todo(items map[string]Item) []string {
	var out []string
	for _, id := range IDs {
		if items[id].State == Todo {
			out = append(out, id)
		}
	}
	return out
}

func TestRules(t *testing.T) {
	verify := "[[verify]]\nname = \"made\"\ntype = \"file_exists\"\npath = \"out.txt\"\n"
	strong := "[reporter]\nharness = \"claude-code\"\nmodel = \"sonnet\"\n"
	good := verify + strong + oneCell
	container := "[environments.box]\nbackend = \"container\"\nimage = \"sha256:" + strings.Repeat("a", 64) + "\"\n"
	for _, tc := range []struct {
		name, trial, task, rest, prompt string
		want                            []string
	}{
		{"fresh scaffold", "", "", oneCell, "Install it.\n", []string{"checks", "rep"}},
		{"all done", "", "", good, "Install it.\n", nil},
		{"prompt says it is observed", "", "", good, "This is a test of AJX.\n", []string{"neutral"}},
		{"prompt with the console's problem words", "", "", good, "Avoid the known problems. WARNING: FAILED error: x\n", []string{"neutral"}},
		{"bash-only command over several lines", "", "", good + "[[teardown]]\nrun = \"\"\"\nif [[ -f x ]]; then\n  rm x\nfi\n\"\"\"\n", "x\n",
			[]string{"acct"}},
		{"personal setup on the machine", "", "", verify + strong + oneCell + "config = \"user\"\n", "x\n", []string{"clean"}},
		{"weak reporter", "", "", verify + "[reporter]\nharness = \"claude-code\"\nmodel = \"claude-haiku-4-5\"\n" + oneCell, "x\n",
			[]string{"rep"}},
		{"two models with one attempt", "", "", verify + strong + "[[cells]]\nid = \"a\"\nharness = \"claude-code\"\nmodels = [\"sonnet\", \"opus\"]\n",
			"x\n", []string{"att"}},
		{"two models with three attempts", "repetitions = 3", "", verify + strong +
			"[[cells]]\nid = \"a\"\nharness = \"claude-code\"\nmodels = [\"sonnet\", \"opus\"]\n", "x\n", nil},
		{"models its agent does not take", "repetitions = 3", "", verify + strong + "[adapters.x]\nexecute = [\"x\", \"{prompt}\"]\nclean_args = []\n" +
			"[[cells]]\nid = \"a\"\nharness = \"x\"\nmodels = [\"m\", \"n\"]\n", "x\n", []string{"one"}},
		{"an effort its agent does not take", "repetitions = 3", "", verify + strong + "[[cells]]\nid = \"a\"\nharness = \"cursor-agent\"\neffort = \"low\"\n" +
			"[[cells]]\nid = \"b\"\nharness = \"cursor-agent\"\neffort = \"high\"\n", "x\n", []string{"clean", "one"}},
		{"identical workers", "repetitions = 3", "", good + "[[cells]]\nid = \"b\"\nharness = \"claude-code\"\n", "x\n", []string{"one"}},
		{"workers differ in one thing", "repetitions = 3", "", good + "model = \"sonnet\"\n" +
			"[[cells]]\nid = \"b\"\nharness = \"claude-code\"\nmodel = \"opus\"\n", "x\n", nil},
		{"another agent brings its own model", "repetitions = 3", "", good + "model = \"sonnet\"\n" +
			"[[cells]]\nid = \"b\"\nharness = \"codex\"\nmodel = \"gpt-x\"\n", "x\n", nil},
		{"workers differ in two things", "repetitions = 3", "", good + "model = \"sonnet\"\n" +
			"[[cells]]\nid = \"b\"\nharness = \"claude-code\"\nmodel = \"opus\"\neffort = \"high\"\n", "x\n", []string{"one"}},
		{"parallel", "parallel = 2", "", good, "x\n", []string{"par"}},
		{"cell ids with the console's problem words", "repetitions = 3", "identity_cmd = \"true\"", verify + strong +
			"[[cells]]\nid = \"failed\"\nharness = \"claude-code\"\nconfig = \"user\"\n" +
			"[[cells]]\nid = \"warning\"\nharness = \"claude-code\"\nconfig = \"user\"\n", "x\n", []string{"clean", "one", "acct", "box"}},
		{"bash-only cleanup", "", "", good + "[[teardown]]\nrun = \"[[ -f x ]] && rm x\"\n", "x\n", []string{"acct"}},
		{"account without preflight", "", "identity_cmd = \"true\"", good, "x\n", []string{"acct", "box"}},
		{"account without cleanup", "", "identity_cmd = \"true\"", good + "[[preflight]]\nrun = \"true\"\n", "x\n", []string{"acct", "box"}},
		{"account on the machine", "", "identity_cmd = \"true\"", good + "[[preflight]]\nrun = \"true\"\n[[teardown]]\nrun = \"true\"\n",
			"x\n", []string{"box"}},
		{"account in a container", "", "identity_cmd = \"true\"", verify + strong + container + boxed +
			"[[preflight]]\nrun = \"true\"\n[[teardown]]\nrun = \"true\"\n", "x\n", nil},
		{"every check inside the worker", "", "", strong + container + boxed +
			"[[verify]]\nname = \"made\"\nrun = \"test -f out.txt\"\nlocation = \"environment\"\n", "x\n", []string{"checks"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			items := load(t, tc.trial, tc.task, tc.rest, tc.prompt)
			if got := todo(items); !reflect.DeepEqual(got, tc.want) {
				for _, id := range got {
					t.Logf("%s: %s", id, items[id].Text)
				}
				t.Fatalf("todo: want %v, got %v", tc.want, got)
			}
		})
	}
}

func TestFixNamesTheFileToEdit(t *testing.T) {
	items := load(t, "", "", oneCell, "This is a test.\n")
	if fix := items["checks"].Fix; filepath.Base(fix.File) != "trial.toml" || !strings.Contains(fix.Change, "[[verify]]") {
		t.Fatalf("checks fix: %+v", fix)
	}
	if fix := items["neutral"].Fix; filepath.Base(fix.File) != "task-prompt.md" {
		t.Fatalf("neutral fix: %+v", fix)
	}
	// The container fix names all a container cell needs: following it must not leave a trial that fails to load.
	boxed := load(t, "", "identity_cmd = \"true\"", oneCell+"[[preflight]]\nrun = \"true\"\n[[teardown]]\nrun = \"true\"\n", "x\n")
	// A container cell has many conditions; the fix must not read as the whole recipe.
	for _, need := range []string{"pinned image", "more conditions", "ajx docs environments", "ajx validate names"} {
		if change := boxed["box"].Fix.Change; !strings.Contains(change, need) {
			t.Fatalf("box fix lacks %q: %s", need, change)
		}
	}
	if got := quoted([]string{"a", "b", "c", "d", "e"}); got != "“a”, “b”, “c” and 2 more" {
		t.Fatalf("long id lists are cut: %s", got)
	}
	if doc := items["checks"].JSON(); doc["id"] != "checks" || doc["state"] != "todo" || doc["fix"] == nil ||
		items["valid"].JSON()["fix"] != nil {
		t.Fatalf("JSON: %v", doc)
	}
}

// The "clean" item tells the truth for every worker: a worker on the machine
// whose agent cannot start clean is named, whatever its config says, and
// nothing then says that no worker loads the person's own setup.
func TestCleanItemIsTrueForEveryWorker(t *testing.T) {
	const falseWhenNotClean = "No worker loads"
	base := "[[verify]]\nname = \"made\"\ntype = \"file_exists\"\npath = \"out.txt\"\n[reporter]\nharness = \"claude-code\"\nmodel = \"sonnet\"\n"
	cell := func(id, harness, more string) string {
		return "[[cells]]\nid = \"" + id + "\"\nharness = \"" + harness + "\"\n" + more
	}
	key := "[auth.key]\ntype = \"env\"\nisolates_config = true\nrequired_env = [\"KIRO_API_KEY\"]\n"
	box := "[environments.box]\nbackend = \"container\"\nimage = \"sha256:" + strings.Repeat("a", 64) + "\"\n"
	local := "[environments.fresh]\nbackend = \"local\"\n"
	plain := "[agent_configurations.plain]\nskills = { mode = \"none\" }\nplugins = { mode = \"none\" }\nhooks = { mode = \"none\" }\n"
	adapter := "[adapters.x]\nexecute = [\"x-agent\", \"{prompt}\"]\n"
	for _, tc := range []struct {
		name, rest string
		state      string
		named      []string // each must be in the text
		unnamed    []string // none may be in the text
		setsClean  bool     // the fix tells the person to set config = "clean"
	}{
		{"claude-code unset", cell("a", "claude-code", ""), Done, nil, nil, false},
		{"claude-code clean", cell("a", "claude-code", "config = \"clean\"\n"), Done, nil, nil, false},
		{"claude-code user", cell("a", "claude-code", "config = \"user\"\n"), Todo, []string{"“a”", "normal setup"}, []string{"cannot start clean"}, true},
		{"codex unset", cell("a", "codex", ""), Done, nil, nil, false},
		{"codex user", cell("a", "codex", "config = \"user\"\n"), Todo, []string{"“a”"}, []string{"cannot start clean"}, true},
		{"kiro-cli unset", cell("k", "kiro-cli", ""), Todo, []string{"“k” (kiro-cli)", "cannot start clean"}, nil, false},
		{"kiro-cli clean", cell("k", "kiro-cli", "config = \"clean\"\n"), Todo, []string{"“k” (kiro-cli)", "cannot start clean"}, nil, false},
		{"kiro-cli user", cell("k", "kiro-cli", "config = \"user\"\n"), Todo, []string{"“k” (kiro-cli)", "cannot start clean"}, []string{"normal setup"}, false},
		{"gemini-cli unset", cell("g", "gemini-cli", ""), Todo, []string{"“g” (gemini-cli)", "cannot start clean"}, nil, false},
		{"cursor-agent clean", cell("c", "cursor-agent", "config = \"clean\"\n"), Todo, []string{"“c” (cursor-agent)", "cannot start clean"}, nil, false},
		{"copilot-cli user", cell("p", "copilot-cli", "config = \"user\"\n"), Todo, []string{"“p” (copilot-cli)", "cannot start clean"}, nil, false},
		{"kiro-cli in a container", key + box + cell("k", "kiro-cli", "auth = \"key\"\nenvironment = \"box\"\n"), Done, nil, nil, false},
		{"kiro-cli in a fresh profile", key + local + cell("k", "kiro-cli", "auth = \"key\"\nenvironment = \"fresh\"\n"), Done, nil, nil, false},
		{"kiro-cli with an agent profile only", key + plain + cell("k", "kiro-cli", "auth = \"key\"\nagent_configuration = \"plain\"\n"), Done, nil, nil, false},
		{"one agent that can and one that cannot", cell("a", "claude-code", "") + cell("k", "kiro-cli", ""), Todo,
			[]string{"“k” (kiro-cli)", "cannot start clean"}, []string{"“a”"}, false},
		{"own setup beside an agent that cannot", cell("a", "claude-code", "config = \"user\"\n") + cell("k", "kiro-cli", ""), Todo,
			[]string{"“k” (kiro-cli)", "cannot start clean", "“a” uses your normal setup"}, nil, true},
		{"one that cannot on the machine and one in a container", key + box + cell("k", "kiro-cli", "") +
			cell("kb", "kiro-cli", "auth = \"key\"\nenvironment = \"box\"\n"), Todo, []string{"“k” (kiro-cli)"}, []string{"“kb”"}, false},
		{"declarative adapter without clean controls", adapter + cell("x", "x", ""), Todo, []string{"“x” (x)", "cannot start clean"}, nil, false},
		{"declarative adapter with clean controls", adapter + "clean_args = [\"--no-config\"]\n" + cell("x", "x", ""), Done, nil, nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			item := load(t, "", "", base+tc.rest, "x\n")["clean"]
			if item.State != tc.state {
				t.Fatalf("state: want %s, got %s: %s", tc.state, item.State, item.Text)
			}
			if (item.State == Done) != strings.Contains(item.Text, falseWhenNotClean) {
				t.Fatalf("only a done item says that no worker loads the person's setup: %s", item.Text)
			}
			for _, s := range tc.named {
				if !strings.Contains(item.Text, s) {
					t.Fatalf("the text lacks %q: %s", s, item.Text)
				}
			}
			for _, s := range tc.unnamed {
				if strings.Contains(item.Text, s) {
					t.Fatalf("the text has %q: %s", s, item.Text)
				}
			}
			if item.Fix != nil && strings.Contains(item.Fix.Change, `config = "clean"`) != tc.setsClean {
				t.Fatalf("a fix names config = \"clean\" only for a worker it makes clean: %s", item.Fix.Change)
			}
			if item.Fix != nil && !tc.setsClean && !strings.Contains(item.Fix.Change, "ajx docs environments") {
				t.Fatalf("the fix says what gives a clean start: %s", item.Fix.Change)
			}
		})
	}
}
