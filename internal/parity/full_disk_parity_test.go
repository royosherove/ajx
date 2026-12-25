package parity

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const attempt = "ajx-reports/p/t/runs/s-r1"

// lostTrial is a trial folder with a worker script, checks and a teardown that leaves a mark.
func lostTrial(t *testing.T, worker, check string) string {
	t.Helper()
	dir := t.TempDir()
	for name, text := range map[string]string{
		"task-prompt.md": "x\n",
		"worker.sh":      worker,
		"check.sh":       check,
		"trial.toml": "[trial]\nid = \"t\"\nproduct = \"p\"\nworkspace_root = \"ws\"\n[task]\nprompt_file = \"task-prompt.md\"\n" +
			"[adapters.a]\nexecute = [\"/bin/sh\", \"" + dir + "/worker.sh\"]\n[[verify]]\nrun = \"sh " + dir + "/check.sh\"\n" +
			"[[teardown]]\nrun = \"echo x >> " + dir + "/torn-down\"\n[[cells]]\nid = \"s\"\nharness = \"a\"\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func both(t *testing.T, test func(t *testing.T, which string)) {
	for _, which := range []string{"py", "go"} {
		t.Run(which, func(t *testing.T) { t.Parallel(); test(t, which) })
	}
}

// TestParityFilesGoneIsNoVerdict: the workspace is gone before the checks (a
// temporary folder that was emptied, a restart). A check that has nothing to look
// at did not fail.
func TestParityFilesGoneIsNoVerdict(t *testing.T) {
	both(t, func(t *testing.T, which string) {
		dir := lostTrial(t, "echo ok > result.txt\n", "! test -e forbidden\n")
		runCLI(t, which, dir, "run", "trial.toml", "--no-synthesis", "--stages", "prepare,execute")
		if err := os.RemoveAll(filepath.Join(dir, "ws")); err != nil {
			t.Fatal(err)
		}
		r := runCLI(t, which, dir, "run", "trial.toml", "--no-synthesis")
		if said := r.stdout + r.stderr; r.code != 1 || !strings.Contains(said, "the worker's files are gone") ||
			!strings.Contains(said, "use a new output_dir") || !strings.Contains(said, "mkdir -p") {
			t.Errorf("exit %d\n%s", r.code, said)
		}
		if v := readJSON(filepath.Join(dir, attempt, "verify.json")); v["outcome"] != nil {
			t.Errorf("a verdict of checks that never ran: %v", v)
		}
		if _, err := os.Stat(filepath.Join(dir, "torn-down")); err == nil {
			t.Error("the teardown ran without its folder")
		}
		// The advice for the teardown, followed: the folder is there again, the files are not.
		place := readJSON(filepath.Join(dir, attempt, "state.json"))["paths"].(map[string]any)["workspace"].(string)
		if err := os.MkdirAll(place, 0o755); err != nil {
			t.Fatal(err)
		}
		runCLI(t, which, dir, "run", "trial.toml", "--no-synthesis", "--runs", "s-r1", "--stages", "teardown,render")
		if data, _ := os.ReadFile(filepath.Join(dir, "torn-down")); string(data) != "x\n" {
			t.Errorf("the advised command ran the teardown %d times", strings.Count(string(data), "x"))
		}
		if r := runCLI(t, which, dir, "run", "trial.toml", "--no-synthesis"); r.code != 1 {
			t.Errorf("exit %d\n%s", r.code, r.stdout+r.stderr)
		}
		if v := readJSON(filepath.Join(dir, attempt, "verify.json")); v["outcome"] != nil {
			t.Errorf("a verdict on an empty folder: %v", v)
		}
	})
}

// TestParityFilesThatComeBackAreJudged: the workspace was away for one run (a disk that was not mounted).
func TestParityFilesThatComeBackAreJudged(t *testing.T) {
	both(t, func(t *testing.T, which string) {
		dir := lostTrial(t, "echo ok > result.txt\n", "test -s result.txt\n")
		runCLI(t, which, dir, "run", "trial.toml", "--no-synthesis", "--stages", "prepare,execute")
		ws := filepath.Join(dir, "ws")
		if err := os.Rename(ws, ws+"-away"); err != nil {
			t.Fatal(err)
		}
		runCLI(t, which, dir, "run", "trial.toml", "--no-synthesis")
		if err := os.RemoveAll(ws); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(ws+"-away", ws); err != nil {
			t.Fatal(err)
		}
		runCLI(t, which, dir, "run", "trial.toml", "--no-synthesis")
		if v := readJSON(filepath.Join(dir, attempt, "verify.json")); v["outcome"] != "succeeded" {
			t.Errorf("verdict: %v", v["outcome"])
		}
		if v := readJSON(filepath.Join(dir, attempt, "run.json")); v["task_outcome_verified"] != "succeeded" {
			t.Errorf("run.json, which the pages are made from: %v", v["task_outcome_verified"])
		}
		if data, _ := os.ReadFile(filepath.Join(dir, attempt, "digest.md")); strings.Contains(string(data), "No verdict") {
			t.Error("the digest still says that there is no verdict")
		}
		if _, err := os.Stat(filepath.Join(dir, attempt, "workspace", "result.txt")); err != nil {
			t.Error("the result is not in the run folder: ", err)
		}
	})
}

// TestParityWorkerRemovesItsWorkspace: that is the worker's own failure, not a lost folder.
func TestParityWorkerRemovesItsWorkspace(t *testing.T) {
	both(t, func(t *testing.T, which string) {
		dir := lostTrial(t, "rm -rf \"$PWD\"\n", "! test -e forbidden\n")
		runCLI(t, which, dir, "run", "trial.toml", "--no-synthesis")
		if v := readJSON(filepath.Join(dir, attempt, "verify.json")); v["outcome"] != "failed" {
			t.Errorf("verdict: %v", v["outcome"])
		}
	})
}

// TestParityLostOutputIsSaid: the disk does not take all that the worker prints
// (here: a file size limit). The run goes on and says so everywhere.
func TestParityLostOutputIsSaid(t *testing.T) {
	both(t, func(t *testing.T, which string) {
		dir := lostTrial(t, "i=0; while [ $i -lt 6000 ]; do echo \"L$i some words that a real transcript would hold\"; i=$((i+1)); done; echo ok > result.txt\n",
			"test -s result.txt\n")
		argv := []string{"-c", `ulimit -f 200; exec "$@"`, "sh", goBin}
		if which == "py" {
			argv = append(argv[:3], python, "-I", filepath.Join(root, "skills", "ajx", "bin", "ajx"))
		}
		cmd := exec.Command("/bin/sh", append(argv, "run", "trial.toml", "--no-synthesis")...)
		cmd.Dir, cmd.Env = dir, env()
		out, _ := cmd.CombinedOutput()
		const lost = " line(s) of the worker's output were lost ("
		if strings.Count(string(out), lost) != 2 { // when it happened, and in the table at the end
			t.Errorf("the run does not say it:\n%s", out)
		}
		if r := runCLI(t, which, dir, "status", "trial.toml"); !strings.Contains(r.stdout, lost) {
			t.Errorf("status does not say it:\n%s", r.stdout)
		}
		for _, name := range []string{"digest.md", "run.json", "report.html"} {
			if data, _ := os.ReadFile(filepath.Join(dir, attempt, name)); !strings.Contains(strings.ReplaceAll(string(data), "&#x27;", "'"), lost) {
				t.Errorf("%s does not say it", name)
			}
		}
		raw, _ := os.ReadFile(filepath.Join(dir, attempt, "execute.raw.jsonl"))
		for _, line := range strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n") {
			if !json.Valid([]byte(line)) {
				t.Fatalf("a broken record: %.200s", line)
			}
		}
		if v := readJSON(filepath.Join(dir, attempt, "verify.json")); v["outcome"] != "succeeded" {
			t.Errorf("verdict: %v", v["outcome"])
		}
	})
}

// TestParityTeardownThatCannotBeRecorded: nothing can be written into the run
// folder any more. The teardown is not started, and that is said by the run and by
// a later status; once there is room, the same command runs it, once.
func TestParityTeardownThatCannotBeRecorded(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes anywhere")
	}
	both(t, func(t *testing.T, which string) {
		dir := lostTrial(t, "echo ok > result.txt\n", "")
		folder := filepath.Join(dir, attempt)
		check := "test -s result.txt || exit 1\ntest -e " + dir + "/once || { touch " + dir + "/once; chmod 555 " + folder + "; }\n"
		if err := os.WriteFile(filepath.Join(dir, "check.sh"), []byte(check), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(folder, 0o755) })
		r := runCLI(t, which, dir, "run", "trial.toml", "--no-synthesis")
		if said := r.stdout + r.stderr; r.code != 1 || !strings.Contains(said, "TEARDOWN WAS NOT RUN") || strings.Contains(said, "Traceback") {
			t.Errorf("exit %d\n%s", r.code, said)
		}
		r = runCLI(t, which, dir, "status", "trial.toml")
		if r.code != 1 || !strings.Contains(r.stdout, "CLEANUP NOT CONFIRMED s-r1: no finished teardown is on record") {
			t.Errorf("status: exit %d\n%s%s", r.code, r.stdout, r.stderr)
		}
		if !strings.Contains(r.stdout, "was abandoned during verify") {
			t.Errorf("status does not say where it ended:\n%s", r.stdout)
		}
		if err := os.Chmod(folder, 0o755); err != nil {
			t.Fatal(err)
		}
		runCLI(t, which, dir, "run", "trial.toml", "--no-synthesis")
		if data, _ := os.ReadFile(filepath.Join(dir, "torn-down")); string(data) != "x\n" {
			t.Errorf("the teardown ran %d times", strings.Count(string(data), "x"))
		}
		if v := readJSON(filepath.Join(folder, "verify.json")); v["outcome"] != "succeeded" {
			t.Errorf("verdict: %v", v["outcome"])
		}
	})
}

// TestParityRerunFinishesACutArchive: a stop cut the archive before it had moved
// the worker's files. Status names them, and the same command moves them.
func TestParityRerunFinishesACutArchive(t *testing.T) {
	both(t, func(t *testing.T, which string) {
		dir := lostTrial(t, "echo ok > result.txt\n", "test -s result.txt\n")
		runCLI(t, which, dir, "run", "trial.toml", "--no-synthesis", "--keep-workspace")
		path := filepath.Join(dir, attempt, "state.json")
		state := readJSON(path)
		state["stages"].(map[string]any)["archive"] = map[string]any{"status": "interrupted", "at": "2026-01-01T00:00:00Z"}
		state["workspace_kept"] = false // the flag only stands in for the stop here
		data, _ := json.Marshal(state)
		if err := os.WriteFile(path, data, 0o644); err != nil {
			t.Fatal(err)
		}
		place := state["paths"].(map[string]any)["workspace"].(string)
		if r := runCLI(t, which, dir, "status", "trial.toml"); r.code != 1 || !strings.Contains(r.stdout, "the worker's files are still in "+place) {
			t.Errorf("status: exit %d\n%s%s", r.code, r.stdout, r.stderr)
		}
		runCLI(t, which, dir, "run", "trial.toml", "--no-synthesis")
		if _, err := os.Stat(filepath.Join(dir, attempt, "workspace", "result.txt")); err != nil {
			t.Error("the result is not in the run folder: ", err)
		}
		if s := stageStatuses(t, filepath.Join(dir, attempt)); !strings.Contains(s, "archive=done") {
			t.Error(s)
		}
	})
}
