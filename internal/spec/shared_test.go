package spec

import (
	"fmt"
	"testing"
)

func TestLocalPorts(t *testing.T) {
	for command, want := range map[string]string{
		"curl -f http://localhost:3000/x | grep a":                   "[3000]",
		"curl http://u:p@127.0.0.1:8080 http://LOCALHOST:8081":       "[8080 8081]",
		"nc -z 127.0.0.1 5432; echo > /dev/tcp/localhost/6379":       "[5432 6379]",
		"curl http://[::1]:9000/ http://0.0.0.0:9001":                "[9000 9001]",
		"curl https://localhost/ && curl http://localhost":           "[443 80]",
		"curl https://example.com:8443; echo localhost":              "[]",
		"curl http://mylocalhost:3000 localhost:99999":               "[]",
		"curl https://localhost.example.com http://localhost/2024/x": "[80]",
	} {
		if got := fmt.Sprint(LocalPorts(command)); got != want {
			t.Errorf("%s: %s, want %s", command, got, want)
		}
	}
}

func TestDockerUser(t *testing.T) {
	for _, c := range []struct {
		args []string
		want string
	}{{nil, ""}, {[]string{"--user", "1:2"}, "1:2"}, {[]string{"-u", "root", "--network", "none"}, "root"},
		{[]string{"--user=me"}, "me"}, {[]string{"-u1000"}, "1000"}, {[]string{"--ulimit", "x"}, ""}} {
		if got := DockerUser(c.args); got != c.want {
			t.Errorf("%v: %q, want %q", c.args, got, c.want)
		}
	}
}

func TestAsksPort(t *testing.T) {
	for command, want := range map[string]bool{
		"curl -s http://localhost:3000/ | grep a":         true,
		"x=$(/usr/bin/curl http://localhost:3000)":        true,
		"echo a > /dev/tcp/localhost/3000":                true,
		"grep -q http://localhost:3000 README.md":         false,
		"curl http://localhost:4000; echo localhost:3000": false,
	} {
		if got := AsksPort(command, 3000); got != want {
			t.Errorf("%s: %v", command, got)
		}
	}
}
