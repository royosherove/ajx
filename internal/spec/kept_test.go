package spec

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/royosherove/ajx/internal/util"
)

// keptProject is a project with a store for its reports, and the look at it.
func keptProject(t *testing.T, files map[string]string) (root string, k *Kept, look func() *ProjectFiles) {
	root = Resolve(t.TempDir())
	t.Setenv("XDG_STATE_HOME", root+"/state")
	for name, text := range files {
		if err := util.WriteFileAtomic(root+"/p/"+name, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	sp := M{"path": root + "/t/trial.toml", "task": M{"fixture_dir": root + "/p"}, "trial": M{"output_dir": root + "/out", "workspace_root": root + "/ws"}}
	return root, KeptFor(root + "/out"), func() *ProjectFiles {
		p, err := LookAtProject(sp, true)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
}

func notStopped() bool { return false }

func TestWhatIsTooLargeIsSaid(t *testing.T) {
	was, cloned := keptLimit, cloneFile
	defer func() { keptLimit, cloneFile = was, cloned }()
	keptLimit, cloneFile = 1000000, func(*os.File, string, string) error { return errNoClone }
	_, k, look := keptProject(t, map[string]string{"big": strings.Repeat("x", 3000000), "small": "s", ".git/HEAD": "x", ".git/pack": strings.Repeat("x", 2000000)})
	var said []string
	for range 2 {
		if err := k.Keep(look(), "a", func(line string) { said = append(said, line) }, notStopped); err != nil {
			t.Fatal(err)
		}
	}
	if want := "NOTE ajx keeps no copy of 5 MB of your folder: big, .git. Back them up if a command of the trial could change them."; strings.Join(said, "\n") != want {
		t.Errorf("%q", said)
	}
	if len(k.have) != 1 {
		t.Errorf("%v", k.have)
	}
}

func TestAFileThatIsWrittenAllTheTimeIsSaid(t *testing.T) {
	cloned := cloneFile
	defer func() { cloneFile = cloned }()
	cloneFile = func(_ *os.File, source, _ string) error {
		if filepath.Base(source) == "a" {
			text, _ := os.ReadFile(source)
			_ = os.WriteFile(source, append(text, "more"...), 0o600)
		}
		return errors.New("not this time")
	}
	_, k, look := keptProject(t, map[string]string{"a": "1", "b": "2"})
	said := ""
	if err := k.Keep(look(), "a", func(line string) { said += line }, notStopped); err != nil {
		t.Fatal(err)
	}
	if want := "NOTE ajx keeps no copy of 1 MB of your folder: a. Back it up if a command of the trial could change it."; said != want {
		t.Errorf("%q", said)
	}
}

func TestAStopAndAFullDiskLeaveNoHalfCopy(t *testing.T) {
	_, k, look := keptProject(t, map[string]string{"a": "1", "b": "2"})
	calls := 0
	if err := k.Keep(look(), "a", nil, func() bool { calls++; return calls > 1 }); !util.Interrupted(err) {
		t.Fatal(err)
	}
	cloned := cloneFile
	defer func() { cloneFile = cloned }()
	cloneFile = func(*os.File, string, string) error { return errNoClone }
	was := writeLost
	defer func() { writeLost = was }()
	if len(k.have) != 0 || len(allsIn(k.dir)) != 0 {
		t.Error(k.have, allsIn(k.dir))
	}
	before := look()
	if err := k.Keep(before, "a", func(line string) { t.Error(line) }, notStopped); err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(before.Folder + "/a")
	now := look()
	now.Since(before)
	writeLost = func(*lostFiles, string) (string, error) {
		return "", &os.PathError{Op: "mkdir", Path: "x", Err: syscall.ENOSPC}
	}
	if _, _, err := k.Lost(before, now, "a-r1"); !errors.Is(err, syscall.ENOSPC) || KeptWhy(err) != "No space left on device" {
		t.Error(err)
	}
	writeLost = was
	if folder, missing, err := k.Lost(before, now, "a-r1"); err != nil || len(missing) > 0 || !isDir(folder) {
		t.Error(folder, missing, err)
	}
}

func TestOnlyWhatIsAjxsOwnGoes(t *testing.T) {
	root, k, look := keptProject(t, map[string]string{"a": "1"})
	for _, name := range []string{"state/ajx/kept/notes/x", "state/ajx/kept/0123456789ab/x", "mine/x"} {
		if err := util.WriteFileAtomic(root+"/"+name, []byte("1"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chmod(root+"/state/ajx/kept", 0o755); err != nil {
		t.Fatal(err)
	}
	folders := map[string]string{}
	for name, days := range map[string]int{"old": 91, "new": 89} {
		other := newKept(root + "/gone/" + name)
		if err := other.begin(func(string) {}); err != nil {
			t.Fatal(err)
		}
		folders[name] = other.dir + "/runs/a-r1-0123abcd"
		_ = os.Mkdir(folders[name], 0o700)
		at := time.Now().Add(-time.Duration(days) * 24 * time.Hour)
		if err := errors.Join(os.Chtimes(folders[name], at, at), os.Symlink(root+"/mine", other.dir+"/all-0123abcd")); err != nil {
			t.Fatal(err)
		}
	}
	if err := k.Keep(look(), "a", func(line string) { t.Error(line) }, notStopped); err != nil {
		t.Fatal(err)
	}
	if isDir(folders["old"]) || !isDir(folders["new"]) || !isFile(root+"/mine/x") || !isFile(root+"/state/ajx/kept/notes/x") || !isFile(root+"/state/ajx/kept/0123456789ab/x") {
		t.Error("wrong ones went")
	}
	if b, _ := os.ReadFile(root + "/state/ajx/kept/.gitignore"); string(b) != util.IgnoreAll || lexistsThere(root+"/state/ajx/.gitignore") || lexistsThere(root+"/state/.gitignore") {
		t.Errorf("git takes the copies: %q", b)
	}
	if st, _ := os.Stat(root + "/state/ajx/kept"); st.Mode().Perm() != 0o700 {
		t.Error(st.Mode())
	}
	k.Closes("a")
	k.Finish()
	if lexistsThere(k.dir) {
		t.Error("nothing was lost, and the store is still there")
	}
}

func TestTheStoreIsLeftOutOfAProjectThatHoldsIt(t *testing.T) {
	root, k, look := keptProject(t, map[string]string{"a": "1"})
	t.Setenv("XDG_STATE_HOME", root+"/p/state")
	k = KeptFor(root + "/out")
	if err := k.Keep(look(), "a", func(line string) { t.Error(line) }, notStopped); err != nil {
		t.Fatal(err)
	}
	k.Closes("a")
	for name := range look().marks {
		if strings.HasPrefix(name, "state/ajx/kept") {
			t.Error(name)
		}
	}
	if !FixtureLeavesOut(M{"path": root + "/t/trial.toml", "task": M{"fixture_dir": root + "/p"}, "trial": M{"output_dir": root + "/out", "workspace_root": root + "/ws"}})(filepath.Join(root, "p/state/ajx/kept")) {
		t.Error("the workspace would hold it")
	}
}

func TestAStopWhileTheCopiesGoLeavesNoneThatCounts(t *testing.T) {
	root, k, look := keptProject(t, map[string]string{"a": "1", "b": "2"})
	if err := k.Keep(look(), "a", func(line string) { t.Error(line) }, notStopped); err != nil {
		t.Fatal(err)
	}
	half := k.dir + "/" + allsIn(k.dir)[0]
	_ = os.Remove(half + "/marks") // the first step of the removal, and then it was killed
	_ = os.Remove(half + "/f/b")
	if err := os.WriteFile(root+"/p/a", []byte("3"), 0o644); err != nil {
		t.Fatal(err)
	}
	next := newKept(root + "/out")
	if err := next.Keep(look(), "a", func(line string) { t.Error(line) }, notStopped); err != nil {
		t.Fatal(err)
	}
	if isDir(half) || len(next.have) != 2 {
		t.Error(next.have)
	}
}
