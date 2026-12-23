package util

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSignInRootIsNeverTakenAlong(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	at := func(name string) string { return filepath.Join(root, name) }
	for _, dir := range []string{"ws", "reports/ws", "repo/.git", "repo/ws", "tree/ws"} {
		if err := os.MkdirAll(at(dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(at("tree/.git"), []byte("gitdir: elsewhere\n"), 0o644); err != nil { // a git worktree
		t.Fatal(err)
	}
	if err := os.Symlink(at("repo/ws"), at("link")); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"reports/ws", "reports", "repo/ws", "repo", "tree/ws", "link", "missing", "ws"} {
		sp := M{"trial": M{"workspace_root": at(name), "output_dir": at("reports")}}
		got, err := SignInRoot(sp)
		if err != nil || (got == at("ws")) != (name == "ws") || name != "ws" && strings.HasPrefix(got, root+"/") {
			t.Errorf("%s: %s %v", name, got, err)
		}
	}
}

func TestReporterCopyFoldersAreThoseOfTheirCall(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	sp := M{"trial": M{"workspace_root": root, "output_dir": filepath.Join(root, "out")}}
	scratch := filepath.Join(root, "out", "extract.reporter")
	mine, err := MakeReporterCopyFolder(sp, scratch)
	if err != nil {
		t.Fatal(err)
	}
	other, err := MakeReporterCopyFolder(sp, filepath.Join(root, "out", "synthesize.reporter"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(root, mine+"-link"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(mine+"-file", nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if found := ReporterCopyFolders(sp, scratch); len(found) != 1 || found[0] != mine {
		t.Errorf("found %v, want %s", found, mine)
	}
	if err := os.WriteFile(filepath.Join(root, "auth.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	NoteOriginal(filepath.Join(root, "auth.json"))
	if err := os.Rename(filepath.Join(root, "auth.json"), filepath.Join(mine, "auth.json")); err != nil { // as an agent can do
		t.Fatal(err)
	}
	RemoveReporterCopyFolder(mine)
	RemoveReporterCopyFolder(other)
	if _, err := os.Stat(filepath.Join(mine, "auth.json")); err != nil {
		t.Error("the person's own sign-in was deleted")
	}
	if _, err := os.Stat(other); err == nil {
		t.Error("the folder stayed")
	}
}
