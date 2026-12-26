package parity

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/royosherove/ajx/internal/util"
)

// TestParityRestartStartsTheAgentsThePageNamed: no [[setup]] of an attempt began while its [[preflight]] works, so after
// the stop of "Restart here" its worker runs, beside the new one. The page counts it (after_stop), and a press that names
// others is refused before anything is stopped. In its [[setup]] the attempt never runs, and is not counted.
func TestParityRestartStartsTheAgentsThePageNamed(t *testing.T) {
	const slow = "cd \"$AJX_TRIAL_DIR/..\"; if mkdir checked; then true; elif mkdir began; then sleep 60; fi" // doctor runs a preflight first, but not one with the token
	for name, c := range map[string]struct {
		table string
		again bool
	}{
		"preflight":                 {"[[preflight]]\nname = \"slow\"\nrun = '" + slow + "'\n", true},
		"preflight that is cleaned": {"[[preflight]]\nname = \"slow\"\nrun = 'echo $AJX_RUN_TOKEN; cd \"$AJX_TRIAL_DIR/..\"; if mkdir began; then sleep 60; fi'\n\n[[teardown]]\nrun = \"true\"\n", true},
		"preflight and setup":       {"[[preflight]]\nname = \"slow\"\nrun = '" + slow + "'\n\n[[setup]]\nrun = \"true\"\n", true},
		"setup":                     {"[[setup]]\nrun = 'cd \"$AJX_TRIAL_DIR/..\"; if mkdir began; then sleep 60; fi'\n", false},
	} {
		for _, impl := range []string{"py", "go"} {
			t.Run(name+" "+impl, func(t *testing.T) {
				t.Setenv("AJX_DEMO_PACE", "0")
				base := realpath(t.TempDir())
				copyTree(t, example("console-demo"), filepath.Join(base, "demo"))
				trial := filepath.Join(base, "demo", "trial.toml")
				text, _ := os.ReadFile(trial)
				ws := fmt.Sprintf("workspace_root = %q", filepath.Join(realpath(t.TempDir()), "ws"))
				if err := os.WriteFile(trial, []byte(regexp.MustCompile(`workspace_root = .*`).ReplaceAllString(string(text), ws)+"\n"+c.table), 0o644); err != nil {
					t.Fatal(err)
				}
				opened := runCLI(t, impl, base, "console", "open", trial, "--no-open")
				link := regexp.MustCompile(`(http://[0-9.:]+)/#token=([^\s&]+)`).FindStringSubmatch(opened.stdout + opened.stderr)
				if link == nil {
					t.Fatalf("no console link\n%s", opened.stderr)
				}
				t.Cleanup(func() { runCLI(t, impl, base, "console", "stop", trial) })
				call := func(path string, body util.M) (int, util.M) {
					method, data := "GET", []byte(nil)
					if body != nil {
						method = "POST"
						data, _ = json.Marshal(body)
					}
					req, _ := http.NewRequest(method, link[1]+path, bytes.NewReader(data))
					req.Header.Set("X-AJX-Token", link[2])
					req.Header.Set("Content-Type", "application/json")
					res, err := http.DefaultClient.Do(req)
					if err != nil {
						t.Fatal(err)
					}
					defer res.Body.Close()
					var doc util.M
					_ = json.NewDecoder(res.Body).Decode(&doc)
					return res.StatusCode, doc
				}
				press := func(path string, starts ...string) (int, string) {
					_, state := call("/api/state", nil)
					code, answer := call(path, util.M{"mode": "same-folder", "plan": util.Get(state, "plan", "sha"), "starts": starts, "accept_warnings": true})
					return code, util.S(answer["error"])
				}
				if code, why := press("/api/start", "demo-r9"); code != 409 || !strings.Contains(why, "Nothing was started: ") || !strings.Contains(why, "It is now 1 agent (demo-r1)") {
					t.Fatalf("a start that names another: %d %s", code, why)
				}
				if code, why := press("/api/start", "demo-r1"); code != 202 {
					t.Fatalf("start: %d %s", code, why)
				}
				var runs []util.M
				look := func(until func(state util.M) bool) {
					t.Helper()
					var state util.M
					for end := time.Now().Add(90 * time.Second); time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
						_, state = call("/api/state", nil)
						if runs = util.Maps(state["runs"]); until(state) {
							return
						}
					}
					t.Fatalf("not reached in time: %v", util.Get(state, "journal", "entries"))
				}
				look(func(util.M) bool {
					_, err := os.Stat(filepath.Join(base, "began"))
					return err == nil
				})
				if look(func(util.M) bool { return true }); runs[0]["current"] != "prepare" { // asked after the command began: the answer before can be older
					t.Fatalf("not in prepare: %v", runs[0]["stages"])
				}
				named, other := []string{"demo-r2"}, []string{"demo-r1", "demo-r2"}
				if c.again {
					named, other = other, named
				}
				if runs[0]["after_stop"] != c.again {
					t.Errorf("after_stop %v", runs[0]["after_stop"])
				}
				if code, why := press("/api/restart", other...); code != 409 || !strings.Contains(why, "the run goes on") || !strings.Contains(why, "("+strings.Join(named, ", ")+")") {
					t.Fatalf("a restart that names others: %d %s", code, why)
				}
				if look(func(util.M) bool { return true }); runs[0]["current"] != "prepare" {
					t.Fatalf("the refused restart touched the run: %v", runs[0]["stages"])
				}
				if code, why := press("/api/restart", named...); code != 202 {
					t.Fatalf("restart: %d %s", code, why)
				}
				look(func(state util.M) bool {
					return util.Get(state, "process", "state") == "idle" && len(runs) == 2 && util.Get(runs[1], "verify", "outcome") == "succeeded"
				})
				var ran []string
				for _, r := range runs {
					if util.Get(r, "execute", "status") != nil {
						ran = append(ran, util.S(r["id"]))
					}
				}
				if fmt.Sprint(ran) != fmt.Sprint(named) {
					t.Errorf("named %v, ran %v", named, ran)
				}
			})
		}
	}
}

// TestParityAPreparedAttemptIsNamedInTheRestart: `--stages prepare` made it ready, with its [[setup]]. A stop of a run of
// another attempt does not touch it, so "Restart here" starts it, and says so before.
func TestParityAPreparedAttemptIsNamedInTheRestart(t *testing.T) {
	for _, impl := range []string{"py", "go"} {
		base, trial, _ := verdictFolder(t, "true", "test -d .", "slow", 60)
		text, _ := os.ReadFile(trial)
		if err := os.WriteFile(trial, []byte(strings.Replace(string(text), "[trial]\n", "[trial]\nrepetitions = 2\n", 1)+"\n[[setup]]\nrun = \"true\"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if made := runCLI(t, impl, base, "run", trial, "--runs", "a-r1", "--stages", "prepare"); made.code != 0 {
			t.Fatalf("%s: %s", impl, made.stderr)
		}
		for _, reader := range []string{"py", "go"} {
			view := runCLI(t, reader, base, "console", "state", trial)
			var state util.M
			if err := json.Unmarshal([]byte(view.stdout), &state); err != nil {
				t.Fatalf("%s: %v %s", reader, err, view.stderr)
			}
			if r := util.Maps(state["runs"])[0]; r["to_start"] != true || r["after_stop"] != true {
				t.Errorf("made by %s, read by %s: to_start %v, after_stop %v", impl, reader, r["to_start"], r["after_stop"])
			}
		}
	}
}
