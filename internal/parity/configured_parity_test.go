package parity

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

// TestParityConfiguredInPlace: one NOTE before each start, never a warning, and gone with the [[setup]] that it prints.
func TestParityConfiguredInPlace(t *testing.T) {
	dir := printedTrial(t, "true", "true", "true", "")
	put(t, dir+"fixture/config.status", "ac_pwd='"+dir+"fixture'\nsrcdir='.'\n")
	line, cure := regexp.MustCompile(`(?m)^.*configure worked in.*$`), ""
	for _, args := range [][]string{{"validate"}, {"doctor", "--offline"}, {"run", "--dry-run"}, {"run"}} {
		var said [2]string
		for i, which := range []string{"py", "go"} {
			r := runCLI(t, which, dir, append(args, dir+"trial.toml")...)
			_ = os.RemoveAll(dir + "own") // the next run starts it all again
			found := line.FindAllString(r.stdout+r.stderr, -1)
			if len(found) != 1 || !strings.Contains(found[0], "NOTE starting files: configure worked in ") {
				t.Fatalf("%s %v: %q\n%s", which, args, found, r.stdout+r.stderr)
			}
			_, said[i], _ = strings.Cut(found[0], "NOTE ")
			_, cure, _ = strings.Cut(said[i], "add a [[setup]] with ")
		}
		diff(t, strings.Join(args, " "), said[0], said[1])
	}
	cure, _, _ = strings.Cut(cure, ": it configures")
	cured := printedTrial(t, "true", "true", "true", "[[setup]]\n"+cure+"\n")
	put(t, cured+"fixture/config.status", "ac_pwd='"+cured+"fixture'\nsrcdir='.'\n")
	for _, which := range []string{"py", "go"} {
		if r := runCLI(t, which, cured, "validate", cured+"trial.toml"); r.code != 0 || line.MatchString(r.stdout) {
			t.Errorf("%s with %s: %s", which, cure, r.stdout+r.stderr)
		}
	}
}
