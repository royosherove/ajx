package runner

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/royosherove/ajx/internal/spec"
)

// nestedTrial is the layout `ajx init trials/x --fixture .` writes: the trial
// lives inside the repo it uses as its fixture, so its reports do too.
func nestedTrial(t *testing.T, workspaceRoot string, repetitions int) (repo, path string) {
	t.Helper()
	repo = resolvePath(t.TempDir())
	trial := filepath.Join(repo, "trials", "x")
	for name, text := range map[string]string{"src/a.txt": "a\n", "ajx-reports/mine.txt": "mine\n", "src/runs/mine.txt": "mine\n",
		"trials/x/.ajx-console/server.json": "{}\n", "trials/x/plugins/__pycache__/p.pyc": "cache\n", "trials/x/task-prompt.md": "x\n"} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(repo, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(repo, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	path = filepath.Join(trial, "trial.toml")
	setRepetitions(t, path, workspaceRoot, repetitions)
	return repo, path
}

func setRepetitions(t *testing.T, path, workspaceRoot string, repetitions int) {
	t.Helper()
	text := fmt.Sprintf("[trial]\nid = \"t\"\nproduct = \"p\"\nworkspace_root = %q\nrepetitions = %d\n[task]\n"+
		"prompt_file = \"task-prompt.md\"\nfixture_dir = \"../..\"\n[[cells]]\nid = \"f\"\nharness = \"fake\"\n", workspaceRoot, repetitions)
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

// workspaceFiles lists every attempt's archived workspace, one line per attempt.
func workspaceFiles(t *testing.T, out string) []string {
	t.Helper()
	runs, err := os.ReadDir(filepath.Join(out, "runs"))
	if err != nil {
		t.Fatal(err)
	}
	var lines []string
	for _, run := range runs {
		var files []string
		root := filepath.Join(out, "runs", run.Name(), "workspace")
		err := filepath.Walk(root, func(p string, info os.FileInfo, err error) error {
			if err == nil && !info.IsDir() {
				rel, _ := filepath.Rel(root, p)
				files = append(files, rel)
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		lines = append(lines, run.Name()+": "+strings.Join(files, " "))
	}
	return lines
}

// A workspace is the fixture plus the fake worker's made.txt: the person's
// files, their own folders named like ajx's, and the trial folder's two files.
const personFiles = "ajx-reports/mine.txt made.txt src/a.txt src/runs/mine.txt trials/x/task-prompt.md trials/x/trial.toml"

func TestTrialInsideItsFixtureCopiesTheFixtureOnceEveryAttempt(t *testing.T) {
	StageOverrides["extract"] = noModelExtract
	defer delete(StageOverrides, "extract")
	for _, c := range []struct{ name, workspaceRoot string }{
		{"workspaces elsewhere", filepath.Join(resolvePath(t.TempDir()), "ws")},
		{"workspace root inside the fixture", "zwork"}, // read from the working folder: the repo
	} {
		t.Run(c.name, func(t *testing.T) {
			repo, path := nestedTrial(t, c.workspaceRoot, 2)
			t.Chdir(repo)
			out := filepath.Join(repo, "trials", "x", "ajx-reports", "p", "t")
			// A second run adds attempts beside the archived ones; each still starts from the fixture alone.
			for _, repetitions := range []int{2, 4} {
				setRepetitions(t, path, c.workspaceRoot, repetitions)
				if _, err := RunMatrix(context.Background(), loadSpec(t, path), MatrixOpts{Log: func(string) {}}); err != nil {
					t.Fatal(err)
				}
				lines := workspaceFiles(t, out)
				if len(lines) != repetitions {
					t.Fatalf("%d workspaces, want %d", len(lines), repetitions)
				}
				for _, line := range lines {
					if _, files, _ := strings.Cut(line, ": "); files != personFiles {
						t.Errorf("after %d attempts, %s\nwant %s", repetitions, line, personFiles)
					}
				}
			}
		})
	}
}

func TestLinkThatLeadsBackIsRefusedBeforeAnythingIsMade(t *testing.T) {
	repo, path := nestedTrial(t, filepath.Join(resolvePath(t.TempDir()), "ws"), 1)
	for _, link := range [][2]string{{"packages/a/node_modules/b", "../../b"}, {"packages/b/node_modules/c", "../../c"},
		{"packages/c/node_modules/a", "../../a"}} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(repo, link[0])), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(link[1], filepath.Join(repo, link[0])); err != nil {
			t.Fatal(err)
		}
	}
	sp := loadSpec(t, path)
	_, err := RunMatrix(context.Background(), sp, MatrixOpts{Log: func(string) {}})
	if !spec.IsError(err) || !strings.Contains(err.Error(), "packages/a/node_modules/b/node_modules/c/node_modules/a") {
		t.Fatalf("want the link named in a trial file error, got %v", err)
	}
	if exists(filepath.Join(repo, "trials", "x", "ajx-reports")) {
		t.Fatal("the refusal left an output folder behind")
	}
	// Cleanup of earlier attempts copies nothing and is not held up by the link.
	if err := CheckFixture(sp, MatrixOpts{Stages: []string{"teardown", "archive"}}); err != nil {
		t.Fatalf("cleanup stages: %v", err)
	}
}
