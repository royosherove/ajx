package runner

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/royosherove/ajx/internal/util"
)

// claudeAttempt is an attempt whose worker has ended, with a config folder as
// Claude Code leaves it. No agent starts.
func claudeAttempt(t *testing.T) (*Run, string) {
	t.Helper()
	root := resolvePath(t.TempDir())
	put := func(name, text string) {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(root, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	put("task-prompt.md", "x\n")
	put("trial.toml", "[trial]\nid = \"t\"\nproduct = \"p\"\nworkspace_root = \""+root+"/ws\"\n[task]\nprompt_file = \"task-prompt.md\"\n"+
		"[reporter]\nharness = \"claude-code\"\n[[cells]]\nid = \"c\"\nharness = \"claude-code\"\nconfig = \"clean\"\n")
	r := newRun(t, loadSpec(t, filepath.Join(root, "trial.toml")), nil)
	paths, owned := M{}, []any{}
	for _, key := range []string{"workspace", "config_dir", "cache_dir"} {
		paths[key] = filepath.Join(root, "ws", key)
		owned = append(owned, paths[key])
		if err := os.MkdirAll(util.S(paths[key]), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"projects/-w/sid-1.jsonl", "projects/-w/sid-other.jsonl", "projects/-w/sid-1/subagents/a.jsonl",
		"history.jsonl", "shell-snapshots/s.sh", "gh/hosts.yml", "locked/file"} {
		put("ws/config_dir/"+name, "{}\n")
	}
	if err := os.Chmod(filepath.Join(root, "ws/config_dir/locked"), 0o500); err != nil {
		t.Fatal(err)
	}
	r.State["paths"], r.State["owned_paths"] = paths, owned
	r.State["execute"] = M{"session_id": "sid-1", "config_isolated": true}
	r.State["worker_cleanup"] = M{"confirmed": true}
	for _, stage := range []string{"prepare", "execute", "verify", "teardown"} {
		r.stages()[stage] = M{"status": "done"}
	}
	if err := r.save(); err != nil {
		t.Fatal(err)
	}
	return r, root
}

func filesIn(dir string) string {
	var found []string
	_ = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			rel, _ := filepath.Rel(dir, path)
			found = append(found, rel)
		}
		return nil
	})
	return strings.Join(found, " ")
}

// Only the transcript a report is made from is kept, also when normalize has
// not run yet, as after a stop: a rerun reads it from the archive.
func TestArchiveKeepsOnlyTheTranscript(t *testing.T) {
	r, root := claudeAttempt(t)
	config := filepath.Join(root, "ws", "config_dir")
	_ = os.Mkdir(filepath.Join(root, "outside"), 0o755)
	_ = os.WriteFile(filepath.Join(root, "outside", "precious"), []byte("mine"), 0o644)
	_ = os.Symlink(filepath.Join(root, "outside"), filepath.Join(config, "link"))
	if _, err := r.Go(context.Background(), []string{"archive"}, false); err != nil || !r.done("archive") {
		t.Fatal(err, r.State)
	}
	if got := filesIn(filepath.Join(r.RunDir, "harness-config")); got != "projects/-w/sid-1.jsonl" {
		t.Errorf("kept: %s", got)
	}
	if exists(config) || !exists(filepath.Join(root, "outside", "precious")) {
		t.Error("the config folder stayed, or a link in it was followed")
	}
	if _, err := r.Go(context.Background(), []string{"normalize"}, false); err != nil {
		t.Fatal(err)
	}
	if got := readMapT(t, filepath.Join(r.RunDir, "telemetry.execute.json"))["transcript_path"]; got != filepath.Join(r.RunDir, "harness-config/projects/-w/sid-1.jsonl") {
		t.Errorf("transcript_path %v", got)
	}
}

// An agent can move the person's own sign-in into its folder. No clean-up may
// remove it there, and it does not go into the reports.
func TestArchiveLeavesThePersonsOwnSignIn(t *testing.T) {
	for _, moved := range []string{"sign-in", "moved/auth.json"} {
		r, root := claudeAttempt(t)
		config, own := filepath.Join(root, "ws", "config_dir"), filepath.Join(root, "own")
		_ = os.Mkdir(own, 0o755)
		_ = os.WriteFile(filepath.Join(own, "auth.json"), []byte(`{"made-up": "a sign-in"}`), 0o600)
		util.NoteOriginal(filepath.Join(own, "auth.json"))
		r.prepared, r.State["sign_in_files"], r.State["sign_in_folders"] = true, []any{filepath.Join(own, "auth.json")}, util.List(util.FolderMarks())
		if moved == "sign-in" {
			_ = os.Rename(filepath.Join(own, "auth.json"), filepath.Join(config, moved))
		} else {
			_ = os.Rename(own, filepath.Join(config, "moved"))
		}
		_, _ = r.Go(context.Background(), []string{"archive"}, false)
		want := map[string]string{"sign-in": "/auth.json", "moved/auth.json": "/codex/auth.json"}[moved]
		if kept, _ := filepath.Glob(filepath.Join(root, "ws", "kept-sign-in-*") + want); len(kept) != 1 || // settleSignIns
			filesIn(filepath.Join(r.RunDir, "harness-config")) != "projects/-w/sid-1.jsonl" {
			t.Errorf("%s: left %q, in the reports %q", moved, filesIn(filepath.Join(root, "ws")), filesIn(filepath.Join(r.RunDir, "harness-config")))
		}
	}
}
