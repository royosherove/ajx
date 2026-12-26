package util

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

func TestClosedModeFollowsTheFolderAround(t *testing.T) {
	top, err := os.MkdirTemp("/var/tmp", "ajx-test-") // every user can get there; TMPDIR on a Mac is closed
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(top) })
	// On a Mac it has the group of the folder above, and then nothing in it can be setgid.
	if err := errors.Join(os.Chown(top, -1, os.Getegid()), os.Chmod(top, 0o755)); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		root  fs.FileMode
		other bool
		want  fs.FileMode
	}{
		{0o755, false, 0o700},
		{0o777 | fs.ModeSticky, false, 0o700},
		{0o755, true, 0o711},
		{0o700, false, 0o700}, // closed already, and can be opened later
		{0o700, true, 0o711},
		{0o775 | fs.ModeSetgid, false, 0o750},
		{0o777 | fs.ModeSetgid, false, 0o700},
	} {
		root := filepath.Join(top, "root")
		_ = os.Mkdir(root, 0o700)
		if err := os.Chmod(root, c.root); err != nil {
			t.Fatal(err)
		}
		got, group := ClosedMode(root, c.other)
		if got != c.want {
			t.Errorf("%v %v: %o, want %o", c.root, c.other, got, c.want)
		}
		path := filepath.Join(root, "new")
		for range 2 { // also one that is there already
			if err := MakeClosed(path, got, group); err != nil {
				t.Fatal(err)
			}
			if st, err := os.Stat(path); err != nil || st.Mode().Perm() != c.want {
				t.Errorf("%v: made with %v (%v)", c.root, st.Mode(), err)
			}
		}
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
	others, more := Admits(top)
	for mode, want := range map[fs.FileMode][2]bool{0o755: {others, more}, 0o750: {false, more && os.Getegid() != os.Geteuid()}, // the caller's own first group: on a Mac, everybody
		0o700: {}, 0o750 | fs.ModeSetgid: {}} {
		if err := os.Chmod(top, mode); err != nil {
			t.Fatal(err)
		}
		if o, m := Admits(top); o != want[0] || m != want[1] {
			t.Errorf("%v admits %v %v, want %v", mode, o, m, want)
		}
	}
	link := filepath.Join(top, "link")
	if err := os.Symlink(top, link); err != nil {
		t.Fatal(err)
	}
	if MakeClosed(link, 0o700, -1) == nil {
		t.Error("a link was taken for a folder of ours")
	}
}
