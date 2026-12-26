package runner

// The archive stage moves the worker's folders into the run folder. A move
// that cannot finish (the original cannot be removed) must never cost a file,
// however often the same command is run again.

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/royosherove/ajx/internal/util"
)

var archiveStages = []string{"prepare", "execute", "verify", "teardown", "archive"}

// archiveTrial writes a trial whose worker runs `script` in its workspace.
func archiveTrial(t *testing.T, tmp, root, script string) string {
	t.Helper()
	_ = os.WriteFile(filepath.Join(tmp, "task-prompt.md"), []byte("x\n"), 0o644)
	text := fmt.Sprintf(`[trial]
id = "t"
product = "p"
workspace_root = %q
timeout_seconds = 30
[task]
prompt_file = "task-prompt.md"
[adapters.shtool]
execute = ["sh", "-c", %q]
[[cells]]
id = "s"
harness = "shtool"
`, root, script)
	path := filepath.Join(tmp, "trial.toml")
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// unlock makes every folder under root removable again when the test ends.
func unlock(t *testing.T, roots ...string) {
	t.Cleanup(func() {
		for _, root := range roots {
			_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
				if err == nil && d.IsDir() {
					_ = os.Chmod(p, 0o755)
				}
				return nil
			})
		}
	})
}

// names lists every path under dir, relative to it.
func names(dir string) []string {
	var out []string
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err == nil && p != dir {
			rel, _ := filepath.Rel(dir, p)
			out = append(out, rel)
		}
		return nil
	})
	sort.Strings(out)
	return out
}

const workerFiles = "echo top > top.txt; mkdir -p sub/deep; echo x > sub/deep/a.txt; ln -s a.txt sub/deep/link"

var workerNames = []string{"sub", "sub/deep", "sub/deep/a.txt", "sub/deep/link", "top.txt"}

func checkArchivedCopy(t *testing.T, step, runDir string) {
	t.Helper()
	ws := filepath.Join(runDir, "workspace")
	if got := names(ws); strings.Join(got, " ") != strings.Join(workerNames, " ") {
		st := util.ReadMap(filepath.Join(runDir, "state.json"))
		t.Fatalf("%s: the archived workspace holds %v, want %v (archive: %v)", step, got, workerNames, util.Get(st, "stages", "archive"))
	}
	if target, err := os.Readlink(filepath.Join(ws, "sub", "deep", "link")); err != nil || target != "a.txt" {
		t.Fatalf("%s: the link was not kept as a link: %q %v", step, target, err)
	}
	if data, _ := os.ReadFile(filepath.Join(ws, "sub", "deep", "a.txt")); string(data) != "x\n" {
		t.Fatalf("%s: a.txt holds %q", step, data)
	}
}

// A workspace ajx may read but not remove (the worker took away the write bit;
// a container worker's root-owned folders behave the same): the first archive
// keeps a complete copy, and no rerun may swap it for what is left of the original.
func TestArchiveRerunKeepsTheCompleteCopyWhenTheOriginalCannotBeRemoved(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root removes anything")
	}
	tmp := resolvePath(t.TempDir())
	root := filepath.Join(tmp, "ws")
	unlock(t, tmp)
	path := archiveTrial(t, tmp, root, workerFiles+"; chmod 555 .")
	runDir := filepath.Join(tmp, "ajx-reports", "p", "t", "runs", "s-r1")
	for i, step := range []string{"first run", "rerun 1", "rerun 2"} {
		if i == 0 {
			goMatrix(t, path, archiveStages)
		} else {
			goMatrix(t, path, []string{"archive"})
		}
		checkArchivedCopy(t, step, runDir)
		st := readMapT(t, filepath.Join(runDir, "state.json"))
		original := util.S(util.Get(st, "paths", "workspace"))
		if util.S(util.Get(st, "archived", "workspace")) != filepath.Join(runDir, "workspace") {
			t.Fatalf("%s: the state does not point at the archived copy: %v", step, st["archived"])
		}
		status, message := util.S(util.Get(st, "stages", "archive", "status")), util.S(util.Get(st, "stages", "archive", "error"))
		if !exists(original) {
			// Where a read-only folder can still be renamed there is nothing left behind.
			if status != "done" {
				t.Fatalf("%s: archive %s %q with nothing left behind", step, status, message)
			}
			continue
		}
		if status != "error" || !strings.Contains(message, original) || !strings.Contains(message, "Nothing is lost") {
			t.Fatalf("%s: archive %s %q does not name what is left at %s", step, status, message, original)
		}
		if exists(filepath.Join(runDir, "workspace.partial")) {
			t.Fatalf("%s: a partial copy was left in the run folder", step)
		}
	}
}

// A file in the copy swapped for a link is not that file.
func TestTreeCoversWantsTheSameKindOfThing(t *testing.T) {
	tmp := t.TempDir()
	a, b := filepath.Join(tmp, "a"), filepath.Join(tmp, "b")
	for _, d := range []string{a, b} {
		if err := os.MkdirAll(filepath.Join(d, "sub"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	_ = os.WriteFile(filepath.Join(a, "f"), []byte("x"), 0o644)
	_ = os.WriteFile(filepath.Join(b, "f"), []byte("x"), 0o644)
	when := time.Unix(1700000000, 0) // the same second on both sides, whenever the test runs
	_ = os.Chtimes(filepath.Join(a, "f"), when, when)
	_ = os.Chtimes(filepath.Join(b, "f"), when, when)
	if !treeCovers(a, b, true) || !treeCovers(b, a, true) {
		t.Fatal("equal trees do not cover each other")
	}
	_ = os.Remove(filepath.Join(a, "f"))
	if err := os.Symlink(filepath.Join(b, "f"), filepath.Join(a, "f")); err != nil {
		t.Fatal(err)
	}
	if treeCovers(a, b, false) {
		t.Fatal("a link was taken for the file it points at")
	}
	_ = os.Remove(filepath.Join(a, "sub"))
	_ = os.Remove(filepath.Join(a, "f"))
	_ = os.WriteFile(filepath.Join(a, "f"), []byte("x"), 0o644)
	if err := os.Symlink(filepath.Join(b, "sub"), filepath.Join(a, "sub")); err != nil {
		t.Fatal(err)
	}
	if treeCovers(a, b, false) {
		t.Fatal("a link was taken for the folder it points at")
	}
}

// Once the person makes the original removable, the same command finishes the archive.
func TestArchiveFinishesOnceTheOriginalCanBeRemoved(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root removes anything")
	}
	tmp := resolvePath(t.TempDir())
	unlock(t, tmp)
	path := archiveTrial(t, tmp, filepath.Join(tmp, "ws"), workerFiles+"; chmod 555 .")
	goMatrix(t, path, archiveStages)
	runDir := filepath.Join(tmp, "ajx-reports", "p", "t", "runs", "s-r1")
	st := readMapT(t, filepath.Join(runDir, "state.json"))
	original := util.S(util.Get(st, "paths", "workspace"))
	if exists(original) {
		if err := os.Chmod(original, 0o755); err != nil {
			t.Fatal(err)
		}
		// A file the copy does not hold keeps the original in place.
		extra := filepath.Join(original, "made-later.txt")
		if err := os.WriteFile(extra, []byte("later\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		goMatrix(t, path, []string{"archive"})
		st = readMapT(t, filepath.Join(runDir, "state.json"))
		if message := util.S(util.Get(st, "stages", "archive", "error")); !exists(extra) || !strings.Contains(message, "differs from its copy in the run folder") ||
			strings.Contains(message, "Nothing is lost") {
			t.Fatalf("an original with a file the copy lacks: exists=%v %q", exists(extra), message)
		}
		if err := os.Remove(extra); err != nil {
			t.Fatal(err)
		}
		// A file changed after the copy (same name, other content) keeps the original too.
		if err := os.WriteFile(filepath.Join(original, "top.txt"), []byte("top\nnewer\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		goMatrix(t, path, []string{"archive"})
		st = readMapT(t, filepath.Join(runDir, "state.json"))
		if data, _ := os.ReadFile(filepath.Join(original, "top.txt")); string(data) != "top\nnewer\n" ||
			!strings.Contains(util.S(util.Get(st, "stages", "archive", "error")), "differs from its copy") {
			t.Fatalf("a changed file in the original: %q %v", data, util.Get(st, "stages", "archive"))
		}
		if err := os.WriteFile(filepath.Join(original, "top.txt"), []byte("top\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		copyInfo, err := os.Stat(filepath.Join(runDir, "workspace", "top.txt"))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(filepath.Join(original, "top.txt"), copyInfo.ModTime(), copyInfo.ModTime()); err != nil {
			t.Fatal(err)
		}
	}
	goMatrix(t, path, []string{"archive"})
	st = readMapT(t, filepath.Join(runDir, "state.json"))
	if util.Get(st, "stages", "archive", "status") != "done" || exists(original) {
		t.Fatalf("archive: %v, original exists: %v", util.Get(st, "stages", "archive"), exists(original))
	}
	checkArchivedCopy(t, "after the fix by hand", runDir)
}

// macOS refuses to rename a folder its owner may not write, also inside one
// parent. The copy of a read-only workspace must still land in the run
// folder, with the original's mode at the end.
func TestArchiveCopyOfAReadOnlyWorkspaceLandsWhereSuchARenameIsRefused(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root removes anything")
	}
	rename := renameTree
	t.Cleanup(func() { renameTree = rename })
	renameTree = func(from, to string) error {
		if st, err := os.Lstat(from); err == nil && st.IsDir() && st.Mode().Perm()&0o200 == 0 {
			return &os.LinkError{Op: "rename", Old: from, New: to, Err: syscall.EACCES}
		}
		return rename(from, to)
	}
	tmp := resolvePath(t.TempDir())
	unlock(t, tmp)
	path := archiveTrial(t, tmp, filepath.Join(tmp, "ws"), workerFiles+"; chmod 555 .")
	goMatrix(t, path, archiveStages)
	runDir := filepath.Join(tmp, "ajx-reports", "p", "t", "runs", "s-r1")
	st := readMapT(t, filepath.Join(runDir, "state.json"))
	message := util.S(util.Get(st, "stages", "archive", "error"))
	if util.S(util.Get(st, "archived", "workspace")) != filepath.Join(runDir, "workspace") {
		t.Fatalf("the copy did not land: %q", message)
	}
	checkArchivedCopy(t, "run", runDir)
	if info, err := os.Lstat(filepath.Join(runDir, "workspace")); err != nil || info.Mode().Perm() != 0o500 {
		t.Fatalf("the copy does not have the original's mode, closed to others: %v %v", info, err)
	}
	if !strings.Contains(message, "Nothing is lost") || lexists(filepath.Join(runDir, "workspace.partial")) {
		t.Fatalf("archive: %q", message)
	}
}

// A failed source removal must not stop the other folders from being archived.
func TestArchiveGoesOnToTheOtherFoldersWhenOneOriginalCannotBeRemoved(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root removes anything")
	}
	tmp := resolvePath(t.TempDir())
	unlock(t, tmp)
	path := archiveTrial(t, tmp, filepath.Join(tmp, "ws"), workerFiles+"; chmod 555 .")
	goMatrix(t, path, archiveStages)
	runDir := filepath.Join(tmp, "ajx-reports", "p", "t", "runs", "s-r1")
	st := readMapT(t, filepath.Join(runDir, "state.json"))
	if exists(util.S(util.Get(st, "paths", "config_dir"))) {
		t.Fatalf("the harness config is still there: %v", st["paths"])
	}
}

// otherFilesystem returns a fresh folder on another filesystem than dir.
func otherFilesystem(t *testing.T, dir string) string {
	t.Helper()
	var here, there syscall.Stat_t
	if syscall.Stat(dir, &here) != nil || syscall.Stat("/dev/shm", &there) != nil || here.Dev == there.Dev {
		t.Skip("no second filesystem to copy across")
	}
	other, err := os.MkdirTemp("/dev/shm", "ajx-test-")
	if err != nil {
		t.Skip("no second filesystem to copy across: " + err.Error())
	}
	t.Cleanup(func() { _ = os.RemoveAll(other) })
	return other
}

func TestArchiveAcrossFilesystemsMovesEverythingAndKeepsLinks(t *testing.T) {
	tmp := resolvePath(t.TempDir())
	root := resolvePath(otherFilesystem(t, tmp))
	path := archiveTrial(t, tmp, root, workerFiles)
	goMatrix(t, path, archiveStages)
	runDir := filepath.Join(tmp, "ajx-reports", "p", "t", "runs", "s-r1")
	checkArchivedCopy(t, "run", runDir)
	st := readMapT(t, filepath.Join(runDir, "state.json"))
	if util.Get(st, "stages", "archive", "status") != "done" {
		t.Fatalf("archive: %v", util.Get(st, "stages", "archive"))
	}
	if left := dirEntries(t, root); len(left) != 0 {
		t.Fatalf("left in the workspace root: %v", left)
	}
}

// A named pipe holds nothing: a copy leaves it out, and does not wait for a
// writer. What the worker closed to everybody is copied all the same.
func TestArchiveAcrossFilesystemsLeavesANamedPipeOut(t *testing.T) {
	tmp := resolvePath(t.TempDir())
	root := resolvePath(otherFilesystem(t, tmp))
	path := archiveTrial(t, tmp, root, workerFiles+"; mkfifo pipe; mkdir closed; echo in > closed/in; chmod 000 closed/in closed")
	goMatrix(t, path, archiveStages)
	runDir := filepath.Join(tmp, "ajx-reports", "p", "t", "runs", "s-r1")
	st := readMapT(t, filepath.Join(runDir, "state.json"))
	if util.Get(st, "stages", "archive", "status") != "done" {
		t.Fatalf("archive: %v", util.Get(st, "stages", "archive"))
	}
	if got := names(filepath.Join(runDir, "workspace")); len(got) != len(workerNames)+2 {
		t.Fatalf("not everything but the pipe: %v", got)
	}
	if text := readFile(t, filepath.Join(runDir, "workspace", "closed", "in")); text != "in\n" {
		t.Fatalf("closed/in: %q", text)
	}
	if left := dirEntries(t, root); len(left) != 0 {
		t.Fatalf("left in the workspace root: %v", left)
	}
}

// An earlier copy the state does not know (an older ajx failed after copying)
// is replaced only when the new one holds every name it holds.
func TestArchiveSetsAsideAnEarlierCopyThatHoldsMore(t *testing.T) {
	tmp := resolvePath(t.TempDir())
	path := archiveTrial(t, tmp, filepath.Join(tmp, "ws"), "echo top > top.txt")
	goMatrix(t, path, []string{"prepare", "execute", "verify", "teardown"})
	runDir := filepath.Join(tmp, "ajx-reports", "p", "t", "runs", "s-r1")
	earlier := filepath.Join(runDir, "workspace")
	if err := os.MkdirAll(earlier, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"top.txt", "only-in-the-copy.txt"} {
		if err := os.WriteFile(filepath.Join(earlier, name), []byte("earlier\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// The earlier copy is read-only, as the copy of a read-only workspace is.
	unlock(t, tmp)
	if err := os.Chmod(earlier, 0o555); err != nil {
		t.Fatal(err)
	}
	rename := renameTree
	t.Cleanup(func() { renameTree = rename })
	renameTree = func(from, to string) error { // the macOS rule
		if st, err := os.Lstat(from); err == nil && st.IsDir() && st.Mode().Perm()&0o200 == 0 {
			return &os.LinkError{Op: "rename", Old: from, New: to, Err: syscall.EACCES}
		}
		return rename(from, to)
	}
	goMatrix(t, path, []string{"archive"})
	if info, err := os.Lstat(filepath.Join(runDir, "workspace.previous-1")); err != nil || info.Mode().Perm() != 0o555 {
		t.Fatalf("the kept copy does not have its mode: %v %v", info, err)
	}
	if data, _ := os.ReadFile(filepath.Join(runDir, "workspace.previous-1", "only-in-the-copy.txt")); string(data) != "earlier\n" {
		t.Fatalf("the earlier copy was not kept: %v", names(runDir))
	}
	if data, _ := os.ReadFile(filepath.Join(runDir, "workspace", "top.txt")); string(data) != "top\n" {
		t.Fatalf("the workspace was not archived: %q", data)
	}
	st := readMapT(t, filepath.Join(runDir, "state.json"))
	if kept := util.Strings(st["archive_kept"]); len(kept) != 1 || kept[0] != filepath.Join(runDir, "workspace.previous-1") {
		t.Fatalf("the state does not list the kept copy: %v", st["archive_kept"])
	}
}

// A recorded copy that was swapped for a link (here: to the original itself)
// is no copy: the rerun must not remove the original on its word.
func TestArchiveRerunDoesNotTrustALinkWhereTheCopyWas(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root removes anything")
	}
	tmp := resolvePath(t.TempDir())
	unlock(t, tmp)
	path := archiveTrial(t, tmp, filepath.Join(tmp, "ws"), workerFiles+"; chmod 555 .")
	goMatrix(t, path, archiveStages)
	runDir := filepath.Join(tmp, "ajx-reports", "p", "t", "runs", "s-r1")
	st := readMapT(t, filepath.Join(runDir, "state.json"))
	original := util.S(util.Get(st, "paths", "workspace"))
	if !exists(original) {
		t.Skip("a read-only folder can be renamed here; nothing is left behind")
	}
	// Python's removal stops at the first refusal, Go's goes on: put back what Go removed.
	if err := os.Chmod(original, 0o755); err != nil {
		t.Fatal(err)
	}
	saved := filepath.Join(runDir, "workspace")
	if err := os.Chmod(saved, 0o755); err != nil {
		t.Fatal(err)
	}
	files, _ := os.ReadDir(saved)
	for _, f := range files { // into the same folder: another one there would be the person's
		if err := errors.Join(removeOwnTree(filepath.Join(original, f.Name())), os.Rename(filepath.Join(saved, f.Name()), filepath.Join(original, f.Name()))); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Remove(saved); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(original, filepath.Join(runDir, "workspace")); err != nil {
		t.Fatal(err)
	}
	goMatrix(t, path, []string{"archive"})
	checkArchivedCopy(t, "after the link", runDir)
	if st, err := os.Lstat(filepath.Join(runDir, "workspace")); err != nil || !st.IsDir() {
		t.Fatalf("the run folder holds a link, not the files: %v", err)
	}
}

// A stale copy that holds nothing the new one lacks is replaced. One with the
// same names and other contents is the result of another worker: it is kept.
func TestArchiveReplacesAnEarlierCopyThatHoldsNothingMore(t *testing.T) {
	for _, stale := range []string{"top\n", "TOP\n"} {
		archiveOverAnEarlierCopy(t, stale)
	}
}

func archiveOverAnEarlierCopy(t *testing.T, stale string) {
	tmp := resolvePath(t.TempDir())
	path := archiveTrial(t, tmp, filepath.Join(tmp, "ws"), "echo top > top.txt; echo more > more.txt")
	goMatrix(t, path, []string{"prepare", "execute", "verify", "teardown"})
	runDir := filepath.Join(tmp, "ajx-reports", "p", "t", "runs", "s-r1")
	earlier := filepath.Join(runDir, "workspace")
	if err := os.MkdirAll(earlier, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(earlier, "top.txt"), []byte(stale), 0o644); err != nil {
		t.Fatal(err)
	}
	goMatrix(t, path, []string{"archive"})
	if data, _ := os.ReadFile(filepath.Join(runDir, "workspace", "top.txt")); string(data) != "top\n" {
		t.Fatalf("the stale copy was kept: %q", data)
	}
	kept, _ := os.ReadFile(filepath.Join(runDir, "workspace.previous-1", "top.txt"))
	if stale == "top\n" && kept != nil {
		t.Fatal("a covered copy was set aside")
	} else if stale != "top\n" && string(kept) != stale {
		t.Fatalf("another worker's result with the same name was deleted: %v", names(runDir))
	}
}
