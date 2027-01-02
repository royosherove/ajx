package util

import (
	"bytes"
	"os"
	"os/exec"
	"testing"
)

var shellQuoteCases = []struct{ arg, quoted string }{
	{"", "''"},
	{"abc_012-DEF", "abc_012-DEF"},
	{"@%+=:,./", "@%+=:,./"},
	{"two words", "'two words'"},
	{"c'd", `'c'"'"'d'`},
	{`a"b`, `'a"b'`},
	{`a\b`, `'a\b'`},
	{"a\nb\tc", "'a\nb\tc'"},
	{"café", "'café'"},
	{"工具", "'工具'"},
	{"~", "'~'"},
	{"$AJX_SHELL_TEST", "'$AJX_SHELL_TEST'"},
	{"$(printf expanded)", "'$(printf expanded)'"},
	{"`printf expanded`", "'`printf expanded`'"},
	{"*?[x]; | & > ( )", "'*?[x]; | & > ( )'"},
}

func TestShellQuotePreservesPOSIXSpelling(t *testing.T) {
	for _, tc := range shellQuoteCases {
		if got := ShellQuote(tc.arg); got != tc.quoted {
			t.Errorf("ShellQuote(%q) = %q, want %q", tc.arg, got, tc.quoted)
		}
	}
	if got := ShellJoin(nil); got != "" {
		t.Errorf("empty argv became %q", got)
	}
}

func TestShellJoinRoundTripsArgumentsWithoutExpansion(t *testing.T) {
	args := make([]string, len(shellQuoteCases))
	var want bytes.Buffer
	for i, tc := range shellQuoteCases {
		args[i] = tc.arg
		want.WriteString(tc.arg)
		want.WriteByte(0)
	}
	cmd := exec.Command("/bin/sh", "-c", `set -- `+ShellJoin(args)+`; printf '%s\000' "$@"`)
	cmd.Env = []string{"PATH=/usr/bin:/bin", "AJX_SHELL_TEST=expanded"}
	got, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want.Bytes()) {
		t.Fatalf("shell changed arguments:\n got %q\nwant %q", got, want.Bytes())
	}
}

// The password of an address of docker, and nothing else of it. The script before docker says the same, or it would take its own docker for another one.
func TestAnAddressOfDockerWithoutItsPassword(t *testing.T) {
	script, err := os.ReadFile("../../skills/ajx/assets/docker-guard.sh")
	if err != nil {
		t.Fatal(err)
	}
	from := bytes.Index(script, []byte("ajx_host=$DOCKER_HOST"))
	to := from + bytes.Index(script[from:], []byte("\n[ \"$ajx_host"))
	for address, want := range map[string]string{
		"tcp://bob:a:p%40w@far:2376": "tcp://bob@far:2376", "ssh://bob:apw@far": "ssh://bob@far", "tcp://:apw@far:1": "tcp://@far:1",
		"tcp://bob:a@b@far:1": "tcp://bob@far:1", "ssh://bob@far:22": "ssh://bob@far:22", "tcp://far:2376": "tcp://far:2376", "tcp://[::1]:1": "tcp://[::1]:1", "unix:///run/a b.sock": "unix:///run/a b.sock", "": "",
	} {
		if got := WithoutPassword(address); got != want {
			t.Errorf("%s: %s", address, got)
		}
		sh := exec.Command("/bin/sh", "-c", string(script[from:to])+"\nprintf %s \"$ajx_host\"")
		sh.Env = []string{"DOCKER_HOST=" + address}
		if got, err := sh.Output(); err != nil || string(got) != want {
			t.Errorf("the script, %s: %s %v", address, got, err)
		}
	}
	if got := WithoutPassword("Cannot connect to the Docker daemon at tcp://bob:apw@far:1. Is it a@b?"); got != "Cannot connect to the Docker daemon at tcp://bob@far:1. Is it a@b?" {
		t.Error(got)
	}
}
