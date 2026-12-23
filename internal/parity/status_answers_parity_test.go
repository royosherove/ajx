package parity

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/royosherove/ajx/internal/util"
)

// TestParityStatusAlwaysAnswers: an attempt was cut while its worker ran.
// Whatever a full disk or a crash left of the .lock, status names it and its
// owed cleanup. In a copy of the folder the same records lead to the first
// folder's worker, which may be healthy: status names that folder, no process
// and no command that ends or cleans up something.
func TestParityStatusAlwaysAnswers(t *testing.T) {
	for _, impl := range []string{"py", "go"} {
		base := realpath(t.TempDir())
		first, second := filepath.Join(base, "it's first"), filepath.Join(base, "second")
		copyTree(t, example("console-demo"), first)
		trial, out := filepath.Join(first, "trial.toml"), filepath.Join(first, "out")
		text := fmt.Sprintf(deadWorkerTrial, filepath.Join(base, "ws"), 60, "true") + "\n[[teardown]]\nrun = \"true\"\n"
		if err := os.WriteFile(trial, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		if res := runCLI(t, impl, base, "run", trial, "--no-synthesis", "--stages", "prepare,execute"); res.code != 0 {
			t.Fatalf("%s: %+v", impl, res)
		}
		file := filepath.Join(out, "runs", "a-r1", "state.json")
		state := util.ReadMap(file)
		util.MapOr(util.Get(state, "stages", "execute"))["status"] = "running"
		delete(state, "worker_cleanup")
		if err := util.WriteJSON(file, state); err != nil {
			t.Fatal(err)
		}
		lock := filepath.Join(out, ".lock")
		for _, left := range []string{"", "{}", `{"host": "a`, "[1]", strings.Repeat("\x00", 200)} {
			if err := os.WriteFile(lock, []byte(left), 0o644); err != nil {
				t.Fatal(err)
			}
			res := runCLI(t, impl, base, "status", trial)
			for _, words := range []string{"a-r1 was abandoned during execute", "CLEANUP NOT CONFIRMED a-r1: no finished teardown is on record"} {
				if res.code != 1 || !strings.Contains(res.stdout, words) || strings.Contains(res.stderr, "Traceback") {
					t.Errorf("%s: .lock %.20q: no %q\n%+v", impl, left, words, res)
				}
			}
			// what a run would say
			if refused := left != ""; strings.Contains(res.stdout, lock+" is no record of a run") != refused {
				t.Errorf("%s: .lock %.20q: %s", impl, left, res.stdout)
			}
		}
		os.Remove(lock)
		if err := os.CopyFS(second, os.DirFS(first)); err != nil {
			t.Fatal(err)
		}
		res := runCLI(t, impl, base, "status", filepath.Join(second, "out"))
		if want := "a-r1 is a copy: the attempt was made in " + filepath.Dir(file); res.code != 1 || !strings.Contains(res.stdout, want) ||
			!strings.Contains(res.stdout, `ajx status '`+strings.ReplaceAll(out, "'", `'"'"'`)+`'`) {
			t.Errorf("%s: the copy does not name the first folder\n%+v", impl, res)
		}
		for _, words := range []string{"abandoned", "STILL RUNS", "Repair it", "ajx run", "ajx ci", "CLEANUP NOT CONFIRMED"} {
			if strings.Contains(res.stdout, words) {
				t.Errorf("%s: the copy says %q\n%s", impl, words, res.stdout)
			}
		}
		// An older ajx kept no place. It is told as before: a path alone does not tell a copy from a renamed folder.
		delete(state, "place")
		if err := util.WriteJSON(file, state); err != nil {
			t.Fatal(err)
		}
		os.Remove(lock)
		renamed := filepath.Join(base, "renamed")
		if err := os.Rename(first, renamed); err != nil {
			t.Fatal(err)
		}
		if res := runCLI(t, impl, base, "status", filepath.Join(renamed, "out")); !strings.Contains(res.stdout, "a-r1 was abandoned during execute") {
			t.Errorf("%s: a renamed folder of an older ajx\n%s", impl, res.stdout)
		}
		if err := os.Rename(renamed, first); err != nil {
			t.Fatal(err)
		}
		state["place"] = util.M{"run_dir": filepath.Dir(file), "dev": "0", "ino": "1"}
		if err := util.WriteJSON(filepath.Join(second, "out", "runs", "a-r1", "state.json"), state); err != nil {
			t.Fatal(err)
		}
		if err := os.RemoveAll(first); err != nil {
			t.Fatal(err)
		}
		if res := runCLI(t, impl, base, "status", filepath.Join(second, "out")); !strings.Contains(res.stdout, `set "place" to "here" in `+filepath.Join(second, "out", "runs", "a-r1", "state.json")) {
			t.Errorf("%s: the first folder is gone\n%+v", impl, res)
		}
	}
}
