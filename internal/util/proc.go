package util

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// ErrInterrupted reports that a stage was cancelled (SIGINT/SIGTERM/SIGHUP).
// It plays the role of Python's KeyboardInterrupt: callers clean up and
// propagate it; the CLI exits 130.
var ErrInterrupted = errors.New("interrupted")

// Interrupted reports whether err is (or wraps) ErrInterrupted or a context cancellation.
func Interrupted(err error) bool {
	return errors.Is(err, ErrInterrupted) || errors.Is(err, context.Canceled)
}

func killpg(pid int, sig syscall.Signal) {
	if pid > 0 {
		_ = syscall.Kill(-pid, sig)
	}
}

// KillGroup sends SIGTERM, waits a second, then SIGKILL to a process group
// left behind by a worker (dev servers, watchers).
func KillGroup(pid int) {
	killpg(pid, syscall.SIGTERM)
	time.Sleep(time.Second)
	killpg(pid, syscall.SIGKILL)
}

// PidAlive reports whether a process with pid exists (signal 0).
func PidAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

// ExitCode converts a finished process state to Python's returncode
// convention: negative signal number when killed by a signal.
func ExitCode(ps *os.ProcessState) int {
	if ps == nil {
		return -1
	}
	if ws, ok := ps.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
		return -int(ws.Signal())
	}
	return ps.ExitCode()
}

// StreamOpts configures RunStreaming.
type StreamOpts struct {
	Env       map[string]string // full child environment (nil = inherit)
	StdinData *string           // nil: stdin is /dev/null
	Grace     time.Duration     // default 3s
	// ReapAfterExit kills the process group after a normal exit so leftovers
	// do not outlive the stage. execute passes false so a server the agent
	// started is still up for verification; the runner reaps it afterwards.
	ReapAfterExit bool
}

// RunStreaming runs argv in its own process group (session), stamping each
// stdout line with its arrival time as {"at": ts, "line": raw} records in
// outPath; stderr goes to errPath. On timeout the whole group gets SIGTERM,
// then SIGKILL after 5s. Cancelling ctx kills the group and returns
// ErrInterrupted (with the partial record). Returns
// M{exit_code, timed_out, pid, started_at, stopped_at}.
func RunStreaming(ctx context.Context, argv []string, cwd, outPath, errPath string, timeout time.Duration, o StreamOpts) (M, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if record, ok := ctx.Value(processRecordKey{}).(string); ok {
		return runRecordedStreaming(ctx, record, argv, cwd, outPath, errPath, timeout, o)
	}
	if o.Grace == 0 {
		o.Grace = 3 * time.Second
	}
	if len(argv) == 0 {
		return nil, fmt.Errorf("empty argv")
	}
	started := Now()
	if err := os.MkdirAll(filepath.Dir(outPath), 0o755); err != nil {
		return nil, err
	}
	out, err := os.Create(outPath)
	if err != nil {
		return nil, err
	}
	defer out.Close()
	errf, err := os.Create(errPath)
	if err != nil {
		return nil, err
	}
	defer errf.Close()

	pr, pw, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir = cwd
	if o.Env != nil {
		cmd.Env = EnvList(o.Env)
	}
	cmd.Stdout = pw
	cmd.Stderr = errf
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	var stdin io.WriteCloser
	if o.StdinData != nil {
		stdin, err = cmd.StdinPipe()
		if err != nil {
			pr.Close()
			pw.Close()
			return nil, err
		}
	}
	if err := cmd.Start(); err != nil {
		pr.Close()
		pw.Close()
		return nil, err
	}
	pw.Close()
	pid := cmd.Process.Pid

	readerDone := make(chan struct{})
	go func() {
		defer close(readerDone)
		r := bufio.NewReaderSize(pr, 1<<16)
		for {
			line, err := r.ReadString('\n')
			if len(line) > 0 {
				_, _ = out.WriteString(Compact(M{"at": Now(), "line": trimNewline(line)}) + "\n")
			}
			if err != nil {
				return
			}
		}
	}()
	if stdin != nil {
		data := *o.StdinData
		go func() {
			_, _ = io.WriteString(stdin, data)
			_ = stdin.Close()
		}()
	}

	var timedOut bool
	var timedMu sync.Mutex
	gone := make(chan struct{})
	var timer *time.Timer
	if timeout > 0 {
		timer = time.AfterFunc(timeout, func() {
			timedMu.Lock()
			timedOut = true
			timedMu.Unlock()
			killpg(pid, syscall.SIGTERM)
			select {
			case <-gone: // once it is collected, its number can belong to anybody
			case <-time.After(5 * time.Second):
				killpg(pid, syscall.SIGKILL)
			}
		})
	}
	waitDone := make(chan error, 1)
	go func() {
		err := cmd.Wait()
		close(gone)
		timedMu.Lock()
		if timedOut {
			killpg(pid, syscall.SIGKILL) // what is left of its group, at once
		}
		timedMu.Unlock()
		waitDone <- err
	}()

	var interrupted bool
	select {
	case <-waitDone:
	case <-ctx.Done():
		interrupted = true
		killpg(pid, syscall.SIGTERM)
		killpg(pid, syscall.SIGKILL)
		<-waitDone
	}
	if timer != nil {
		timer.Stop()
	}
	join := func(d time.Duration) bool {
		select {
		case <-readerDone:
			return true
		case <-time.After(d):
			return false
		}
	}
	if !interrupted {
		// The pipe stays open while grandchildren hold it; give them a moment,
		// then reap (or leave them for the runner when survivors are wanted).
		if !join(o.Grace) && o.ReapAfterExit {
			killpg(pid, syscall.SIGTERM)
			if !join(o.Grace) {
				killpg(pid, syscall.SIGKILL)
				join(o.Grace)
			}
		} else if o.ReapAfterExit {
			killpg(pid, syscall.SIGTERM)
		}
	} else {
		join(o.Grace)
	}
	pr.Close()
	lastWrite(readerDone)

	timedMu.Lock()
	to := timedOut
	timedMu.Unlock()
	res := M{"exit_code": int64(ExitCode(cmd.ProcessState)), "timed_out": to, "pid": int64(pid),
		"started_at": started, "stopped_at": Now()}
	if interrupted {
		return res, ErrInterrupted
	}
	return res, nil
}

// lastWrite waits for a reader whose pipe is closed: it still records what it
// has, a line without an end included. A last line of hundreds of megabytes can
// take longer; it is then left out.
func lastWrite(readerDone <-chan struct{}) {
	select {
	case <-readerDone:
	case <-time.After(2 * time.Second):
	}
}

func trimNewline(s string) string {
	if n := len(s); n > 0 && s[n-1] == '\n' {
		return s[:n-1]
	}
	return s
}

// ShellOpts configures RunShell.
type ShellOpts struct {
	Env   map[string]string // full environment (nil = inherit)
	Shell string            // default /bin/sh
	// Watch is given every piece of the standard output (the result holds
	// only its end). It must not fail.
	Watch io.Writer
	// Left is given what the command left running in its process group, for
	// the caller to stop. Without it that is not signalled.
	Left func(*Leftover)
}

// tailWriter keeps enough bytes for the last chars characters of an output.
type tailWriter struct {
	mu   sync.Mutex
	size int
	data []byte
	also *Watcher
	auth AuthScan
}

func newTail(chars int, also io.Writer) *tailWriter {
	return &tailWriter{size: 4*chars + 4, also: &Watcher{W: also}}
}

// Watcher passes an output on to W (nil: to nobody) and counts how long that
// kept the command waiting: that is not the command's time.
type Watcher struct {
	W      io.Writer
	mu     sync.Mutex
	count  int
	since  time.Time
	waited time.Duration
}

func (w *Watcher) Write(p []byte) (int, error) {
	if w.W == nil {
		return len(p), nil
	}
	w.mu.Lock()
	w.since = time.Now()
	w.count += len(p)
	w.mu.Unlock()
	_, _ = w.W.Write(p)
	w.mu.Lock()
	w.waited += time.Since(w.since)
	w.since = time.Time{}
	w.mu.Unlock()
	return len(p), nil
}

func (w *Watcher) state() (blocked time.Duration, count int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.since.IsZero() {
		return w.waited, w.count
	}
	return w.waited + time.Since(w.since), w.count
}

// PipeBytes is more than an ended command can have left in its pipe.
const PipeBytes = 1 << 18

// After is time.After(limit) without the time spent in W. After most more
// bytes that time counts too (0: never, -1: from the start). stop frees it.
func (w *Watcher) After(limit time.Duration, most int) (over <-chan struct{}, stop func()) {
	ch, quit := make(chan struct{}), make(chan struct{})
	end := time.Now().Add(limit)
	waited, begun := w.state()
	go func() {
		var extra time.Duration
		for {
			if blocked, count := w.state(); most == 0 || count-begun <= most {
				extra = blocked - waited
			}
			left := time.Until(end.Add(extra))
			if left <= 0 {
				close(ch)
				return
			}
			select {
			case <-time.After(min(left, 100*time.Millisecond)):
			case <-quit:
				return
			}
		}
	}()
	return ch, func() { close(quit) }
}

func (t *tailWriter) Write(p []byte) (int, error) {
	t.mu.Lock()
	t.data = append(t.data, p...)
	if len(t.data) > 2*t.size {
		t.data = append([]byte(nil), t.data[len(t.data)-t.size:]...)
	}
	t.mu.Unlock()
	_, _ = t.auth.Write(p)
	return t.also.Write(p)
}

func (t *tailWriter) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return toValidUTF8(string(t.data))
}

// Leftover is what an ended command left running in the process group ajx
// made for it. The shell is collected, so its pid, the group's id, is the
// command's only while the group has a member. This looks five times a second,
// and an empty group is never signalled again. As long as it runs, its output
// is read (a server that logs must not end with a broken pipe); only a tail
// is kept.
type Leftover struct {
	pid   int
	mu    sync.Mutex
	empty bool
	over  bool
	pipes []*os.File
}

func (l *Leftover) alive() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	// EPERM: macOS says this of a group whose processes have all ended.
	if !l.empty && errors.Is(syscall.Kill(-l.pid, 0), syscall.ESRCH) {
		l.empty = true
	}
	return !l.empty
}

func (l *Leftover) signal(sig syscall.Signal) {
	if l.alive() {
		killpg(l.pid, sig)
	}
}

// end closes the output: a child in another session that still writes gets a
// broken pipe, and nothing is read for it.
func (l *Leftover) end() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.over = true
	for _, f := range l.pipes {
		_ = f.Close()
	}
}

func (l *Leftover) watch() {
	for {
		time.Sleep(200 * time.Millisecond)
		l.mu.Lock()
		over := l.over
		l.mu.Unlock()
		if over {
			return
		}
		if !l.alive() {
			l.end()
			return
		}
	}
}

func (l *Leftover) gone(within time.Duration) {
	for end := time.Now().Add(within); l.alive() && time.Now().Before(end); {
		time.Sleep(50 * time.Millisecond)
	}
}

// Stop ends the group: TERM, and KILL for what is left after two seconds.
func (l *Leftover) Stop() {
	l.signal(syscall.SIGTERM)
	l.gone(2 * time.Second)
	if l.alive() {
		l.signal(syscall.SIGKILL)
		l.gone(time.Second)
	}
	l.end()
}

// RunShell runs `<shell> -c cmd` non-interactively (stdin /dev/null) in its
// own process group, keeping output tails (stdout 8000, stderr 4000 chars).
// The values that NoteSecret has are taken out of both.
// A timeout kills the group and records exit_code nil and timed_out true.
// Otherwise the answer is the command's own exit code: a background child that
// keeps the output open holds it for at most 5 seconds, and stays (see
// ShellOpts.Left).
// Returns M{cmd, exit_code, timed_out, stdout, stderr, started_at, stopped_at}, and
// AuthSeen when an output held a credential error anywhere (AuthErrorsOf).
func RunShell(ctx context.Context, command, cwd string, timeout time.Duration, o ShellOpts) M {
	if ctx == nil {
		ctx = context.Background()
	}
	if timeout <= 0 {
		timeout = 600 * time.Second
	}
	shell := o.Shell
	if shell == "" {
		shell = "/bin/sh"
	}
	started := Now()
	cmd := exec.Command(shell, "-c", command)
	cmd.Dir = cwd
	if o.Env != nil {
		cmd.Env = EnvList(o.Env)
	}
	cmd.Stdin = nil
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	res := M{"cmd": command, "exit_code": nil, "timed_out": false, "stdout": "", "stderr": "",
		"started_at": started}
	tails := []*tailWriter{newTail(8000, o.Watch), newTail(4000, nil)}
	var reads, writes []*os.File
	closeAll := func(files []*os.File) {
		for _, f := range files {
			_ = f.Close()
		}
	}
	var err error
	for range tails {
		var r, w *os.File
		if r, w, err = os.Pipe(); err != nil {
			break
		}
		reads, writes = append(reads, r), append(writes, w)
	}
	if err == nil {
		cmd.Stdout, cmd.Stderr = writes[0], writes[1]
		err = cmd.Start()
	}
	closeAll(writes)
	if err != nil {
		closeAll(reads)
		res["stderr"] = fmt.Sprintf("%T: %v", err, err)
		if pe, ok := err.(*os.PathError); ok {
			res["stderr"] = "FileNotFoundError: " + pe.Error()
		}
		res["stopped_at"] = Now()
		return res
	}
	closed, stdoutClosed := make(chan struct{}), make(chan struct{})
	var readers sync.WaitGroup
	for i, f := range reads {
		readers.Add(1)
		go func(w io.Writer, f *os.File) {
			defer readers.Done()
			_, _ = io.Copy(w, f)
			if i == 0 {
				close(stdoutClosed)
			}
		}(tails[i], f)
	}
	go func() { readers.Wait(); close(closed) }()
	rest := &Leftover{pid: cmd.Process.Pid, pipes: reads}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	var interrupted, held bool
	timeUp, stopClock := tails[0].also.After(timeout, 0)
	defer stopClock()
	select {
	case <-done:
		res["exit_code"] = int64(ExitCode(cmd.ProcessState))
		// A child it left can hold the output open.
		limit, stopLimit := tails[0].also.After(5*time.Second, PipeBytes)
		defer stopLimit()
		tick := time.NewTicker(100 * time.Millisecond)
		for waiting := true; waiting; {
			select {
			case <-closed:
				waiting = false
			case <-tick.C:
				rest.alive()
			case <-limit:
				held, waiting = true, false
				select {
				case <-stdoutClosed:
				default:
					// Said only when it happened: the standard output was still open.
					res["output_held_open"] = true
				}
			case <-ctx.Done():
				interrupted, waiting = true, false
				rest.signal(syscall.SIGTERM)
				rest.signal(syscall.SIGKILL)
			}
		}
		tick.Stop()
	case <-timeUp:
		killpg(cmd.Process.Pid, syscall.SIGKILL)
		<-done
		res["timed_out"] = true
	case <-ctx.Done():
		interrupted = true
		killpg(cmd.Process.Pid, syscall.SIGTERM)
		killpg(cmd.Process.Pid, syscall.SIGKILL)
		<-done
	}
	if !interrupted && res["timed_out"] == false && (held || o.Left != nil) && rest.alive() {
		go rest.watch()
		if o.Left != nil {
			o.Left(rest)
		}
	} else {
		if held {
			rest.end()
		}
		// Do not wait forever for a child in another session.
		select {
		case <-closed:
		case <-time.After(5 * time.Second):
		}
		rest.end()
	}
	res["stdout"] = HideTail(tails[0].String(), 8000)
	res["stderr"] = HideTail(tails[1].String(), 4000)
	NoteAuthLines(res, &tails[0].auth, &tails[1].auth)
	res["stopped_at"] = Now()
	if interrupted {
		res["interrupted"] = true
	}
	return res
}

func toValidUTF8(s string) string { return string(bytes.ToValidUTF8([]byte(s), []byte("�"))) }

// Which finds an executable on PATH ("" when absent).
func Which(binary string) string {
	if binary == "" {
		return ""
	}
	p, err := exec.LookPath(binary)
	if err != nil {
		return ""
	}
	return p
}

// WhichIn finds an executable using the PATH of env (nil = caller's PATH).
func WhichIn(binary string, env map[string]string) string {
	if env == nil {
		return Which(binary)
	}
	if filepath.IsAbs(binary) {
		if st, err := os.Stat(binary); err == nil && !st.IsDir() && st.Mode()&0o111 != 0 {
			return binary
		}
		return ""
	}
	for _, dir := range filepath.SplitList(env["PATH"]) {
		if dir == "" {
			continue
		}
		p := filepath.Join(dir, binary)
		if st, err := os.Stat(p); err == nil && !st.IsDir() && st.Mode()&0o111 != 0 {
			return p
		}
	}
	return ""
}

// OwnGroup starts cmd (from exec.CommandContext) in a session of its own, as
// RunShell does (a background group of our terminal would hang on /dev/tty),
// and makes its context, a stop or a time limit, end that whole group:
// the program's children go with it.
func OwnGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.Cancel = func() error {
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if err == syscall.ESRCH {
			return os.ErrProcessDone
		}
		return err
	}
}

// Output runs argv with a timeout and returns combined stdout (or stderr when
// stdout is empty), trimmed, and the error. A cancelled ctx ends the program
// and its children (nil: only the time limit does).
func Output(ctx context.Context, argv []string, timeout time.Duration, env map[string]string) (string, error) {
	if len(argv) == 0 {
		return "", fmt.Errorf("empty argv")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	OwnGroup(cmd)
	if env != nil {
		cmd.Env = EnvList(env)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	text := stdout.String()
	if text == "" {
		text = stderr.String()
	}
	return string(bytes.TrimSpace([]byte(toValidUTF8(text)))), err
}

// Recorded workers use a private control socket and a live session leader.
// Recovery never sends a signal to a PID read from disk: the authenticated
// leader signals its own group. This avoids the check-then-kill PID reuse race.
// The leader remains alive after the task exits so task-created servers can be
// verified, then stopped at teardown (family.go says how). An unavailable leader with live group
// members is an explicit, recoverable uncertainty, not permission to signal.
type processRecordKey struct{}

func WithProcessRecord(ctx context.Context, path string) context.Context {
	return context.WithValue(ctx, processRecordKey{}, path)
}

type ProcessRecord struct {
	Version int    `json:"version"`
	PID     int    `json:"pid"`
	Host    string `json:"host"`
	Token   string `json:"token"`
	Socket  string `json:"socket"`
	Stopped bool   `json:"stopped"`
	// Descendants is "none" when the owner had the system's word that no
	// process of the worker is left, else "unproven".
	Descendants string `json:"descendants,omitempty"`
	// Left names what ajx saw still running then and does not end itself.
	Left []string `json:"left,omitempty"`
	// LeftAt is when that was (Unix time).
	LeftAt int64 `json:"left_at,omitempty"`
}

type processReply struct {
	PID   int    `json:"pid"`
	Left  []int  `json:"left,omitempty"` // what the last stop could not end
	Error string `json:"error,omitempty"`
}

type processIdentityError struct{ message string }

func (e *processIdentityError) Error() string { return e.message }

type processResult struct {
	ExitCode  int    `json:"exit_code"`
	PID       int    `json:"worker_pid"`
	StartedAt string `json:"started_at"`
	StoppedAt string `json:"stopped_at"`
	Error     string `json:"error,omitempty"`
}

const processGuardArg = "__ajx_owned_process_v1"
const processGuardEnv = "_AJX_OWNED_PROCESS_GUARD"
const processHand = 3 // the owner's descriptor for capture.handOver

// This private helper mode works in the native CLI and in Go test binaries.
// No shell is used to encode worker argv, environment, or standard input.
func init() {
	if mode := os.Getenv(processGuardEnv); len(os.Args) >= 5 && os.Args[1] == processGuardArg && mode != "" {
		os.Unsetenv(processGuardEnv)
		serveRecordedProcess(os.Args[2], os.Args[3], os.Args[4:], mode == "follow")
		os.Exit(1)
	}
}

func writeProcessJSON(path string, value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".process-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(append(data, '\n')); err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if err = os.Rename(f.Name(), path); err != nil {
		return err
	}
	d, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

func readProcessJSON(path string, value any) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, value)
}

// launches are the workers this process started, by the path of their record.
// The report folder, and the record in it, can be removed, renamed or replaced
// during a run (`git clean -fdx`): that must not make ajx forget its worker.
var launches sync.Map

// readLaunch is the launch record at path; the one in memory when the file is
// gone or belongs to another launch.
func readLaunch(path string) (ProcessRecord, error) {
	var rec ProcessRecord
	err := readProcessJSON(path, &rec)
	if known, ok := launches.Load(path); ok {
		if known := known.(ProcessRecord); err != nil || rec.Token != known.Token {
			return known, nil
		}
	}
	return rec, err
}

// writeLaunch updates the record. For a worker of this process the memory
// counts: a file that cannot be written does not stop a stop.
func writeLaunch(path string, rec ProcessRecord) error {
	known, ok := launches.Load(path)
	if !ok || known.(ProcessRecord).Token != rec.Token {
		return writeProcessJSON(path, rec)
	}
	launches.Store(path, rec)
	_ = os.MkdirAll(filepath.Dir(path), 0o755)
	_ = writeProcessJSON(path, rec)
	return nil
}

// Launched reports whether a worker was launched for this record.
func Launched(path string) bool {
	if _, ok := launches.Load(path); ok {
		return true
	}
	_, err := os.Lstat(path)
	return !errors.Is(err, os.ErrNotExist)
}

func processCall(rec ProcessRecord, action string) (processReply, error) {
	return processCallUntil(rec, action, time.Now().Add(2*time.Second))
}

func processCallUntil(rec ProcessRecord, action string, deadline time.Time) (processReply, error) {
	return processSend(rec, map[string]string{"action": action}, deadline)
}

func processSend(rec ProcessRecord, message map[string]string, deadline time.Time) (processReply, error) {
	message["token"] = rec.Token
	var reply processReply
	remaining := time.Until(deadline)
	if remaining <= 0 {
		return reply, context.DeadlineExceeded
	}
	c, err := net.DialTimeout("unix", rec.Socket, min(300*time.Millisecond, remaining))
	if err != nil {
		return reply, err
	}
	defer c.Close()
	if perCall := time.Now().Add(2 * time.Second); perCall.Before(deadline) {
		deadline = perCall
	}
	_ = c.SetDeadline(deadline)
	if err = json.NewEncoder(c).Encode(message); err != nil {
		return reply, err
	}
	if err = json.NewDecoder(c).Decode(&reply); err != nil {
		return reply, err
	}
	if reply.Error != "" {
		return reply, &processIdentityError{reply.Error}
	}
	if reply.PID <= 1 || (rec.PID != 0 && reply.PID != rec.PID) {
		return reply, &processIdentityError{"worker control identity does not match its launch record"}
	}
	return reply, nil
}

// What RecordedWorker answers.
const (
	WorkerRuns       = "runs"
	WorkerChildRuns  = "child_runs" // the worker itself ended, a process it started has not
	WorkerHasEnded   = "ended"
	WorkerNotCertain = "unknown"
)

// RecordedWorker says whether the worker of a launch record still runs, and
// the pid of its owner. It only looks: it signals nothing and writes nothing.
// A process that merely has the recorded pid is "unknown", never "runs".
func RecordedWorker(path string) (string, int) {
	var rec ProcessRecord
	if readProcessJSON(path, &rec) != nil || rec.Version != 1 || rec.PID < 0 || rec.PID == 1 || len(rec.Token) != 64 || filepath.Base(rec.Socket) != "control.sock" {
		return WorkerNotCertain, 0
	}
	if rec.Stopped || rec.lastWord() {
		return WorkerHasEnded, 0
	}
	if reply, err := processCall(rec, "status"); err == nil {
		if _, err := os.Stat(filepath.Join(filepath.Dir(rec.Socket), "result.json")); err == nil {
			return WorkerChildRuns, reply.PID
		}
		return WorkerRuns, reply.PID
	}
	if host, err := os.Hostname(); err == nil && rec.Host == host && rec.PID > 1 {
		if active, err := ProcessGroupActive(rec.PID); err == nil && !active {
			return WorkerHasEnded, 0
		}
	}
	return WorkerNotCertain, 0
}

// StopRecordedProcess asks the recorded owner to end the worker and every
// process it started, and waits until no live group member remains.
// RecordedFamilyEnded then says whether that is proven. Missing identity or a lost owner with live
// descendants fails closed, without signaling any potentially reused PID.
func StopRecordedProcess(path string) error { return stopRecordedProcess(path, familyAsk) }

// stopRecordedProcess: ask is the time from TERM to KILL.
func stopRecordedProcess(path string, ask time.Duration) error {
	rec, err := readLaunch(path)
	if err != nil {
		return fmt.Errorf("cannot read worker launch identity: %w", err)
	}
	if rec.Version != 1 || rec.PID < 0 || rec.PID == 1 || len(rec.Token) != 64 || filepath.Base(rec.Socket) != "control.sock" {
		return errors.New("invalid worker launch identity")
	}
	if rec.Stopped {
		return nil
	}
	// The owner's last word counts whatever this machine is called now, and
	// whoever has its pid.
	if rec.lastWord() {
		rec.Stopped = true
		if err := writeLaunch(path, rec); err != nil {
			return err
		}
		removeProcessControl(rec)
		return nil
	}
	host, err := os.Hostname()
	if err != nil || host == "" || rec.Host != host {
		// A machine can get a new name: an owner that answers with our token
		// is here all the same.
		_, err = processCall(rec, "status")
	}
	if err != nil || host == "" {
		return errors.New("worker launch host is missing or differs from this host; cleanup is unconfirmed. " +
			wayOut(path, "If that machine or container is gone"))
	}
	// A durable PID can precede the owner's listening socket. Cancellation
	// during that window must wait for authenticated control, not abandon a
	// live owner after one failed connection. Never fall back to PID signals.
	deadline := time.Now().Add(5 * time.Second)
	authenticated, stopRequested := false, false
	for {
		if !stopRequested {
			reply, contactErr := processCallUntil(rec, "status", deadline)
			var identityErr *processIdentityError
			if errors.As(contactErr, &identityErr) {
				return contactErr
			}
			if contactErr == nil {
				authenticated = true
				if rec.PID == 0 {
					rec.PID = reply.PID
					// Preserve recovered identity before the stop request:
					// this coordinator can also die during recovery.
					if err := writeLaunch(path, rec); err != nil {
						return err
					}
				}
				_, stopErr := processSend(rec, map[string]string{"action": "stop", "ask": fmt.Sprint(ask.Seconds())}, deadline)
				if errors.As(stopErr, &identityErr) {
					return stopErr
				}
				if stopErr == nil {
					stopRequested = true
					deadline = time.Now().Add(ask + familyForce + 4*time.Second)
				}
			}
		}
		if rec.PID > 1 {
			active, err := ProcessGroupActive(rec.PID)
			if err != nil {
				return err
			}
			if !active {
				rec.Stopped, rec.Descendants = true, "unproven"
				told := rec.lastWord()
				if err := writeLaunch(path, rec); err != nil {
					return err
				}
				// A stale/corrupted record cannot authorize filesystem deletion.
				if authenticated || told {
					removeProcessControl(rec)
				}
				return nil
			}
		}
		if time.Now().After(deadline) {
			if rec.PID <= 1 {
				// The start is granted only after the pid is on record: this
				// worker never ran, and an owner without a grant ends by itself.
				rec.Stopped, rec.Descendants = true, "none"
				return writeLaunch(path, rec)
			}
			if !stopRequested {
				return errors.New("worker owner is unreachable and its group is still active; no process was signaled. " +
					wayOut(path, fmt.Sprintf("If pid %d is not the worker", rec.PID)))
			}
			var left []string
			reply, _ := processCall(rec, "status")
			for _, pid := range reply.Left {
				if pid > 0 {
					left = append(left, strconv.Itoa(pid))
				}
			}
			if left != nil {
				return fmt.Errorf("worker process group did not stop; cleanup is unconfirmed (still running: pid %s)", strings.Join(left, ", "))
			}
			return errors.New("worker process group did not stop; cleanup is unconfirmed")
		}
		time.Sleep(25 * time.Millisecond)
	}
}

func wayOut(path, when string) string {
	return fmt.Sprintf(`%s (a restart, a new container), set "stopped" to true in %s and run again`, when, path)
}

func removeProcessControl(rec ProcessRecord) {
	dir := filepath.Dir(rec.Socket)
	if !strings.HasPrefix(filepath.Base(dir), ".ajx-worker-") {
		return
	}
	st, err := os.Lstat(dir)
	if err != nil || !st.IsDir() || st.Mode().Perm() != 0700 {
		return
	}
	owner, ok := st.Sys().(*syscall.Stat_t)
	if !ok || int(owner.Uid) != os.Geteuid() {
		return
	}
	// Pin the checked directory. Remove only direct children through this
	// descriptor, so a path replacement cannot redirect the unlink operations.
	root, err := os.OpenRoot(dir)
	if err != nil {
		return
	}
	defer root.Close()
	pinned, err := root.Stat(".")
	if err != nil || !os.SameFile(st, pinned) {
		return
	}
	for _, name := range []string{"control.sock", "result.json", "ended.json"} {
		info, err := root.Lstat(name)
		if err != nil || info.Mode()&os.ModeSymlink != 0 {
			continue
		}
		owner, ok := info.Sys().(*syscall.Stat_t)
		if !ok || int(owner.Uid) != os.Geteuid() {
			continue
		}
		if name == "control.sock" && info.Mode()&os.ModeSocket == 0 ||
			name != "control.sock" && !info.Mode().IsRegular() {
			continue
		}
		_ = root.Remove(name)
	}
	// Non-recursive removal cannot erase any unrelated child if the path was
	// changed after validation.
	_ = os.Remove(dir)
}

func serveRecordedProcess(socket, token string, argv []string, follow bool) {
	if len(token) != 64 || len(argv) == 0 {
		return
	}
	// A caught disposition resets to default in the exec'ed worker. The owner
	// itself must outlive what is sent to its group: its own TERM, a worker's `kill 0`.
	sigs := make(chan os.Signal, 8)
	signal.Notify(sigs, syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP, syscall.SIGQUIT, syscall.SIGUSR1, syscall.SIGUSR2, syscall.SIGALRM)
	go func() {
		for range sigs {
		}
	}()
	// Before anything here opens a file: a number 3 that is no socket was not
	// given by ajx, and can be the Go runtime's own.
	var hand *os.File
	var st syscall.Stat_t
	if syscall.Fstat(processHand, &st) == nil && uint32(st.Mode)&syscall.S_IFMT == syscall.S_IFSOCK {
		syscall.CloseOnExec(processHand) // not for the worker
		hand = os.NewFile(processHand, "ajx")
	}
	ln, err := net.Listen("unix", socket)
	if err != nil {
		return
	}
	defer ln.Close()
	pid := os.Getpid()
	control := filepath.Dir(socket)
	kin := newFamily(follow)
	kin.parent = os.Getppid()
	if hand != nil {
		go kin.readOn(hand)
	}
	// If the launching coordinator dies before granting permission, no worker
	// starts and the idle owner cannot remain forever.
	idle := time.AfterFunc(10*time.Second, func() { os.Exit(1) })
	started := false
	for {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		_ = c.SetDeadline(time.Now().Add(2 * time.Second))
		var req map[string]string
		reply := processReply{PID: pid}
		stopNow := false
		if err := json.NewDecoder(c).Decode(&req); err != nil || req["token"] != token {
			reply.Error = "worker control identity rejected"
		} else {
			switch req["action"] {
			case "status":
				reply.Left = kin.left
			case "stop":
				stopNow = true
			case "start":
				if !started && idle.Stop() {
					started = true
					child := exec.Command(argv[0], argv[1:]...)
					child.Stdin, child.Stdout, child.Stderr = os.Stdin, os.Stdout, os.Stderr
					began := Now()
					childEnded := make(chan os.Signal, 1)
					signal.Notify(childEnded, syscall.SIGCHLD)
					if err := kin.start(child); err != nil {
						_ = writeProcessJSON(filepath.Join(control, "result.json"), processResult{ExitCode: -1, StartedAt: began, StoppedAt: Now(), Error: err.Error()})
					} else {
						go kin.watch(childEnded, func() { kin.closeBooks(control, token) })
						go func() {
							code := <-kin.ended // the family collects the worker; exec's Wait must not
							result := processResult{ExitCode: code, PID: child.Process.Pid, StartedAt: began, StoppedAt: Now()}
							for writeProcessJSON(filepath.Join(control, "result.json"), result) != nil {
								time.Sleep(200 * time.Millisecond) // a full disk; ajx waits for this file
							}
						}()
					}
					// The owner must not keep the worker's output pipe open.
					os.Stdin.Close()
					os.Stdout.Close()
					os.Stderr.Close()
				}
			default:
				reply.Error = "unknown worker control action"
			}
		}
		_ = json.NewEncoder(c).Encode(reply)
		c.Close()
		if stopNow {
			idle.Stop()
			ask := familyAsk
			if seconds, err := strconv.ParseFloat(req["ask"], 64); err == nil && seconds > 0 {
				ask = min(time.Duration(seconds*float64(time.Second)), familyAskAtLimit)
			}
			if kin.end(ask) {
				kin.mu.Lock() // watch can come to the same end: one of them writes
				kin.closeBooks(control, token)
			}
			// Something could not be ended: stay reachable, so the next run can try again.
		}
	}
}

func runRecordedStreaming(ctx context.Context, path string, argv []string, cwd, outPath, errPath string, timeout time.Duration, o StreamOpts) (result M, retErr error) {
	if len(argv) == 0 {
		return nil, errors.New("empty argv")
	}
	if _, err := os.Lstat(path); err == nil {
		return nil, errors.New("refusing to replace an existing worker launch record")
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return nil, err
	}
	dir, err := os.MkdirTemp("", ".ajx-worker-")
	if err != nil {
		return nil, err
	}
	// Unix socket paths are limited to 104 bytes on macOS (108 on Linux).
	// Test and CI temporary roots can already exceed that before our suffix.
	if len(filepath.Join(dir, "control.sock")) >= 104 {
		_ = os.Remove(dir)
		dir, err = os.MkdirTemp("/tmp", ".ajx-worker-")
		if err != nil {
			return nil, err
		}
	}
	var nonce [32]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		os.Remove(dir)
		return nil, err
	}
	host, err := os.Hostname()
	if err != nil || host == "" {
		os.Remove(dir)
		return nil, errors.New("cannot identify worker launch host")
	}
	rec := ProcessRecord{Version: 1, Host: host, Token: hex.EncodeToString(nonce[:]), Socket: filepath.Join(dir, "control.sock")}
	if err := writeProcessJSON(path, rec); err != nil {
		os.Remove(dir)
		return nil, err
	}
	launched, keepOwner := false, false
	defer func() {
		if !launched {
			// No child can act: retain that positive evidence even if creating
			// capture files or spawning the owner failed.
			rec.Stopped, rec.Descendants = true, "none"
			retErr = errors.Join(retErr, writeProcessJSON(path, rec))
			_ = os.Remove(dir)
		} else if !keepOwner {
			stopErr := StopRecordedProcess(path)
			retErr = errors.Join(retErr, stopErr)
			if stopErr == nil && result != nil && result["stopped_at"] == nil {
				result["stopped_at"] = Now()
			}
		}
	}()
	out, err := os.Create(outPath)
	if err != nil {
		return nil, err
	}
	defer out.Close()
	errFile, err := os.Create(errPath)
	if err != nil {
		return nil, err
	}
	defer errFile.Close()
	pr, pw, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	defer pw.Close()
	reading := false
	defer func() {
		if !reading { // else its capture closes it
			pr.Close()
		}
	}()
	errRead, errWrite, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	defer errWrite.Close()
	defer func() {
		if !reading {
			errRead.Close()
		}
	}()
	hand, its, err := socketPair()
	if err != nil {
		return nil, err
	}
	defer hand.Close()
	defer its.Close()
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	args := append([]string{processGuardArg, rec.Socket, rec.Token}, argv...)
	cmd := exec.Command(exe, args...)
	cmd.Dir = cwd
	env := o.Env
	if env == nil {
		env = Environ()
	}
	cmd.Env = append(EnvList(env), processGuardEnv+"="+guardMode)
	cmd.Stdout, cmd.Stderr = pw, errWrite
	cmd.ExtraFiles = []*os.File{its} // processHand
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	var stdin io.WriteCloser
	if o.StdinData != nil {
		stdin, err = cmd.StdinPipe()
		if err != nil {
			return nil, err
		}
	}
	began, startedAt := time.Now(), Now()
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	launched = true
	pw.Close()
	errWrite.Close()
	its.Close()
	ownerDone := make(chan struct{})
	go func() { _ = cmd.Wait(); close(ownerDone) }()
	rec.PID = cmd.Process.Pid
	launches.Store(path, rec)
	result = M{"pid": int64(rec.PID), "worker_pid": int64(0), "exit_code": int64(-1),
		"timed_out": false, "started_at": startedAt, "stopped_at": nil, "process_record": path}
	if err := writeProcessJSON(path, rec); err != nil {
		return result, err
	}
	// Read from the start: a worker can run and write although the answer to its start is late.
	stdout, err := newCapture(pr, out, true)
	if err != nil {
		return result, err
	}
	stderr, err := newCapture(errRead, errFile, false)
	if err != nil {
		return result, err
	}
	reading = true
	var lost error // the worker's end is unknown; what it wrote is recorded all the same
	granted, interrupted, timedOut := false, false, false
	// Grant start only after the PID, endpoint and nonce are durable.
	deadline := time.Now().Add(5 * time.Second)
	for !granted && lost == nil {
		if interrupted = ctx.Err() != nil; interrupted {
			break
		}
		if timedOut = timeout > 0 && time.Since(began) >= timeout; timedOut {
			break
		}
		if _, err = processCall(rec, "start"); err == nil {
			granted = true
		} else if time.Now().After(deadline) {
			lost = fmt.Errorf("worker owner did not start: %w", err)
		} else {
			time.Sleep(10 * time.Millisecond)
		}
	}
	if stdin != nil && granted {
		go func() { _, _ = io.WriteString(stdin, *o.StdinData); _ = stdin.Close() }()
	}
	var proc processResult
wait:
	for granted {
		if err := readProcessJSON(filepath.Join(dir, "result.json"), &proc); err == nil {
			break
		}
		if ctx.Err() != nil {
			interrupted = true
			break
		}
		if timeout > 0 && time.Since(began) >= timeout {
			timedOut = true
			break
		}
		select {
		case <-ownerDone:
			result, lost = nil, errors.New("worker owner exited before reporting the task result")
			break wait
		case <-time.After(10 * time.Millisecond):
		}
	}
	if lost == nil && (interrupted || timedOut || o.ReapAfterExit) {
		if interrupted || timedOut {
			result["exit_code"], result["timed_out"] = int64(-int(syscall.SIGKILL)), timedOut
		}
		ask := familyAsk
		if timedOut {
			ask = familyAskAtLimit
		}
		lost = stopRecordedProcess(path, ask)
		if lost != nil && interrupted && !granted {
			lost = errors.Join(ErrInterrupted, lost)
		}
	}
	if o.Grace <= 0 {
		o.Grace = 3 * time.Second
	}
	stdout.workerEnded()
	stderr.workerEnded()
	late := time.After(min(lateErrors, o.Grace))
	select {
	case <-stdout.done:
	case <-stdout.full:
	case <-time.After(o.Grace):
	}
	select {
	case <-stderr.done:
	case <-stderr.full:
	case <-late:
	}
	stdout.finish()
	stderr.finish()
	if lost != nil {
		return result, lost
	}
	result = M{"pid": int64(rec.PID), "worker_pid": int64(proc.PID), "exit_code": int64(proc.ExitCode), "timed_out": timedOut, "started_at": proc.StartedAt, "stopped_at": proc.StoppedAt, "process_record": path}
	if interrupted || timedOut {
		result["exit_code"] = int64(-int(syscall.SIGKILL))
		result["started_at"] = startedAt
		result["stopped_at"] = Now()
	}
	if interrupted {
		return result, ErrInterrupted
	}
	if proc.Error != "" {
		return result, errors.New(proc.Error)
	}
	if keepOwner = !timedOut && !o.ReapAfterExit; keepOwner {
		stdout.handOver(hand)
		stderr.handOver(hand)
	}
	return result, nil
}
