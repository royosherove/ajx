package parity

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/royosherove/ajx/internal/util"
)

// closedFrom: a folder on the way from root down to path lets no other user in.
func closedFrom(t *testing.T, root, path string) bool {
	t.Helper()
	for at := path; at != filepath.Clean(root) && at != "/"; at = filepath.Dir(at) {
		st, err := os.Stat(at)
		if err != nil {
			t.Fatal(err)
		}
		if st.IsDir() && st.Mode().Perm()&0o077 == 0 {
			return true
		}
	}
	return false
}

func modeOf(t *testing.T, path string) fs.FileMode {
	t.Helper()
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return st.Mode().Perm()
}

// TestParityWorkspaceIsClosedToOtherUsers: while the worker runs, when it is kept
// and in the reports. Inside, every mode is the one of the starting files.
func TestParityWorkspaceIsClosedToOtherUsers(t *testing.T) {
	const modes = `ls -ld . .env run.sh | cut -c1-10 | tr '\n' ' '`
	const open = "drwxr-xr-x -rw-r--r-- -rwxr-xr-x "
	for _, which := range []string{"py", "go"} {
		for _, keep := range []bool{false, true} {
			t.Run(which+map[bool]string{true: " kept"}[keep], func(t *testing.T) {
				dir := printedTrial(t, modes+` > HERE/seen; touch HERE/at; while ! test -e HERE/go; do sleep 0.1; done`,
					`test "$(`+modes+`)" = "`+open+`"`, "true", "")
				put(t, dir+"fixture/.env", "made up\n")
				put(t, dir+"fixture/run.sh", "#!/bin/sh\n")
				put(t, dir+"ws/mine", "")
				for path, mode := range map[string]fs.FileMode{"fixture": 0o755, "fixture/.env": 0o644, "fixture/run.sh": 0o755, "ws": 0o755} {
					if err := os.Chmod(dir+path, mode); err != nil {
						t.Fatal(err)
					}
				}
				args := []string{"run", "trial.toml", "--no-synthesis"}
				if keep {
					args = append(args, "--keep-workspace")
				}
				cmd := startCLI(t, which, dir, args...)
				appears(t, dir+"at")
				workspace := util.S(util.Get(readJSON(dir+"own/runs/a-r1/state.json"), "paths", "workspace"))
				if !closedFrom(t, dir+"ws", workspace) {
					t.Error("open while the worker runs")
				}
				put(t, dir+"go", "")
				_ = cmd.Wait()
				if seen, _ := os.ReadFile(dir + "seen"); string(seen) != open {
					t.Errorf("the worker saw %q", seen)
				}
				if got := readJSON(dir + "own/runs/a-r1/verify.json")["outcome"]; got != "succeeded" {
					t.Errorf("the check saw other modes: %v", got)
				}
				if keep {
					if !closedFrom(t, dir+"ws", workspace) {
						t.Error("open when it is kept")
					}
				} else {
					if saved := dir + "own/runs/a-r1/workspace"; !closedFrom(t, dir+"own", saved) || modeOf(t, saved+"/.env") != 0o644 {
						t.Error("open in the reports")
					}
					if left, _ := os.ReadDir(dir + "ws"); len(left) != 1 {
						t.Errorf("left: %v", left)
					}
				}
				if modeOf(t, dir+"ws") != 0o755 || modeOf(t, dir+"fixture") != 0o755 {
					t.Error("a folder of the person has another mode")
				}
			})
		}
	}
}

// TestParityOwedChecksFindTheFirstModes: the saved workspace is closed. Checks that
// are still owed run where the attempt worked, with its modes, in a closed folder.
func TestParityOwedChecksFindTheFirstModes(t *testing.T) {
	for _, order := range [][3]string{{"py", "go"}, {"go", "py"}, {"py", "go", "other disk"}, {"go", "py", "other disk"}} {
		t.Run(strings.Join(order[:], " "), func(t *testing.T) {
			dir := printedTrial(t, "touch x", "ls -ld . .. | cut -c1-10 > HERE/seen; test -e HERE/second || { touch HERE/at; sleep 30; }", "", "")
			data, _ := os.ReadFile(dir + "trial.toml")
			text := strings.Replace(string(data), "[[teardown]]\nrun = ''''''\n", "", 1)
			if order[2] != "" {
				other := otherDisk(t, dir)
				if other == "" {
					t.Skip("no second file system")
				}
				text = strings.Replace(text, dir+"ws", other, 1)
			}
			put(t, dir+"trial.toml", text)
			if err := os.Chmod(dir+"fixture", 0o755); err != nil {
				t.Fatal(err)
			}
			cmd := startCLI(t, order[0], dir, "run", "trial.toml", "--no-synthesis")
			appears(t, dir+"at")
			_ = cmd.Process.Signal(syscall.SIGINT)
			_ = cmd.Wait()
			saved := dir + "own/runs/a-r1/workspace"
			if modeOf(t, saved) != 0o700 {
				t.Errorf("saved with %o", modeOf(t, saved))
			}
			put(t, dir+"second", "")
			r := runCLI(t, order[1], dir, "run", "trial.toml", "--no-synthesis")
			if seen, _ := os.ReadFile(dir + "seen"); string(seen) != "drwxr-xr-x\ndrwx------\n" {
				t.Errorf("the check saw %q: %s%s", seen, r.stdout, r.stderr)
			}
			if modeOf(t, saved) != 0o700 {
				t.Errorf("saved again with %o", modeOf(t, saved))
			}
		})
	}
}

// TestParityOpenWorkspaceIsSaid: what works as another user must get in. The
// folder above lets it through and shows no names, and that is said first.
func TestParityOpenWorkspaceIsSaid(t *testing.T) {
	const word = "sudo in [[teardown]] works as another user"
	said := map[string]string{}
	for _, which := range []string{"py", "go"} {
		dir := printedTrial(t, "ls -ld .. | cut -c1-10 > HERE/seen", "true", "exit 0; sudo -u ajx-nobody true", "")
		root, err := os.MkdirTemp("/var/tmp", "ajx-test-") // every user can get there; TMPDIR on a Mac is closed
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(root) })
		if err := os.Chmod(root, 0o755); err != nil {
			t.Fatal(err)
		}
		data, _ := os.ReadFile(dir + "trial.toml")
		put(t, dir+"trial.toml", strings.Replace(string(data), dir+"ws", root, 1))
		r := runCLI(t, which, dir, "run", "trial.toml", "--no-synthesis")
		if seen, _ := os.ReadFile(dir + "seen"); string(seen) != "drwx--x--x\n" || !strings.Contains(r.stdout+r.stderr, word) {
			t.Errorf("%s: %q\n%s%s", which, seen, r.stdout, r.stderr)
		}
		r = runCLI(t, which, dir, "validate", "trial.toml")
		for _, line := range strings.Split(r.stdout, "\n") {
			if strings.Contains(line, word) {
				said[which] = line
			}
		}
	}
	if said["go"] == "" || said["go"] != said["py"] {
		t.Errorf("validate says %q", said)
	}
}
