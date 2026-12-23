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

func TestAsksPort(t *testing.T) {
	for command, want := range map[string]bool{
		"curl -fs http://localhost:3000/":                          true,
		"pg_isready -h localhost -p 5432 || nc -z localhost 3000":  true,
		"until curl -s localhost:3000; do sleep 1; done":           true,
		"while ! nc -z localhost 3000; do sleep 1; done":           true,
		"bash -c 'exec 3<>/dev/tcp/localhost/3000'":                true,
		"echo > /dev/tcp/localhost/3000":                           true,
		"DB=x psql postgres://u@localhost:3000/db -c 'select 1'":   true,
		"if curl -s localhost:3000; then true; fi":                 true,
		"curl -s http://localhost:3000/ || true":                   true,
		"if ! curl -sf http://localhost:3000/; then exit 1; fi":    true,
		"python3 - <<E\nopen('http://localhost:3000')\nE":          true,
		"echo URL=http://localhost:3000 > .env":                    false,
		"export URL=http://localhost:3000":                         false,
		"URL=http://localhost:3000":                                false,
		"command -v curl && echo URL=http://localhost:3000 > .env": false,
		"! curl -s http://localhost:3000/":                         false,
		"cat > .env <<E\nURL=http://localhost:3000\nE":             false,
		"sed -i s,@,http://localhost:3000, .env":                   false,
		"curl http://localhost:3001":                               false,
	} {
		if got := AsksPort(command, 3000); got != want {
			t.Errorf("%s: %v", command, got)
		}
	}
	for command, want := range map[string]string{
		"curl -s http://127.0.0.1:3000/x | grep a":         "127.0.0.1",
		"curl http://[::1]:3000/":                          "::1",
		"curl http://localhost:3000/":                      "",
		"curl http://127.0.0.1:3000 http://[::1]:3000":     "",
		"curl http://127.0.0.1:3000 http://localhost:4000": "127.0.0.1",
		"nc -z 0.0.0.0 3000":                               "",
	} {
		if got := PortAddress(command, 3000); got != want {
			t.Errorf("%s: %q, want %q", command, got, want)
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

func TestOnlyAsks(t *testing.T) {
	for command, want := range map[string]bool{
		"curl -fsS http://localhost:3000/index.html | grep -q RIGHT":               true,
		"curl -s --max-time 5 -o out.txt 'http://127.0.0.1:3000/a?b'":              true,
		"curl -s localhost:3000/page.txt | grep GOOD":                              true,
		"curl -s -o /dev/null -w '%{http_code}' http://localhost:3000/ | grep 200": true,
		"wget -q http://localhost:3000/":                                           true,
		"curl http://localhost:3000/ || curl http://localhost:4000/":               false,
		"grep -q 'curl http://localhost:3000/' README.md":                          false,
		"# by hand: curl http://localhost:3000/\ntest -f out.txt":                  false,
		"curl -H 'Origin: http://localhost:3000' http://example.com":               false,
		"curl -x proxy.local http://localhost:3000/":                               false,
		"flock l sh -c 'curl http://localhost:3000/'":                              false,
		"docker exec app curl http://localhost:3000/":                              false,
		"curl http://localhost:3000/ | grep a\ntest -f out.txt":                    false,
		"curl http://localhost:4000/":                                              false,
	} {
		if got := OnlyAsks(command, 3000); got != want {
			t.Errorf("%s: %v", command, got)
		}
	}
}
