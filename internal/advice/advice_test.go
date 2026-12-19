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
	if pushes := strings.Count(body[:end], "I.push("); pushes != 18 {
		t.Fatalf("the coach now pushes items in %d places, not 18: check for a new or removed item, then update this count", pushes)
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
