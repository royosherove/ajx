package parity

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// outTrial points a demo copy's output folder at <dir>/out.
func outTrial(t *testing.T, dir string, more ...string) {
	t.Helper()
	trial := filepath.Join(dir, "trial.toml")
	text, err := os.ReadFile(trial)
	if err != nil {
		t.Fatal(err)
	}
	put(t, trial, strings.Replace(string(text), "[trial]", "[trial]\noutput_dir = \"out\"\n"+strings.Join(more, "\n"), 1))
}

func put(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

// doctor names what the run would refuse in the output folder, in the run's
// own words, and is not READY. Nothing in the folder changes.
func TestParityDoctorSaysWhatTheRunWouldRefuse(t *testing.T) {
	for _, held := range []string{"index.html", "synthesis", "runs/demo-r1/report.html"} {
		base, py, gov, dirs := demoCopies(t, func(base, dir string) {
			outTrial(t, dir)
			if held == "synthesis" { // a link out of the output folder
				put(t, filepath.Join(dir, "other", "synthesize.raw.jsonl"), "mine\n")
				put(t, filepath.Join(dir, "out", "notes.txt"), "mine\n")
				put(t, filepath.Join(dir, "other", "synthesize.reporter", "config", "auth.json"), "{}") // no left copy of ajx's
				old := time.Unix(1, 0)
				if err := os.Chtimes(filepath.Join(dir, "other", "synthesize.reporter", "config"), old, old); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink("../other", filepath.Join(dir, "out", held)); err != nil {
					t.Fatal(err)
				}
				return
			}
			put(t, filepath.Join(dir, "out", held), "mine\n")
		})
		var runs [2]result
		for i, which := range []string{"py", "go"} {
			dir := []string{py, gov}[i]
			trial := filepath.Join(dir, "trial.toml")
			before := strings.Join(listFiles(t, filepath.Join(dir, "out")), "\n")
			runs[i] = runCLI(t, which, base, "run", trial, "--no-synthesis")
			refused, ok := strings.CutPrefix(strings.TrimSpace(runs[i].stderr), "trial file error: ")
			if runs[i].code != 2 || !ok {
				t.Errorf("%s: %s run exit %d\n%s", held, which, runs[i].code, runs[i].stderr)
			}
			for _, args := range [][]string{{"doctor", trial}, {"doctor", trial, "--offline"}} {
				r := runCLI(t, which, base, args...)
				if r.code != 1 || !strings.Contains(r.stdout, "    FAILED trial.output_dir: "+refused+"\n") || !strings.Contains(r.stdout, "\nNOT READY") {
					t.Errorf("%s: %s %v exit %d; want the words %q\n%s", held, which, args, r.code, refused, r.stdout)
				}
			}
			diff(t, held+": "+which+" files", before, strings.Join(listFiles(t, filepath.Join(dir, "out")), "\n"))
			if _, err := os.Stat(filepath.Join(dir, "other", "synthesize.reporter", "config", "auth.json")); held == "synthesis" && err != nil {
				t.Errorf("%s run removed a person's file through the link: %v", which, err)
			}
			if held != "synthesis" {
				if got, _ := os.ReadFile(filepath.Join(dir, "out", held)); string(got) != "mine\n" {
					t.Errorf("%s: %s left %q", held, which, got)
				}
			}
		}
		same(t, held, runs[0], runs[1], dirs)
	}
}

// ajx writes its JSON files through a temporary file beside them. A person's
// file or link under that name is neither written over nor followed.
func TestParityTemporaryNamesOfThePersonAreKept(t *testing.T) {
	base, py, gov, _ := demoCopies(t, func(base, dir string) {
		outTrial(t, dir)
		put(t, filepath.Join(dir, "out", "matrix-plan.json.tmp"), "mine\n")
		put(t, filepath.Join(dir, "keep.txt"), "mine\n")
		if err := os.Symlink("../keep.txt", filepath.Join(dir, "out", "matrix.json.tmp")); err != nil {
			t.Fatal(err)
		}
	})
	for i, which := range []string{"py", "go"} {
		dir := []string{py, gov}[i]
		for range 2 {
			if r := runCLI(t, which, base, "run", filepath.Join(dir, "trial.toml"), "--no-synthesis"); r.code != 0 {
				t.Errorf("%s: exit %d\n%s", which, r.code, r.stderr)
			}
		}
		for _, name := range []string{"keep.txt", "out/matrix-plan.json.tmp", "out/matrix.json.tmp"} {
			if got, _ := os.ReadFile(filepath.Join(dir, name)); string(got) != "mine\n" {
				t.Errorf("%s: %s holds %.60q", which, name, got)
			}
		}
		var top []string
		entries, _ := os.ReadDir(filepath.Join(dir, "out"))
		for _, e := range entries {
			if e.Name() != ".report.lock" {
				top = append(top, e.Name())
			}
		}
		if got := strings.Join(top, " "); got != "index.html input-files.json matrix-plan.json matrix-plan.json.tmp matrix.json matrix.json.tmp matrix.md runs task-prompt.md" {
			t.Errorf("%s: the folder holds %s", which, got)
		}
	}
}

// A finished attempt with an environment profile: its environment is released
// and its workspace archived. Asking for the cleanup again leaves a confirmed
// cleanup confirmed, whichever CLI made the attempt; a cleanup that failed
// stays failed, with a record of why it could not be repeated.
func TestParityCleanupAgainAfterAFinishedProfileRun(t *testing.T) {
	const profile = `
[environments.dev]
backend = "local"
[auth.none]
type = "env"
isolates_config = true
[adapters.sh1]
version = ["true"]
execute = ["/bin/sh", "-c", "true"]
`
	for name, c := range map[string]struct{ teardown, want string }{
		"no command":   {"", "ok"},
		"passed":       {"[[teardown]]\nrun = \"echo cleaned\"\n", "ok"},
		"failed":       {"[[teardown]]\nrun = \"exit 3\"\n", "failed"},
		"kept":         {"[[teardown]]\nrun = \"echo cleaned\"\n", "ok"}, // released, not archived
		"on the host":  {"[[teardown]]\nrun = \"true\"\nlocation = \"host\"\n", "ok"},
		"with version": {"", "ok"},
	} {
		base, py, gov, _ := demoCopies(t, func(base, dir string) {
			extra := ""
			if name == "with version" {
				extra = "product_version_cmd = \"echo 1\""
			}
			outTrial(t, dir, extra)
			trial := filepath.Join(dir, "trial.toml")
			text, _ := os.ReadFile(trial)
			head, _, ok := strings.Cut(string(text), "[[cells]]")
			if !ok {
				t.Fatal("no cells in the demo trial")
			}
			put(t, trial, head+"[[cells]]\nid = \"demo\"\nharness = \"sh1\"\nenvironment = \"dev\"\nauth = \"none\"\n"+c.teardown+profile)
		})
		for i, maker := range []string{"py", "go"} {
			dir := []string{py, gov}[i]
			trial, state := filepath.Join(dir, "trial.toml"), filepath.Join(dir, "out", "runs", "demo-r1", "state.json")
			keep := []string{}
			if name == "kept" {
				keep = []string{"--keep-workspace"}
			}
			runCLI(t, maker, base, append([]string{"run", trial, "--no-synthesis"}, keep...)...)
			status := func() (string, string) {
				st := readJSON(state)
				teardown, _ := st["teardown"].(map[string]any)
				stages, _ := st["stages"].(map[string]any)
				stage, _ := stages["teardown"].(map[string]any)
				a, _ := teardown["status"].(string)
				b, _ := stage["status"].(string)
				return a, b
			}
			if a, b := status(); a != c.want || b != "done" {
				t.Fatalf("%s: %s made teardown %s, stage %s", name, maker, a, b)
			}
			for _, stages := range []string{"teardown,release", "teardown,release,render,archive"} { // the second is what ajx advises
				for _, which := range []string{"py", "go"} {
					r := runCLI(t, which, base, append([]string{"run", trial, "--stages", stages}, keep...)...)
					if a, b := status(); a != c.want || b != "done" {
						t.Errorf("%s: made by %s, %s again by %s: teardown %s, stage %s\n%s%s", name, maker, stages, which, a, b, r.stdout, r.stderr)
					}
				}
			}
			// A command corrected since is a cleanup that did not run: that is said, not "nothing is repeated".
			// A record that cannot be read is no proof either.
			if name == "passed" {
				record := filepath.Join(filepath.Dir(state), "teardown.json")
				for _, which := range []string{"go", "py"} {
					ok, _ := os.ReadFile(state)
					rec, _ := os.ReadFile(record)
					text, _ := os.ReadFile(trial)
					for _, change := range []func(){
						func() { put(t, trial, strings.Replace(string(text), "echo cleaned", "echo corrected", 1)) },
						func() { put(t, record, `[{"cmd": "e`) },
					} {
						change()
						r := runCLI(t, which, base, "run", trial, "--stages", "teardown,release")
						if a, _ := status(); a != "failed" || r.code != 1 || strings.Contains(r.stdout, "nothing is repeated") {
							t.Errorf("made by %s, again by %s: teardown %s, exit %d\n%s%s", maker, which, a, r.code, r.stdout, r.stderr)
						}
						put(t, state, string(ok))
						put(t, record, string(rec))
						put(t, trial, string(text))
					}
				}
			}
		}
	}
}

// sources is evidence without what Python itself keeps of a plugin it loads.
func sources(t *testing.T, dir string) string {
	t.Helper()
	var kept []string
	for _, line := range strings.Split(evidence(t, dir), "\n") {
		if !strings.Contains(line, "__pycache__") && !strings.Contains(line, ".ajx-console/") {
			kept = append(kept, line)
		}
	}
	return strings.Join(kept, "\n")
}

// doctorSaysAsRun checks that in both CLIs doctor is not READY for an output
// folder that the run refuses, gives the run's reason, and changes no file.
func doctorSaysAsRun(t *testing.T, base, trial, what string, more ...string) {
	t.Helper()
	dir := filepath.Dir(trial)
	before := sources(t, dir)
	for _, which := range []string{"py", "go"} {
		run := runCLI(t, which, base, "run", trial, "--no-synthesis")
		_, reason, _ := strings.Cut(strings.TrimSpace(run.stderr), ": ")
		r := runCLI(t, which, base, append([]string{"doctor", trial}, more...)...)
		if run.code < 2 || reason == "" || r.code != 1 || !strings.Contains(r.stdout, "    FAILED trial.output_dir: "+reason+"\n") ||
			!strings.Contains(r.stdout, "\nNOT READY") {
			t.Errorf("%s: %s run exit %d says %q; doctor exit %d\n%s", what, which, run.code, reason, r.code, r.stdout)
		}
	}
	diff(t, what+": files", before, sources(t, dir))
}

// doctor asks what the run asks of an output folder that holds attempts, and
// leaves no trace in it or beside the trial.
func TestParityDoctorKnowsWhatChangedSinceTheAttempts(t *testing.T) {
	const first, second = "first-value-of-the-setting", "second-value-of-the-setting"
	for _, maker := range []string{"py", "go"} {
		base, trial, original, _ := rerunFolder(t, maker, "[trial]\n", "[env]\nFLAG = \""+first+"\"\n[trial]\n",
			"[[preflight]]\nrun = \"true\"\n", "")
		dir := filepath.Dir(trial)
		out := filepath.Join(dir, "out")
		if _, err := os.Stat(filepath.Join(out, "runs", "demo-r1", "verify.json")); err != nil {
			t.Fatalf("%s: no first run: %v", maker, err)
		}
		ready := func(what string) {
			t.Helper()
			before := sources(t, dir)
			for _, which := range []string{"py", "go"} {
				for _, args := range [][]string{{"doctor", trial}, {"doctor", trial, "--offline"}} {
					r := runCLI(t, which, base, args...)
					if r.code != 0 || strings.Contains(r.stdout, "FAILED") {
						t.Errorf("%s, %s: %s %v exit %d\n%s", maker, what, which, args, r.code, r.stdout)
					}
				}
			}
			diff(t, maker+", "+what+": files", before, sources(t, dir))
		}
		ready("nothing changed")
		put(t, trial, strings.Replace(original, "[trial]", "[trial]\nrepetitions = 2", 1))
		ready("one more attempt")

		put(t, trial, strings.Replace(original, first, second, 1))
		doctorSaysAsRun(t, base, trial, maker+", an [env] value")
		for _, which := range []string{"py", "go"} {
			if r := runCLI(t, which, base, "doctor", trial); strings.Contains(r.stdout+r.stderr, "-value-of-the-setting") {
				t.Errorf("%s: %s shows an [env] value\n%s", maker, which, r.stdout)
			}
		}
		if err := os.Remove(filepath.Join(dir, ".ajx-console", "settings.key")); err != nil {
			t.Fatal(err)
		}
		doctorSaysAsRun(t, base, trial, maker+", the key is lost")
		put(t, trial, strings.Replace(original, `human = "unavailable"`, `human = "available"`, 1))
		doctorSaysAsRun(t, base, trial, maker+", a task input")
		put(t, trial, original)

		state := filepath.Join(out, "runs", "demo-r1", "state.json")
		saved, _ := os.ReadFile(state)
		for _, damaged := range []string{"null\n", "{", "{}", `{"stages": []}`, `{"stages": {"prepare": "done"}}`, `{"stages": {}, "paths": {"workspace": "x"}}`} {
			put(t, state, damaged)
			doctorSaysAsRun(t, base, trial, maker+", state.json is "+damaged, "--offline")
		}
		put(t, state, string(saved))

		lock := filepath.Join(out, ".lock")
		host, _ := os.Hostname()
		put(t, lock, fmt.Sprintf(`{"pid": %d, "host": %q, "at": "x"}`, os.Getpid(), host))
		doctorSaysAsRun(t, base, trial, maker+", a run is at work")
		put(t, lock, fmt.Sprintf(`{"pid": "abc", "host": %q}`, host))
		ready("a lock that names no process")
		os.Remove(lock)

		prompt := filepath.Join(out, "task-prompt.md")
		text, _ := os.ReadFile(prompt)
		os.Remove(prompt)
		os.Mkdir(prompt, 0o755)
		doctorSaysAsRun(t, base, trial, maker+", a folder named as the prompt's copy")
		os.Remove(prompt)
		put(t, prompt, string(text))

		if err := os.Remove(filepath.Join(out, "input-files.json")); err != nil {
			t.Fatal(err)
		}
		ready("a folder of an older ajx")
		os.RemoveAll(out)
		ready("a fresh folder")
	}
}

// What doctor says is saved beside the trial, again and again, by `>` and by
// `| tee`, and the run goes on; a file of the person's stays "changed", also
// when doctor's words went over it. The record of what the attempts knew stays.
func TestParityDoctorSavedBesideTheTrial(t *testing.T) {
	for _, maker := range []string{"py", "go"} {
		_, trial, _, _ := rerunFolder(t, maker, "[[preflight]]\nrun = \"true\"\n", "")
		dir := filepath.Dir(trial)
		out, expected := filepath.Join(dir, "out"), filepath.Join(dir, "expected.csv")
		os.RemoveAll(out)
		// Known by another name than its own: a link, a folder of starting files elsewhere.
		put(t, filepath.Join(dir, "..", "shared", "linked.csv"), "mine\n")
		if err := os.Symlink("../shared/linked.csv", filepath.Join(dir, "linked.csv")); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(filepath.Join(dir, "fixture"), filepath.Join(dir, "..", "fx")); err != nil {
			t.Fatal(err)
		}
		text, _ := os.ReadFile(trial)
		put(t, trial, strings.Replace(string(text), `fixture_dir = "fixture"`, `fixture_dir = "../fx"`, 1))
		put(t, filepath.Join(dir, "logs", "kept.txt"), "a file that a check can read\n") // new files in logs/ count
		binary := map[string]string{"go": `"$AJX_GO"`, "py": `"$AJX_PYTHON" -I "$AJX_PY"`}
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
		lines := []string{"AJX doctor trial.toml > doctor.txt", "AJX doctor trial.toml | tee doctor2.txt",
			"AJX doctor trial.toml --offline > doctor.txt", "AJX doctor trial.toml --offline | tee doctor2.txt"}
		for _, line := range lines[:2] {
			sh(maker, line)
		}
		if code, said := sh(maker, "AJX run trial.toml --no-synthesis"); code != 0 {
			t.Fatalf("%s: first run %d\n%s", maker, code, said)
		}
		record := readJSON(filepath.Join(out, "input-files.json"))
		lines = append(lines, "AJX doctor trial.toml > logs/new.txt", "AJX doctor trial.toml | tee logs/new2.txt",
			"{ AJX doctor trial.toml 2> logs/new.err; } > logs/new3.txt")
		for _, which := range []string{"py", "go"} {
			for _, line := range lines {
				_, said := sh(which, line)
				if file := line[strings.LastIndex(line, " ")+1:]; !strings.Contains(line, "tee") {
					data, _ := os.ReadFile(filepath.Join(dir, file))
					said = string(data)
				}
				if !strings.Contains(said, "\nREADY: ") && !strings.Contains(said, "\nCONFIG OK") {
					t.Errorf("%s: %s %s\n%s", maker, which, line, said)
				}
				for _, next := range []string{"py", "go"} {
					if code, said := sh(next, "AJX run trial.toml --dry-run"); code != 0 {
						t.Errorf("%s: %s run after %s %s: %d\n%s", maker, next, which, line, code, said)
					}
				}
				if strings.Contains(line, "logs/") {
					os.Remove(filepath.Join(dir, line[strings.LastIndex(line, " ")+1:]))
				}
			}
			after := readJSON(filepath.Join(out, "input-files.json"))
			if fmt.Sprint(after["files"]) != fmt.Sprint(record["files"]) || strings.Contains(fmt.Sprint(after["ajx_files"]), "expected.csv") {
				t.Errorf("%s: %s doctor changed what the attempts knew: %v", maker, which, after["ajx_files"])
			}
			os.Remove(filepath.Join(dir, "logs", "new.err"))
			mine, _ := os.ReadFile(expected)
			for _, line := range []string{"AJX doctor trial.toml > expected.csv", "AJX doctor trial.toml | tee expected.csv",
				": > expected.csv; AJX doctor trial.toml | cat"} {
				_, said := sh(which, line)
				if strings.HasSuffix(line, "> expected.csv") {
					data, _ := os.ReadFile(expected)
					said = string(data)
				}
				if !strings.Contains(said, "\nNOT READY") || !strings.Contains(said, "expected.csv (changed)") {
					t.Errorf("%s: %s %s\n%s", maker, which, line, said)
				}
				for _, next := range []string{"py", "go"} {
					if code, said := sh(next, "AJX run trial.toml --no-synthesis"); code != 2 || !strings.Contains(said, "expected.csv (changed)") {
						t.Errorf("%s: %s run after %s %s: %d\n%s", maker, next, which, line, code, said)
					}
				}
				put(t, expected, string(mine))
			}
			for _, name := range []string{"linked.csv", "../fx/orders.json", "../fx/new.txt"} {
				kept, err := os.ReadFile(filepath.Join(dir, name))
				sh(which, "AJX doctor trial.toml > "+name)
				said, _ := os.ReadFile(filepath.Join(dir, name))
				put(t, filepath.Join(dir, name), "a later change\n")
				if !strings.Contains(string(said), "\nNOT READY") {
					t.Errorf("%s: %s doctor > %s\n%s", maker, which, name, said)
				}
				for _, next := range []string{"py", "go"} {
					if code, said := sh(next, "AJX run trial.toml --no-synthesis"); code != 2 || !strings.Contains(said, name+" (") {
						t.Errorf("%s: %s run after %s doctor > %s: %d\n%s", maker, next, which, name, code, said)
					}
				}
				if put(t, filepath.Join(dir, name), string(kept)); err != nil {
					os.Remove(filepath.Join(dir, name))
				}
			}
			// A file that held doctor's answer when the attempts were made is the person's again with other words in it.
			answer, _ := os.ReadFile(filepath.Join(dir, "doctor.txt"))
			put(t, filepath.Join(dir, "doctor.txt"), "mine\n")
			if code, said := sh(which, "AJX run trial.toml --no-synthesis"); code != 2 || !strings.Contains(said, "doctor.txt (changed)") {
				t.Errorf("%s: %s run after doctor.txt was the person's: %d\n%s", maker, which, code, said)
			}
			put(t, filepath.Join(dir, "doctor.txt"), string(answer))
			// A new starting file behind a link beside the trial.
			if err := os.Symlink("../../fx/new.txt", filepath.Join(dir, "logs", "link.txt")); err != nil {
				t.Fatal(err)
			}
			sh(which, "AJX doctor trial.toml 2> ../fx/new.txt")
			if code, said := sh(which, "AJX run trial.toml --no-synthesis"); code != 2 || !strings.Contains(said, "fx/new.txt (new)") {
				t.Errorf("%s: %s run with a new starting file behind a link: %d\n%s", maker, which, code, said)
			}
			os.Remove(filepath.Join(dir, "logs", "link.txt"))
			os.Remove(filepath.Join(dir, "..", "fx", "new.txt"))
			// A new file that is a starting file too, by a link among the starting files.
			if err := os.Symlink("../trial/both.txt", filepath.Join(dir, "..", "fx", "both.txt")); err != nil {
				t.Fatal(err)
			}
			for range 2 {
				sh(which, "AJX doctor trial.toml > both.txt")
				if code, said := sh(which, "AJX run trial.toml --no-synthesis"); code != 2 || !strings.Contains(said, "fx/both.txt (new)") {
					t.Errorf("%s: %s run with a new starting file that leads beside the trial: %d\n%s", maker, which, code, said)
				}
			}
			os.Remove(filepath.Join(dir, "..", "fx", "both.txt"))
			os.Remove(filepath.Join(dir, "both.txt"))
			// What a command of the attempts wrote.
			record := readJSON(filepath.Join(out, "input-files.json"))
			before, _ := os.ReadFile(filepath.Join(out, "input-files.json"))
			record["during"] = map[string]any{"trial/logs/made.csv": []any{"0 1", "unsure"}}
			data, _ := json.Marshal(record)
			put(t, filepath.Join(out, "input-files.json"), string(data))
			sh(which, "AJX doctor trial.toml > logs/made.csv")
			if code, said := sh(which, "AJX run trial.toml --no-synthesis"); code != 2 || !strings.Contains(said, "logs/made.csv (new)") {
				t.Errorf("%s: %s run after doctor went over a file the attempts wrote: %d\n%s", maker, which, code, said)
			}
			os.Remove(filepath.Join(dir, "logs", "made.csv"))
			put(t, filepath.Join(out, "input-files.json"), string(before))
			if noted := fmt.Sprint(readJSON(filepath.Join(out, "input-files.json"))["ajx_files"]); strings.Contains(noted, ".csv") || strings.Contains(noted, "fx/") {
				t.Errorf("%s: %s doctor took the person's file for its own: %s", maker, which, noted)
			}
		}
	}
}

// A run is at work, its output_dir is edited and its reports are deleted. No typed command says that nothing runs, and
// none starts a second worker beside it. With the reports there, `ajx run` starts, and says so first.
func TestParityASecondRunAfterOutputDirWasEdited(t *testing.T) {
	for _, gone := range []bool{true, false} {
		base, py, gov, dirs := demoCopies(t, func(base, dir string) { outTrial(t, dir) })
		run := exec.Command("sleep", "120")
		run.Args[0] = "ajx run x"
		if err := run.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = run.Process.Kill(); _ = run.Wait() })
		host, _ := os.Hostname()
		at := time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
		for _, dir := range []string{py, gov} {
			dir, err := filepath.EvalSymlinks(dir)
			if err != nil {
				t.Fatal(err)
			}
			trial, first := filepath.Join(dir, "trial.toml"), filepath.Join(dir, "first")
			record := fmt.Sprintf(`{"pid": %d, "host": %q, "at": %q, "output": %q}`, run.Process.Pid, host, at, first)
			if !gone {
				put(t, filepath.Join(first, ".lock"), record)
			}
			path := fmt.Sprintf("/tmp/.ajx-lock-%d-%.16s-test", os.Geteuid(), fmt.Sprintf("%x", sha256.Sum256([]byte("\x00"+trial))))
			put(t, path, record)
			t.Cleanup(func() { _ = os.Remove(path) })
			held, err := os.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { held.Close() })
			if err := syscall.Flock(int(held.Fd()), syscall.LOCK_EX); err != nil {
				t.Fatal(err)
			}
		}
		for _, args := range [][]string{{"status"}, {"doctor", "--offline"}, {"console", "since"}, {"run", "--no-synthesis"}} {
			var runs [2]result
			for i, which := range []string{"py", "go"} {
				words := append([]string{}, args...)
				runs[i] = runCLI(t, which, base, append(words, filepath.Join([]string{py, gov}[i], "trial.toml"))...)
				said := runs[i].stdout + runs[i].stderr
				names := strings.Contains(said, fmt.Sprintf("(pid %d)", run.Process.Pid)) && strings.Contains(said, "/first") ||
					strings.Contains(said, "A run is in progress") && strings.Contains(said, fmt.Sprintf(`"pid": %d`, run.Process.Pid))
				if quiet := args[0] == "doctor" && !gone; names == quiet {
					t.Errorf("gone %v: %s %v: names the run: %v\n%s", gone, which, args, names, said)
				}
				if want := map[string]int{"run": 3, "doctor": 1}[args[0]]; gone && runs[i].code != want || !gone && args[0] == "run" && runs[i].code != 0 {
					t.Errorf("gone %v: %s %v: exit %d\n%s", gone, which, args, runs[i].code, said)
				}
			}
			if args[0] == "status" || args[0] == "run" && gone { // the others tell the time and the version
				same(t, fmt.Sprintf("gone %v: %v", gone, args), runs[0], runs[1], dirs)
			}
		}
	}
}
