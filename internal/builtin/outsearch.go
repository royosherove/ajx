package builtin

import (
	"bufio"
	"io"
	"regexp"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"
)

// outputSearch looks for a check's expect_stdout in all of a command's output
// while the command writes it, without keeping it. The Python CLI does the
// same in lib/ajx/outsearch.py.
//
// A search that kept the command waiting for allowed is given up. Then the
// stored end of the output is searched alone, and a miss says that this was
// not all.
type outputSearch struct {
	re      *regexp.Regexp
	r       *io.PipeReader
	w       *io.PipeWriter
	done    chan struct{}
	hit     bool
	allowed time.Duration // what is left of it
	gaveUp  atomic.Bool
}

func newOutputSearch(re *regexp.Regexp, allowed time.Duration) *outputSearch {
	r, w := io.Pipe()
	s := &outputSearch{re: re, r: r, w: w, done: make(chan struct{}), allowed: allowed}
	go func() {
		defer close(s.done)
		s.hit = matchText(re, r)
		_ = r.Close() // the answer is known: later writes return at once
	}()
	return s
}

// Write never fails: the command's output is read to its end in any case.
// Only one goroutine writes.
func (s *outputSearch) Write(p []byte) (int, error) {
	if s.gaveUp.Load() {
		return len(p), nil
	}
	began := time.Now()
	late := time.AfterFunc(s.allowed, func() {
		s.gaveUp.Store(true)
		_ = s.r.Close()
	})
	_, _ = s.w.Write(p)
	late.Stop()
	s.allowed -= time.Since(began)
	return len(p), nil
}

func (s *outputSearch) end() { _ = s.w.Close() }

// found ends the output and gives the answer, and for a miss what was not looked at.
func (s *outputSearch) found(tail string) (bool, string) {
	s.end()
	<-s.done
	if !s.gaveUp.Load() {
		return s.hit, ""
	}
	return matchText(s.re, strings.NewReader(tail)), ", and not all of the output was looked at: the search is slower than the command"
}

// matchText looks for re in the lines of r, a file or an output.
func matchText(re *regexp.Regexp, r io.Reader) bool {
	return re.MatchReader(&outputRunes{r: bufio.NewReaderSize(r, 1<<16), lines: true, begun: asksForMark(re)})
}

// namesCR tells how a file is read for a pattern that names a carriage return:
// as it is too, or only as it is ("[^\r]\n" asks for a line end without one).
// "[^\r\n]" and "[^\r]*" are just the rest of a line.
func namesCR(re *regexp.Regexp) (too, only bool) {
	pattern := strings.NewReplacer(`\\`, "", `[^\r\n]`, "", `[^\n\r]`, "").Replace(re.String())
	return namedCR.MatchString(pattern), withoutCR.MatchString(pattern)
}

var withoutCR = regexp.MustCompile(`\[\^\\r\]($|[^*+{])|\\A\[\^\\r\][*+]\\[Zz]`)

var namedCR = regexp.MustCompile(`\r|\\r|\\x0[dD]`)

const byteOrderMark = '\uFEFF'

// asksForMark: the pattern itself names the byte order mark.
func asksForMark(re *regexp.Regexp) bool {
	return strings.Contains(strings.ToLower(re.String()), "feff") || strings.ContainsRune(re.String(), byteOrderMark)
}

// outputRunes reads text as Python does: with lines every line end is "\n", and
// one replacement character stands for each cut-off or wrong UTF-8 sequence. A
// byte order mark in front of the text is left out (Excel and PowerShell write
// one), unless begun is set before the first read.
type outputRunes struct {
	r            *bufio.Reader
	lines, begun bool
}

func (o *outputRunes) ReadRune() (rune, int, error) {
	c, size, err := o.r.ReadRune()
	if c == byteOrderMark && !o.begun && err == nil {
		c, size, err = o.r.ReadRune()
	}
	o.begun = true
	if err != nil {
		return c, size, err
	}
	if c == '\r' && o.lines {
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
