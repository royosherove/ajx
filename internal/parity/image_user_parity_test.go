package parity

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// dockerWithUser is a stand-in docker whose image has a user: it answers what ajx
// asks before a worker starts, and notes what it was asked.
const dockerWithUser = `#!/bin/sh
echo "$*" >> HERE/asked
case "$1 $2" in
"image inspect") cat HERE/user ;;
info*) cat HERE/security ;;
run*) for file; do :; done; cat HERE/${file##*/} ;;
*) echo 1 ;;
esac
`

// TestParityImageUserThatCannotWrite: doctor says so before a worker starts, for
// each user who will not be able to write, and is silent for each who will.
func TestParityImageUserThatCannotWrite(t *testing.T) {
	if runtime.GOOS != "linux" || os.Geteuid() == 0 {
		t.Skip("all files belong to the caller, or the caller is root")
	}
	uid, gid := os.Getuid(), os.Getgid()
	cure := fmt.Sprintf(`"--user", "%d:%d" in args`, uid, gid)
	for _, c := range []struct {
		name, user, args, more string
		mode, file             os.FileMode
		want                   string // "" for no word
	}{
		{name: "a number", user: "54321", want: "works as user 54321, who cannot write in the workspace, so right work can count as failed. Put " + cure},
		{name: "a name", user: "app", want: "works as user app, who cannot write"},
		{name: "a name in args", args: `"--user=app"`, want: "works as user app, who cannot write"},
		{name: "a number that the image does not know", user: "999", mode: 0o775, want: "works as user 999, who cannot write"},
		{name: "a group without the right", user: "team", want: "works as user team, who cannot write"},
		{name: "a file in an open folder", user: "app", mode: 0o777, file: 0o644, want: "who cannot write in a.txt in the workspace"},
		{name: "a private file in an open folder", user: "app", mode: 0o777, file: 0o600},
		{name: "a folder that nobody can write", user: "app", mode: 0o555},
		{name: "root by another name", user: "toor", want: "runs as root"},
		{name: "root", user: "", want: "runs as root, so its files belong to root"},
		{name: "root by number", user: "0:0", want: "runs as root"},
		{name: "rootless Docker and a user", user: "app", more: "[name=rootless]", want: `Put "--user", "0:0" in args`},
		{name: "rootless Docker and your number", user: "me", more: "[name=rootless]", want: `Put "--user", "0:0" in args`},
		{name: "rootless Docker and root", user: "", more: "[name=rootless]"},
		{name: "the same number by name", user: "me"},
		{name: "args name you", user: "app", args: fmt.Sprintf(`"--user", "%d:%d"`, uid, gid)},
		{name: "a group with the right", user: "team", mode: 0o775},
		{name: "a group in args", user: "app", args: fmt.Sprintf(`"--group-add", "%d"`, gid), mode: 0o775},
		{name: "a group named after the user", user: "app:us", mode: 0o775},
		{name: "a folder open to all", user: "app", mode: 0o777},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := printedTrial(t, "true", "true", "true", fmt.Sprintf("[runner]\ntype = \"docker\"\nimage = \"img:1\"\nargs = [%s]\n", c.args))
			put(t, dir+"bin/docker", strings.ReplaceAll(dockerWithUser, "HERE/", dir))
			put(t, dir+"user", c.user+"\n")
			put(t, dir+"security", c.more+"\n")
			put(t, dir+"passwd", fmt.Sprintf("root:x:0:0::/:/bin/sh\ntoor:x:0:0::/:/bin/sh\napp:x:54321:54321::/:/bin/sh\nteam:x:54322:54322::/:/bin/sh\nme:x:%d:54323::/:/bin/sh", uid))
			put(t, dir+"group", fmt.Sprintf("root:x:0:\nus:x:%d:other,team", gid))
			if c.mode == 0 {
				c.mode = 0o755
			}
			if c.file == 0 {
				c.file = 0o666
			}
			for path, mode := range map[string]os.FileMode{"bin/docker": 0o755, "fixture": c.mode, "fixture/a.txt": c.file} {
				if err := os.Chmod(dir+path, mode); err != nil {
					t.Fatal(err)
				}
			}
			t.Cleanup(func() { _ = os.Chmod(dir+"fixture", 0o755) }) // so that it can be removed
			said := map[string]string{}
			for _, which := range []string{"py", "go"} {
				out, _ := output(t, which, dir, "PATH="+dir+"bin:"+os.Getenv("PATH"), "doctor", "trial.toml")
				for _, line := range strings.Split(out, "\n") {
					if strings.Contains(line, "the worker in image") {
						said[which] += line
					}
				}
				asked, _ := os.ReadFile(dir + "asked")
				if strings.Contains(string(asked), "create ") || strings.Count(string(asked), "run ") != strings.Count(string(asked), "run --rm ") {
					t.Errorf("%s can leave a container: %s", which, asked)
				}
			}
			if said["go"] != said["py"] || c.want == "" && said["go"] != "" || !strings.Contains(said["go"], c.want) {
				t.Errorf("want %q\ngo %q\npy %q", c.want, said["go"], said["py"])
			}
		})
	}
}

// TestParityImageUserAfterThePull: Docker does not have the image before the run.
// The word comes after the pull and before the worker starts, and stands beside
// the verdict.
func TestParityImageUserAfterThePull(t *testing.T) {
	if runtime.GOOS != "linux" || os.Geteuid() == 0 {
		t.Skip("all files belong to the caller, or the caller is root")
	}
	const id = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	for _, which := range []string{"py", "go"} {
		dir := printedTrial(t, "true", "test -e made", "true", "[runner]\ntype = \"docker\"\nimage = \"img:1\"\n")
		put(t, dir+"bin/docker", strings.ReplaceAll(`#!/bin/sh
case "$1 $2" in
"image inspect") test -e HERE/pulled || exit 1; case "$*" in *User*) echo 54321:54321 ;; *) echo sha256:one ;; esac ;;
pull*) touch HERE/pulled ;;
create*) echo `+id+` ;;
start*) touch HERE/started ;;
rm*) touch HERE/removed ;;
"container inspect") test ! -e HERE/removed || { echo "Error: No such container: x" >&2; exit 1; }; case "$*" in *State*) echo '{"Status":"exited","ExitCode":0,"StartedAt":"2026-01-01T00:00:00Z"}' ;; *) echo sha256:one ;; esac ;;
*) echo 1 ;;
esac
`, "HERE/", dir))
		for path, mode := range map[string]os.FileMode{"bin/docker": 0o755, "fixture": 0o755} {
			if err := os.Chmod(dir+path, mode); err != nil {
				t.Fatal(err)
			}
		}
		out, _ := output(t, which, dir, "PATH="+dir+"bin:"+os.Getenv("PATH"), "run", "trial.toml", "--no-synthesis")
		if !here(dir+"started") || strings.Count(out, "works as user 54321:54321, who cannot write in the workspace") != 1 ||
			!strings.Contains(out, "failed (the worker's container worked as user 54321:54321") {
			t.Errorf("%s: %s", which, out)
		}
	}
}

// output runs a CLI with one more variable and gives back all it printed.
func output(t *testing.T, which, dir, variable string, args ...string) (string, int) {
	t.Helper()
	argv := []string{goBin}
	if which == "py" {
		argv = []string{python, "-I", filepath.Join(root, "skills", "ajx", "bin", "ajx")}
	}
	cmd := exec.Command(argv[0], append(argv[1:], args...)...)
	cmd.Dir, cmd.Env = dir, env(variable)
	said, _ := cmd.CombinedOutput()
	return string(said), cmd.ProcessState.ExitCode()
}
