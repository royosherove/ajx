package cli

import (
	"strings"
	"testing"
)

func TestInitHelpStatesTheDefaultLimits(t *testing.T) {
	offline(t)
	code, out, _ := run(t, "init", "--help")
	help := strings.Join(strings.Fields(out), " ")
	if code != 0 || !strings.Contains(help, "worker time limit (default 900)") ||
		!strings.Contains(help, "default 5 where the harness enforces one") {
		t.Fatalf("init --help hides the default limits: %d %s", code, out)
	}
}
