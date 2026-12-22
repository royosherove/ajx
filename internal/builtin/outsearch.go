package builtin

import (
	"bufio"
	"io"
	"regexp"
	"sync"
	"unicode/utf8"
)

// outputSearch looks for a check's expect_stdout in all of a command's output
// while the command writes it, without keeping it. The Python CLI does the
// same in lib/ajx/outsearch.py.
type outputSearch struct {
	w    *io.PipeWriter
	once sync.Once
	done chan struct{}
	hit  bool
}

func newOutputSearch(re *regexp.Regexp) *outputSearch {
	r, w := io.Pipe()
	s := &outputSearch{w: w, done: make(chan struct{})}
	go func() {
		defer close(s.done)
		s.hit = re.MatchReader(&outputRunes{r: bufio.NewReaderSize(r, 1<<16)})
		_ = r.Close() // the answer is known: later writes return at once
	}()
	return s
}

// Write never fails: the command's output is read to its end in any case.
func (s *outputSearch) Write(p []byte) (int, error) {
	_, _ = s.w.Write(p)
	return len(p), nil
}

// found ends the output and gives the answer.
func (s *outputSearch) found() bool {
	s.once.Do(func() { _ = s.w.Close() })
	<-s.done
	return s.hit
}

// outputRunes reads text as Python does: every line end is "\n", and one
// replacement character stands for each cut-off or wrong UTF-8 sequence.
type outputRunes struct{ r *bufio.Reader }

func (o *outputRunes) ReadRune() (rune, int, error) {
	c, size, err := o.r.ReadRune()
	if err != nil {
		return c, size, err
	}
	if c == '\r' {
		if next, _ := o.r.Peek(1); len(next) == 1 && next[0] == '\n' {
			_, _ = o.r.Discard(1)
			size++
		}
		return '\n', size, nil
	}
	if c == utf8.RuneError && size == 1 {
		_ = o.r.UnreadRune()
		most, _ := o.r.Peek(utf8.UTFMax)
		for size < len(most) && !utf8.FullRune(most[:size+1]) {
			size++
		}
		_, _ = o.r.Discard(size)
	}
	return c, size, nil
}
