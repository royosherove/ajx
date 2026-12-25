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
