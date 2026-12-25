package parity

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

// TestParityDoctorLeavesNoComposeStack: what a [[preflight]] of doctor made with docker compose is removed,
// however it ended. A stack under a name of the trial stays, and one that docker keeps is told.
func TestParityDoctorLeavesNoComposeStack(t *testing.T) {
	const docker = `#!/bin/sh
echo "$*" >> HERE/calls
case "$1 $2" in
"compose up") echo "$COMPOSE_PROJECT_NAME" > HERE/stack ;;
"ps -aq") ! grep -q x HERE/silent || exit 1; case "$*" in *"compose.project=$(cat HERE/stack 2>/dev/null || echo none) "*oneoff) echo c1 ;; esac ;;
"network ls") ! grep -q x HERE/used || echo n1 ;;
"rm -fv") ! grep -q x HERE/stuck || exit 1; [ "$3" = c1 ] && rm HERE/stack ;;
esac
`
	const up = "docker compose up"
	for _, c := range []struct {
		name, run, more, file string // file: what docker does not do
		code, says            string
		stays                 bool
	}{
		{"it passes", up, "", "", "0", "", false},
		{"it fails after the start", up + "; exit 3", "", "", "1", "", false},
		{"its time is over", up + "; sleep 30", "timeout = 1\n", "", "1", "", false},
		{"the trial sets the name", up, "[env]\nCOMPOSE_PROJECT_NAME = \"mine\"\n", "", "0", "", true},
		{"docker keeps it", up, "", "stuck", "1", "FAILED docker compose: docker still has the docker compose stack of a [[preflight]], and the run may need its ports. " +
			"Remove it: `docker rm -fv $(docker ps -aq --filter label=com.docker.compose.oneoff=True --filter label=com.docker.compose.project=NAME); docker compose -p NAME down; docker volume rm $(docker volume ls -q --filter name=^NAME_)`", true},
		{"something else uses the network", up, "", "used", "0", "WARNING docker still has a network or volume of the docker compose stack of a [[preflight]], " +
			"because something else uses it. When that has ended, type `docker rm -fv $(docker ps -aq --filter label=com.docker.compose.oneoff=True --filter label=com.docker.compose.project=NAME); docker compose -p NAME down; docker volume rm $(docker volume ls -q --filter name=^NAME_)`", false},
		{"docker is silent", up, "", "silent", "0", "WARNING docker did not answer, so a docker compose stack of a [[preflight]] may be left. " +
			"When docker answers, type `docker rm -fv $(docker ps -aq --filter label=com.docker.compose.oneoff=True --filter label=com.docker.compose.project=NAME); docker compose -p NAME down; docker volume rm $(docker volume ls -q --filter name=^NAME_)`", true},
		{"docker is silent, no compose", "true", "", "silent", "0", "", false},
	} {
		names := map[string]bool{}
		for _, which := range []string{"py", "go", "go"} {
			dir := printedTrial(t, "true", "true", "true", "[[preflight]]\nname = \"p\"\nrun = \""+c.run+"\"\n"+c.more)
			put(t, dir+"fake/docker", strings.ReplaceAll(docker, "HERE/", dir))
			if err := os.Chmod(dir+"fake/docker", 0o755); err != nil {
				t.Fatal(err)
			}
			put(t, dir+"silent", "")
			put(t, dir+"stuck", "")
			put(t, dir+"used", "")
			if c.file != "" {
				put(t, dir+c.file, "x\n")
			}
			out := typed(t, which, dir, "export PATH="+dir+"fake:$PATH; ajx doctor trial.toml; echo exit $?")
			stack, _ := os.ReadFile(dir + "stack")
			calls, _ := os.ReadFile(dir + "calls")
			name := regexp.MustCompile(`ajx-doctor-[0-9a-f]{8}`).FindString(string(calls))
			if (len(stack) > 0) != c.stays || !strings.HasSuffix(out, "exit "+c.code+"\n") || !strings.Contains(out, strings.ReplaceAll(c.says, "NAME", name)) ||
				c.says == "" && strings.Contains(out, "stack of a [[preflight]]") || strings.Contains(string(calls), "volume ls -q --filter label") {
				t.Errorf("%s: %s: left %q, calls:\n%s\n%s", which, c.name, stack, calls, out)
			}
			if names[name] && name != "" {
				t.Errorf("%s: %s: two doctors have the project %s", which, c.name, name)
			}
			names[name] = true
		}
	}
}

// TestParityDoctorDoesNotWaitForASilentDockerInEachCell: one long wait and one line for a docker that does not answer, however many
// cells have variables of their own, and no question at all when the preflights start no program. A docker that is back is asked.
func TestParityDoctorDoesNotWaitForASilentDockerInEachCell(t *testing.T) {
	for _, c := range []struct {
		name, run   string
		asked, told int
		stays       bool
	}{
		{"a program", "test -e x || ls", 3, 1, false},
		{"only looks", "command -v sh >/dev/null 2>&1 && test -n x", 0, 0, false},
		{"a hidden command", `test a \>& ls`, 3, 1, false},
		{"back for the last cell", `echo up >> HERE/stack; [ "$N" != 2 ] || touch HERE/back`, 3, 1, false},
	} {
		for _, which := range []string{"py", "go"} {
			more := ""
			for _, n := range []string{"1", "2"} {
				more += "[[cells]]\nid = \"c" + n + "\"\nharness = \"sh1\"\nenv = { N = \"" + n + "\" }\n"
			}
			dir := printedTrial(t, "true", "true", "true", more)
			text, err := os.ReadFile(dir + "trial.toml")
			if err != nil {
				t.Fatal(err)
			}
			put(t, dir+"trial.toml", string(text)+"[[preflight]]\nname = \"p\"\nrun = '"+strings.ReplaceAll(c.run, "HERE/", dir)+"'\n")
			put(t, dir+"fake/docker", strings.ReplaceAll("#!/bin/sh\n[ \"$1\" != ps ] || echo ps >> HERE/calls\n[ -e HERE/back ] || exec sleep 60\n"+
				"sleep 0.3; case \"$1\" in ps) [ ! -e HERE/stack ] || echo c1 ;; rm) rm HERE/stack ;; esac\n", "HERE/", dir))
			if err := os.Chmod(dir+"fake/docker", 0o755); err != nil {
				t.Fatal(err)
			}
			out := typed(t, which, dir, "export PATH="+dir+"fake:$PATH; ajx doctor trial.toml; echo exit $?")
			calls, _ := os.ReadFile(dir + "calls")
			asked := strings.Count(string(calls), "ps")
			told := strings.Count(out, "WARNING docker did not answer in 10 seconds. If a [[preflight]] started a docker compose stack, it may be left.")
			_, err = os.Stat(dir + "stack")
			if (c.asked == 0) != (asked == 0) || asked < c.asked || told != c.told || (err == nil) != c.stays || !strings.HasSuffix(out, "exit 0\n") {
				t.Errorf("%s: %s: asked %d, told %d, left %v\n%s", which, c.name, asked, told, err == nil, out)
			}
		}
	}
}

// TestParityDoctorAnswersWhenItsFolderStays: a scratch folder that cannot be removed (here its parent is closed; in life root's files of
// a container) is named with a command that removes it, and does not decide the answer.
func TestParityDoctorAnswersWhenItsFolderStays(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root removes everything")
	}
	for _, which := range []string{"py", "go"} {
		dir := printedTrial(t, "true", "true", "true", "")
		at := dir + "it's here"
		if err := os.Mkdir(at, 0o755); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(at, 0o755) })
		text, err := os.ReadFile(dir + "trial.toml")
		if err != nil {
			t.Fatal(err)
		}
		put(t, dir+"trial.toml", string(text)+"[[preflight]]\nname = \"p\"\nrun = 'chmod a-w \"$TMPDIR\"'\n")
		out := typed(t, which, dir, "export TMPDIR=\"$PWD/it's here\"; ajx doctor trial.toml; echo exit $?")
		cure := regexp.MustCompile("Remove it: `sudo (rm -rf .*)`\n").FindStringSubmatch(out)
		if !strings.HasSuffix(out, "exit 0\n") || !strings.Contains(out, "\nREADY") || cure == nil || !strings.Contains(out, "WARNING doctor's temporary folder "+at+"/") {
			t.Errorf("%s: %s", which, out)
			continue
		}
		typed(t, which, dir, "chmod u+w \"it's here\"; "+cure[1])
		if left, _ := os.ReadDir(at); len(left) > 0 {
			t.Errorf("%s: %s left %v", which, cure[1], left)
		}
	}
}
