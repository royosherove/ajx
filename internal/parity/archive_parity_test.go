package parity

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

var randomDirRe = regexp.MustCompile(`/ws/[0-9a-f]{10}(/[0-9a-f]{10})?`)

// TestParityArchiveLeavesTheOriginalBehind: a workspace the worker made
// read-only can be copied into the run folder but not removed. Both CLIs must
// keep the complete copy through every rerun, say the same words about what
// is left, and never swap the copy for the remains.
func TestParityArchiveLeavesTheOriginalBehind(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root removes anything")
	}
	base := t.TempDir()
	t.Cleanup(func() {
		_ = filepath.WalkDir(base, func(p string, d fs.DirEntry, err error) error {
			if err == nil && d.IsDir() {
				_ = os.Chmod(p, 0o755)
			}
			return nil
		})
	})
	py, gov := filepath.Join(base, "py"), filepath.Join(base, "go")
	for _, d := range []string{py, gov} {
		os.MkdirAll(d, 0o755)
		os.WriteFile(filepath.Join(d, "task-prompt.md"), []byte("x\n"), 0o644)
		os.WriteFile(filepath.Join(d, "trial.toml"), []byte(`[trial]
id = "t"
product = "p"
workspace_root = "ws"
timeout_seconds = 30
[task]
prompt_file = "task-prompt.md"
[adapters.shtool]
execute = ["sh", "-c", "echo top > top.txt; mkdir -p sub/deep; echo x > sub/deep/a.txt; ln -s a.txt sub/deep/link; chmod 555 ."]
[[cells]]
id = "s"
harness = "shtool"
`), 0o644)
	}
	dirs := marks("TRIAL", py, gov)
	run := func(which, dir string, stages string) result {
		r := runCLI(t, which, dir, "run", "trial.toml", "--stages", stages, "--no-synthesis")
		r.stdout, r.stderr = randomDirRe.ReplaceAllString(r.stdout, "/ws/RANDOM"), randomDirRe.ReplaceAllString(r.stderr, "/ws/RANDOM")
		return r
	}
	const runDir = "ajx-reports/p/t/runs/s-r1"
	for _, stages := range []string{"prepare,execute,verify,teardown,archive", "archive", "archive"} {
		same(t, "run --stages "+stages, run("py", py, stages), run("go", gov, stages), dirs)
		diff(t, "stage statuses", stageStatuses(t, filepath.Join(py, runDir)), stageStatuses(t, filepath.Join(gov, runDir)))
		for _, d := range []string{py, gov} {
			got := strings.Join(listFiles(t, filepath.Join(d, runDir, "workspace")), " ")
			if !strings.Contains(got, "top.txt") || !strings.Contains(got, "a.txt") {
				t.Errorf("%s after --stages %s: the archived workspace holds only: %s", filepath.Base(d), stages, got)
			}
			if target, err := os.Readlink(filepath.Join(d, runDir, "workspace", "sub", "deep", "link")); err != nil || target != "a.txt" {
				t.Errorf("%s after --stages %s: the link was not kept: %q %v", filepath.Base(d), stages, target, err)
			}
		}
	}
}
