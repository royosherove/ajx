package util

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestAStopEndsALookAndACopy(t *testing.T) {
	ctx, stop := context.WithCancel(context.Background())
	if got, err := While(ctx, func() int { return 7 }); got != 7 || err != nil {
		t.Fatal(got, err)
	}
	ends := make(chan bool)
	defer close(ends)
	time.AfterFunc(50*time.Millisecond, stop)
	began := time.Now()
	if _, err := While(ctx, func() int { <-ends; return 7 }); !errors.Is(err, ErrInterrupted) || time.Since(began) > 5*time.Second {
		t.Fatal(err, time.Since(began))
	}
	from, to := filepath.Join(t.TempDir(), "from"), filepath.Join(t.TempDir(), "to")
	for _, size := range []int64{0, 10, 1 << 16, 65<<20 + 1} {
		if err := os.WriteFile(from, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		_ = os.Truncate(from, size)
		in, _ := os.Open(from)
		out, _ := os.Create(to)
		err := CopyBytes(context.Background(), out, in, size)
		if st, _ := os.Stat(to); err != nil || st.Size() != size {
			t.Errorf("%d: %v, %d", size, err, st.Size())
		}
		if err := CopyBytes(ctx, out, in, size); size >= 1<<16 && !errors.Is(err, ErrInterrupted) {
			t.Errorf("%d: a stop did not end it: %v", size, err)
		}
		in.Close()
		out.Close()
	}
	for _, size := range []int64{10, 1<<16 + 10} { // it grew since
		in, _ := os.Open(from)
		out, _ := os.Create(to)
		if err := CopyBytes(context.Background(), out, in, size); err != nil {
			t.Error(err)
		}
		if st, _ := os.Stat(to); st.Size() != size {
			t.Errorf("%d: %d", size, st.Size())
		}
		in.Close()
		out.Close()
	}
}
