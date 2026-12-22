package cli

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/royosherove/ajx/internal/spec"
	"github.com/royosherove/ajx/internal/util"
)

func TestInitPreservesTaskArgumentBytes(t *testing.T) {
	offline(t)
	for _, task := range []string{"Write result.json.", "  Keep this spacing.\n\nAnd this line.\n\n", "Use café data.\r\n"} {
		dir := filepath.Join(t.TempDir(), "trial")
		code, out, diagnostic := run(t, "init", dir, "--product", "demo", "--task", task,
			"--material", "demo --help", "--no-input", "--json")
		if code != 0 {
			t.Fatalf("%d %s %s", code, out, diagnostic)
		}
		got, err := os.ReadFile(filepath.Join(dir, "task-prompt.md"))
		if err != nil || string(got) != task {
			t.Fatalf("task argument changed: got %q, want %q, error %v", got, task, err)
		}
		sp, err := spec.Load(filepath.Join(dir, "trial.toml"), spec.LoadOpts{})
		if err != nil || len(util.List(util.Get(sp, "task", "materials"))) != 1 {
			t.Fatalf("materials must remain recorded separately: %v %v", sp, err)
		}
	}
}

func TestInitNamesChecksAndRecordsProductVersionCommand(t *testing.T) {
	offline(t)
	dir := filepath.Join(t.TempDir(), "trial")
	code, out, diagnostic := run(t, "init", dir, "--product", "demo", "--task", "Write result.json.",
		"--check", `test -s result.json`, "--check-name", `result "exists"`,
		"--check", "file:result.json", "--check-name", "saved result",
		"--product-version-cmd", "demo --version", "--no-input", "--json")
	if code != 0 {
		t.Fatalf("%d %s %s", code, out, diagnostic)
	}
	sp, err := spec.Load(filepath.Join(dir, "trial.toml"), spec.LoadOpts{})
	if err != nil {
		t.Fatal(err)
	}
	checks := util.Maps(sp["verify"])
	if len(checks) != 2 || checks[0]["name"] != `result "exists"` || checks[1]["name"] != "saved result" ||
		util.Get(sp, "trial", "product_version_cmd") != "demo --version" {
		t.Fatalf("wrong scaffold: %v", sp)
	}
	text, _ := os.ReadFile(filepath.Join(dir, "trial.toml"))
	if !strings.Contains(string(text), "type = \"shell\"\nrun = ") {
		t.Fatalf("shell check type must be explicit: %s", text)
	}
}

func TestInitRejectsAmbiguousCheckNames(t *testing.T) {
	offline(t)
	for _, args := range [][]string{
		{"--check-name", "unused"},
		{"--check", "file:one", "--check", "file:two", "--check-name", "only one"},
		{"--check", "file:one", "--check-name", "  "},
		{"--task", "  "},
	} {
		dir := filepath.Join(t.TempDir(), "invalid")
		code, out, diagnostic := run(t, append([]string{"init", dir, "--product", "demo", "--no-input", "--json"}, args...)...)
		if code != 2 {
			t.Fatalf("invalid arguments accepted: %v => %d %s %s", args, code, out, diagnostic)
		}
		if _, err := os.Stat(dir); !os.IsNotExist(err) {
			t.Fatalf("invalid arguments wrote files: %v", err)
		}
	}
}

func TestDoctorEndsWithExplicitVerdict(t *testing.T) {
	offline(t)
	for _, identity := range []string{`['/bin/sh','-c','echo synthetic-identity']`, `['/bin/sh','-c','exit 7']`} {
		path := headlessDoctorFixture(t, identity, "#!/bin/sh\necho synthetic-v1\n", "", "")
		code, text, diagnostic := run(t, "doctor", path)
		lines := strings.Split(strings.TrimSpace(text), "\n")
		last := lines[len(lines)-1]
		verdict := "READY:"
		if code != 0 {
			verdict = "NOT READY:"
		}
		if !strings.HasPrefix(last, verdict) {
			t.Fatalf("missing final verdict: %d %s %s", code, text, diagnostic)
		}
		code, _, doc, err := Doctor(context.Background(), path, true)
		if err != nil || doc["ready"] != (code == 0) {
			t.Fatalf("doctor API lacks matching readiness: %d %v %v", code, doc, err)
		}
	}
}

func TestDoctorIncludesAWSStartupSourceAndRemedy(t *testing.T) {
	home := offline(t)
	t.Setenv("ZDOTDIR", home)
	if err := os.WriteFile(filepath.Join(home, ".zshenv"), []byte("export AWS_PROFILE=synthetic-default\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	path := headlessDoctorFixture(t, `['/bin/sh','-c','echo synthetic-identity']`, "#!/bin/sh\necho synthetic-v1\n", "", "")
	text, _ := os.ReadFile(path)
	text = []byte(strings.Replace(string(text), "[task]\n", "[task]\nidentity_cmd='aws sts get-caller-identity --profile task'\n", 1))
	if err := os.WriteFile(path, text, 0o600); err != nil {
		t.Fatal(err)
	}
	stub := "#!/bin/sh\ncase \"$*\" in *--profile*) echo synthetic-task;; *) echo synthetic-default;; esac\n"
	if err := os.WriteFile(filepath.Join(filepath.Dir(path), "aws"), []byte(stub), 0o700); err != nil {
		t.Fatal(err)
	}
	code, out, diagnostic := run(t, "doctor", path, "--json")
	if code != 0 {
		t.Fatalf("%d %s %s", code, out, diagnostic)
	}
	cells := util.Maps(decode(t, out)["cells"])
	if len(cells) != 1 || !strings.Contains(util.S(cells[0]["aws_profile_source"]), ".zshenv line 1") {
		t.Fatalf("missing startup source: %v", cells)
	}
	warnings := strings.Join(util.Strings(cells[0]["warnings"]), "\n")
	if !strings.Contains(warnings, ".zshenv line 1") || !strings.Contains(warnings, `shell_startup = "skip"`) {
		t.Fatalf("warning lacks source and remedy: %s", warnings)
	}
}

func TestBundledDocsAreDiscoverableAndReadableOffline(t *testing.T) {
	offline(t)
	_, help, _ := run(t, "--help")
	if !strings.Contains(help, "docs") || !strings.Contains(help, "https://ajx.dev/agents/") {
		t.Fatalf("help lacks working documentation entry points: %s", help)
	}
	code, out, diagnostic := run(t, "docs", "trial", "--json")
	if code != 0 {
		t.Fatalf("%d %s %s", code, out, diagnostic)
	}
	doc := decode(t, out)
	if doc["topic"] != "trial" || !strings.Contains(util.S(doc["content"]), "[[verify]]") {
		t.Fatalf("trial reference was not readable: %s", out)
	}
	code, text, _ := run(t, "docs", "checks")
	if code != 0 || !strings.Contains(text, "--check") {
		t.Fatalf("check reference was not readable: %d %s", code, text)
	}
	code, text, _ = run(t, "docs", "artifacts")
	if code != 0 || !strings.Contains(text, "task_outcome_verified") || !strings.Contains(text, "fromjson") {
		t.Fatalf("artifact reference was not readable: %d %s", code, text)
	}
	if code, _, _ := run(t, "docs", "../private"); code != 2 {
		t.Fatalf("unknown documentation topic accepted: %d", code)
	}
}

func TestPreparationDocsTopicsMatchBundledFiles(t *testing.T) {
	offline(t)
	t.Setenv("AJX_SKILL_DIR", "")
	code, out, diagnostic := run(t, "docs", "--json")
	if code != 0 {
		t.Fatalf("docs index: %d %s %s", code, out, diagnostic)
	}
	index := map[string]string{}
	for _, item := range util.Maps(decode(t, out)["topics"]) {
		index[util.S(item["topic"])] = util.S(item["path"])
	}
	_, help, _ := run(t, "docs", "--help")
	for _, topic := range []string{"briefing", "environments", "console"} {
		t.Run(topic, func(t *testing.T) {
			relative := "references/" + topic + ".md"
			if index[topic] != relative || !strings.Contains(help, topic) {
				t.Fatalf("topic is not discoverable: index=%v help=%s", index, help)
			}
			expected, err := os.ReadFile(filepath.Join(repoRoot(t), "skills", "ajx", relative))
			if err != nil {
				t.Fatal(err)
			}
			code, text, diagnostic := run(t, "docs", topic)
			if code != 0 || text != string(expected) {
				t.Fatalf("plain document differs from bundled source: code=%d diagnostic=%s", code, diagnostic)
			}
			code, text, diagnostic = run(t, "docs", topic, "--json")
			if code != 0 {
				t.Fatalf("JSON document failed: %d %s", code, diagnostic)
			}
			document := decode(t, text)
			if document["topic"] != topic || document["content"] != string(expected) ||
				!strings.HasSuffix(util.S(document["source"]), relative) {
				t.Fatalf("JSON document differs from bundled source: %v", document)
			}
		})
	}
}

// The top-level help sends a newcomer to the short first page, and still names the guide.
func TestHelpNamesFirstTrialBeforeTheGuide(t *testing.T) {
	offline(t)
	code, help, _ := run(t, "--help")
	if code != 0 || !strings.Contains(help, "\nStart with: ajx docs first-trial   |   Full guide: ajx docs guide\n") {
		t.Fatalf("help does not name `ajx docs first-trial` first and `ajx docs guide` on the same line: %d %s", code, help)
	}
}

// A coordinating agent reads one short page before a first console trial.
func TestFirstTrialPageIsShortListedAndInOrder(t *testing.T) {
	offline(t)
	t.Setenv("AJX_SKILL_DIR", "")
	code, index, _ := run(t, "docs")
	if code != 0 || !strings.HasPrefix(index, "ajx docs first-trial  references/first-trial.md\n") {
		t.Fatalf("first-trial is not listed first: %d %s", code, index)
	}
	if _, help, _ := run(t, "docs", "--help"); !strings.Contains(help, "first-trial") {
		t.Fatalf("docs --help does not name first-trial: %s", help)
	}
	code, page, diagnostic := run(t, "docs", "first-trial")
	expected, err := os.ReadFile(filepath.Join(repoRoot(t), "skills", "ajx", "references", "first-trial.md"))
	if err != nil || code != 0 || page != string(expected) {
		t.Fatalf("page differs from bundled source: code=%d err=%v diagnostic=%s", code, err, diagnostic)
	}
	if words := len(strings.Fields(page)); words >= 500 {
		t.Errorf("page has %d words, want under 500", words)
	}
	at := 0
	for _, step := range []string{"ajx console demo ", " --finished", "ajx init ", "[[verify]]", "ajx validate ",
		"ajx doctor ", "ajx console trials/my-cli --no-open", "ajx console since trials/my-cli --cursor", "examples/jq-smoke"} {
		next := strings.Index(page[at:], step)
		if next < 0 {
			t.Fatalf("page lacks %q after offset %d", step, at)
		}
		at += next
	}
	// The example it points to starts real agents: every mention must say so, in these words.
	const example = "`<skill-dir>/examples/jq-smoke` (two live workers and a reporter: it\ncalls models)"
	if strings.Count(page, "examples/jq-smoke") != 1 || !strings.Contains(page, example) {
		t.Errorf("the page does not name examples/jq-smoke once, as %q", example)
	}
	// The page's init command and its check block must give a valid trial with one check.
	const initLine = `ajx init trials/my-cli --product my-cli --harness claude-code --task "Use my-cli to export the orders to out.csv."`
	const block = "[[verify]]\nname = \"out.csv is not empty\"\ntype = \"shell\"\nrun = \"test -s out.csv\"\n"
	if !strings.Contains(page, initLine) || !strings.Contains(page, block) || strings.Contains(page, "--check ") {
		t.Fatalf("page lacks the init command or the check block that both CLIs accept")
	}
	trial := filepath.Join(t.TempDir(), "trials", "my-cli")
	if code, _, errText := run(t, "init", trial, "--product", "my-cli", "--harness", "claude-code", "--task", "Use my-cli to export the orders to out.csv."); code != 0 {
		t.Fatalf("init: %d %s", code, errText)
	}
	file := filepath.Join(trial, "trial.toml")
	body, _ := os.ReadFile(file)
	os.WriteFile(file, []byte(strings.Replace(string(body), "\n[reporter]", "\n"+block+"\n[reporter]", 1)), 0o644)
	if code, out, errText := run(t, "validate", file); code != 0 || !strings.Contains(out, "verify checks=1 ") {
		t.Fatalf("validate: %d %s %s", code, out, errText)
	}
	guide, _ := os.ReadFile(filepath.Join(repoRoot(t), "skills", "ajx", "SKILL.md"))
	first, briefing := strings.Index(string(guide), "ajx docs first-trial"), strings.Index(string(guide), "ajx docs briefing")
	if first < 0 || first > briefing {
		t.Errorf("SKILL.md does not point to `ajx docs first-trial` before the other references")
	}
}

// The guide and the headless page describe the scaffold as `ajx init` writes it today.
func TestGuideAndHeadlessPageMatchTheScaffold(t *testing.T) {
	offline(t)
	t.Setenv("AJX_SKILL_DIR", "")
	dir := filepath.Join(t.TempDir(), "trial")
	code, out, diagnostic := run(t, "init", dir, "--product", "demo", "--harness", "claude-code", "--no-input", "--json")
	if code != 0 {
		t.Fatalf("init: %d %s", code, diagnostic)
	}
	answer := decode(t, out)
	scaffold, _ := os.ReadFile(filepath.Join(dir, "trial.toml"))
	facts := []string{"`timeout_seconds = 900`", "`max_budget_usd = 5`", "(today `claude-code`)"}
	for _, line := range []string{"timeout_seconds = 900", "max_budget_usd = 5"} {
		if !strings.Contains(string(scaffold), "\n"+line+" ") {
			t.Fatalf("the claude-code scaffold no longer writes %q: update this test and both pages", line)
		}
	}
	for _, name := range util.List(answer["templates"]) {
		facts = append(facts, "`"+name.(string)+"`")
	}
	var when []string
	for _, entry := range util.List(answer["next_when"]) {
		when = append(when, "`"+entry.(string)+"`")
	}
	if len(when) != 4 || answer["next_note"] == nil {
		t.Fatalf("init --json no longer returns four next_when entries and a next_note: %s", out)
	}
	_, guide, _ := run(t, "docs", "guide")
	_, headless, _ := run(t, "docs", "checks")
	for _, fact := range facts {
		if !strings.Contains(guide, fact) || !strings.Contains(headless, fact) {
			t.Errorf("`ajx docs guide` or `ajx docs checks` does not name %s", fact)
		}
	}
	for _, fact := range []string{strings.Join(when, ", "), "`next_note`", "--template"} {
		if !strings.Contains(headless, fact) {
			t.Errorf("`ajx docs checks` does not name %s", fact)
		}
	}
	// What validate and status print for that scaffold is what the guide quotes.
	_, plan, _ := run(t, "validate", filepath.Join(dir, "trial.toml"), "--json")
	states := map[string]bool{}
	for _, item := range util.Maps(decode(t, plan)["advice"]) {
		states["`"+item["state"].(string)+"`"] = true
	}
	_, table, _ := run(t, "status", filepath.Join(dir, "trial.toml"))
	if len(states) != 2 || !strings.Contains(table, "No runs yet") {
		t.Fatalf("a fresh scaffold no longer has two advice states and a `No runs yet` status: %v %s", states, table)
	}
	states["`No runs yet`"] = true
	for fact := range states {
		if !strings.Contains(guide, fact) {
			t.Errorf("`ajx docs guide` does not name %s", fact)
		}
	}
	if strings.Contains(guide, "The scaffold contains a placeholder prompt and no active success check") {
		t.Errorf("`ajx docs guide` still says every scaffold lacks an active success check")
	}
}
