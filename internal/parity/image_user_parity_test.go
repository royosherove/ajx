package parity

import (
	"fmt"
	"os"
	"runtime"
	"strings"
	"testing"
)

// dockerWithUser is a stand-in docker whose image has a user: it answers what ajx
// asks before a worker starts, and notes what it was asked. As the real one, cp
// gives a tar: zeros stand before the first line.
const dockerWithUser = `#!/bin/sh
echo "$*" >> HERE/asked
case "$1 $2" in
"image inspect") cat HERE/user ;;
info*) cat HERE/security ;;
create*) echo made ;;
cp*) printf 'head\0\0'; case "$3" in */passwd) cat HERE/passwd ;; *) cat HERE/group ;; esac ;;
rm*) ;;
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
		mode                   os.FileMode
		want                   string // "" for no word
	}{
		{name: "a number", user: "54321", want: "works as user 54321, who cannot write in the workspace, so right work counts as failed. Put " + cure},
		{name: "a name", user: "app", want: "works as user app, who cannot write"},
		{name: "a name in args", args: `"--user=app"`, want: "works as user app, who cannot write"},
		{name: "a number that the image does not know", user: "999", mode: 0o775, want: "works as user 999, who cannot write"},
		{name: "a group without the right", user: "team", want: "works as user team, who cannot write"},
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
			put(t, dir+"passwd", fmt.Sprintf("root:x:0:0::/:/bin/sh\napp:x:54321:54321::/:/bin/sh\nteam:x:54322:54322::/:/bin/sh\nme:x:%d:54323::/:/bin/sh\n", uid))
			put(t, dir+"group", fmt.Sprintf("root:x:0:\nus:x:%d:other,team\n", gid))
			if c.mode == 0 {
				c.mode = 0o755
			}
			for path, mode := range map[string]os.FileMode{"bin/docker": 0o755, "fixture": c.mode} {
				if err := os.Chmod(dir+path, mode); err != nil {
					t.Fatal(err)
				}
			}
			said := map[string]string{}
			for _, which := range []string{"py", "go"} {
				out, _ := output(t, which, dir, "PATH="+dir+"bin:"+os.Getenv("PATH"), "doctor", "trial.toml")
				for _, line := range strings.Split(out, "\n") {
					if strings.Contains(line, "the worker in image") {
						said[which] += line
					}
				}
				asked, _ := os.ReadFile(dir + "asked")
				if strings.Count(string(asked), "create ") != strings.Count(string(asked), "rm -f -v made") {
					t.Errorf("%s left a container: %s", which, asked)
				}
			}
			if said["go"] != said["py"] || c.want == "" && said["go"] != "" || !strings.Contains(said["go"], c.want) {
				t.Errorf("want %q\ngo %q\npy %q", c.want, said["go"], said["py"])
			}
		})
	}
}
