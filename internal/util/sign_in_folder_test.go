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

func TestReporterFolders(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	at := func(name string) string { return filepath.Join(root, name) }
	for _, dir := range []string{"ws", "other", "own", "out/extract.reporter", "out/synthesize.reporter"} {
		must(os.MkdirAll(at(dir), 0o755))
	}
	sp := M{"trial": M{"workspace_root": at("ws"), "output_dir": at("out")}}
	scratch := at("out/extract.reporter")
	make := func(scratch string) *ReporterFolder {
		t.Helper()
		f, err := NewReporterFolder(sp, scratch)
		must(err)
		return f
	}
	left := func(want ...string) []*ReporterFolder {
		t.Helper()
		found := LeftReporterFolders(sp, scratch)
		var paths []string
		for _, f := range found {
			paths = append(paths, f.Path)
		}
		if strings.Join(paths, " ") != strings.Join(want, " ") {
			t.Errorf("left: %v, want %v", paths, want)
		}
		return found
	}
	mine, synthesis := make(scratch), make(at("out/synthesize.reporter"))
	if st, err := os.Stat(mine.Path); err != nil || st.Mode().Perm() != 0o700 {
		t.Errorf("%v %v", st, err)
	}
	left() // a call that runs is not what a killed ajx left
	mine.lock.Close()
	synthesis.lock.Close()
	must(os.Symlink(at("own"), mine.Path+"l"))
	must(os.WriteFile(mine.Path+"f", nil, 0o600))
	sp["trial"].(M)["workspace_root"] = at("other") // found by the note all the same
	left(mine.Path)[0].lock.Close()
	sp["trial"].(M)["workspace_root"] = at("ws")
	must(os.Remove(mine.pointer)) // found by its name all the same
	must(os.WriteFile(filepath.Join(mine.Path, "log"), nil, 0o600))
	left(mine.Path)[0].RemoveLeft()
	if _, err := os.Stat(filepath.Join(mine.Path, "log")); err != nil {
		t.Error("a file that ajx does not know was removed from a killed call's folder")
	}
	must(os.Remove(filepath.Join(mine.Path, "log")))
	left(mine.Path)[0].RemoveLeft()
	left()

	// A further name of a file that is still in its place goes with the folder.
	must(os.MkdirAll(at("own"), 0o755))
	must(os.WriteFile(at("own/auth.json"), nil, 0o600))
	f := make(scratch)
	must(os.Link(at("own/auth.json"), filepath.Join(f.Path, "log")))
	must(os.MkdirAll(filepath.Join(f.Path, "shut", "x"), 0o700))
	must(os.Chmod(filepath.Join(f.Path, "shut"), 0))
	// Notes that ajx did not write do no harm.
	must(os.WriteFile(filepath.Join(scratch, "ajx-reporter-0123456789-x.at"), []byte(at("own")), 0))
	left()
	f.Remove()
	for _, gone := range []string{f.Path, f.pointer} {
		if _, err := os.Lstat(gone); err == nil {
			t.Errorf("%s stayed", gone)
		}
	}
}
