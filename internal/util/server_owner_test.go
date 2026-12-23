package util

import (
	"context"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// A server that a check left in a session of its own is known by its mark: as
// this attempt's, as another attempt's, as another run's; without a mark ajx
// cannot tell. EndMarked ends it (on macOS: names it) and nothing else.
func TestAServerIsKnownByTheAttemptThatStartedIt(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("needs python3")
	}
	dir := t.TempDir()
	runs := filepath.Join(dir, "runs")
	for name, token := range map[string]string{"a-r1": "aaaa1", "a-r2": "bbbb2"} {
		if err := os.MkdirAll(filepath.Join(runs, name), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := WriteJSON(filepath.Join(runs, name, "state.json"), M{"run_token": token}); err != nil {
			t.Fatal(err)
		}
	}
	own := filepath.Join(runs, "a-r1")
	free, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := free.Addr().(*net.TCPAddr).Port
	free.Close()
	loop := netip.MustParseAddr("127.0.0.1")
	if owner, mine, listening := ServerOwner(own, netip.Addr{}, port); owner != "" || mine || listening {
		t.Fatalf("nobody listens: %q %v %v", owner, mine, listening)
	}
	for _, c := range []struct {
		token, owner string
		mine         bool
	}{{"aaaa1", "attempt a-r1", true}, {"bbbb2", "attempt a-r2", false}, {"cccc3", "another ajx run", false}, {"", "", false}} {
		work := t.TempDir()
		env := map[string]string{"PATH": os.Getenv("PATH")}
		if c.token != "" {
			env[CheckMark] = c.token
		}
		var left []*Leftover
		res := RunShell(context.Background(), python+` -c '
import os, socket, sys, time
s = socket.socket(); s.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1); s.bind(("127.0.0.1", int(sys.argv[1]))); s.listen()
if os.fork(): os._exit(0)
os.setsid(); open("pid", "w").write(str(os.getpid())); time.sleep(600)' `+S(Str(port))+` >/dev/null 2>&1; while [ ! -s pid ]; do sleep 0.05; done`,
			work, time.Minute, ShellOpts{Env: env, Left: func(l *Leftover) { left = append(left, l) }})
		if res["exit_code"] != int64(0) || len(left) > 0 {
			t.Fatalf("the server did not start on its own: %v", res)
		}
		pid := leftPid(t, work)
		t.Cleanup(func() { p, _ := os.FindProcess(pid); _ = p.Kill() })
		for _, ip := range []netip.Addr{loop, {}} {
			owner, mine, listening := ServerOwner(own, ip, port)
			if owner != c.owner || mine != c.mine || !listening {
				t.Errorf("token %q at %v: %q mine=%v listening=%v, want %q mine=%v", c.token, ip, owner, mine, listening, c.owner, c.mine)
			}
		}
		if gone := EndMarked("dddd4", []int{port}); len(gone) > 0 || !stillThere(pid) {
			t.Fatalf("another token's end reached it: %v", gone)
		}
		named := EndMarked(c.token, []int{port})
		switch {
		case c.token == "" || runtime.GOOS != "linux":
			if c.token != "" && !strings.Contains(strings.Join(named, " "), Str(pid)) {
				t.Errorf("not named: %v", named)
			}
			p, _ := os.FindProcess(pid)
			_ = p.Kill()
		case len(named) > 0:
			t.Errorf("not ended: %v", named)
		}
		if !goneSoon(pid) {
			t.Fatalf("pid %d still runs", pid)
		}
	}
}
