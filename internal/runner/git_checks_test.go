package runner

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/royosherove/ajx/internal/spec"
	"github.com/royosherove/ajx/internal/util"
)

var printedSetup = regexp.MustCompile(`\[\[setup\]\] (?:of its own )?(?:with )?run = ('[^'\n]+')`)

// The cases are shared with the Python suite (test_git_checks.py).
func TestWhatGitAnswersCounts(t *testing.T) {
	data, err := os.ReadFile("../../skills/ajx/tests/fixtures/git_truth.json")
	if err != nil {
		t.Fatal(err)
	}
	type gitCase struct {
		Name, Make, Setup, Worker, Check, Warn, Note string
		Outcomes                                     []string
	}
	var shared struct{ Cases []gitCase }
	if err := json.Unmarshal(data, &shared); err != nil || len(shared.Cases) < 20 {
		t.Fatal(err, len(shared.Cases))
	}
	for name, value := range map[string]string{"GIT_CONFIG_GLOBAL": os.DevNull, "GIT_CONFIG_NOSYSTEM": "1", "GIT_AUTHOR_NAME": "t",
		"GIT_AUTHOR_EMAIL": "t@example.com", "GIT_COMMITTER_NAME": "t", "GIT_COMMITTER_EMAIL": "t@example.com"} {
		t.Setenv(name, value)
	}
	quote := func(s string) string { data, _ := json.Marshal(s); return string(data) }
	groups, order := map[string][]gitCase{}, []string{} // cases of one project and one worker are checks of one attempt
	for _, c := range shared.Cases {
		key := strings.Join([]string{c.Make, c.Setup, c.Worker, fmt.Sprint(len(c.Outcomes))}, "\x00")
		if groups[key] == nil {
			order = append(order, key)
		}
		groups[key] = append(groups[key], c)
	}
	for _, key := range order {
		group := groups[key]
		c := group[0]
		t.Run(strings.ReplaceAll(c.Name, ",", ""), func(t *testing.T) {
			root := spec.Resolve(t.TempDir())
			t.Setenv("AJX_ONCE", filepath.Join(root, "once"))
			cmd := exec.Command("sh", "-c", c.Make)
			cmd.Dir = root
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("%v %s", err, out)
			}
			trial := filepath.Join(root, "trial")
			toml := fmt.Sprintf("[trial]\nid = \"t\"\nproduct = \"p\"\nworkspace_root = %q\nrepetitions = %d\n[task]\nprompt_file = \"task-prompt.md\"\n"+
				"fixture_dir = \"../proj\"\n[[setup]]\nrun = %s\n[adapters.sh1]\nversion = [\"true\"]\n"+
				"execute = [\"/bin/sh\", \"-c\", %s]\n[[cells]]\nid = \"a\"\nharness = \"sh1\"\n",
				filepath.Join(root, "ws"), len(c.Outcomes), quote(c.Setup), quote(c.Worker))
			warn := ""
			for _, one := range group {
				toml += fmt.Sprintf("[[verify]]\nname = %s\nrun = %s\n", quote(one.Name), quote(one.Check))
				warn = util.OrStr(warn, one.Warn)
			}
			if err := os.Mkdir(trial, 0o755); err != nil {
				t.Fatal(err)
			}
			for name, text := range map[string]string{"task-prompt.md": "x\n", "trial.toml": toml} {
				if err := os.WriteFile(filepath.Join(trial, name), []byte(text), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			sp := loadSpec(t, filepath.Join(trial, "trial.toml"))
			if c.Setup == "as printed" { // each printed line, word for word, in the printed order
				plan, err := spec.RunPlan(sp, nil)
				if err != nil {
					t.Fatal(err)
				}
				lines, printed := "", printedSetup.FindAllStringSubmatch(strings.Join(append(spec.GitCheckWarnings(sp), spec.RunnerWarnings(sp, plan)...), "\n"), -1)
				for _, m := range printed {
					lines += "[[setup]]\nrun = " + m[1] + "\n"
				}
				if len(printed) == 0 {
					t.Fatal("nothing was printed")
				}
				toml = strings.Replace(toml, "[[setup]]\nrun = \"as printed\"\n", lines, 1)
				if err := os.WriteFile(filepath.Join(trial, "trial.toml"), []byte(toml), 0o644); err != nil {
					t.Fatal(err)
				}
				sp = loadSpec(t, filepath.Join(trial, "trial.toml"))
			}
			if warned := strings.Join(spec.GitCheckWarnings(sp), "\n"); (warned == "") != (warn == "") || !strings.Contains(warned, warn) {
				t.Errorf("warnings: %q", warned)
			}
			for i := range c.Outcomes {
				r, err := NewRun(sp, util.Maps(sp["cells"])[0], i+1, func(string) {})
				if err != nil {
					t.Fatal(err)
				}
				state, err := r.Go(context.Background(), []string{"prepare", "execute", "verify", "teardown", "archive"}, false)
				if err != nil {
					t.Fatal(err, state["stages"])
				}
				verify, _ := r.readMap("verify.json")
				for n, check := range util.Maps(verify["checks"]) {
					one, outcome, said := group[n], "failed", util.S(check["note"])
					if util.Truthy(check["passed"]) {
						outcome = "succeeded"
					} else if util.Truthy(check["not_made"]) {
						outcome, said = "not_run", util.S(check["detail"])
					}
					if outcome != one.Outcomes[i] || i == len(one.Outcomes)-1 && ((said == "") != (one.Note == "") || !strings.Contains(said, one.Note)) {
						t.Errorf("%s, attempt %d: %s, said %q, %v", one.Name, i+1, outcome, said, check)
					}
				}
			}
		})
	}
}
