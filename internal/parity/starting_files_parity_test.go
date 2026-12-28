package parity

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/royosherove/ajx/internal/util"
)

// TestParityEachAttemptNotesItsStartingFiles: a starting file changes while the first attempt works, so the second one begins
// from another. Each notes what it got, and compare does not call the two the same.
func TestParityEachAttemptNotesItsStartingFiles(t *testing.T) {
	standin, err := os.ReadFile(filepath.Join(root, "skills", "ajx", "tests", "fixtures", "agent-standin"))
	if err != nil {
		t.Fatal(err)
	}
	for _, which := range []string{"go", "py"} {
		t.Run(which, func(t *testing.T) {
			dir, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			at := func(name string) string { return filepath.Join(dir, name) }
			for file, text := range map[string]string{"bin/claude": string(standin), "home/x": "", "proj/calc.txt": "first\n", "proj/same.txt": "same\n", "task-prompt.md": "Make made.txt\n",
				"trial.toml": "[trial]\nid = \"t\"\nproduct = \"p\"\nworkspace_root = \"" + at("ws") + "\"\noutput_dir = \"out\"\nrepetitions = 2\n[task]\nprompt_file = \"task-prompt.md\"\nfixture_dir = \"proj\"\n" +
					"[reporter]\nharness = \"claude-code\"\n[[verify]]\nname = \"made\"\nrun = \"test -f made.txt\"\n[[setup]]\nname = \"s\"\nrun = \"echo second > " + at("proj/calc.txt") + "\"\n[[cells]]\nid = \"c\"\nharness = \"claude-code\"\n"} {
				if err := os.MkdirAll(filepath.Dir(at(file)), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(at(file), []byte(text), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			ajx := func(argv ...string) string {
				cmd := exec.Command(argv[0], argv[1:]...)
				cmd.Env = append(env(), "HOME="+at("home"), "PATH="+at("bin")+":"+os.Getenv("PATH"), "STANDIN_REC="+at("rec"))
				out, _ := cmd.CombinedOutput()
				return string(out)
			}
			argv := []string{goBin}
			if which == "py" {
				argv = []string{python, "-I", filepath.Join(root, "skills", "ajx", "bin", "ajx")}
			}
			out := ajx(append(argv, "run", at("trial.toml"))...)
			notes := func(id string) string {
				return util.Compact(util.ReadMap(at("out/runs/" + id + "/state.json"))["starting_files"])
			}
			if first, second := notes("c-r1"), notes("c-r2"); first != "{}" || !strings.HasPrefix(second, `{"trial/proj/calc.txt":"`) || strings.Contains(second, "same.txt") {
				t.Fatalf("noted %s and %s\n%s", first, second, out)
			}
			if text := ajx(goBin, "compare", at("out/runs/c-r1"), at("out/runs/c-r2")); !strings.Contains(text, "the sides differ in starting files.") || !strings.Contains(text, "starting files: calc.txt: ") {
				t.Errorf("compare:\n%s", text)
			}
		})
	}
}

// TestParityEachAttemptNotesWhatItsChecksRead: a check's file is corrected while the second worker works. Each attempt notes
// what its own checks had, and compare does not call the two the same.
func TestParityEachAttemptNotesWhatItsChecksRead(t *testing.T) {
	standin, err := os.ReadFile(filepath.Join(root, "skills", "ajx", "tests", "fixtures", "agent-standin"))
	if err != nil {
		t.Fatal(err)
	}
	for _, which := range []string{"go", "py"} {
		t.Run(which, func(t *testing.T) {
			dir, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			at := func(name string) string { return filepath.Join(dir, name) }
			// The worker's program itself makes the edit of the person, as the second one starts.
			worker := "#!/bin/sh\ncase \"$*\" in *--version*) ;; *) echo x >> " + at("count.log") + "; [ $(wc -l < " + at("count.log") + ") != 2 ] || echo 2 > " + at("expected.csv") + " ;; esac\nexec " + at("bin/real/claude") + " \"$@\"\n"
			for file, text := range map[string]string{"bin/real/claude": string(standin), "bin/claude": worker, "home/x": "", "expected.csv": "1\n", "same.csv": "1\n", "task-prompt.md": "Make made.txt\n",
				"trial.toml": "[trial]\nid = \"t\"\nproduct = \"p\"\nworkspace_root = \"" + at("ws") + "\"\noutput_dir = \"out\"\nrepetitions = 3\n[task]\nprompt_file = \"task-prompt.md\"\n" +
					"[reporter]\nharness = \"claude-code\"\n[[verify]]\nname = \"right\"\nrun = \"grep -q 2 " + at("expected.csv") + "; r=$?; echo x >> " + at("made-by-a-check.txt") + "; exit $r\"\n[[cells]]\nid = \"c\"\nharness = \"claude-code\"\n"} {
				if err := os.MkdirAll(filepath.Dir(at(file)), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(at(file), []byte(text), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			ajx := func(argv ...string) string {
				cmd := exec.Command(argv[0], argv[1:]...)
				cmd.Env = append(env(), "HOME="+at("home"), "PATH="+at("bin")+":"+os.Getenv("PATH"), "STANDIN_REC="+at("rec.log"))
				out, _ := cmd.CombinedOutput()
				return string(out)
			}
			argv := []string{goBin}
			if which == "py" {
				argv = []string{python, "-I", filepath.Join(root, "skills", "ajx", "bin", "ajx")}
			}
			out := ajx(append(argv, "run", at("trial.toml"))...)
			for id, corrected := range map[string]bool{"c-r1": false, "c-r2": true, "c-r3": true} {
				got := util.Compact(util.ReadMap(at("out/runs/" + id + "/state.json"))["trial_files"])
				if !strings.Contains(got, `"before_checks":{`) || !strings.Contains(got, `"after_checks":{`) || strings.Contains(got, "expected.csv") != corrected || strings.Contains(got, "same.csv") {
					t.Fatalf("%s noted %s\n%s", id, got, out)
				}
			}
			if text := ajx(goBin, "compare", at("out/runs/c-r1"), at("out/runs/c-r2")); !strings.Contains(text, "the sides differ in files in the trial folder.") || !strings.Contains(text, "expected.csv: ") {
				t.Errorf("compare:\n%s", text)
			}
			// Both had the corrected file; what a check itself wrote there is named and holds nothing up.
			if text := ajx(goBin, "compare", at("out/runs/c-r2"), at("out/runs/c-r3")); strings.Contains(text, "Not a fair compare") || !strings.Contains(text, "the other files in the trial folder") ||
				!strings.Contains(text, "files that came into the trial folder, or logs that grew there, while the attempts ran (") || !strings.Contains(text, "made-by-a-check.txt") {
				t.Errorf("compare:\n%s", text)
			}
		})
	}
}
