package wizard

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"

	"github.com/royosherove/ajx/internal/testenv"
)

// A first-time person met "not installed, verified live, can report" on
// every row with no word on what the tags mean or whether to go on. The
// screen says both, in the line-based form too (it prints titles only).
func TestWorkerAgentScreenSaysWhatItsTagsMean(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("PATH", testenv.SystemPath()) // no agent CLI is installed here
	for _, line := range strings.Split(agentHelp(true), "\n") {
		if len(line) > 90 {
			t.Errorf("line too long for a 96-column terminal: %q", line)
		}
	}
	if strings.Contains(agentHelp(false), "not installed") {
		t.Errorf("with every agent installed the help still speaks of one that is not: %q", agentHelp(false))
	}
	lines := []string{"orders-cli", filepath.Join(t.TempDir(), "trial"), "Export the orders.", "", ""}
	var out bytes.Buffer
	o := Options{}
	_ = Ask(&o, IO{In: &lineReader{lines: lines}, Out: &out, Accessible: true}) // input ends: defaults
	for _, want := range []string{
		"One that is not installed can still be chosen: ajx doctor says what a run needs.",
		"verified live: tried as a worker in a real run.",
		"can report: it can also write the report.",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("the worker agent screen does not say %q:\n%s", want, out.String())
		}
	}
}
