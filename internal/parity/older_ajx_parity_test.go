package parity

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/royosherove/ajx/internal/util"
)

var olderWayOut = regexp.MustCompile(`then run: (echo .*older-worker\.json)`)

// TestParityFolderOfAnOlderAjx: attempts as v1.2.3 left them. Both CLIs say
// the same in every command, write nothing, and take the same way out.
func TestParityFolderOfAnOlderAjx(t *testing.T) {
	stamp := "2026-01-01T00:00:00.000Z"
	for _, c := range []struct {
		name          string
		mark, execute util.M
		docker, asked bool
	}{
		{"killed", util.M{"status": "running"}, util.M{"stop_reason": "running"}, false, true},
		{"stopped", util.M{"status": "interrupted", "note": "execution interrupted; keeping captured evidence"},
			util.M{"stop_reason": "interrupted", "interrupted": true}, false, false},
		{"docker stopped", util.M{"status": "interrupted", "note": "execution interrupted; keeping captured evidence"},
			util.M{"stop_reason": "interrupted", "interrupted": true}, true, true},
		{"docker time limit", util.M{"status": "done"},
			util.M{"stop_reason": "timeout", "timed_out": true, "exit_code": int64(-9), "pid": int64(999999), "reaped": true}, true, true},
		{"docker ended", util.M{"status": "done"},
			util.M{"stop_reason": "exit", "timed_out": false, "exit_code": int64(0), "pid": int64(999999), "reaped": true}, true, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			said, after := map[string]string{}, map[string]string{}
			for _, impl := range []string{"py", "go"} {
				base := t.TempDir()
				dir := filepath.Join(base, "trial")
				copyTree(t, example("console-demo"), dir)
				trial, run := filepath.Join(dir, "trial.toml"), filepath.Join(dir, "out", "runs", "demo-r1")
				text := strings.Replace(rerunTrial, "%q", `"`+filepath.Join(realpath(base), "ws")+`"`, 1)
				if err := os.WriteFile(trial, []byte(text), 0o644); err != nil {
					t.Fatal(err)
				}
				runCLI(t, impl, base, "run", trial, "--stages", "prepare")
				state := util.ReadMap(filepath.Join(run, "state.json"))
				stages := util.Map(state["stages"])
				if stages == nil {
					t.Fatal("no attempt was prepared")
				}
				c.mark["at"], c.execute["started_at"], c.execute["requested"] = stamp, stamp, util.M{"harness": "console-demo"}
				state["execute"], stages["execute"] = c.execute, c.mark
				if c.mark["status"] != "running" { // that ajx went on to its cleanup
					state["teardown"] = util.M{"status": "ok", "commands": int64(1), "failed": []any{}, "auth_errors": []any{}}
					stages["teardown"] = util.M{"status": "done", "at": stamp}
				}
				environment := util.ReadMap(filepath.Join(run, "environment.json"))
				if c.docker {
					environment["runner"] = util.M{"type": "docker", "image": "x"}
				}
				for name, value := range map[string]util.M{"state.json": state, "environment.json": environment} {
					if err := util.WriteJSON(filepath.Join(run, name), value); err != nil {
						t.Fatal(err)
					}
				}
				before := evidence(t, filepath.Join(dir, "out"))
				stable := func(s string) string { // each folder has its own workspace name
					s = strings.ReplaceAll(s, util.S(util.Get(state, "paths", "workspace")), "WS")
					return regexp.MustCompile(`\[\d\d:\d\d:\d\d\]`).ReplaceAllString(strings.ReplaceAll(strings.ReplaceAll(s, realpath(dir), "TRIAL"), dir, "TRIAL"), "[T]")
				}
				first := runCLI(t, impl, base, "status", trial)
				if warned := strings.Contains(strings.ToLower(first.stdout), "an older ajx started this worker"); warned != c.asked {
					t.Errorf("%s: status:\n%s", impl, first.stdout)
				}
				if !c.asked {
					continue
				}
				if c.mark["status"] == "running" { // each `ajx run` below leaves no lock: the same answer without one
					os.Remove(filepath.Join(dir, "out", ".lock"))
				}
				if unlocked := runCLI(t, impl, base, "status", trial); first.code != 1 || unlocked.code != 1 {
					t.Errorf("%s: status exits %d, without a lock %d", impl, first.code, unlocked.code)
				}
				rerun, cleanup := runCLI(t, impl, base, "run", trial), runCLI(t, impl, base, "run", trial, "--stages", "teardown,render")
				if rerun.code != 1 || cleanup.code != 1 || !strings.Contains(rerun.stderr, "may still run") {
					t.Fatalf("%s: went on: exit %d and %d\n%s%s", impl, rerun.code, cleanup.code, rerun.stdout, rerun.stderr)
				}
				if evidence(t, filepath.Join(dir, "out")) != before {
					t.Errorf("%s: the refusal changed the folder", impl)
				}
				said[impl] = stable(rerun.stderr)
				if ci := runCLI(t, "go", base, "ci", trial, "--allow-reuse"); ci.code != 4 || !strings.Contains(ci.stdout+ci.stderr, "may still run") {
					t.Errorf("%s folder: ci exit %d\n%s%s", impl, ci.code, ci.stdout, ci.stderr)
				}
				command := olderWayOut.FindStringSubmatch(rerun.stderr)
				if command == nil {
					t.Fatalf("%s: no way out in %s", impl, rerun.stderr)
				}
				if out, err := exec.Command("/bin/sh", "-c", command[1]).CombinedOutput(); err != nil {
					t.Fatalf("%v %s", err, out)
				}
				runCLI(t, impl, base, "run", trial, "--no-synthesis")
				state = util.ReadMap(filepath.Join(run, "state.json"))
				after[impl] = util.Compact(state["worker_cleanup"]) + util.S(util.Get(state, "teardown", "status")) +
					util.S(util.Get(state, "stages", "archive", "status"))
			}
			if said["py"] != said["go"] || after["py"] != after["go"] {
				t.Errorf("the CLIs differ:\n%q\n%q\n%s\n%s", said["py"], said["go"], after["py"], after["go"])
			}
			if c.asked && !strings.HasSuffix(after["go"], "okdone") {
				t.Errorf("the attempt was not finished: %s", after["go"])
			}
		})
	}
}

// TestParityATeardownThatAnOlderAjxLeftCut: v1.2.3 marked it and recorded no result. Each place names it, a plain run
// does not repeat it, and the printed command cleans up.
func TestParityATeardownThatAnOlderAjxLeftCut(t *testing.T) {
	for _, impl := range []string{"py", "go"} {
		base := realpath(t.TempDir())
		dir := filepath.Join(base, "trial")
		copyTree(t, example("console-demo"), dir)
		trial, run, made := filepath.Join(dir, "trial.toml"), filepath.Join(dir, "out", "runs", "demo-r1"), filepath.Join(base, "made")
		text := strings.Replace(rerunTrial, "%q", `"`+filepath.Join(base, "ws")+`"`, 1) + "\n[[teardown]]\nrun = \"rm " + made + "\"\n"
		for path, content := range map[string]string{trial: text, made: ""} {
			if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		runCLI(t, impl, base, "run", trial, "--stages", "prepare,execute,verify")
		state := util.ReadMap(filepath.Join(run, "state.json"))
		util.MapOr(state["stages"])["teardown"] = util.M{"status": "interrupted", "at": util.Now(), "note": "execution interrupted; keeping captured evidence"}
		if err := util.WriteJSON(filepath.Join(run, "state.json"), state); err != nil {
			t.Fatal(err)
		}
		named := func(when string) {
			t.Helper()
			status := runCLI(t, impl, base, "status", trial)
			if !strings.Contains(status.stdout, "CLEANUP NOT CONFIRMED demo-r1: teardown was interrupted before it finished\n") || !strings.Contains(status.stdout, "--stages teardown,render") || status.code != 1 {
				t.Errorf("%s: status %s: exit %d\n%s", impl, when, status.code, status.stdout)
			}
			if since := runCLI(t, impl, base, "console", "since", trial); !strings.Contains(since.stdout, `"unfinished"`) {
				t.Errorf("%s: since %s:\n%s", impl, when, since.stdout)
			}
		}
		named("at first")
		runCLI(t, impl, base, "run", trial, "--keep-workspace")
		if _, err := os.Stat(made); err != nil {
			t.Errorf("%s: a plain run repeated the cleanup", impl)
		}
		named("after a plain run")
		if ci := runCLI(t, "go", base, "ci", trial, "--allow-reuse", "--require-cleanup"); ci.code != 1 || !strings.Contains(ci.stdout+ci.stderr, "cleanup is unfinished") {
			t.Errorf("%s folder: ci exit %d\n%s%s", impl, ci.code, ci.stdout, ci.stderr)
		}
		runCLI(t, impl, base, "run", trial, "--runs", "demo-r1", "--stages", "teardown,render")
		if _, err := os.Stat(made); err == nil {
			t.Errorf("%s: the printed command did not clean up", impl)
		}
		if status := runCLI(t, impl, base, "status", trial); strings.Contains(status.stdout, "NOT CONFIRMED") {
			t.Errorf("%s: cleaned up, and still named:\n%s", impl, status.stdout)
		}
	}
}
