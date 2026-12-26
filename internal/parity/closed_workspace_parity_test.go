package parity

import (
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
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

// openPlace is a folder that every user can get to, for the workspaces and the
// reports of the trial in dir. (TMPDIR is closed on a Mac, and in the tests.)
func openPlace(t *testing.T, dir string) string {
	t.Helper()
	place, err := os.MkdirTemp("/var/tmp", "ajx-test-")
	if err != nil {
		t.Fatal(err)
	}
	place = realpath(place)
	t.Cleanup(func() { _ = os.RemoveAll(place) })
	if err := os.Chmod(place, 0o755); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(dir + "trial.toml")
	put(t, dir+"trial.toml", strings.NewReplacer(dir+"ws", place+"/ws", `"own"`, `"`+place+`/own"`).Replace(string(data)))
	return place + "/"
}

// otherDisk is a folder on another file system than dir; "" when there is none.
func otherDisk(t *testing.T, dir string) string {
	t.Helper()
	var here, there syscall.Stat_t
	if syscall.Stat(dir, &here) != nil || syscall.Stat("/dev/shm", &there) != nil || here.Dev == there.Dev {
		return ""
	}
	other, err := os.MkdirTemp("/dev/shm", "ajx-test-")
	if err != nil {
		return ""
	}
	t.Cleanup(func() { _ = os.RemoveAll(other) })
	return other
}

func startCLI(t *testing.T, which, dir string, args ...string) *exec.Cmd {
	t.Helper()
	argv := []string{goBin}
	if which == "py" {
		argv = []string{python, "-I", filepath.Join(root, "skills", "ajx", "bin", "ajx")}
	}
	cmd := exec.Command(argv[0], append(argv[1:], args...)...)
	cmd.Dir, cmd.Env = dir, env()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	return cmd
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
	const first = "drwxr-xr-x -rw-r--r-- -rwxr-xr-x "
	for _, which := range []string{"py", "go"} {
		for _, keep := range []bool{false, true} {
			t.Run(which+map[bool]string{true: " kept"}[keep], func(t *testing.T) {
				dir := printedTrial(t, modes+` > HERE/seen; touch HERE/at; while ! test -e HERE/go; do sleep 0.1; done`,
					`test "$(`+modes+`)" = "`+first+`"`, "true", "")
				open := openPlace(t, dir)
				put(t, dir+"fixture/.env", "made up\n")
				put(t, dir+"fixture/run.sh", "#!/bin/sh\n")
				put(t, open+"ws/.mine", "")
				for path, mode := range map[string]fs.FileMode{"fixture": 0o755, "fixture/.env": 0o644, "fixture/run.sh": 0o755} {
					if err := os.Chmod(dir+path, mode); err != nil {
						t.Fatal(err)
					}
				}
				if err := os.Chmod(open+"ws", 0o755); err != nil {
					t.Fatal(err)
				}
				args := []string{"run", "trial.toml", "--no-synthesis"}
				if keep {
					args = append(args, "--keep-workspace")
				}
				cmd := startCLI(t, which, dir, args...)
				appears(t, dir+"at")
				workspace := util.S(util.Get(readJSON(open+"own/runs/a-r1/state.json"), "paths", "workspace"))
				if !closedFrom(t, open+"ws", workspace) {
					t.Error("open while the worker runs")
				}
				put(t, dir+"go", "")
				_ = cmd.Wait()
				if seen, _ := os.ReadFile(dir + "seen"); string(seen) != first {
					t.Errorf("the worker saw %q", seen)
				}
				if got := readJSON(open + "own/runs/a-r1/verify.json")["outcome"]; got != "succeeded" {
					t.Errorf("the check saw other modes: %v", got)
				}
				if keep {
					if !closedFrom(t, open+"ws", workspace) {
						t.Error("open when it is kept")
					}
				} else {
					if saved := open + "own/runs/a-r1/workspace"; !closedFrom(t, open+"own", saved) || modeOf(t, saved+"/.env") != 0o644 {
						t.Error("open in the reports")
					}
					if left, _ := os.ReadDir(open + "ws"); len(left) != 1 {
						t.Errorf("left: %v", left)
					}
				}
				if modeOf(t, open+"ws") != 0o755 || modeOf(t, dir+"fixture") != 0o755 {
					t.Error("a folder of the person has another mode")
				}
			})
		}
	}
}

// TestParityOwedChecksFindTheFirstModes: the saved workspace is closed. Owed checks find
// the modes of the starting files in it, as a container that a script or the worker started
// can need them. The run folder is closed from the archive on until they are made, also when
// ajx is killed then: who got hold of the closed workspace could read it once it is open.
func TestParityOwedChecksFindTheFirstModes(t *testing.T) {
	for _, order := range [][3]string{{"py", "go"}, {"go", "py"}, {"py", "go", "other disk"}, {"go", "py", "other disk"}} {
		t.Run(strings.Join(order[:], " "), func(t *testing.T) {
			dir := printedTrial(t, "touch x", "ls -ld . .. | cut -c1-10 > HERE/seen; chmod 755 .; test -e HERE/second || { touch HERE/at; sleep 30; }", "", "")
			open := openPlace(t, dir)
			data, _ := os.ReadFile(dir + "trial.toml")
			text := strings.Replace(string(data), "[[teardown]]\nrun = ''''''\n", "", 1)
			root := open + "ws"
			if order[2] != "" {
				other := otherDisk(t, dir)
				if other == "" {
					t.Skip("no second file system")
				}
				if err := os.Chmod(other, 0o755); err != nil {
					t.Fatal(err)
				}
				text, root = strings.Replace(text, open+"ws", other, 1), other
			}
			put(t, dir+"trial.toml", text)
			if err := os.Chmod(dir+"fixture", 0o755); err != nil {
				t.Fatal(err)
			}
			cmd := startCLI(t, order[0], dir, "run", "trial.toml", "--no-synthesis")
			appears(t, dir+"at")
			_ = cmd.Process.Signal(syscall.SIGINT)
			_ = cmd.Wait()
			saved := open + "own/runs/a-r1/workspace"
			if modeOf(t, saved) != 0o700 {
				t.Errorf("saved with %o", modeOf(t, saved))
			}
			if modeOf(t, filepath.Dir(saved)) != 0o700 {
				t.Error("the run folder is open while its checks are owed")
			}
			_ = os.Remove(dir + "at")
			waits := runCLI(t, order[1], dir, "run", "trial.toml", "--no-synthesis")
			if !putBack(t, waits.stdout) || waits.code != 1 || here(dir+"at") || modeOf(t, filepath.Dir(saved)) != modeOf(t, open+"own/runs") || modeOf(t, saved) != 0o700 {
				t.Fatalf("after a plain run the reports are open and the saved workspace is not: %+v", waits)
			}
			cmd = startCLI(t, order[0], dir, "run", "trial.toml", "--no-synthesis")
			appears(t, dir+"at")
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
			if modeOf(t, saved) != 0o700 {
				t.Error("open while a check runs elsewhere")
			}
			runCLI(t, order[1], dir, "run", "trial.toml", "--no-synthesis", "--stages", "normalize")
			if modeOf(t, saved) != 0o700 {
				t.Error("open after a kill")
			}
			put(t, dir+"second", "")
			r := runCLI(t, order[1], dir, "run", "trial.toml", "--no-synthesis")
			if seen, _ := os.ReadFile(dir + "seen"); string(seen) != "drwxr-xr-x\ndrwx------\n" {
				t.Errorf("the check saw %q: %s%s", seen, r.stdout, r.stderr)
			}
			if modeOf(t, saved) != 0o700 {
				t.Errorf("saved again with %o", modeOf(t, saved))
			}
			state := readJSON(filepath.Dir(saved) + "/state.json")
			if got, runDir := modeOf(t, filepath.Dir(saved)), modeOf(t, open+"own/runs"); got != runDir || state["run_dir_mode"] != nil {
				t.Errorf("the run folder had %o, now %o (%v)", runDir, got, state["run_dir_mode"])
			}
			if left, _ := os.ReadDir(root); len(left) != 1 || filepath.Join(root, left[0].Name()) != filepath.Dir(util.S(util.Get(state, "paths", "workspace"))) {
				t.Errorf("not only the folder that was put back: %v", left)
			}
		})
	}
}

// TestParityOwedCommandLeavesItClosed: without a container the saved workspace stays
// closed for owed commands, and is closed after one that opens it.
func TestParityOwedCommandLeavesItClosed(t *testing.T) {
	for _, order := range [][2]string{{"py", "go"}, {"go", "py"}} {
		dir := printedTrial(t, "touch x", "true", "ls -ld . | cut -c1-10 >> HERE/seen; chmod 755 .; test -e HERE/second", "")
		open := openPlace(t, dir)
		if err := os.Chmod(dir+"fixture", 0o755); err != nil {
			t.Fatal(err)
		}
		runCLI(t, order[0], dir, "run", "trial.toml", "--no-synthesis")
		put(t, dir+"second", "")
		args := []string{"run", "trial.toml", "--no-synthesis", "--stages", "teardown,render"}
		if r := runCLI(t, order[1], dir, args...); !putBack(t, r.stderr) {
			t.Fatalf("%+v", r)
		}
		r := runCLI(t, order[1], dir, args...)
		seen, _ := os.ReadFile(dir + "seen")
		if saved := open + "own/runs/a-r1/workspace"; string(seen) != "drwxr-xr-x\ndrwxr-xr-x\n" || modeOf(t, saved) != 0o700 ||
			modeOf(t, filepath.Dir(util.S(util.Get(readJSON(filepath.Dir(saved)+"/state.json"), "paths", "workspace")))) != 0o700 {
			t.Errorf("%v: saw %q, now %o\n%s%s", order, seen, modeOf(t, saved), r.stdout, r.stderr)
		}
	}
}

// TestParityOpenWorkspaceIsSaid: what works as another user must get in. The
// folder above lets it through and shows no names, and that is said first.
func TestParityOpenWorkspaceIsSaid(t *testing.T) {
	const word = "sudo in [[teardown]] works as another user"
	said := map[string]string{}
	for _, which := range []string{"py", "go"} {
		dir := printedTrial(t, "ls -ld .. | cut -c1-10 > HERE/seen", "true", "exit 0; sudo -u ajx-nobody true", "")
		openPlace(t, dir)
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

// TestParityFilesBesideTheWorkspace: where nobody else can get to workspace_root the
// workspace lies directly in it, and ../x leads to what is there. Elsewhere it lies
// one folder deeper, and that is said first.
func TestParityFilesBesideTheWorkspace(t *testing.T) {
	const word = "a path such as ../lib does not lead"
	said := map[string]string{}
	for _, which := range []string{"py", "go"} {
		dir := printedTrial(t, "cp ../lib/a a", "test -s a", "true", "")
		open := openPlace(t, dir)
		put(t, open+"ws/lib/a", "x\n")
		if err := os.Chmod(open+"ws", 0o755); err != nil {
			t.Fatal(err)
		}
		for _, line := range strings.Split(runCLI(t, which, dir, "validate", "trial.toml").stdout, "\n") {
			if strings.Contains(line, word) {
				said[which] = strings.ReplaceAll(line, open, "/OPEN/")
			}
		}
		if err := os.Chmod(open, 0o700); err != nil {
			t.Fatal(err)
		}
		if out := runCLI(t, which, dir, "validate", "trial.toml").stdout; strings.Contains(out, word) {
			t.Errorf("%s: closed above, and still said: %s", which, out)
		}
		runCLI(t, which, dir, "run", "trial.toml", "--no-synthesis")
		if got := readJSON(open + "own/runs/a-r1/verify.json")["outcome"]; got != "succeeded" {
			t.Errorf("%s: %v", which, got)
		}
	}
	if said["go"] == "" || said["go"] != said["py"] {
		t.Errorf("validate says %q", said)
	}
}

// TestParitySavedWorkspaceIsClosedUnderAClosedFolder: a person can open, move or copy the
// reports later. A group that they let into the output folder is told first that it does not get in.
func TestParitySavedWorkspaceIsClosedUnderAClosedFolder(t *testing.T) {
	groups, _ := os.Getgroups()
	groups = slices.DeleteFunc(groups, func(gid int) bool { return gid == os.Getegid() })
	for _, which := range []string{"py", "go"} {
		for _, how := range []string{"reports closed", "closed above", "other disk", "group", "group other disk", "ci"} {
			t.Run(which+" "+how, func(t *testing.T) {
				dir := printedTrial(t, "touch x", "true", "true", "")
				open := openPlace(t, dir)
				if err := os.Chmod(dir+"fixture", 0o755); err != nil {
					t.Fatal(err)
				}
				if how == "ci" && which == "py" {
					t.Skip("only the native CLI has it")
				}
				if strings.HasSuffix(how, "other disk") {
					other := otherDisk(t, dir)
					if other == "" {
						t.Skip("no second file system")
					}
					data, _ := os.ReadFile(dir + "trial.toml")
					put(t, dir+"trial.toml", strings.Replace(string(data), open+"ws", other, 1))
				}
				closed, mode := open+"own", fs.FileMode(0o700)
				if how == "closed above" {
					closed = open
				}
				if err := os.MkdirAll(closed, 0o755); err != nil {
					t.Fatal(err)
				}
				if strings.HasPrefix(how, "group") {
					if len(groups) == 0 {
						t.Skip("the caller is in one group only")
					}
					if err := os.Chown(closed, -1, groups[0]); err != nil {
						t.Skip(err)
					}
					mode = 0o750
				}
				if err := os.Chmod(closed, mode); err != nil {
					t.Fatal(err)
				}
				saved, args := open+"own/runs/a-r1/workspace", []string{"run", "trial.toml", "--no-synthesis"}
				if how == "ci" {
					saved, args = open+"own/out/runs/a-r1/workspace", []string{"ci", "trial.toml", "--output", open + "own/out"}
				}
				r := runCLI(t, which, dir, args...)
				if got := modeOf(t, saved); got != 0o700 {
					t.Errorf("saved with %o\n%s%s", got, r.stdout, r.stderr)
				}
				if strings.Contains(r.stdout+r.stderr, "other users of this machine") || strings.Contains(r.stdout+r.stderr, "is open to the group") != (mode == 0o750) {
					t.Errorf("a line for nothing, or none for the group:\n%s%s", r.stdout, r.stderr)
				}
			})
		}
	}
}

// TestParityOwedCommandUnderClosedReports: nobody else gets to the reports, so a container of
// another user that no command names finds the saved workspace open while owed commands run,
// as it did when ajx never closed it there. Before and after it is closed, and the first modes
// stay known when the person takes the reports from a group in between.
func TestParityOwedCommandUnderClosedReports(t *testing.T) {
	groups, _ := os.Getgroups()
	groups = slices.DeleteFunc(groups, func(gid int) bool { return gid == os.Getegid() })
	for _, order := range [][3]string{{"py", "go"}, {"go", "py"}, {"py", "go", "group"}, {"go", "py", "group"}} {
		dir := printedTrial(t, "touch x", "true", "cat HERE/where 2>/dev/null | xargs -r ls -ld | cut -c1-10 >> HERE/seen; test -e HERE/second", "")
		open := openPlace(t, dir)
		if err := os.Chmod(dir+"fixture", 0o775); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(open+"own", 0o700); err != nil {
			t.Fatal(err)
		}
		if order[2] != "" {
			if len(groups) == 0 || os.Chown(open+"own", -1, groups[0]) != nil {
				continue // the caller is in one group only
			}
			if err := os.Chmod(open+"own", 0o750); err != nil {
				t.Fatal(err)
			}
		}
		runCLI(t, order[0], dir, "run", "trial.toml", "--no-synthesis")
		saved := open + "own/runs/a-r1/workspace"
		if modeOf(t, saved) != 0o700 {
			t.Errorf("%v: saved with %o", order, modeOf(t, saved))
		}
		put(t, dir+"where", saved+" "+filepath.Dir(saved)+"\n")
		put(t, dir+"second", "")
		if err := os.Chmod(open+"own", 0o700); err != nil {
			t.Fatal(err)
		}
		args := []string{"run", "trial.toml", "--no-synthesis", "--stages", "teardown,render"}
		if r := runCLI(t, order[1], dir, args...); !putBack(t, r.stderr) {
			t.Fatalf("%+v", r)
		}
		runDir := modeOf(t, filepath.Dir(saved))
		r := runCLI(t, order[1], dir, args...)
		if seen, _ := os.ReadFile(dir + "seen"); string(seen) != "drwx------\ndrwxrwxr-x\n" || modeOf(t, saved) != 0o700 || modeOf(t, filepath.Dir(saved)) != runDir {
			t.Errorf("%v: saw %q, now %o\n%s%s", order, seen, modeOf(t, saved), r.stdout, r.stderr)
		}
	}
}

// TestParityPutBackKeepsItsOwnGroup: a workspace that was kept in a workspace_root of a group has
// that group, and so has the saved one. The folder that is put back is as the first one was: a
// container with the caller's group can need that.
func TestParityPutBackKeepsItsOwnGroup(t *testing.T) {
	groups, _ := os.Getgroups()
	groups = slices.DeleteFunc(groups, func(gid int) bool { return gid == os.Getegid() })
	if len(groups) == 0 {
		t.Skip("the caller is in one group only")
	}
	for _, order := range [][2]string{{"py", "go"}, {"go", "py"}} {
		dir := printedTrial(t, "touch x", "true", "ls -ldn . | cut -c1-10 >> HERE/seen; ls -ldn . | tr -s ' ' | cut -d' ' -f4 >> HERE/seen; test -e HERE/second", "")
		open := openPlace(t, dir)
		put(t, open+"ws/mine", "")
		if err := errors.Join(os.Chmod(dir+"fixture", 0o770), os.Chown(open+"ws", -1, groups[0]), os.Chmod(open+"ws", 0o750), os.Mkdir(open+"own", 0o700)); err != nil {
			t.Skip(err)
		}
		runCLI(t, order[0], dir, "run", "trial.toml", "--no-synthesis", "--keep-workspace")
		runCLI(t, order[0], dir, "run", "trial.toml", "--no-synthesis", "--stages", "archive")
		put(t, dir+"second", "")
		if saved := open + "own/runs/a-r1/workspace"; modeOf(t, saved) != 0o700 {
			t.Errorf("%v: saved with %o", order, modeOf(t, saved))
		}
		args := []string{"run", "trial.toml", "--no-synthesis", "--stages", "teardown,render"}
		if r := runCLI(t, order[1], dir, args...); !putBack(t, r.stderr) {
			t.Fatalf("%+v", r)
		}
		r := runCLI(t, order[1], dir, args...)
		seen, _ := os.ReadFile(dir + "seen")
		if lines := strings.Fields(string(seen)); len(lines) != 4 || lines[0] != lines[2] || lines[1] != lines[3] {
			t.Errorf("%v: the first cleanup and the second saw %q\n%s%s", order, seen, r.stdout, r.stderr)
		}
	}
}
