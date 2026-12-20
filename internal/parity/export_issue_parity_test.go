package parity

import (
	"path/filepath"
	"testing"
)

// TestParityExportOneAskAsIssueText compares `export --ask ID --format issue`
// of both CLIs over the example report: output, exit code and the file.
func TestParityExportOneAskAsIssueText(t *testing.T) {
	base := t.TempDir()
	py, gov := filepath.Join(base, "py"), filepath.Join(base, "go")
	copyTree(t, filepath.Join(root, "docs", "example-report"), py)
	copyTree(t, filepath.Join(root, "docs", "example-report"), gov)
	dirs := marks("OUT", py, gov)
	id := "baseline-codex-r1"
	for _, args := range [][]string{
		{"--ask", "ASK-001", "--format", "issue"},
		{"--ask", "ask-002", "--format", "issue"},
		{"--ask", "ASK-001", "--format", "issue"},            // the file exists
		{"--ask", "ASK-001", "--format", "issue", "--force"}, // overwritten
		{"--ask", "ASK-099", "--format", "issue"},
		{"--ask", "ASK-001"},
		{"--format", "issue"},
		{"--format", "html", "--ask", "ASK-001"},
		{"--ask", "x y", "--format", "issue"},
		{"--ask=", "--format="},
	} {
		label := "export " + id + " " + filepath.Join(args...)
		same(t, label, runCLI(t, "py", base, append([]string{"export", py, "--run", id}, args...)...),
			runCLI(t, "go", base, append([]string{"export", gov, "--run", id}, args...)...), dirs)
	}
	same(t, "export with --dest", runCLI(t, "py", base, "export", py, "--run", id, "--ask", "ASK-003", "--format", "issue", "--dest", filepath.Join(py, "elsewhere")),
		runCLI(t, "go", base, "export", gov, "--run", id, "--ask", "ASK-003", "--format", "issue", "--dest", filepath.Join(gov, "elsewhere")), dirs)
	compareTrees(t, "dest files", filepath.Join(py, "elsewhere"), filepath.Join(gov, "elsewhere"), dirs, nil)
	compareTrees(t, "issue files", filepath.Join(py, "share", id), filepath.Join(gov, "share", id), dirs, nil)
	// A plain export next to the issue files still needs --force, and gives the same three files.
	for _, args := range [][]string{{}, {"--force"}} {
		same(t, "plain export after an ask", runCLI(t, "py", base, append([]string{"export", py, "--run", id}, args...)...),
			runCLI(t, "go", base, append([]string{"export", gov, "--run", id}, args...)...), dirs)
	}
	compareTrees(t, "all files", filepath.Join(py, "share", id), filepath.Join(gov, "share", id), dirs, nil)
}
