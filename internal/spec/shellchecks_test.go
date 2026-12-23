package spec

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/royosherove/ajx/internal/util"
)

// test_shellchecks.py has the same tables.
var lostFailures = []struct{ cmd, command, why string }{
	{"test -f a\ntest -f b", "test -f a", "line"},
	{"test -f a; test -f b", "test -f a", "line"},
	{"pytest -q\necho done", "pytest -q", "line"},
	{"cd app\ngrep -q x f\ntest -f g", "grep -q x f", "line"},
	{"test -f a && echo ok\ntest -f b && echo ok", "test -f a && echo ok", "line"},
	{"python3 - <<'PY'\nassert 1\nPY\ntest -f b", "python3 -", "line"},
	{"server & P=$!\nsleep 1\ncurl -sf localhost:3000\nkill $P", "curl -sf localhost:3000", "line"},
	{"bash -c 'test -f a; test -f b'", "test -f a", "line"},
	{"if true; then\n test -f a\n test -f b\nfi", "test -f a", "line"},
	{"for f in a b; do test -f $f; done", "test -f $f", "loop"},
	{"npm test 2>&1 | tee log.txt", "npm test | tee log.txt", "pipe"},
	{"set -e\n! grep -q TODO a\ntest -f b", "! grep -q TODO a", "kept"},
	{"set -e\ntest -f a && test -f b\ntest -f c", "test -f a && test -f b", "kept"},
	{"set -e\nbash -c 'bad; good'", "bad", "line"},
	{"ls | while read f; do test -s \"$f\"; done\ntest -f b", "test -s \"$f\"", "loop"},
	{"ls | while read f; do test -s \"$f\" || exit 1; done\ntest -f b", "test -s \"$f\" || exit 1", "inner"},
	{"(npm run build; npm test) || exit 1", "npm run build", "line"},
	{"test -f a || { echo no; exit 1; }\nnpm run lint\nnpm test", "npm run lint", "line"},
	{"# don't skip\nnpm run lint # it's\nnpm test", "npm run lint", "line"},
	{"{ npm run lint; npm test; } 2>&1 | tee log", "{ ... } | tee log", "pipe"},
	{"pytest && echo PASS || echo FAIL", "pytest && echo PASS || echo FAIL", "answer"},
	{"curl -f https://bob:secret-word@h/x\ntest -f b", "curl -f https://***@h/x", "line"},
	{"[ \"$(./app 1 2)\" = \"3\" ]\n[ \"$(./app \"2\" 2)\" = \"4\" ]", "[ \"$(./app 1 2)\" = \"3\" ]", "line"},
	{"npm run build || (echo bad; exit 1)\nnpm test", "npm run build || ( ... )", "inner"},
	{"test -f ${OUT}/a.txt\nnpm test", "test -f ${OUT}/a.txt", "line"},
	{"cut -d' ' -f1 a\nnpm test", "cut -d' ' -f1 a", "line"},
}

var noLostFailures = []string{
	"test -f a", "test -f a # first\n", "set -e\ntest -f a\ntest -f b", "set -eu\npytest\ntest -f b", "cd x && pytest", "X=1\ntest -f $X",
	"out=$(cat f)\ntest \"$out\" = x", "test -f a && \\\ntest -f b", "test -f a &&\n test -f b", "mkdir -p t\ncp a t\npytest t", "npm ci\nnpm test",
	"pytest\ncode=$?\ntest $code = 0", "if ! test -f a; then echo no; exit 1; fi\ntest -f b", "test -f a || exit 1\ntest -f b",
	"test -f a || { echo no; exit 1; }\ntest -f b", "fail() { echo \"$1\"; exit 1; }\ntest -f a || fail \"no a\"\ntest -f b",
	"for i in 1 2 3; do curl -sf x && break; sleep 1; done\ncurl -sf x", "python3 - <<'PY'\nimport os\nassert os.path.exists('a')\nPY",
	"cat a | grep -q x", "bash -ec 'test -f a; test -f b'", "bash -euo pipefail -c 'npm test | tee l'", "[ -f .env ] && . ./.env\nnpm test",
	"while ! curl -s x; do sleep 1; done\ntest -f a", "case $x in a) b;; esac\ntest -f b", ". .venv/bin/activate\npytest",
	"for f in a b; do test -s \"$f\" || exit 1; done",
	"set -Eeuo pipefail\nnpm run lint\nnpm test",
	"grep -q TODO a && (echo t; exit 1)\npytest",
	"grep -q TODO a && { echo t; exit 1; }\npytest",
	"fail() {\n echo \"F: ${1}\"\n exit 1\n}\ngrep -q TODO s && fail \"x\"\ntest -f a || fail \"no a\"\ntest -f b",
	"ls | while read f; do test -s \"$f\" || exit 1; done || exit 1\ntest -f b",
	"(npm run build || exit 1; npm test) || exit 1",
	"bash -c 'diff <(sort a) <(sort b)'",
	"node s.js & disown\ntest -f a",
	"test \"$?\" = 0; test -f a",
	"files=(a.txt b.txt)\nfor f in \"${files[@]}\"; do test -f \"$f\" || exit 1; done",
	"grep -q 'it'\\''s; ok' note.txt",
	"(( n > 3 ))\ntest -f a",
	"[ \"$(cat a)\" = \"1\" ] || exit 1\necho \"ok\"\nnpm run x || exit 1\nnpm test",
	"function die { echo \"$1\"; exit 1; }\nnpm run build || die \"b\"\nnpm test",
	"eval \"npm run x || exit 1\"\nnpm test",
}

var missingPrograms = []struct {
	run    string
	code   int
	stderr string
	want   string
}{
	{"a >&2; $MY_TOKEN x", 127, "/bin/sh: line 1: abcdQlongvalue: command not found", "(/bin/sh: line 1: ...: command not found)"},
	{"gone -q", 127, "/bin/sh: 1: gone: not found\n", "was not found (/bin/sh: 1: gone: not found). If the worker was to install it"},
	{"gone", 127, "", "was not found (exit 127)"},
	{"exit 127", 127, "some words\n", "was not found (exit 127)"},
	{"./x", 126, "/bin/sh: line 0: ./x: Permission denied", "could not be started (/bin/sh"},
	{"./build/app", 127, "/bin/sh: line 1: ./build/app: No such file or directory", "If the worker was to make it"},
	{"! gone", 0, "/bin/sh: line 1: gone: command not found", "The check passed without it"},
	{"! gone || exit 1", 0, "/bin/sh: line 1: gone: command not found", "The check passed without it"},
	{"gone || grep x a", 0, "/bin/sh: 1: gone: not found", ""},
	{"python3 t.py", 0, "sh: foo: not found", ""},
	{"./chk.sh", 1, "./chk.sh: line 2: jqq: command not found", "was not found (./chk.sh"},
	{"python3 -m pytest", 1, "/usr/bin/python3: No module named pytest", "was not found (/usr"},
	{"gone", 1, "error: page not found", ""},
	{"gone", 1, "", ""},
	{"./app get k", 1, "./app: k: not found", ""},
	{"! jqq .x a 2>&1", 0, "/bin/sh: 1: jqq: not found", "passed without it"},
	{"! jqq '.a || .b' a", 0, "/bin/sh: 1: jqq: not found", "passed without it"},
}

func TestAFailureThatTheShellPassesOver(t *testing.T) {
	for _, c := range lostFailures {
		if command, why := LostFailure(c.cmd, "verify", false); command != c.command || why != c.why {
			t.Errorf("%q: %q %q", c.cmd, command, why)
		}
	}
	for _, cmd := range noLostFailures {
		if command, why := LostFailure(cmd, "verify", false); command != "" {
			t.Errorf("%q: warned of %q (%s)", cmd, command, why)
		}
	}
	// What only prepares a check is the work of a setup; a check of the output sees what a command printed.
	if command, _ := LostFailure("npm ci\nnpm run build", "setup", false); command != "npm ci" {
		t.Errorf("setup: %q", command)
	}
	if command, _ := LostFailure("./report\n./total", "verify", true); command != "" {
		t.Errorf("expect_stdout: %q", command)
	}
}

func TestAProgramThatIsNotThere(t *testing.T) {
	bin := t.TempDir()
	os.WriteFile(filepath.Join(bin, "here"), []byte("#!/bin/sh\n"), 0o755)
	t.Setenv("PATH", bin)
	for cmd, want := range map[string]string{
		"here && gone-1 -q": "gone-1", "timeout-x 5 here": "timeout-x", "test \"$(gone-2 .a f)\" = 1": "gone-2", "here | gone-3": "gone-3",
		"./gone": "", "/opt/gone": "", "$TOOL x": "", "gone || here": "", "command -v gone && gone": "", ". env/bin/activate\ngone": "",
		"PATH=$PWD/bin:$PATH gone": "", "x=(gone b)": "", "(( gone > 3 ))": "", "here 'a'\\''; gone'": "", "test -f a; [ -f b ]; echo x": "", "if gone; then here; fi": "", "gone() { here; }\ngone": "",
	} {
		sp := util.M{"verify": []any{util.M{"type": "shell", "name": "c", "run": cmd}}, "adapters": util.M{"a": util.M{"execute": []any{"true"}}}}
		got := MissingProgramWarnings(sp, []PlanItem{{Cell: util.M{"id": "a", "harness": "a"}, Rep: 1}})
		if want == "" && len(got) > 0 || want != "" && (len(got) != 1 || !strings.Contains(got[0], " starts "+want+",")) {
			t.Errorf("%q: %q, want %q", cmd, got, want)
		}
		sp["setup"] = []any{util.M{"run": "npm install -g x"}}
		if got := MissingProgramWarnings(sp, []PlanItem{{Cell: util.M{"id": "a", "harness": "a"}, Rep: 1}}); len(got) > 0 {
			t.Errorf("%q: a setup may install it: %q", cmd, got)
		}
	}
	for _, c := range missingPrograms {
		got := ProgramMissing(util.M{"type": "shell", "run": c.run}, util.M{"exit_code": int64(c.code), "stderr": c.stderr, "passed": c.code == 0})
		if c.want == "" && got != "" || !strings.Contains(got, c.want) {
			t.Errorf("%q %d %q: %q", c.run, c.code, c.stderr, got)
		}
	}
	if got := ProgramMissing(util.M{"type": "shell", "run": "gone", "expect_exit": 127}, util.M{"exit_code": int64(127), "passed": true}); got != "" {
		t.Errorf("a check that wants 127: %q", got)
	}
}
