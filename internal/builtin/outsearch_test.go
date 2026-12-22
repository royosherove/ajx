package builtin

import (
	"math/rand"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/royosherove/ajx/internal/plugin"
	"github.com/royosherove/ajx/internal/util"
)

func shellCheck(t *testing.T, run, pattern string) M {
	t.Helper()
	res, err := ShellCheck(M{"run": run, "expect_stdout": pattern, "timeout": 30}, &plugin.Ctx{Workspace: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func TestExpectStdoutLooksAtTheWholeOutput(t *testing.T) {
	long := "i=0; while [ $i -lt 4000 ]; do echo 123456789; i=$((i+1)); done"
	for _, c := range []struct {
		run, pattern string
		passed       bool
		detail       string
	}{
		{"echo id,item; " + long, "^id,item$", true, "exit=0"},
		{long, "absent", false, "exit=0; expect_stdout not found"},
		{"echo hit; " + long + "; exit 3", "hit", false, "exit=3"},
		{long + "; printf 'one tw'; sleep 0.3; printf 'o three'", "^one two three$", true, "exit=0"},
		{"printf 'no line end'", "end$", true, "exit=0"},
		{`printf 'ok\r\nnext\r\n'`, "^ok$", true, "exit=0"},
		{`printf 'a\377b\n'`, "^a.b$", true, "exit=0"},
		{`printf 'a\342\202b\n'`, "^a.b$", true, "exit=0"},
		{long + `; printf '\303'; sleep 0.2; printf '\251t\303\251'`, "^été$", true, "exit=0"},
	} {
		res := shellCheck(t, c.run, c.pattern)
		if res["passed"] != c.passed || res["detail"] != c.detail || len([]rune(util.S(res["stdout"]))) > 8000 {
			t.Errorf("%.60q with %q: passed=%v detail=%v", c.run, c.pattern, res["passed"], res["detail"])
		}
	}
}

func TestOutputSearchAnswersAsOnTheWholeText(t *testing.T) {
	rng := rand.New(rand.NewSource(5))
	for _, pattern := range []string{"^ab$", "a$", `b\b`, "a.*b", `ab[\s\S]*c$`, `\Aab`, "^$", `ab\n+c`} {
		re := regexp.MustCompile("(?m)" + pattern)
		for range 200 {
			text := make([]byte, rng.Intn(60))
			for i := range text {
				text[i] = "aabc \n\r"[rng.Intn(7)]
			}
			s := newOutputSearch(re, time.Minute)
			for rest := text; len(rest) > 0; {
				n := 1 + rng.Intn(len(rest))
				_, _ = s.Write(rest[:n])
				rest = rest[n:]
			}
			whole := strings.ReplaceAll(strings.ReplaceAll(string(text), "\r\n", "\n"), "\r", "\n")
			got, problem := s.found("")
			if want := re.MatchString(whole); got != want || problem != "" {
				t.Fatalf("%q in %q: %v, want %v", pattern, text, got, want)
			}
		}
	}
}

func TestASlowSearchIsNotTheCommandsTime(t *testing.T) {
	// About 5 MB/s for this pattern: slower than the command's limit of a second.
	run := "yes '2026 ERROR request failed path=/ status=500 ms=3' | head -c 40000000; echo 'rollback done'"
	res, err := ShellCheck(M{"run": run, "expect_stdout": `(?s)ERROR.{0,500}rollback done`, "timeout": 1}, &plugin.Ctx{Workspace: t.TempDir()})
	if err != nil || res["passed"] != true || res["detail"] != "exit=0" {
		t.Errorf("%v %v %v", res["passed"], res["detail"], err)
	}
}

func TestASearchIsGivenUpAndTheEndIsStillLookedAt(t *testing.T) {
	line := []byte(strings.Repeat("ERROR request failed\n", 1000))
	re := regexp.MustCompile(`(?ms)ERROR.{0,500}done`)
	for tail, want := range map[string]bool{"ERROR all done\n": true, "nothing\n": false} {
		s := newOutputSearch(re, 50*time.Millisecond)
		began := time.Now()
		for range 2000 {
			_, _ = s.Write(line)
		}
		got, problem := s.found(tail)
		if took := time.Since(began); took > 5*time.Second || got != want || !strings.Contains(problem, "not all of the output") {
			t.Errorf("%q: %v %q after %v", tail, got, problem, took)
		}
	}
}
