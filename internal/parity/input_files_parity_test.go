package parity

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestParityChangedInputFiles: a file that a check can read changes after the
// attempts were made. Neither CLI gives the old verdict as today's, whichever
// one made the attempts, and both say it with the same words.
func TestParityChangedInputFiles(t *testing.T) {
	for _, first := range []string{"py", "go"} {
		// The worker is a command that cannot tell its story, so a run ends with exit code 1.
		base, trial, original, dirs := rerunFolder(t, first, "[trial]\n", "[env]\nFLAG = \"yes\"\n[adapters.sh1]\nversion = [\"true\"]\n"+
			"execute = [\"/bin/sh\", \"-c\", \"echo one > f\"]\n[trial]\n", "id = \"demo\"\nharness = \"console-demo\"", "id = \"demo\"\nharness = \"sh1\"")
		dir := filepath.Dir(trial)
		out := filepath.Join(dir, "out")
		write := func(name, text string) {
			t.Helper()
			path := filepath.Join(dir, name)
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		expected, err := os.ReadFile(filepath.Join(dir, "expected.csv"))
		if err != nil {
			t.Fatal(err)
		}
		before := evidence(t, out)
		for _, c := range []struct {
			name         string
			change, back func()
		}{
			{"expected.csv (changed)", func() { write("expected.csv", "NEVER\n") }, func() { write("expected.csv", string(expected)) }},
			{"expected.csv (gone)", func() { os.Remove(filepath.Join(dir, "expected.csv")) }, func() { write("expected.csv", string(expected)) }},
			{"expected.csv (changed)", func() { os.Chmod(filepath.Join(dir, "expected.csv"), 0o755) }, func() { os.Chmod(filepath.Join(dir, "expected.csv"), 0o644) }},
			{"fixture/more/case.json (new)", func() { write("fixture/more/case.json", "{}") }, func() { os.RemoveAll(filepath.Join(dir, "fixture", "more")) }},
			{"the worker's command ([adapters]) of demo (changed)", func() {
				write("trial.toml", strings.Replace(original, "echo one", "echo TWO", 1))
			}, func() { write("trial.toml", original) }},
			{"[runner] of demo (changed)", func() {
				write("trial.toml", "[runner]\ntype = \"docker\"\nimage = \"a:3\"\n"+original)
			}, func() { write("trial.toml", original) }},
			{"limits timeout_seconds: 60 -> 61", func() {
				write("trial.toml", strings.Replace(original, "timeout_seconds = 60", "timeout_seconds = 61", 1))
			}, func() { write("trial.toml", original) }},
			{"the [env] values of demo (changed)", func() { write("trial.toml", strings.Replace(original, "yes", "no", 1)) }, func() { write("trial.toml", original) }},
			{"trial.toml (changed, and the key to compare", func() {
				os.RemoveAll(filepath.Join(dir, ".ajx-console"))
				write("trial.toml", strings.Replace(original, "yes", "no", 1))
			}, func() { write("trial.toml", original) }},
		} {
			c.change()
			for _, args := range [][]string{{"run", trial, "--no-synthesis"}, {"run", trial, "--dry-run"}} {
				py, gov := runCLI(t, "py", base, args...), runCLI(t, "go", base, args...)
				same(t, first+" then "+c.name, py, gov, dirs)
				for which, r := range map[string]result{"python": py, "go": gov} {
					if r.code != 2 || !strings.Contains(r.stderr, c.name) ||
						!strings.Contains(r.stderr, "use a new") {
						t.Errorf("%s then %s: %s %v: %d\n%s\n%s", first, c.name, which, args, r.code, r.stdout, r.stderr)
					}
				}
			}
			doctorSaysAsRun(t, base, trial, first+" then "+c.name, "--offline")
			for _, input := range []string{trial, out} {
				py, gov := runCLI(t, "py", base, "status", input), runCLI(t, "go", base, "status", input)
				same(t, first+" status after "+c.name, py, gov, dirs)
				if !strings.Contains(gov.stdout, "CHANGED SINCE THESE RUNS: "+c.name) {
					t.Errorf("%s: status after %s:\n%s", first, c.name, gov.stdout)
				}
			}
			if after := evidence(t, out); after != before {
				diff(t, first+" then "+c.name+": the refused runs changed the folder", before, after)
			}
			c.back()
		}
		for _, which := range []string{"py", "go"} {
			if r := runCLI(t, which, base, "run", trial, "--no-synthesis"); r.code == 2 || strings.Contains(r.stdout, "CHANGED") ||
				strings.Contains(r.stdout, "cannot tell") {
				t.Errorf("%s then %s with every file put back: %d\n%s\n%s", first, which, r.code, r.stdout, r.stderr)
			}
		}
		write("notes.md", "a note")
		same(t, first+" status with a new file", runCLI(t, "py", base, "status", trial), runCLI(t, "go", base, "status", trial), dirs)
		write("expected.csv", "NEVER\n")
		for _, which := range []string{"py", "go"} {
			if r := runCLI(t, which, base, "report", trial, "--no-synthesis"); r.code != 0 || !strings.Contains(r.stderr, "CHANGED SINCE THESE RUNS: expected.csv (changed)") || strings.Count(r.stdout, "\n") != 1 {
				t.Errorf("%s then %s report: %d\n%s\n%s", first, which, r.code, r.stdout, r.stderr)
			}
			for _, page := range []string{"index.html", "matrix.md", "runs/demo-r1/report.html"} {
				if data, _ := os.ReadFile(filepath.Join(out, page)); !strings.Contains(string(data), "Changed since these runs:") {
					t.Errorf("%s then %s report: %s says nothing", first, which, page)
				}
			}
		}
	}
}

// TestParityChangeAfterAKilledSetup: the cleanup of an attempt that was killed
// in its setup does not make a later change look like one of a command, and a
// copy of the pages names the change.
func TestParityChangeAfterAKilledSetup(t *testing.T) {
	for _, which := range []string{"py", "go"} {
		base, trial, _, _ := rerunFolder(t, which, "[trial]\n", "[adapters.sh1]\nversion = [\"true\"]\n"+
			"execute = [\"/bin/sh\", \"-c\", \"echo one > f\"]\n[trial]\nrepetitions = 2\n", "id = \"demo\"\nharness = \"console-demo\"", "id = \"demo\"\nharness = \"sh1\"")
		dir := filepath.Dir(trial)
		run := filepath.Join(dir, "out", "runs", "demo-r2")
		data, err := os.ReadFile(filepath.Join(run, "state.json"))
		var state map[string]any
		if err != nil || json.Unmarshal(data, &state) != nil {
			t.Fatal(err)
		}
		state["stages"] = map[string]any{"prepare": map[string]any{"status": "running", "at": "2020-01-01T00:00:00.000Z"}}
		state["setup_started"] = true
		delete(state, "teardown")
		delete(state, "execute")
		delete(state, "place") // the folder is made anew below: with it, that would be a copy
		data, _ = json.Marshal(state)
		if os.RemoveAll(run) != nil || os.Mkdir(run, 0o755) != nil {
			t.Fatal("cannot empty the run folder")
		}
		if err := os.WriteFile(filepath.Join(run, "state.json"), data, 0o644); err != nil {
			t.Fatal(err)
		}
		expected, err := os.ReadFile(filepath.Join(dir, "expected.csv"))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "expected.csv"), []byte("NEVER\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		const changed = "CHANGED SINCE THESE RUNS: expected.csv (changed)"
		// The time this takes also keeps the edit out of the 25 ms before the cleanup's own commands.
		if r := runCLI(t, "py", base, "status", trial); !strings.Contains(r.stdout, changed) {
			t.Errorf("%s, before the cleanup:\n%s", which, r.stdout)
		}
		if r := runCLI(t, which, base, "run", trial, "--runs", "demo-r2", "--stages", "teardown,render", "--no-synthesis"); !putBack(t, r.stderr) {
			t.Fatalf("%s: %+v", which, r)
		}
		if r := runCLI(t, which, base, "run", trial, "--runs", "demo-r2", "--stages", "teardown,render", "--no-synthesis"); !strings.Contains(r.stdout+r.stderr, "demo-r2] stage teardown: done") {
			t.Fatalf("%s: no cleanup: %d\n%s\n%s", which, r.code, r.stdout, r.stderr)
		}
		for _, reader := range []string{"py", "go"} {
			if r := runCLI(t, reader, base, "status", trial); !strings.Contains(r.stdout, changed) {
				t.Errorf("%s cleaned up, %s status:\n%s", which, reader, r.stdout)
			}
			if r := runCLI(t, reader, base, "run", trial, "--runs", "demo-r1", "--no-synthesis"); r.code != 2 {
				t.Errorf("%s cleaned up, %s run: %d\n%s\n%s", which, reader, r.code, r.stdout, r.stderr)
			}
			dest := filepath.Join(dir, "out", "copy-"+reader)
			r := runCLI(t, reader, base, "export", trial, "--run", "demo-r1", "--dest", dest)
			page, _ := os.ReadFile(filepath.Join(dest, "report.html"))
			if r.code != 0 || !strings.Contains(r.stderr, changed) || !strings.Contains(string(page), "Changed since these runs:") {
				t.Errorf("%s then %s export: %d\n%s\n%s", which, reader, r.code, r.stdout, r.stderr)
			}
		}
		if err := os.WriteFile(filepath.Join(dir, "expected.csv"), expected, 0o644); err != nil {
			t.Fatal(err)
		}
		for _, reader := range []string{"py", "go"} {
			dest := filepath.Join(dir, "out", "copy-"+reader)
			r := runCLI(t, reader, base, "export", trial, "--run", "demo-r1", "--dest", dest, "--force")
			page, _ := os.ReadFile(filepath.Join(dest, "report.html"))
			if r.code != 0 || strings.Contains(r.stderr, "CHANGED") || len(page) == 0 || strings.Contains(string(page), "Changed since") {
				t.Errorf("%s then %s export with the file put back: %d\n%s\n%s", which, reader, r.code, r.stdout, r.stderr)
			}
		}
	}
}

// What ajx printed is saved beside the trial by a redirect or a pipe. ajx takes
// those bytes, and no other, for its own: its log blocks no run, and a file that
// the attempts knew stays compared, whichever CLI printed and whichever reads.
func TestParitySavedOutputHidesNoChange(t *testing.T) {
	binary := map[string]string{"go": `"$AJX_GO"`, "py": `"$AJX_PYTHON" -I "$AJX_PY"`}
	for i, maker := range []string{"py", "go", "py", "go"} {
		other := []string{"go", "py", "py", "go"}[i]
		_, trial, original, _ := rerunFolder(t, maker, "[[preflight]]\nrun = \"true\"\n", "", "fixture_dir = \"fixture\"", "fixture_dir = \"..\"")
		dir := filepath.Dir(trial)
		sh := func(which, line string) (int, string) {
			t.Helper()
			cmd := exec.Command("sh", "-c", strings.ReplaceAll(line, "AJX ", binary[which]+" "))
			cmd.Dir = dir
			cmd.Env = env("AJX_GO="+goBin, "AJX_PYTHON="+python, "AJX_PY="+filepath.Join(root, "skills", "ajx", "bin", "ajx"))
			said, err := cmd.CombinedOutput()
			if err != nil && cmd.ProcessState == nil {
				t.Fatal(err)
			}
			return cmd.ProcessState.ExitCode(), string(said)
		}
		again := func(what, refused string) {
			t.Helper()
			code, said := sh(other, "AJX run trial.toml --no-synthesis")
			if (refused == "") != (code == 0) || refused != "" && (code != 2 || !strings.Contains(said, refused)) {
				t.Errorf("%s then %s, %s: exit %d, want %q\n%s", maker, other, what, code, refused, said)
			}
		}
		fresh := func(first string) {
			t.Helper()
			for _, name := range []string{"out", "logs", ".ajx-console"} {
				os.RemoveAll(filepath.Join(dir, name))
			}
			put(t, trial, original)
			put(t, filepath.Join(dir, "..", "NOTES.md"), "notes\n")
			put(t, filepath.Join(dir, "logs", "kept.txt"), "a file that a check can read\n") // new files in logs/ count
			if code, said := sh(maker, first); code != 0 {
				t.Fatalf("%s: %s: %d\n%s", maker, first, code, said)
			}
		}
		notes, expected := filepath.Join(dir, "..", "NOTES.md"), filepath.Join(dir, "expected.csv")
		add := func(path, text string) {
			t.Helper()
			data, _ := os.ReadFile(path)
			put(t, path, string(data)+text)
		}

		fresh("AJX run trial.toml --no-synthesis")
		for _, line := range []string{"AJX status trial.toml >> ../NOTES.md", "AJX status trial.toml >> ../NOTES.md 2>&1", "AJX status trial.toml 2>&1 | tee -a ../NOTES.md",
			"AJX run trial.toml --no-synthesis >> ../NOTES.md", "AJX report trial.toml --no-synthesis >> ../NOTES.md 2>&1"} {
			sh(maker, line)
			again(line, "")
		}
		saved, _ := os.ReadFile(notes)
		add(notes, "new instructions\n")
		again("an edit after the saved outputs", "../NOTES.md (changed)")
		put(t, notes, "NOTES\n"+strings.TrimPrefix(string(saved), "notes\n"))
		again("an edit before the saved outputs", "../NOTES.md (changed)")
		put(t, notes, "notes\n")
		again("the outputs taken away", "")
		mine, _ := os.ReadFile(expected)
		for _, line := range []string{"AJX status trial.toml > expected.csv", "AJX status trial.toml | tee expected.csv", "AJX run trial.toml --no-synthesis > expected.csv"} {
			sh(maker, line)
			again(line, "expected.csv (changed)")
			put(t, expected, string(mine))
			again(line+", put back", "")
		}
		add(expected, "\n")
		again("a blank line", "expected.csv (changed)")
		put(t, expected, string(mine))

		for _, first := range []string{"AJX run trial.toml --no-synthesis | tee logs/run.txt", "AJX run trial.toml --no-synthesis > logs/run.txt 2>&1",
			"AJX run trial.toml --no-synthesis 2>&1 | head -n 12 > logs/run.txt"} {
			fresh(first)
			again(first, "")
			sh(maker, first)
			again(first+", twice", "")
			sh(maker, "AJX status trial.toml | tee logs/status.txt")
			again("a second log", "")
			log := filepath.Join(dir, "logs", "run.txt")
			add(log, "my words\n")
			again("words in the log", "logs/run.txt (changed)")
			os.Remove(log)
			again("the log deleted", "")
		}
		fresh("AJX run trial.toml --no-synthesis >> ../NOTES.md")
		again("the first run added to the notes", "")
		add(notes, "new instructions\n")
		again("an edit after the first run's output", "../NOTES.md (changed)")
		put(t, notes, "notes\n")
		again("the first run's output taken away", "")
		fresh("AJX run trial.toml --no-synthesis | sed s/run/RUN/ > logs/run.txt")
		again("a log with other words", "logs/run.txt (changed)")
		os.Remove(filepath.Join(dir, "logs", "run.txt"))
		again("that log deleted", "")
	}
}

// A folder that holds starting files only is the worker's: ajx's own words there count too.
func TestParitySavedOutputInStartingFiles(t *testing.T) {
	for _, which := range []string{"py", "go"} {
		base, trial, _, _ := rerunFolder(t, which, "[[preflight]]\nrun = \"true\"\n", "")
		name := filepath.Join(filepath.Dir(trial), "fixture", "NOTES.md")
		r := runCLI(t, which, base, "status", trial)
		put(t, name, r.stdout)
		for _, next := range []string{"py", "go"} {
			if r := runCLI(t, next, base, "run", trial, "--no-synthesis"); r.code != 2 || !strings.Contains(r.stderr, "fixture/NOTES.md (new)") {
				t.Errorf("%s then %s: %s", which, next, fmt.Sprint(r))
			}
		}
	}
}
