package util

import (
	"regexp"
	"strings"
)

// ShellQuote quotes one argument for a POSIX shell, matching shlex.quote.
// It leaves only the ASCII shell-safe character set unquoted.
func ShellQuote(s string) string {
	if s == "" {
		return "''"
	}
	for _, c := range s {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune("@%+=:,./-_", c)) {
			return "'" + strings.ReplaceAll(s, "'", `'"'"'`) + "'"
		}
	}
	return s
}

// ShellJoin quotes an argument vector for a POSIX shell, matching shlex.join.
// Prefer passing argv directly when a shell is not required.
func ShellJoin(argv []string) string {
	out := make([]string, len(argv))
	for i, arg := range argv {
		out[i] = ShellQuote(arg)
	}
	return strings.Join(out, " ")
}

var passwordInAddress = regexp.MustCompile(`((?:^|://)[^/?#:\s]*):[^/?#\s]*@`) // docker takes one without tcp:// too

// WithoutPassword is an address of docker, or docker's words with one, without the password in it: docker does not use one, and refuses
// it for ssh. Its user stays.
func WithoutPassword(address string) string {
	return passwordInAddress.ReplaceAllString(address, "$1@")
}

// DockerPlace says which docker the variables of a container record name, also as
// the command that a person types in any shell; no variables: not known.
func DockerPlace(env map[string]string) (where map[string]string, docker string) {
	where, docker = map[string]string{}, "docker"
	if name := env["DOCKER_CONTEXT"]; name != "" {
		where["DOCKER_CONTEXT"], docker = name, "docker --context "+ShellQuote(name)
		if name == "default" { // that one means DOCKER_HOST, where the shell has one
			docker = "env -u DOCKER_HOST " + docker
		}
	}
	if host := WithoutPassword(env["DOCKER_HOST"]); host != "" { // docker takes it before the other; an older ajx recorded the password too
		where["DOCKER_HOST"], docker = host, "docker --host "+ShellQuote(host)
	}
	return where, docker
}
