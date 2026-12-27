package util

import (
	"context"
	"fmt"
	"io"
	"os"
	"sync"
	"time"
)

// lookSlow is how long a look at the files may take in silence.
const lookSlow = 3 * time.Second

var sayLook = sync.OnceFunc(func() {
	fmt.Fprintln(os.Stderr, "ajx is still reading the starting files; many or large files take a while")
})

// SayWhenSlow says once in this process what takes so long, when done is not called soon. (Python: util.say_when_slow.)
func SayWhenSlow() (done func()) {
	timer := time.AfterFunc(lookSlow, sayLook)
	return func() { timer.Stop() }
}

// While is one of ajx's own looks at the files. A stop does not wait for its end: the look goes on alone until ajx ends, so it
// may change nothing that another one reads.
func While[T any](ctx context.Context, look func() T) (T, error) {
	defer SayWhenSlow()()
	if ctx == nil || ctx.Done() == nil {
		return look(), nil
	}
	seen := make(chan T, 1)
	go func() { seen <- look() }()
	select {
	case out := <-seen:
		return out, nil
	case <-ctx.Done():
		var none T
		return none, ErrInterrupted
	}
}

// CopyBytes writes all of in to out, by parts, so that a stop ends it. A small file is written and not shared with the other one, as
// the disk could do it: ajx reads the copy next, and shared files come from the disk one by one. No more than size is taken: a file that a
// program writes to all the time has no end.
func CopyBytes(ctx context.Context, out, in *os.File, size int64) error {
	if size == 0 {
		size = 1 << 20 // those of /proc say 0
	}
	if size < 1<<16 {
		_, err := io.Copy(struct{ io.Writer }{out}, io.LimitReader(in, size))
		return err
	}
	for ctx == nil || ctx.Err() == nil {
		n, err := io.CopyN(out, in, min(size, 64<<20))
		if size -= n; err == io.EOF || err == nil && size == 0 {
			return nil
		} else if err != nil {
			return err
		}
	}
	return ErrInterrupted
}
