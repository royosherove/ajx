package util

import (
	"bytes"
	"errors"
	"io"
	"net"
	"os"
	"sync"
	"syscall"
	"time"
)

// recording is the file for what a worker prints. What a full disk does not take
// waits in memory and is tried again. What is lost in the end is counted: a
// recording with a hole must never pass for a whole one.
type recording struct {
	file *os.File
	room string // the folder whose room (KeepRoom) must not go to what waits here

	mu      sync.Mutex
	size    int64 // whole lines only once a write failed: half a record is cut off again
	waiting []byte
	tried   time.Time  // the last write that failed; zero when none did since
	lines   int        // lost
	err     error      // why
	note    streamNote // of the worker's own words
}

// waitingBytes is how much may wait for the disk. Tests lower it.
var waitingBytes = 16 << 20

func (r *recording) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.note.said != nil {
		r.note.said.add(p)
	}
	r.waiting = append(r.waiting, p...)
	if r.tried.IsZero() || time.Since(r.tried) > 200*time.Millisecond || len(r.waiting) > waitingBytes {
		r.flush()
	}
	if len(r.waiting) > waitingBytes {
		r.drop()
	}
	return len(p), nil
}

func (r *recording) flush() {
	if !r.tried.IsZero() && r.room != "" {
		if err := KeepRoom(r.room, true); err != nil {
			r.tried, r.err = time.Now(), err
			return
		}
	}
	n, err := r.file.WriteAt(r.waiting, r.size)
	if err != nil {
		n = bytes.LastIndexByte(r.waiting[:n], '\n') + 1
		_ = r.file.Truncate(r.size + int64(n))
		r.note.add(r.waiting[:n])
		r.size, r.waiting = r.size+int64(n), r.waiting[n:]
		r.tried, r.err = time.Now(), err
		return
	}
	r.size += int64(n)
	r.note.add(r.waiting)
	r.waiting, r.tried = r.waiting[:0], time.Time{}
}

func (r *recording) drop() {
	r.lines += max(bytes.Count(r.waiting, []byte("\n")), 1)
	r.waiting = nil
}

// end closes the file: how many lines it lacks, and why. No error: it is whole.
func (r *recording) end() (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.file == nil {
		return 0, nil
	}
	if len(r.waiting) > 0 {
		r.flush()
	}
	if len(r.waiting) > 0 {
		r.drop()
	}
	if r.note.said != nil {
		r.note.said.flush()
	}
	r.note.add(nil) // a full disk can have refused this line
	printedAll(r.file)
	err := r.file.Close()
	if r.lines > 0 {
		err = r.err
	}
	return r.lines, err
}

// outputLost is what a stage's record says when a recording is not whole, else nil.
func outputLost(stdout, stderr *recording) any {
	lines, err := stdout.end()
	errLines, errErr := 0, error(nil)
	if stderr != nil {
		errLines, errErr = stderr.end()
	}
	printedAll(stdout.note.file) // both write into it
	_ = stdout.note.file.Close()
	if err == nil {
		err = errErr
	}
	if err == nil {
		return nil
	}
	reason := err.Error()
	var no syscall.Errno
	if errors.As(err, &no) {
		reason = no.Error()
	}
	return M{"stdout_lines": int64(lines), "stderr_lines": int64(errLines), "error": reason}
}

// capture records one output of a recorded worker while its stage runs. Every
// chunk is read and recorded in one step under mu, so when finish finds the
// pipe empty, all that was written is recorded.
type capture struct {
	pipe  *os.File
	raw   syscall.RawConn
	out   io.Writer
	lines bool // {"at": ts, "line": raw} records; else the bytes as they are
	done  chan struct{}

	mu   sync.Mutex
	rest []byte // the start of a line that has no end yet
	over bool   // the stage ended: what still comes is read and thrown away
	left int    // after workerEnded: how much more is recorded
	full chan struct{}
}

// leftBytes is what is recorded of an output after the worker's own end, while
// its children get a moment to finish. A server that floods must not fill the
// disk or the memory in that time. Tests lower it.
var leftBytes = 64 << 20

// lateErrors is how long the error output is waited for when it alone is still
// held: a filter behind the worker's stderr can lag. A server that only holds
// its stderr costs the stage no more than this.
const lateErrors = 300 * time.Millisecond

func (c *capture) workerEnded() {
	c.mu.Lock()
	c.left = leftBytes
	c.mu.Unlock()
}

func newCapture(pipe *os.File, out io.Writer, lines bool) (*capture, error) {
	raw, err := pipe.SyscallConn()
	if err != nil {
		return nil, err
	}
	c := &capture{pipe: pipe, raw: raw, out: out, lines: lines, done: make(chan struct{}), full: make(chan struct{})}
	go c.read()
	return c, nil
}

// next reads what is there. again: nothing now; end: no writer is left. The caller holds mu.
func (c *capture) next(fd uintptr, buf []byte) (n int, again, end bool) {
	for {
		n, err := syscall.Read(int(fd), buf)
		if err == syscall.EINTR {
			continue
		}
		if err == syscall.EAGAIN {
			return 0, true, false
		}
		if n <= 0 || err != nil {
			c.last()
			return 0, false, true
		}
		c.take(buf[:n])
		if c.left > 0 && !c.over {
			if c.left -= n; c.left <= 0 {
				c.last()
				c.over = true
				close(c.full)
			}
		}
		return n, false, false
	}
}

func (c *capture) take(p []byte) {
	if c.over {
		return
	}
	if !c.lines {
		_, _ = c.out.Write(p)
		return
	}
	for {
		i := bytes.IndexByte(p, '\n')
		if i < 0 {
			c.rest = append(c.rest, p...)
			return
		}
		c.record(append(c.rest, p[:i]...))
		c.rest, p = nil, p[i+1:]
	}
}

func (c *capture) record(line []byte) {
	_, _ = io.WriteString(c.out, Compact(M{"at": Now(), "line": string(line)})+"\n")
}

// last records a last line that got no end.
func (c *capture) last() {
	if !c.over && len(c.rest) > 0 {
		c.record(c.rest)
	}
	c.rest = nil
}

// read goes on until no writer is left: a server the worker left must not end
// with a broken pipe while the checks still need it.
func (c *capture) read() {
	defer close(c.done)
	defer c.pipe.Close()
	buf := make([]byte, 1<<16)
	for end := false; !end; {
		err := c.raw.Read(func(fd uintptr) (ready bool) {
			c.mu.Lock()
			defer c.mu.Unlock()
			var again bool
			_, again, end = c.next(fd, buf)
			return !again
		})
		if err != nil {
			return
		}
	}
}

// finish ends the recording: first what is already in the pipe, also a line
// without an end. It does not wait for a writer that is left.
func (c *capture) finish() {
	c.mu.Lock()
	defer c.mu.Unlock()
	buf := make([]byte, 1<<16)
	_ = c.raw.Control(func(fd uintptr) {
		for got := 0; got < PipeBytes; { // one that never stops writing must not hold the stage
			n, again, end := c.next(fd, buf)
			if again || end {
				return
			}
			got += n
		}
	})
	c.last()
	c.over = true
}

// handOver gives the read end to the worker's owner too: it reads on when this
// ajx is gone (`--stages prepare,execute`, and the checks later).
func (c *capture) handOver(owner *net.UnixConn) {
	select {
	case <-c.done:
		return
	default:
	}
	_ = owner.SetDeadline(time.Now().Add(2 * time.Second))
	sent := false
	_ = c.raw.Control(func(fd uintptr) {
		_, _, err := owner.WriteMsgUnix([]byte{1}, syscall.UnixRights(int(fd)), nil)
		sent = err == nil
	})
	if sent {
		_, _ = owner.Read(make([]byte, 1)) // it holds the end now, so this ajx may go
	}
}

// socketPair is a private line for handOver: this side, and the owner's.
func socketPair() (*net.UnixConn, *os.File, error) {
	syscall.ForkLock.RLock()
	fds, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
	if err == nil {
		syscall.CloseOnExec(fds[0])
		syscall.CloseOnExec(fds[1])
	}
	syscall.ForkLock.RUnlock()
	if err != nil {
		return nil, nil, err
	}
	mine, its := os.NewFile(uintptr(fds[0]), "owner"), os.NewFile(uintptr(fds[1]), "ajx")
	defer mine.Close() // FileConn has a copy
	conn, err := net.FileConn(mine)
	if err != nil {
		its.Close()
		return nil, nil, err
	}
	return conn.(*net.UnixConn), its, nil
}

// readOn is the owner's side of handOver: every pipe it is given is read until
// no writer is left, and nothing is kept.
func (f *family) readOn(line *os.File) {
	defer line.Close()
	conn, err := net.FileConn(line)
	if err != nil {
		return
	}
	defer conn.Close()
	unix, ok := conn.(*net.UnixConn)
	if !ok {
		return
	}
	data, control := make([]byte, 1), make([]byte, syscall.CmsgSpace(4))
	for {
		n, size, _, _, err := unix.ReadMsgUnix(data, control)
		if err != nil || n == 0 {
			return
		}
		messages, _ := syscall.ParseSocketControlMessage(control[:size])
		for i := range messages {
			fds, _ := syscall.ParseUnixRights(&messages[i])
			for _, fd := range fds {
				syscall.CloseOnExec(fd)
				f.reading.Add(1)
				go func() {
					defer f.reading.Add(-1)
					pipe := os.NewFile(uintptr(fd), "worker output")
					_, _ = io.Copy(io.Discard, pipe)
					pipe.Close()
				}()
			}
		}
		if _, err := unix.Write([]byte{1}); err != nil && !errors.Is(err, syscall.EINTR) {
			return
		}
	}
}
