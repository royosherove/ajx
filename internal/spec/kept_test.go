package spec

import (
	"encoding/json"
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

func TestWhatIsGoneFromARepositoryWithoutACopyIsSaid(t *testing.T) {
	was, cloned := keptLimit, cloneFile
	defer func() { keptLimit, cloneFile = was, cloned }()
	keptLimit, cloneFile = 1000, func(*os.File, string, string) error { return errNoClone }
	root, k, look := keptProject(t, map[string]string{"a": "1", ".git/HEAD": "x", ".git/objects/x": "x", ".git/refs/x": "x", ".git/lfs/objects/x": strings.Repeat("x", 2000),
		".git/modules/s/HEAD": "x", ".git/modules/s/objects/x": "x", ".git/modules/s/refs/x": "x"})
	before := look()
	if err := k.Keep(before, "a", func(string) {}, notStopped); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"a", ".git/lfs", ".git/modules"} {
		_ = os.RemoveAll(root + "/p/" + name)
	}
	now := look()
	now.Since(before)
	folder, missing, err := k.Lost(before, now, "a-r1")
	if err != nil || strings.Join(missing, " ") != ".git/lfs .git/modules/s" {
		t.Error(missing, err)
	}
	said, err := PutBack(folder)
	if want := "Gone, and ajx has no copy: .git/lfs, .git/modules/s. What an install or a build made, it makes again.\nAll that ajx kept is back."; err != nil || !strings.Contains(said, want) {
		t.Error(said, err)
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
	long := time.Now().Add(-1000 * 24 * time.Hour)
	seen := k.dir + "/runs/a-r1-0123abcd"
	if err := errors.Join(os.MkdirAll(root+"/out/runs/a-r1", 0o755), os.MkdirAll(seen+"/0", 0o700),
		os.WriteFile(seen+"/0/gone", nil, 0o600), util.WriteJSON(seen+"/to", []any{1, "", []any{encoded(root + "/p")}}), os.WriteFile(seen+"/gone", nil, 0o600), os.Chtimes(seen, long, long), os.Chtimes(seen+"/gone", long, long)); err != nil {
		t.Fatal(err)
	}
	for name, days := range map[string]int{"old": 91, "new": 89} {
		other := newKept(root+"/gone/"+name, KeptHome()+"/"+keptID(root+"/gone/"+name))
		if err := other.begin(func(string) {}); err != nil {
			t.Fatal(err)
		}
		folders[name] = other.dir + "/runs/a-r1-0123abcd"
		_ = os.Mkdir(folders[name], 0o700)
		at := time.Now().Add(-time.Duration(days) * 24 * time.Hour)
		if err := errors.Join(os.WriteFile(folders[name]+"/gone", nil, 0o600), os.Chtimes(folders[name]+"/gone", at, at), os.Symlink(root+"/mine", other.dir+"/all-0123abcd")); err != nil {
			t.Fatal(err)
		}
	}
	if err := k.Keep(look(), "a", func(line string) { t.Error(line) }, notStopped); err != nil {
		t.Fatal(err)
	}
	if isDir(folders["old"]) || !isDir(folders["new"]) || !isFile(root+"/mine/x") || !isFile(root+"/state/ajx/kept/notes/x") || !isFile(root+"/state/ajx/kept/0123456789ab/x") {
		t.Error("wrong ones went")
	}
	if !isDir(seen) || isFile(seen+"/gone") {
		t.Error("its 90 days begin when the reports are gone")
	}
	k.DropRun(seen)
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
	next := newKept(root+"/out", KeptHome()+"/"+keptID(root+"/out"))
	if err := next.Keep(look(), "a", func(line string) { t.Error(line) }, notStopped); err != nil {
		t.Fatal(err)
	}
	if isDir(half) || len(next.have) != 2 {
		t.Error(next.have)
	}
}

func TestTheFilesOfADatabaseAreOfOneMoment(t *testing.T) {
	cloned, busy := cloneFile, 2
	defer func() { cloneFile = cloned }()
	root, k, look := keptProject(t, map[string]string{"a.db": "SQLite format 3\x00", "a.db-wal": "1\x00", "a.db-shm": "1\x00"})
	cloneFile = func(in *os.File, source, target string) error {
		err := cloned(in, source, target)
		if errors.Is(err, errNoClone) { // ext4: but this is asked again for the next file
			err = errors.New("not this time")
		}
		if strings.HasSuffix(source, "a.db-wal") && busy > 0 { // the server goes on between the first file and the last
			busy--
			for _, name := range []string{"a.db", "a.db-wal"} {
				text, _ := os.ReadFile(root + "/p/" + name)
				_ = os.WriteFile(root+"/p/"+name, append(text, '+'), 0o644)
			}
		}
		return err
	}
	said, before := "", look()
	if err := k.Keep(before, "a", func(line string) { said += line }, notStopped); err != nil || said != "" || len(k.have) != 3 {
		t.Fatal(err, said, k.have)
	}
	for _, name := range []string{"a.db", "a.db-wal"} {
		if !keptSame(k.have[[2]string{name, before.marks[name]}], root+"/p/"+name) {
			t.Error(name)
		}
	}
	busy = 1 << 30
	if err := newKept(root+"/out", KeptHome()+"/"+keptID(root+"/out")).Keep(look(), "a", func(line string) { said += line }, notStopped); err != nil ||
		said != "NOTE ajx keeps no copy of 1 MB of your folder: a.db. Back it up if a command of the trial could change it." {
		t.Error(err, said)
	}
}

func TestADiskWhoseClockIsAheadHoldsNoRunUp(t *testing.T) {
	if left := stepLeft(time.Now().Add(time.Hour)); left != diskStep {
		t.Error(left)
	}
	if left := stepLeft(time.Now().Add(-time.Hour)); left > 0 {
		t.Error(left)
	}
}

func TestWhatAStashChangedStandsInAFile(t *testing.T) {
	data, _ := os.ReadFile("../../skills/ajx/tests/fixtures/kept.json")
	var shared struct {
		StashLines [][4]any `json:"stash_lines"`
	}
	if err := json.Unmarshal(data, &shared); err != nil || len(shared.StashLines) == 0 {
		t.Fatal(err)
	}
	for _, c := range shared.StashLines {
		if stands := bringsNothing(c[0].(string), c[1].(string), c[2].(string)); stands != c[3] {
			t.Errorf("%q: %v", c, stands)
		}
	}
}

// To another disk a folder is copied, and a pipe would wait for ever.
func TestAPipeIsNotCopied(t *testing.T) {
	dir := t.TempDir()
	if err := errors.Join(os.Mkdir(dir+"/a", 0o755), syscall.Mkfifo(dir+"/a/pipe", 0o644)); err != nil {
		t.Fatal(err)
	}
	if bring(dir+"/a", dir+"/b") == nil {
		t.Fatal("copied")
	}
}

// Which page of another trial is the person's, and which record beside the attempts is an older one.
func TestWhoseIsWhatStandsThere(t *testing.T) {
	for name, mine := range map[string]bool{"r/runs/a-r1/asks.md": false, "r/runs/a-r1/REVIEW.md": false, "r/runs/a-r1/workspace-notes.md": false,
		"r/task-prompt.md": true, "r/ci-summary.md": true, "r/runs/a-r1/digest.narrator.md": true, "r/runs/a-r1/workspace.previous-1/x.md": true} {
		if noMark.MatchString(name) != mine {
			t.Error(name)
		}
	}
	dir := t.TempDir()
	there, copied := dir+"/there", dir+"/copied"
	if err := errors.Join(os.WriteFile(there, []byte(`"2026-01-01T00:00:00Z"`), 0o644), os.WriteFile(copied, []byte(`"2026-01-02T00:00:00Z"`), 0o644)); err != nil {
		t.Fatal(err)
	}
	if !otherThan(InputsFile, there, copied) || otherThan(InputsFile, copied, there) {
		t.Fatal("the time tells")
	}
	if util.Wrote(there, false); otherThan(InputsFile, there, copied) {
		t.Fatal("this process wrote it, whatever the clock said")
	}
}
