package spec

import (
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

func TestTheCopyOfALockedFileCanBeRemoved(t *testing.T) {
	source, target := filepath.Join(t.TempDir(), "a"), filepath.Join(t.TempDir(), "b")
	if err := os.WriteFile(source, []byte("1"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := unix.Chflags(source, unix.UF_IMMUTABLE); err != nil {
		t.Fatal(err)
	}
	defer unix.Chflags(source, 0)
	in, err := os.Open(source)
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	if err := clone(in, source, target); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(target); err != nil {
		t.Error(err)
	}
}
