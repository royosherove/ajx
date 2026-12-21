package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/royosherove/ajx/internal/util"
)

// ciMarkerTrial is the console demo with a shell worker and a preflight
// command that each leave a file behind, so a test can see what was started.
func ciMarkerTrial(t *testing.T, verify string) (trial, worker, preflight string) {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(base, "demo")
	copyTree(t, filepath.Join(repoRoot(t), "skills", "ajx", "examples", "console-demo"), dir)
	worker, preflight = filepath.Join(base, "worker-started"), filepath.Join(base, "preflight-started")
	body := fmt.Sprintf(`[trial]
id = "no-checks"
product = "orders-cli"
workspace_root = %q
timeout_seconds = 60
narrate_timeout_seconds = 60

[task]
prompt_file = "task-prompt.md"
fixture_dir = "fixture"

[[preflight]]
run = %q
%s
[reporter]
harness = "console-demo"

[adapters.fake]
execute = ["/bin/sh", "-c", %q]

[[cells]]
id = "fake"
harness = "fake"
`, filepath.Join(base, "ws"), "touch '"+preflight+"'", verify,
		"touch '"+worker+"' out.csv")
	trial = filepath.Join(dir, "trial.toml")
	if err := os.WriteFile(trial, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return trial, worker, preflight
}

// `ajx ci` on a trial with no [[verify]] check ends before anything is
// started, with the verdict and reason it gave before, and still writes its
// three files.
func TestCIWithNoChecksStartsNothing(t *testing.T) {
	offline(t)
	trial, worker, preflight := ciMarkerTrial(t, "")
	out := filepath.Join(t.TempDir(), "ci")
	code, text, errText := run(t, "ci", trial, "--output", out, "--no-synthesis")
	if code != 4 || !strings.Contains(text, "ci: decision inconclusive (no_checks)") || !strings.Contains(text, "nothing was run") {
		t.Fatalf("ci: %d\n%s\n%s", code, text, errText)
	}
	for _, started := range []string{worker, preflight, filepath.Join(out, "runs"), filepath.Join(out, "ci-doctor.txt")} {
		if _, err := os.Stat(started); err == nil {
			t.Fatalf("%s exists: something was started\n%s", started, text)
		}
	}
	res := util.ReadMap(filepath.Join(out, "ci-result.json"))
	reasons := util.Maps(res["reasons"])
	if res["decision"] != "inconclusive" || util.Int(res["exit_code"], -1) != 4 || len(reasons) != 1 || reasons[0]["code"] != "no_checks" ||
		len(util.List(res["runs"])) != 0 {
		t.Fatalf("%v", res)
	}
	for _, name := range []string{"junit.xml", "ci-summary.md"} {
		if b, err := os.ReadFile(filepath.Join(out, name)); err != nil || !strings.Contains(string(b), "no_checks") ||
			!strings.Contains(string(b), "nothing was run") {
			t.Fatalf("%s must say that nothing was run and why: %v\n%s", name, err, b)
		}
	}

	// The markers are real: with a check, the same trial starts both.
	trial, worker, preflight = ciMarkerTrial(t, "\n[[verify]]\nrun = \"test -e out.csv\"\n")
	code, text, errText = run(t, "ci", trial, "--output", filepath.Join(t.TempDir(), "ci"), "--no-synthesis")
	if code != 0 || !strings.Contains(text, "ci: decision passed") {
		t.Fatalf("ci with a check: %d\n%s\n%s", code, text, errText)
	}
	for _, started := range []string{worker, preflight} {
		if _, err := os.Stat(started); err != nil {
			t.Fatalf("with a check, %s must exist: %v", started, err)
		}
	}
}
