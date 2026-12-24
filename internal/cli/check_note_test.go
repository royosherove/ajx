package cli

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/royosherove/ajx/internal/util"
)

// A program that was there before the attempt answers a check. ci and results say so beside the verdict,
// wherever they say it, and the decision stays what it is.
func TestCIAndResultsSayWhatMakesACheckDoubtful(t *testing.T) {
	offline(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(200) }))
	defer server.Close()
	dir := filepath.Join(t.TempDir(), "demo")
	copyTree(t, filepath.Join(repoRoot(t), "skills", "ajx", "examples", "console-demo"), dir)
	trial := filepath.Join(dir, "trial.toml")
	text, err := os.ReadFile(trial)
	if err != nil {
		t.Fatal(err)
	}
	check := "[[verify]]\nname = \"page answers\"\ntype = \"http\"\nurl = \"" + server.URL + "/\"\n"
	if err := os.WriteFile(trial, []byte(strings.Replace(string(text), "[[verify]]", check+"[[verify]]", 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), "out")
	code, said, stderr := run(t, "ci", dir, "--output", out)
	const words = "was in use before this attempt began"
	read := func(name string) string {
		data, _ := os.ReadFile(filepath.Join(out, name))
		return string(data)
	}
	if code != 0 || !strings.Contains(said, "ci: decision passed\nci:   check_note: demo-r1: in doubt: check page answers: port ") || !strings.Contains(said, words) {
		t.Fatalf("exit=%d\n%s\n%s", code, said, stderr)
	}
	result := util.ReadMap(filepath.Join(out, "ci-result.json"))
	reasons, one := util.Maps(result["reasons"]), util.MapOr(util.Maps(result["runs"])[0]["verification"])
	if len(reasons) != 1 || reasons[0]["code"] != "check_note" || reasons[0]["severity"] != "warning" || result["decision"] != "passed" ||
		!strings.Contains(util.Compact(one["check_notes"]), words) || !strings.Contains(util.Compact(one["checks"]), `"note":"port `) {
		t.Errorf("result: %s\n%s", util.Compact(reasons), util.Compact(one))
	}
	if junit := read("junit.xml"); !strings.Contains(junit, "check page answers: passed (in doubt)\n") || strings.Contains(junit, "<failure") {
		t.Errorf("junit:\n%s", junit)
	}
	if md := read("ci-summary.md"); !strings.Contains(md, " · **1 check(s) in doubt, see below**\n") || !strings.Contains(md, "| passed (1 check(s) in doubt) |") || !strings.Contains(md, "does not say this again\n") || strings.Count(md, words) != 1 {
		t.Errorf("summary:\n%s", md)
	}
	code, said, _ = run(t, "results", out)
	if code != 0 || !strings.Contains(said, "1 verified (1 in doubt); 1 reports ready; 1 needs attention.") || !strings.Contains(said, "  ! in doubt: check page answers: port ") {
		t.Errorf("results: exit=%d\n%s", code, said)
	}
	for _, command := range []string{"results", "status"} {
		_, said, _ = run(t, command, out, "--json")
		if notes := util.Maps(decode(t, said)["runs"])[0]["check_notes"]; !strings.Contains(util.Compact(notes), words) {
			t.Errorf("%s --json: %v", command, notes)
		}
	}
	// A later check that was cut: what the earlier ones met does not count.
	editJSON(t, filepath.Join(out, "runs", "demo-r1", "state.json"), func(doc util.M) {
		util.MapOr(util.MapOr(doc["stages"])["verify"])["status"] = "interrupted"
	})
	if _, said, _ = run(t, "results", out); strings.Contains(said, words) || !strings.Contains(said, "check_cut") {
		t.Errorf("results after a cut check:\n%s", said)
	}
}
