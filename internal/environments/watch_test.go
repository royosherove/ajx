package environments

import (
	"bytes"
	"context"
	"testing"
	"time"

	"github.com/royosherove/ajx/internal/util"
)

func TestTailProcessGivesAllOutputToTheWatcher(t *testing.T) {
	var all bytes.Buffer
	res, err := runTailProcess(context.Background(), []string{"/bin/sh", "-c",
		"echo first; echo elsewhere >&2; i=0; while [ $i -lt 4000 ]; do echo 123456789; i=$((i+1)); done"},
		t.TempDir(), 30, map[string]string{"PATH": "/usr/bin:/bin"}, &all)
	if err != nil {
		t.Fatal(err)
	}
	if got := all.Len(); got != 40006 || !bytes.HasPrefix(all.Bytes(), []byte("first\n123456789\n")) {
		t.Errorf("the watcher was given %d bytes", got)
	}
	if got := len(util.S(res["stdout"])); got != 8000 {
		t.Errorf("%d bytes are kept", got)
	}
}

type slowWriter struct{ bytes.Buffer }

func (s *slowWriter) Write(p []byte) (int, error) {
	if s.Len() == 0 {
		time.Sleep(1500 * time.Millisecond)
	}
	return s.Buffer.Write(p)
}

func TestTailProcessReadsWhatIsBehindASlowWatcher(t *testing.T) {
	var all slowWriter
	res, err := runTailProcess(context.Background(), []string{"/bin/sh", "-c", "echo first; sleep 0.2; echo the end"},
		t.TempDir(), 30, map[string]string{"PATH": "/usr/bin:/bin"}, &all)
	if err != nil || all.String() != "first\nthe end\n" || res["stdout"] != "first\nthe end\n" {
		t.Errorf("%q %q %v", all.String(), res["stdout"], err)
	}
}

func TestAStopDoesNotWaitForTheWatcher(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	began := time.Now()
	_, err := runTailProcess(ctx, []string{"/bin/sh", "-c", "echo slow; sleep 30"}, t.TempDir(), 60,
		map[string]string{"PATH": "/usr/bin:/bin"}, sleeper(8*time.Second))
	if took := time.Since(began); err == nil || took > 5*time.Second {
		t.Errorf("%v after %v", err, took)
	}
}

type sleeper time.Duration

func (s sleeper) Write(p []byte) (int, error) {
	time.Sleep(time.Duration(s))
	return len(p), nil
}
