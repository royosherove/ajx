package console

// Side-by-side checks against the Python console (skills/ajx/lib/ajx/console.py)
// run with `python3 -I`. They use synthetic trials only and skip without python3.

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/royosherove/ajx/internal/planedit"
	"github.com/royosherove/ajx/internal/plugin"
	"github.com/royosherove/ajx/internal/runner"
	"github.com/royosherove/ajx/internal/spec"
	"github.com/royosherove/ajx/internal/util"
)

func pythonLib(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not installed")
	}
	_, file, _, _ := runtime.Caller(0)
	lib := filepath.Join(filepath.Dir(file), "..", "..", "skills", "ajx", "lib")
	if !isDir(filepath.Join(lib, "ajx")) {
		t.Skip("skills/ajx/lib not found")
	}
	return resolvePath(lib)
}

// python runs a script with the Python console importable and decodes its JSON output.
func python(t *testing.T, script string, input any) any {
	t.Helper()
	lib := pythonLib(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "parity.py")
	prelude := "import json, sys\nsys.path.insert(0, " + util.PyQuote(lib) + ")\nfrom ajx import console, plan_edit\n" +
		"plan_edit._DOCKER.update(at=float('inf'), info={'images': [], 'host': ''})  # never ask Docker in tests\n" +
		"data = json.loads(sys.stdin.read())\n"
	if err := os.WriteFile(path, []byte(prelude+script), 0o644); err != nil {
		t.Fatal(err)
	}
	in, _ := json.Marshal(input)
	cmd := exec.Command("python3", "-I", path)
	cmd.Stdin = strings.NewReader(string(in))
	cmd.Env = append(os.Environ(), "AJX_DEMO_PACE=0")
	out, err := cmd.Output()
	if err != nil {
		msg := ""
		if ee, ok := err.(*exec.ExitError); ok {
			msg = string(ee.Stderr)
		}
		t.Fatalf("python: %v\n%s", err, msg)
	}
	v, err := util.DecodeJSON(out)
	if err != nil {
		t.Fatalf("python output: %v\n%s", err, out)
	}
	return v
}

func writeTree(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for rel, content := range files {
		p := filepath.Join(root, filepath.FromSlash(rel))
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestPlanShaMatchesPython(t *testing.T) {
	pythonLib(t)
	d := newDemo(t, "0")
	dir := filepath.Dir(d.trial)
	// Names whose order differs between plain string sorting and Python's
	// path-part sorting, hidden files, caches, the console's own state and a symlink.
	writeTree(t, filepath.Join(dir, "fixture"), map[string]string{
		"a/b.txt": "ab", "a-c.txt": "a-c", "a.txt": "a", ".hidden": "h", "z/__pycache__/x.pyc": "cache",
		".ajx-console/actions.jsonl": "{}", "dir/sub/deep.json": "{\"k\": 1}", "café.md": "unicode",
	})
	if err := os.Symlink("a.txt", filepath.Join(dir, "fixture", "link-to-a")); err != nil {
		t.Fatal(err)
	}
	writeTree(t, filepath.Join(dir, "plugins"), map[string]string{"extra/helper.py": "x = 1\n"})
	goSha := planSha(d.trial, d.spec())
	goNoSpec := planSha(d.trial, nil)
	goDigest, goComplete := treeDigest(filepath.Join(dir, "fixture"), spec.FixtureLeavesOut(d.spec()), d.trial)
	got := util.MapOr(python(t, `
from ajx import spec as specmod
trial = console.trial_file(data["trial"])
spec = specmod.load(trial, readiness=False)
digest, complete = console._tree_digest(trial.parent / "fixture", specmod.fixture_leaves_out(spec), str(trial))
print(json.dumps({"sha": console.plan_sha(trial, spec), "no_spec": console.plan_sha(trial, None),
                  "digest": digest, "complete": complete, "covers": console.plan_info(trial, spec)["covers"]}))
`, M{"trial": d.trial}))
	if got["sha"] != goSha || got["no_spec"] != goNoSpec || got["digest"] != goDigest || got["complete"] != goComplete {
		t.Fatalf("plan ids differ:\n go     %s %s %s %v\n python %v %v %v %v", goSha, goNoSpec, goDigest, goComplete,
			got["sha"], got["no_spec"], got["digest"], got["complete"])
	}
	info, _ := PlanInfo(d.trial, d.spec())
	if util.PyJSON(info["covers"]) != util.PyJSON(got["covers"]) {
		t.Fatalf("covers %v vs %v", info["covers"], got["covers"])
	}
}

func TestPlanShaOfATrialInsideItsFixtureMatchesPython(t *testing.T) {
	pythonLib(t)
	d, repo := newNestedDemo(t)
	writeTree(t, d.tmp, map[string]string{"shared/helper.py": "x = 1\n", "reports/r.txt": "r"})
	for name, target := range map[string]string{
		"trials/x/plugins/shared": "../../../../shared", "trials/x/plugins/cache": "keep/__pycache__", // plugins by link
		"nowhere": "missing", "chain": "again/a.txt", "up-down": "src/../src/a.txt", "absolute": repo + "/src", "slashes": "/" + repo + "//src/", "way-in": "../out-and-in", "dot": "./src/a.txt",
		"src/up": "../ajx-reports/mine.txt", "via-out": "data/d.txt", "left-out-hop": "trials/x/ajx-reports/hop", "cached": "trials/x/plugins/keep/__pycache__/c.pyc", "to-trial": "trials/x/trial.toml",
	} {
		os.Symlink(target, filepath.Join(repo, name))
	}
	writeTree(t, repo, map[string]string{"trials/x/plugins/keep/__pycache__/c.pyc": "c", "é/z.txt": "z"})
	writeTree(t, repo, map[string]string{"trials/x/ajx-reports/.keep": ""})
	_ = os.WriteFile(filepath.Join(repo, "caf\xe9.txt"), nil, 0o644) // not UTF-8: macOS refuses the name
	os.Symlink("../../../src/a.txt", filepath.Join(repo, "trials/x/ajx-reports/hop"))
	os.Symlink("repo/trials/y", filepath.Join(d.tmp, "out-and-in")) // below it, a link that is plain in its own place
	os.Symlink("../../src/a.txt", filepath.Join(repo, "trials/y/plain"))
	states := []func(){func() {}}
	for _, w := range nestedWrites(repo) {
		states = append(states, func() { writeTree(t, repo, map[string]string{w.path: w.text}) })
	}
	states = append(states, func() { writeTree(t, d.tmp, map[string]string{"shared/helper.py": "x = 2\n"}) },
		func() { d.set("trial", "output_dir", "../../out", 0) },
		func() { os.Symlink(filepath.Join(d.tmp, "reports"), filepath.Join(repo, "out")) },
		func() { d.set("trial", "workspace_root", filepath.Join(repo, "src"), 0) },
		func() { os.Symlink("..", filepath.Join(d.tmp, "data", "up")) }) // leads back above the fixture
	states = append(states, func() {
		writeTree(t, d.tmp, map[string]string{"data/secret": "s"})
		os.Chmod(filepath.Join(d.tmp, "data", "secret"), 0)
	}, func() { // folders that hold only links, two to the next one: 2^20 ways through
		for i := 0; i <= 20; i++ {
			dir := filepath.Join(d.tmp, "data", "ways", fmt.Sprint(i))
			os.MkdirAll(dir, 0o755)
			if i < 20 {
				os.Symlink(fmt.Sprintf("../%d", i+1), filepath.Join(dir, "a"))
				os.Symlink(fmt.Sprintf("../%d", i+1), filepath.Join(dir, "b"))
			}
		}
	}, func() { d.set("task", "fixture_dir", ".", 0) })
	script := `
print(json.dumps(console._plan_parts(console.trial_file(data["trial"]), console.load(data["trial"])[0])))
`
	for i, change := range states {
		change()
		info, file, rest, err := planParts(d.trial, d.spec())
		if err != nil {
			t.Fatal(err)
		}
		if got, want := util.PyJSON(python(t, script, M{"trial": d.trial})), util.PyJSON([]any{info, file, rest}); got != want {
			t.Errorf("state %d:\n go     %s\n python %s", i, want, got)
		}
	}
}

func TestSetValueMatchesPython(t *testing.T) {
	cases := []M{
		{"text": sample, "table": "trial", "key": "timeout_seconds", "value": 120, "index": 0},
		{"text": sample, "table": "trial", "key": "max_budget_usd", "value": 2.5, "index": 0},
		{"text": sample, "table": "trial", "key": "max_budget_usd", "value": 0.01, "index": 0},
		{"text": sample, "table": "trial", "key": "output_dir", "value": "ajx-reports/x \"q\" é", "index": 0},
		{"text": sample, "table": "cells", "key": "model", "value": "big", "index": 1},
		{"text": sample, "table": "cells", "key": "model", "value": "big", "index": 0},
		{"text": sample, "table": "cells", "key": "harness", "value": nil, "index": 0},
		{"text": sample, "table": "reporter", "key": "model", "value": "small", "index": 0},
		{"text": sample, "table": "env", "key": "FOO", "value": "bar", "index": 0},
		{"text": sample, "table": "trial", "key": "parallel", "value": true, "index": 0},
		{"text": "[trial]\nid = \"x\"\n# trailing comment\n\n", "table": "trial", "key": "repetitions", "value": 2, "index": 0},
		{"text": "trial = { id = \"x\" }\n", "table": "trial", "key": "repetitions", "value": 2, "index": 0},
		{"text": sample, "table": "cells", "key": "model", "value": "m", "index": 5},
	}
	var goOut []any
	for _, c := range cases {
		v := c["value"]
		if i, ok := v.(int); ok {
			v = int64(i)
		}
		text, err := SetValue(util.S(c["text"]), util.S(c["table"]), util.S(c["key"]), v, util.Int(c["index"], 0))
		if err != nil {
			goOut = append(goOut, M{"error": true})
		} else {
			goOut = append(goOut, M{"text": text})
		}
	}
	pyOut := util.List(python(t, `
out = []
for c in data:
    try:
        out.append({"text": console.set_value(c["text"], c["table"], c["key"], c["value"], index=c["index"])})
    except console.ConsoleError:
        out.append({"error": True})
print(json.dumps(out))
`, cases))
	for i := range cases {
		if util.PyJSON(goOut[i]) != util.PyJSON(pyOut[i]) {
			t.Errorf("case %d (%v.%v=%v):\n go     %q\n python %q", i, cases[i]["table"], cases[i]["key"], cases[i]["value"],
				util.PyJSON(goOut[i]), util.PyJSON(pyOut[i]))
		}
	}
}

func TestJournalsAreSharedWithPython(t *testing.T) {
	d := newDemo(t, "0")
	record(d.trial, "user", "message", M{"text": "Go wrote this “quote”", "about": "plan"})
	record(d.trial, "agent", "approved", M{"plan": strings.Repeat("ab", 32), "via": "chat", "quote": "go"})
	record(d.trial, "console", "job_finished", M{"job_n": 3, "pid": 1, "job": "run", "exit_code": 130})
	got := util.MapOr(python(t, `
trial = console.trial_file(data["trial"])
console.record(trial, "user", "message", text="Python wrote this", reply_to=None)
console.record(trial, "user", "settings_changed", changes=["time limit 5 -> 4 min"])
entries, cursor = console.read_entries(trial)
print(json.dumps({"cursor": cursor, "texts": [console.describe(e) for e in entries], "n": [e["n"] for e in entries],
                  "raw": open(trial.parent / ".ajx-console" / "actions.jsonl", encoding="utf-8").read().splitlines()}))
`, M{"trial": d.trial}))
	entries, cursor := readEntries(d.trial, 0)
	if cursor != util.Int(got["cursor"], -1) || cursor != 5 {
		t.Fatalf("cursor go %d python %v", cursor, got["cursor"])
	}
	var texts []any
	for _, e := range entries {
		texts = append(texts, describe(e))
	}
	if util.PyJSON(texts) != util.PyJSON(got["texts"]) {
		t.Fatalf("texts\n go     %v\n python %v", texts, got["texts"])
	}
	// Byte-identical line shape: Python's lines re-encode the same way in Go.
	for i, raw := range util.Strings(got["raw"]) {
		v, err := util.DecodeJSON([]byte(raw))
		if err != nil {
			t.Fatal(err)
		}
		m := util.MapOr(v)
		if util.PyJSON(normalizeNumbers(m)) != raw {
			t.Errorf("line %d: go would write\n %s\npython wrote\n %s", i+1, util.PyJSON(normalizeNumbers(m)), raw)
		}
	}
}

// normalizeNumbers turns integral float64 values (from encoding/json) back into ints.
func normalizeNumbers(v any) any {
	switch t := v.(type) {
	case M:
		out := M{}
		for k, x := range t {
			out[k] = normalizeNumbers(x)
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, x := range t {
			out[i] = normalizeNumbers(x)
		}
		return out
	case float64:
		if t == float64(int64(t)) {
			return int64(t)
		}
	}
	return v
}

func TestSinceMatchesPython(t *testing.T) {
	d := newDemo(t, "0")
	rd := filepath.Join(d.out(), "runs", "demo-r1")
	marks := M{}
	for _, s := range []string{"prepare", "execute", "verify", "teardown", "normalize", "narrate", "release", "extract", "measure", "render"} {
		marks[s] = M{"status": "done", "at": "2026-01-01T10:00:00Z"}
	}
	writeJSONFile(t, filepath.Join(rd, "state.json"), M{"stages": marks, "teardown": M{"status": "ok"},
		"execute": M{"exit_code": 0, "started_at": "2026-01-01T09:59:00Z", "stopped_at": "2026-01-01T10:00:00Z",
			"requested": M{"harness": "console-demo", "model": nil}}})
	writeJSONFile(t, filepath.Join(rd, "verify.json"), M{"outcome": "succeeded", "passed": 1, "total": 1, "checks": []any{}})
	writeJSONFile(t, filepath.Join(rd, "asks.json"), M{"extraction_status": "ok", "asks": []any{M{"id": "A-1", "title": "t"}}})
	writeJSONFile(t, filepath.Join(rd, "run.json"), M{"review_status": "ready"})
	os.WriteFile(filepath.Join(rd, "report.html"), []byte("<p>r</p>"), 0o644)
	sp := d.spec()
	writeJSONFile(t, filepath.Join(d.out(), "matrix-plan.json"), M{"task_prompt_sha256": util.Get(sp, "task", "prompt_sha256"), "order": []any{"demo-r1"},
		"task_inputs": runner.TaskInputs(sp)})
	_, _ = message(d.trial, "is it done?", nil)
	goView, err := Since(d.trial, 0, false) // journals the milestones first; Python must not repeat them
	if err != nil {
		t.Fatal(err)
	}
	pyView := util.MapOr(python(t, `
print(json.dumps(console.since(data["trial"], 0, touch=False)))
`, M{"trial": d.trial}))
	for _, key := range []string{"headline", "do_not", "messages_for_agent", "cursor", "plan", "process", "output"} {
		g, p := util.PyJSON(normalizeNumbers(goView[key])), util.PyJSON(normalizeNumbers(pyView[key]))
		if g != p {
			t.Errorf("%s:\n go     %s\n python %s", key, g, p)
		}
	}
	strip := func(v any) string {
		var out []any
		for _, c := range util.Maps(v) {
			out = append(out, M{"n": c["n"], "kind": c["kind"], "actor": c["actor"], "text": c["text"]})
		}
		return util.PyJSON(normalizeNumbers(out))
	}
	if strip(goView["changes"]) != strip(pyView["changes"]) {
		t.Errorf("changes:\n go     %s\n python %s", strip(goView["changes"]), strip(pyView["changes"]))
	}
	runKeys := []string{"id", "stage", "complete", "verified", "cleanup", "exit_code", "error", "could_not_start", "asks", "review_status", "files"}
	g, p := util.Maps(goView["runs"]), util.Maps(pyView["runs"])
	if len(g) != 1 || len(p) != 1 {
		t.Fatalf("runs go %v python %v", g, p)
	}
	for _, k := range runKeys {
		if util.PyJSON(normalizeNumbers(g[0][k])) != util.PyJSON(normalizeNumbers(p[0][k])) {
			t.Errorf("runs[0].%s: go %v python %v", k, g[0][k], p[0][k])
		}
	}
}

// plan.ready_to_start and plan.not_ready are for agents: both consoles must give the same answer
// and the same words in every state of the trial and of its last check.
func TestReadyToStartMatchesPython(t *testing.T) {
	pythonLib(t)
	d := newDemo(t, "0")
	text, _ := os.ReadFile(d.trial)
	withChecks := string(text)
	from, to := strings.Index(withChecks, "[[verify]]"), strings.Index(withChecks, "[reporter]")
	if from < 0 || to < from {
		t.Fatal("the demo trial no longer has [[verify]] right before [reporter]")
	}
	noChecks := withChecks[:from] + withChecks[to:]
	inside := strings.Replace(withChecks, "[[verify]]\n", "[[verify]]\nlocation = \"environment\"\n", 1)
	sha := planSha(d.trial, d.spec())
	shaOf := func(text string) string {
		if err := os.WriteFile(d.trial, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		return planSha(d.trial, d.spec())
	}
	check := func(status, plan string, problems, warnings []any) M {
		return M{"status": status, "plan": plan, "checked_at": "2026-01-01T10:00:00Z", "problems": problems, "warnings": warnings}
	}
	long := func(n int) []any {
		items := make([]any, n)
		for i := range items {
			items[i] = strings.Repeat("é", 1000)
		}
		return items
	}
	steps := []struct {
		name      string
		trial     string
		readiness any
		ready     bool
	}{
		{"never checked", withChecks, nil, false},
		{"checked", withChecks, check("ready", sha, []any{}, []any{}), true},
		{"warnings", withChecks, check("ready", sha, []any{}, []any{"first “warning”", "second"}), false},
		{"a note", withChecks, M{"status": "ready", "plan": sha, "warnings": []any{"a note"}, "notes": []any{"a note"}}, true},
		{"a note and a warning", withChecks, M{"status": "ready", "plan": sha, "warnings": []any{"a warning", "a note"}, "notes": []any{"a note"}}, false},
		{"failed", withChecks, check("not_ready", sha, []any{"doctor: NOT READY", 5}, []any{"ignored"}), false},
		{"failed, no problems", withChecks, check("not_ready", sha, nil, nil), false},
		{"checking", withChecks, check("checking", sha, nil, nil), false},
		{"another plan", withChecks, check("ready", "other", []any{}, []any{}), false},
		{"no checks", noChecks, check("ready", shaOf(noChecks), []any{}, []any{}), false},
		{"checks inside only", inside, check("ready", shaOf(inside), []any{}, []any{}), true},
		{"hand-edited: null and odd items", withChecks, check("ready", sha, []any{}, []any{nil, true, 1.5, M{"a": 1}, "x: "}), false},
		{"hand-edited: null problem", withChecks, check("not_ready", sha, []any{nil, "doctor: "}, []any{}), false},
		{"hand-edited: warnings no list", withChecks, M{"status": "ready", "plan": sha, "warnings": "abc", "problems": 7}, true},
		{"hand-edited: number", withChecks, M{"status": "ready", "plan": sha, "warnings": 7}, true},
		{"hand-edited: problems no list", withChecks, M{"status": "not_ready", "plan": sha, "problems": "abc"}, false},
		{"hand-edited: no word among the warnings", withChecks, check("ready", sha, []any{}, []any{M{"step": "doctor", "detail": "x"}, 123456789012345678901234567890.0, []any{"\u00a0"}}), true},
		{"hand-edited: a list", withChecks, []any{1, 2}, false},
		{"hand-edited: a list of pairs", withChecks, []any{[]any{"status", "ready"}, []any{"plan", sha}}, false},
		{"hand-edited: a string", withChecks, "abc", false},
		{"many long warnings", withChecks, check("ready", sha, []any{}, long(30)), false},
		{"many long problems", withChecks, check("not_ready", sha, long(30), []any{}), false},
		{"broken trial", "", check("ready", sha, []any{}, []any{}), false},
	}
	for _, step := range steps {
		if err := os.WriteFile(d.trial, []byte(step.trial), 0o644); err != nil {
			t.Fatal(err)
		}
		os.Remove(readinessPath(d.trial))
		if step.readiness != nil {
			writeJSONFile(t, readinessPath(d.trial), step.readiness)
		}
		goSince, err := Since(d.trial, 0, false)
		if err != nil {
			t.Fatalf("%s: %v", step.name, err)
		}
		goState, err := Snapshot(d.trial, SnapshotOpts{})
		if err != nil {
			t.Fatalf("%s: %v", step.name, err)
		}
		views := util.MapOr(python(t, `
print(json.dumps({"since": console.since(data["trial"], 0, touch=False)["plan"], "state": console.snapshot(data["trial"])["plan"]}))
`, M{"trial": d.trial}))
		var diffs []string
		diffJSON("since.plan", goSince["plan"], views["since"], &diffs)
		diffJSON("state.plan", goState["plan"], views["state"], &diffs)
		if len(diffs) > 0 {
			t.Errorf("%s:\n  %s", step.name, strings.Join(diffs, "\n  "))
		}
		reasons, size := util.List(util.Get(goSince, "plan", "not_ready")), 0
		for _, reason := range reasons {
			size += util.RuneLen(util.S(reason))
		}
		if len(reasons) > 12 || size > 4000 {
			t.Errorf("%s: not_ready is not kept short: %d reasons, %d characters", step.name, len(reasons), size)
		}
		if got := util.Get(goSince, "plan", "ready_to_start"); got != step.ready {
			t.Errorf("%s: ready_to_start %v, want %v (%v)", step.name, got, step.ready, util.Get(goSince, "plan", "not_ready"))
		}
	}
}

// ajx run refuses an output folder that holds the lock of another machine, so the field must not say ready.
func TestReadyToStartIsFalseUnderAnotherMachinesLock(t *testing.T) {
	d := newDemo(t, "0")
	writeJSONFile(t, readinessPath(d.trial), M{"status": "ready", "plan": planSha(d.trial, d.spec()), "problems": []any{}, "warnings": []any{}})
	for _, lock := range []M{{"pid": 4242, "host": "another-machine"}, {"pid": 4242}, {"host": 5}} {
		writeJSONFile(t, filepath.Join(d.out(), ".lock"), lock)
		goSince, err := Since(d.trial, 0, false)
		if err != nil {
			t.Fatal(err)
		}
		plan := util.MapOr(goSince["plan"])
		if plan["ready_to_start"] != false || !strings.Contains(util.PyJSON(plan["not_ready"]), "another machine") {
			t.Fatalf("lock %v: %v", lock, plan)
		}
		if pythonLib(t); true {
			var diffs []string
			diffJSON("since.plan", goSince["plan"], python(t, `print(json.dumps(console.since(data["trial"], 0, touch=False)["plan"]))`, M{"trial": d.trial}), &diffs)
			if len(diffs) > 0 {
				t.Errorf("lock %v:\n  %s", lock, strings.Join(diffs, "\n  "))
			}
		}
	}
}

// Each state here stops a start (ajx run refuses a lock file it cannot read as much as another
// machine's), so each must be named in plan.not_ready, alike in both consoles.
func TestReadyToStartNamesWhatStopsAStart(t *testing.T) {
	pythonLib(t)
	d := newDemo(t, "0")
	ready := M{"status": "ready", "plan": planSha(d.trial, d.spec()), "problems": []any{}, "warnings": []any{}}
	writeJSONFile(t, readinessPath(d.trial), ready)
	lock := filepath.Join(d.out(), ".lock")
	if err := os.MkdirAll(d.out(), 0o755); err != nil {
		t.Fatal(err)
	}
	check := func(name, want string) {
		t.Helper()
		goSince, err := Since(d.trial, 0, false)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		plan := util.MapOr(goSince["plan"])
		if want == "" && plan["ready_to_start"] != true {
			t.Errorf("%s: want ready, got %v", name, plan)
		}
		if want != "" && (plan["ready_to_start"] != false || !strings.Contains(util.PyJSON(plan["not_ready"]), want)) {
			t.Errorf("%s: want a reason with %q, got %v", name, want, plan)
		}
		// The page's Start card reads the blocker: without it the card offers a start that ajx run refuses.
		blocker := util.S(util.Get(goSince, "output", "blocker"))
		if strings.Contains(want, "lock file") && (!strings.Contains(blocker, want) || strings.Count(util.PyJSON(plan["not_ready"]), want) != 1) {
			t.Errorf("%s: want one reason, also as the blocker, got %q and %v", name, blocker, plan)
		}
		var diffs []string
		diffJSON("since", []any{goSince["plan"], blocker}, python(t, `s = console.since(data["trial"], 0, touch=False)
print(json.dumps([s["plan"], s["output"]["blocker"] or ""]))`, M{"trial": d.trial}), &diffs)
		if len(diffs) > 0 {
			t.Errorf("%s:\n  %s", name, strings.Join(diffs, "\n  "))
		}
	}
	for _, text := range []string{"[1,2]", "null", "{}", `"abc"`, "garbage{", " "} {
		if err := os.WriteFile(lock, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		check("lock "+text, "lock file that cannot be read")
	}
	host, _ := os.Hostname()
	for _, text := range []string{`{"host":"zz","x":-Infinity}`, `{"host":"` + host + `","x":NaN}`} { // no JSON: both must say so
		if err := os.WriteFile(lock, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		check("lock "+text, "lock file that cannot be read")
	}
	if err := os.WriteFile(lock, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	check("empty lock", "")
	// ajx run opens the lock for writing and follows no link: an empty file it cannot write, or a
	// link to an empty file, stops it.
	if err := os.Chmod(lock, 0o444); err != nil {
		t.Fatal(err)
	}
	check("empty lock, read only", "lock file that cannot be read")
	if err := os.Chmod(lock, 0o200); err != nil {
		t.Fatal(err)
	}
	check("empty lock, write only", "lock file that cannot be read")
	os.Remove(lock)
	empty := filepath.Join(d.out(), "empty")
	if err := os.WriteFile(empty, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("empty", lock); err != nil {
		t.Fatal(err)
	}
	check("lock is a link to an empty file", "lock file that cannot be read")
	os.Remove(lock)
	os.Remove(empty)
	if err := os.Mkdir(lock, 0o755); err != nil {
		t.Fatal(err)
	}
	check("lock is a folder", "lock file that cannot be read")
	os.Remove(lock)
	// The record of a run on this machine that ended: ajx run takes such a lock over, but only a
	// file that it can write, and not by way of a link.
	stale := filepath.Join(d.out(), "stale")
	writeJSONFile(t, stale, M{"pid": 99999999, "host": host, "at": "2026-01-02T10:00:00.000Z"})
	if err := os.Symlink("stale", lock); err != nil {
		t.Fatal(err)
	}
	check("lock is a link to a stale record", "lock file that cannot be read")
	if err := os.Rename(stale, lock); err != nil {
		t.Fatal(err)
	}
	check("a stale record", "no longer active")
	if out := util.MapOr(d.snap()["output"]); out["blocker"] != nil {
		t.Errorf("a stale record blocks a start: %v", out["blocker"])
	}
	if err := os.Chmod(lock, 0o400); err != nil {
		t.Fatal(err)
	}
	check("a stale record, read only", "lock file that cannot be read")
	os.Remove(lock)
	check("no lock", "")

	if err := os.WriteFile(readinessPath(d.trial), []byte(`{"status":"ready","plan":"`+util.S(ready["plan"])+`","x":NaN}`), 0o644); err != nil {
		t.Fatal(err)
	}
	check("a check file that is no JSON", "has not been checked for this plan")
	writeJSONFile(t, readinessPath(d.trial), M{"status": "checking", "plan": ready["plan"], "pid": os.Getpid()})
	check("a check is running", "A run or a check is in progress (checking).")

	fixture := util.S(util.Get(d.spec(), "task", "fixture_dir"))
	if fixture == "" {
		t.Fatal("the demo trial has no starting files")
	}
	for i := 0; i < 2001; i++ {
		if err := os.WriteFile(filepath.Join(fixture, fmt.Sprintf("many-%d", i)), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	check("too many starting files", "too large to fingerprint")
	for i := 0; i < 2001; i++ {
		os.Remove(filepath.Join(fixture, fmt.Sprintf("many-%d", i)))
	}

	writeJSONFile(t, readinessPath(d.trial), ready)
	d.state(map[string]string{"prepare": "done", "execute": "done", "render": "done"}, nil)
	writeJSONFile(t, filepath.Join(d.out(), "matrix-plan.json"), M{"task_prompt_sha256": util.Get(d.spec(), "task", "prompt_sha256"), "order": []any{"demo-r1"},
		"task_inputs": runner.TaskInputs(d.spec())})
	blocker := util.S(util.Get(d.snap(), "output", "blocker"))
	if blocker == "" {
		t.Fatal("a finished output folder gave no blocker")
	}
	check("a finished output folder", util.PyJSON(blocker))
}

// A lock whose runner died is no state to start from: the headline says so, and so must the field.
func TestReadyToStartIsFalseUnderAStaleLock(t *testing.T) {
	d := newDemo(t, "0")
	writeJSONFile(t, readinessPath(d.trial), M{"status": "ready", "plan": planSha(d.trial, d.spec()), "problems": []any{}, "warnings": []any{}})
	host, _ := os.Hostname()
	writeJSONFile(t, filepath.Join(d.out(), ".lock"), M{"pid": 2147483647, "host": host})
	goSince, err := Since(d.trial, 0, false)
	if err != nil {
		t.Fatal(err)
	}
	plan := util.MapOr(goSince["plan"])
	if plan["ready_to_start"] != false || !strings.Contains(util.PyJSON(plan["not_ready"]), "no longer active") {
		t.Fatalf("stale lock: %v", plan)
	}
	if pythonLib(t); true {
		var diffs []string
		diffJSON("since.plan", goSince["plan"], python(t, `print(json.dumps(console.since(data["trial"], 0, touch=False)["plan"]))`, M{"trial": d.trial}), &diffs)
		if len(diffs) > 0 {
			t.Errorf("stale lock:\n  %s", strings.Join(diffs, "\n  "))
		}
	}
}

// A run that was cut off leaves times that are null, missing or no timestamp, and a state file can
// be empty or hold something else than an object. Both consoles must read every such record alike.
func TestSinceOnBrokenRunRecordsMatchesPython(t *testing.T) {
	pythonLib(t)
	d := newDemo(t, "0")
	rd := filepath.Join(d.out(), "runs", "demo-r1")
	writeJSONFile(t, filepath.Join(rd, "telemetry.execute.json"), M{"events": []any{}, "final_text": "the worker was cut off"})
	record := func(started, stopped string) string {
		return `{"stages": {"prepare": {"status": "done", "at": null}, "execute": {"status": "done", "at": 7}},
			"execute": {"exit_code": 1, "stop_reason": "exit_1", "started_at": ` + started + `, "stopped_at": ` + stopped + `}}`
	}
	const at = `"2026-01-01T10:00:00Z"`
	states := []string{record("null", "null"), record(at, "null"), record("null", at), record("5", at), record(at, `["x"]`),
		record(`"yesterday"`, `"soon"`), record(`""`, `""`), record(at, `"2026-01-01T10:00:03Z"`),
		`{"stages": {"execute": {"status": "interrupted"}}, "execute": {"started_at": ` + at + `}}`,
		"", "{not json", "[1, 2]", "null", `"text"`, `{"stages": [1], "execute": "x"}`,
		`{"stages": {"execute": "done", "prepare": {"status": "done"}}, "execute": [1], "teardown": "ok"}`,
		`{"stages": {"execute": {"status": "done"}}, "execute": {"exit_code": 1, "requested": 5}, "archived": "x",
			"paths": [1], "environment_cleanup": [1]}`,
		"{\"stages\": {\"execute\": {\"status\": \"done\"}}, \"execute\": {\"exit_code\": 1, \"stop_reason\": \"\xff\"}}",
		"{\"stages\": {\"execute\": {\"status\": \"error\", \"error\": \"a\xe2\x82z \xf0\x9f\x98 \xed\xa0\x80\"}}}",
		record(at, `"2026-01-01T10:00:03Z"`)}
	for i, state := range states {
		if err := os.WriteFile(filepath.Join(rd, "state.json"), []byte(state), 0o644); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"verify.json", "asks.json", "run.json", "teardown.json", "telemetry.narrate.json",
			"telemetry.execute.json"} {
			if i < len(states)-1 { // the last state: the run's other files are cut off too
				break
			}
			if err := os.WriteFile(filepath.Join(rd, name), []byte("{not json"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		goSince, err := Since(d.trial, 0, false)
		if err != nil {
			t.Fatalf("state %d: %v", i, err)
		}
		views := util.MapOr(python(t, `
print(json.dumps({"since": console.since(data["trial"], 0, touch=False), "runs": console.snapshot(data["trial"])["runs"]}))
`, M{"trial": d.trial}))
		var diffs []string
		pySince := util.MapOr(views["since"])
		for _, key := range []string{"headline", "cursor", "runs"} {
			diffJSON("since."+key, goSince[key], pySince[key], &diffs)
		}
		goSnap, err := Snapshot(d.trial, SnapshotOpts{})
		if err != nil {
			t.Fatalf("state %d: %v", i, err)
		}
		diffJSON("state.runs", goSnap["runs"], views["runs"], &diffs)
		if len(diffs) > 0 {
			t.Errorf("state %d %s:\n  %s", i, state, strings.Join(diffs, "\n  "))
		}
	}
}

// diffJSON lists the paths where two JSON-shaped values differ.
func diffJSON(path string, a, b any, out *[]string) {
	a, b = normalizeNumbers(a), normalizeNumbers(b)
	am, aok := a.(M)
	bm, bok := b.(M)
	if aok && bok {
		keys := map[string]bool{}
		for k := range am {
			keys[k] = true
		}
		for k := range bm {
			keys[k] = true
		}
		for _, k := range util.SortedKeys(keys) {
			av, ain := am[k]
			bv, bin := bm[k]
			if ain != bin {
				*out = append(*out, path+"."+k+" present only in "+map[bool]string{true: "go", false: "python"}[ain])
				continue
			}
			diffJSON(path+"."+k, av, bv, out)
		}
		return
	}
	al, alok := a.([]any)
	bl, blok := b.([]any)
	if alok && blok && len(al) == len(bl) {
		for i := range al {
			diffJSON(path+"["+py(i)+"]", al[i], bl[i], out)
		}
		return
	}
	if util.PyJSON(a) != util.PyJSON(b) {
		*out = append(*out, path+": go "+util.Clip(util.PyJSON(a), 200)+" | python "+util.Clip(util.PyJSON(b), 200))
	}
}

func TestSnapshotMatchesPython(t *testing.T) {
	d := newDemo(t, "0")
	rd := filepath.Join(d.out(), "runs", "demo-r1")
	marks := M{}
	for _, s := range []string{"prepare", "execute", "verify", "teardown", "normalize", "narrate", "release"} {
		marks[s] = M{"status": "done", "at": "2026-01-01T10:00:00Z"}
	}
	marks["extract"] = M{"status": "error", "at": "2026-01-01T10:00:01Z", "error": "RuntimeError: reporter failed"}
	writeJSONFile(t, filepath.Join(rd, "state.json"), M{"stages": marks, "teardown": M{"status": "failed"},
		"environment_cleanup": M{"status": "released", "confirmed": false},
		"execute": M{"exit_code": 1, "stop_reason": "exit_1", "started_at": "2026-01-01T09:59:00Z", "stopped_at": "2026-01-01T10:00:00Z",
			"requested": M{"harness": "console-demo", "model": "sonnet"}}})
	writeJSONFile(t, filepath.Join(rd, "verify.json"), M{"outcome": "partial", "passed": 1, "total": 2,
		"checks": []any{M{"name": "a", "passed": true, "detail": strings.Repeat("x", 250)}, M{"name": "b", "passed": false}}})
	writeJSONFile(t, filepath.Join(rd, "telemetry.execute.json"), M{"model_ids": []any{"claude-sonnet-x"},
		"events": []any{M{"kind": "tool"}}, "final_text": "  It   failed\n badly "})
	os.WriteFile(filepath.Join(rd, "execute.stderr.txt"), []byte("\nboom\n"), 0o644)
	os.WriteFile(filepath.Join(rd, "journey.md"), []byte("# j\n"), 0o644)
	_, _ = message(d.trial, "why?", "demo-r1")
	_, _ = Note(d.trial, "Looking.", 1, "agent")
	record(d.trial, "user", "approved", M{"plan": "0123456789abcdef", "via": "console"})
	goSnap, err := Snapshot(d.trial, SnapshotOpts{})
	if err != nil {
		t.Fatal(err)
	}
	pySnap := util.MapOr(python(t, `
print(json.dumps(console.snapshot(data["trial"])))
`, M{"trial": d.trial}))
	for _, s := range []M{goSnap, pySnap} {
		delete(s, "generated_at")
	}
	withoutTestHarnesses(goSnap)
	var diffs []string
	diffJSON("snapshot", goSnap, pySnap, &diffs)
	for _, d := range diffs {
		t.Error(d)
	}
}

// withoutTestHarnesses drops the harnesses only these tests register (plain-test) from a snapshot's plan options.
func withoutTestHarnesses(snap M) {
	opts := util.Map(snap["plan_options"])
	if opts == nil {
		return
	}
	var kept []any
	for _, h := range util.Maps(opts["harnesses"]) {
		if plugin.Source("harness", util.S(h["name"])) != "test" {
			kept = append(kept, h)
		} else {
			delete(util.MapOr(opts["auth"]), util.S(h["name"]))
		}
	}
	opts["harnesses"] = kept
}

// savePlanCases are Plan-tab edits written in Python; each preview runs in
// both consoles on the same trial folder with the same model JSON.
var savePlanCases = []struct {
	setup string // "", "attempt" (the folder holds an attempt), "nofixture" (and trial.toml no longer loads)
	edit  string
}{
	{"", ""},
	{"", `m["run"]["minutes"] = 3`},
	{"", `m["envs"].append({"id": "box", "kind": "container", "image": "sha256:" + "b" * 64, "network": "none"})
m["workers"][0]["env"] = "box"`},
	{"", `m["run"]["minutes"] = "soon"`},
	{"", `m["task"]["prompt"] = "New task.\nSecond line"`},
	{"", `m["task"]["prompt"] = "   "`},
	{"", `m["workers"][0]["model"] = "has space"`},
	{"", `m.clear(); m["workers"] = "x"`},
	{"", `m["workers"].append({"id": "claude", "cli": "claude-code", "model": "sonnet", "models": [], "models_form": False,
                    "effort": "", "config": "clean", "auth": "bedrock-keys", "env": "@local", "skills": "none",
                    "skillPaths": [], "profile": "", "extra": {}})`},
	{"", `m["checks"][0]["run"] = "test -s out.csv"
m["task"]["materials"] = []
m["run"]["output_dir"] = "ajx-reports/other"`},
	{"attempt", `m["workers"][0]["model"] = "other"`},
	{"attempt", `m["checks"][0]["expect_exit"] = 3`},
	{"attempt", `m["task"]["prompt"] = "A different task.\n"`},
	{"attempt", `m["reporter"]["model"] = "demo-model"`},
	{"attempt", `m["task"]["human"] = "available"
m["account"]["teardown"] = [{"run": "true", "name": "", "extra": {}}]`},
	{"attempt", `m["run"]["attempts"] = 2
w = dict(m["workers"][0]); w["id"] = "demo-two"; m["workers"].append(w)`},
	{"attempt", `m["workers"][0]["model"] = "other"
m["run"]["output_dir"] = "ajx-reports/orders-cli/fresh"`},
	{"nofixture", `m["task"]["prompt"] = "A different task.\n"`},
}

func TestSavePlanPreviewMatchesPython(t *testing.T) {
	pythonLib(t)
	var input []any
	for _, c := range savePlanCases {
		d := newDemo(t, "0")
		switch c.setup {
		case "attempt":
			d.recordAttempt()
		case "nofixture":
			d.recordAttempt()
			os.RemoveAll(filepath.Join(filepath.Dir(d.trial), "fixture"))
		}
		input = append(input, M{"trial": d.trial, "edit": c.edit})
	}
	got := util.List(python(t, `
import copy
out = []
for case in data:
    m = plan_edit.read_model(case["trial"])
    exec(case["edit"], {"m": m, "copy": copy})
    out.append({"model": json.dumps(m), "view": console.save_plan(case["trial"], m, dry_run=True)})
print(json.dumps(out))
`, input))
	for i, c := range savePlanCases {
		want := util.MapOr(got[i])
		m, err := planedit.DecodeJSON([]byte(util.S(want["model"])))
		if err != nil {
			t.Fatal(err)
		}
		view, err := savePlan(util.S(util.MapOr(input[i])["trial"]), m, nil, nil, "user", true)
		if err != nil {
			t.Errorf("case %d: %v", i, err)
			continue
		}
		var diffs []string
		diffJSON(fmt.Sprintf("case %d (%s %q)", i, c.setup, util.Clip(c.edit, 50)), view, want["view"], &diffs)
		for _, d := range diffs {
			t.Error(d)
		}
	}
}

func TestJourneyHighlightsMatchPython(t *testing.T) {
	samples := []string{
		"## Chronological account\n1. 🚧 Roadblock. It failed [E-003].\n2. I read the help [E-004].\n\n## What helped\nnothing\n",
		"# Journey\n## Chronology\n1) **Wall**: blocked E-0001 and E-12\n   continued   line\n* not a step\n" +
			"2. ↩️Detour: went around E-005x E-006.\n3. Wrong Turn it took [E-007]\n4. Delightful but not a label\n" +
			"## Other\n5. ignored\n## Chronological (again)\n10. ⏳ **Wait** — slow\r\n11. Cost\n",
		"no headings at all\n1. a step\n",
		"## Chronological account\n" + strings.Repeat("1. 🔀 Fork. "+strings.Repeat("long text ", 40)+"\n", 3),
		"## Chronology\r\n  １.\u00a0⏳ **Wait**: E-００１ E-002x éE-003\r\n\tcontinued  text\r\n" +
			"2. Waité E-004\r\n## Other\r\n3. ignored\r\n## CHRONOLOGICAL again\n4. no references\n",
		"## Chronological account\n1. \n\t**Fork**: chose E-005\n2. **Wait**\n\ncontinued E-006\n",
	}
	got := util.List(python(t, `
print(json.dumps([console.journey_highlights(s) for s in data]))
`, samples))
	for i, s := range samples {
		if g, p := util.PyJSON(JourneyHighlights(s)), util.PyJSON(got[i]); g != p {
			t.Errorf("sample %d:\n go     %s\n python %s", i, g, p)
		}
	}
}

func TestOutputsMatchPython(t *testing.T) {
	d := newDemo(t, "0")
	ws := filepath.Join(d.tmp, "ws", "attempt")
	files := map[string]string{"b.txt": "b", "a.txt": "a", "A.txt": "A", "sub/z.txt": "z", "sub/inner/y.txt": "yy",
		".git/HEAD": "x", "node_modules/x/index.js": "x", "venv/bin/python": "x", "café/é.txt": "é", ".hidden": "h"}
	for i := 0; i < 230; i++ {
		files[fmt.Sprintf("many/f%03d.txt", i)] = "x"
	}
	writeTree(t, ws, files)
	os.Symlink(filepath.Join(ws, "a.txt"), filepath.Join(ws, "link.txt"))
	os.Symlink(filepath.Join(ws, "sub"), filepath.Join(ws, "linkdir"))
	rd := filepath.Join(d.out(), "runs", "demo-r1")
	for _, st := range []M{{"paths": M{"workspace": ws}}, {"archived": M{"workspace": filepath.Join(ws, "sub")}, "paths": M{"workspace": ws}},
		{"paths": M{"workspace": filepath.Join(d.tmp, "missing")}}, {}} {
		goFiles, goTrunc := outputs(rd, st, filepath.Join(d.tmp, "fixture"))
		goOut := []any{goFiles, goTrunc}
		pyOut := python(t, `
print(json.dumps(console._outputs(data["d"], data["st"], fixture=data["fixture"])))
`, M{"d": rd, "st": st, "fixture": filepath.Join(d.tmp, "fixture")})
		if g, p := util.PyJSON(normalizeNumbers(goOut)), util.PyJSON(normalizeNumbers(pyOut)); g != p {
			t.Errorf("state %v:\n go     %s\n python %s", st, util.Clip(g, 600), util.Clip(p, 600))
		}
	}
}

func TestPlanSnapshotMatchesPython(t *testing.T) {
	d := newDemo(t, "0")
	d.write(d.text() + "\n[auth.keys]\ntype = \"claude-bedrock\"\nisolates_config = false\n\n[environments.box]\nbackend = \"container\"\n" +
		"image = \"sha256:" + strings.Repeat("d", 64) + "\"\n")
	ws := filepath.Join(d.tmp, "ws", "attempt")
	writeTree(t, ws, map[string]string{"out.csv": "id\n1\n", "sub/deep.txt": "deep", ".git/HEAD": "x"})
	rd := filepath.Join(d.out(), "runs", "demo-r1")
	writeJSONFile(t, filepath.Join(rd, "state.json"), M{"paths": M{"workspace": ws}, "journey_provenance": "SELF_NARRATED",
		"stages": M{"prepare": M{"status": "done", "at": "2026-01-01T10:00:00Z"}, "execute": M{"status": "done", "at": "2026-01-01T10:01:00Z"}}})
	os.WriteFile(filepath.Join(rd, "journey.md"), []byte("# Journey\n## Chronological account\n1. 🧱 Wall. Stuck [E-001].\n"+
		"2. ✅ **Delight**: it worked E-002\n"), 0o644)
	record(d.trial, "user", "plan_changed", M{"changes": []any{"a", "b", "c", "d", "e"}})
	record(d.trial, "user", "plan_changed", M{"changes": []any{}})
	goSnap, err := Snapshot(d.trial, SnapshotOpts{})
	if err != nil {
		t.Fatal(err)
	}
	pySnap := util.MapOr(python(t, `
print(json.dumps(console.snapshot(data["trial"])))
`, M{"trial": d.trial}))
	for _, s := range []M{goSnap, pySnap} {
		delete(s, "generated_at")
	}
	withoutTestHarnesses(goSnap)
	var diffs []string
	diffJSON("snapshot", goSnap, pySnap, &diffs)
	for _, d := range diffs {
		t.Error(d)
	}
	if len(util.List(util.Get(util.Maps(goSnap["runs"])[0], "outputs"))) != 2 {
		t.Errorf("outputs %v", util.Get(util.Maps(goSnap["runs"])[0], "outputs"))
	}
}

// The checks that guard a start, a run again and a restart refuse the same
// plans with the same words in both CLIs, and split the plan id the same way.
func TestPlanChecksMatchPython(t *testing.T) {
	d := newDemo(t, "0")
	current := *d.plan()
	plans := []any{nil, "", "  ", current[:6], current[:7], strings.ToUpper(current[:12]), " " + current + " ",
		strings.Repeat("0", 64), current + "0", 7, true, []any{current},
		false, 0, []any{}, M{}, M{"plan": current}}
	type row struct{ Start, Again, Restart string }
	say := func(err error) string {
		if err == nil {
			return "ok"
		}
		ce, ok := asConsoleError(err)
		if !ok {
			return "other: " + err.Error()
		}
		return fmt.Sprintf("%d %s", ce.Status, ce.Msg)
	}
	var want []any
	for _, p := range plans {
		plan := planArg(M{"plan": p})
		for _, mode := range AgainModes {
			_, _, startErr := preflightStart(d.trial, plan)
			_, _, _, againErr := againPreflight(d.trial, mode, plan)
			want = append(want, []any{say(startErr), say(againErr), say(restartPreflight(d.trial, d.spec(), mode, plan))})
		}
	}
	_, file, rest, err := planParts(d.trial, d.spec())
	if err != nil {
		t.Fatal(err)
	}
	want = append(want, []any{file, rest})
	got := python(t, `
def say(fn, *args):
    try:
        fn(*args)
        return "ok"
    except console.ConsoleError as exc:
        return f"{exc.status} {exc}"
trial = console.trial_file(data["trial"])
spec = console.load(trial)[0]
out = []
for plan in data["plans"]:
    for mode in console.AGAIN_MODES:
        out.append([say(console.preflight_start, trial, plan), say(console._again_preflight, trial, mode, plan),
                    say(console._restart_preflight, trial, spec, mode, plan)])
out.append(list(console._plan_parts(trial, spec)[1:]))
print(json.dumps(out))
`, M{"trial": d.trial, "plans": plans})
	var diffs []string
	diffJSON("", normalizeNumbers(want), normalizeNumbers(got), &diffs)
	if len(diffs) > 0 {
		t.Fatalf("plan checks differ from Python:\n%s", strings.Join(diffs, "\n"))
	}
}
