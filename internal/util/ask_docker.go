package util

import (
	"context"
	"os/exec"
	"strings"
	"time"
)

// AskDocker gives the lines of docker's answer; false when it gives none in this time.
func AskDocker(most time.Duration, docker string, env []string, args ...string) ([]string, bool) {
	limit, stop := context.WithTimeout(context.Background(), most)
	defer stop()
	cmd := exec.CommandContext(limit, docker, args...)
	cmd.Env, cmd.WaitDelay = env, time.Second // a wrapper can leave its child behind
	out, err := cmd.Output()
	return strings.FieldsFunc(string(out), func(c rune) bool { return c == '\n' }), err == nil
}
