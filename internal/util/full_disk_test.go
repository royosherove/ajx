package util

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// refusing opens path so that no write to it works: what a full disk does to the
// recording, without one.
func refusing(t *testing.T, path string) *os.File {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

// What the disk did not take is written once it can be; what is lost in the end is counted.
func TestARecordingWaitsForTheDiskAndCountsWhatIsLost(t *testing.T) {
	path := filepath.Join(t.TempDir(), "raw")
	good, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	r := &recording{file: good}
	say := func(line string) { _, _ = r.Write([]byte(line + "\n")) }
	say("one")
	r.file = refusing(t, path)
	say("two")
	say("three")
	r.file.Close()
	r.file, r.tried = good, r.tried.Add(-time.Second)
	say("four")
	if lines, err := r.end(); lines != 0 || err != nil {
		t.Errorf("nothing was lost, but: %d, %v", lines, err)
	}
	if data, _ := os.ReadFile(path); string(data) != "one\ntwo\nthree\nfour\n" {
		t.Errorf("recorded: %q", data)
	}

	r = &recording{file: refusing(t, path)}
	say("five")
	say("six")
	lost := MapOr(outputLost(r, nil))
	if lost["stdout_lines"] != int64(2) || S(lost["error"]) == "" {
		t.Errorf("two lines are lost, but: %v", lost)
	}

	defer func(before int) { waitingBytes = before }(waitingBytes)
	waitingBytes = 100
	r = &recording{file: refusing(t, path)}
	for range 10 {
		say(strings.Repeat("x", 30))
	}
	if len(r.waiting) > waitingBytes {
		t.Errorf("%d bytes wait in memory", len(r.waiting))
	}
	if lines, _ := r.end(); lines != 10 {
		t.Errorf("10 lines are lost, counted: %d", lines)
	}
}

func TestARecordIsWrittenWithTheRoomThatWasKept(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.json")
	full := &os.PathError{Op: "write", Path: path, Err: syscall.ENOSPC}
	writes := 0
	write := func() error { // a disk that takes the record only once the room is given up
		writes++
		if _, err := os.Stat(filepath.Join(dir, roomFile)); err == nil || writes == 1 {
			return full
		}
		return nil
	}
	if err := withRoom(path, write); !errors.Is(err, syscall.ENOSPC) || writes != 1 {
		t.Errorf("without room: %v after %d writes", err, writes)
	}
	if err := KeepRoom(dir, false); err != nil {
		t.Fatal(err)
	}
	if err := withRoom(path, write); err != nil {
		t.Errorf("with room: %v", err)
	}
	if DropRoom(dir) {
		t.Error("the room is still there")
	}
}
