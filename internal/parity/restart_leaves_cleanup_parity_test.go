package parity

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/royosherove/ajx/internal/util"
)

// TestParityARestartKeepsNamingTheCleanupThatFailed: "Restart in a fresh folder" stops an attempt whose cleanup then fails.
// Its page moves to the new folder and goes on naming the old one, also from a new console and in the other CLI, until the
// commands it prints, typed as they stand, have cleaned it up. Nothing it made is left then.
func TestParityARestartKeepsNamingTheCleanupThatFailed(t *testing.T) {
	for _, impl := range []string{"py", "go"} {
		t.Run(impl, func(t *testing.T) {
			t.Setenv("AJX_DEMO_PACE", "0")
			base := realpath(t.TempDir())
			copyTree(t, example("console-demo"), filepath.Join(base, "my demo"))
			trial := filepath.Join(base, "my demo", "trial.toml")
			text, _ := os.ReadFile(trial)
			ws := fmt.Sprintf("workspace_root = %q", filepath.Join(realpath(t.TempDir()), "ws"))
			table := "\n[[verify]]\nname = \"slow\"\nrun = 'if mkdir \"" + base + "/began\"; then sleep 60; fi'\n" + // the press cuts it
				"\n[[setup]]\nrun = 'mkdir \"" + base + "/thing-$AJX_RUN_TOKEN\"'\n" + // the first teardown fails, every later one is good
				"\n[[teardown]]\nrun = 'if mkdir \"" + base + "/once\" 2>/dev/null; then exit 1; fi; rmdir \"" + base + "/thing-$AJX_RUN_TOKEN\"'\n"
			if err := os.WriteFile(trial, []byte(regexp.MustCompile(`workspace_root = .*`).ReplaceAllString(string(text), ws)+table), 0o644); err != nil {
				t.Fatal(err)
			}
			var link []string
			open := func() {
				t.Helper()
				opened := runCLI(t, impl, base, "console", "open", trial, "--no-open")
				if link = regexp.MustCompile(`(http://[0-9.:]+)/#token=([^\s&]+)`).FindStringSubmatch(opened.stdout + opened.stderr); link == nil {
					t.Fatalf("no console link\n%s", opened.stderr)
				}
			}
			open()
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
			look := func(what string, until func(state util.M) bool) (state util.M) {
				t.Helper()
				for end := time.Now().Add(90 * time.Second); time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
					if _, state = call("/api/state", nil); until(state) {
						return state
					}
				}
				t.Fatalf("%s: not reached in time: %v", what, util.Get(state, "journal", "entries"))
				return nil
			}
			first := look("state", func(util.M) bool { return true })
			if code, answer := call("/api/start", util.M{"plan": util.Get(first, "plan", "sha"), "accept_warnings": true}); code != 202 {
				t.Fatalf("start: %d %v", code, answer)
			}
			working := look("the checks", func(state util.M) bool {
				runs := util.Maps(state["runs"])
				return len(runs) == 1 && runs[0]["current"] == "verify"
			})
			old := util.S(util.Get(working, "output", "dir"))
			if code, answer := call("/api/restart", util.M{"mode": "fresh-folder", "plan": util.Get(working, "plan", "sha"), "accept_warnings": true}); code != 202 {
				t.Fatalf("restart: %d %v", code, answer)
			}
			look("the new attempt", func(state util.M) bool {
				runs := util.Maps(state["runs"])
				return util.Get(state, "process", "state") == "idle" && util.Get(state, "output", "dir") != old && len(runs) == 1 && runs[0]["complete"] == true
			})
			runCLI(t, impl, base, "console", "stop", trial)
			open()
			left := func() []util.M { return util.Maps(look("state", func(util.M) bool { return true })["left_cleanups"]) }
			found := left()
			if len(found) != 1 || found[0]["dir"] != old || len(util.List(found[0]["attempts"])) != 1 {
				t.Fatalf("the page of a new console names %v, not %s", found, old)
			}
			for _, other := range []string{"py", "go"} {
				var state util.M
				_ = json.Unmarshal([]byte(runCLI(t, other, base, "console", "state", trial).stdout), &state)
				if util.PyJSON(state["left_cleanups"]) != util.PyJSON(any(found)) && util.PyJSON(util.List(state["left_cleanups"])[0]) != util.PyJSON(found[0]) {
					t.Fatalf("%s says %v\nthe page %v", other, state["left_cleanups"], found)
				}
			}
			attempt := util.Maps(found[0]["attempts"])[0]
			for _, line := range append(strings.Split(util.S(attempt["first"]), "\n"), "  "+util.S(attempt["command"])) {
				if !strings.HasPrefix(line, "  ") {
					continue
				}
				words, err := exec.Command("/bin/sh", "-c", "ajx() { printf '%s\\n' \"$@\"; }\n"+line).CombinedOutput()
				if err != nil {
					t.Fatalf("%s: %v\n%s", line, err, words)
				}
				if strings.HasPrefix(line, "  ajx ") {
					runCLI(t, impl, "/", strings.Split(strings.TrimSpace(string(words)), "\n")...)
				}
			}
			if found := left(); len(found) != 0 {
				t.Fatalf("still named after its cleanup: %v", found)
			}
			if things, _ := filepath.Glob(filepath.Join(base, "thing-*")); len(things) != 0 {
				t.Fatalf("still there: %v", things)
			}
		})
	}
}
