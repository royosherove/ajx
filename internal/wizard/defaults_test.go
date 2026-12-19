package wizard

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/royosherove/ajx/internal/plugin"
	"github.com/royosherove/ajx/internal/spec"
	"github.com/royosherove/ajx/internal/util"
)

// A plugin harness that wraps claude-code. Registered once for the package:
// the registry has no removal, and a fixed set keeps test order irrelevant.
func init() {
	plugin.RegisterHarness("team-agent", "/plugins/team.py", func() plugin.Harness {
		h, err := plugin.NewHarness("claude-code")
		if err != nil {
			panic(err)
		}
		return h
	})
}

func scaffold(t *testing.T, o Options) (string, util.M) {
	t.Helper()
	o.Dir = filepath.Join(t.TempDir(), "trial")
	if o.Product == "" {
		o.Product = "demo"
	}
	r, err := Write(o)
	if err != nil || !r.Valid {
		t.Fatalf("scaffold: %v %+v", err, r)
	}
	text, err := os.ReadFile(r.TrialFile)
	if err != nil {
		t.Fatal(err)
	}
	sp, err := spec.Load(r.TrialFile, spec.LoadOpts{SkipReadiness: true})
	if err != nil {
		t.Fatal(err)
	}
	return string(text), sp
}

func lineWith(t *testing.T, text, part string) string {
	t.Helper()
	for _, line := range strings.Split(text, "\n") {
		if strings.Contains(line, part) {
			return line
		}
	}
	t.Fatalf("no line with %q", part)
	return ""
}

// A first trial cannot run long or spend without a limit a person can see.
func TestScaffoldDefaultsLimitTimeAndSpend(t *testing.T) {
	text, sp := scaffold(t, Options{})
	if got := util.Int(util.Get(sp, "trial", "timeout_seconds"), 0); got != DefaultTimeout || DefaultTimeout != 900 {
		t.Fatalf("default time limit %d", got)
	}
	if got, ok := util.Num(util.Get(sp, "trial", "max_budget_usd")); !ok || got != DefaultBudgetUSD || DefaultBudgetUSD != 5 {
		t.Fatalf("claude-code enforces a spend cap, so the scaffold writes one: %v", util.Get(sp, "trial", "max_budget_usd"))
	}
	if line := lineWith(t, text, "max_budget_usd"); !strings.HasPrefix(line, "max_budget_usd = 5 ") || !strings.Contains(line, "enforced by claude-code") {
		t.Fatalf("spend cap line: %q", line)
	}
	if line := lineWith(t, text, "timeout_seconds"); !strings.HasPrefix(line, "timeout_seconds = 900 ") || !strings.Contains(line, "# ") {
		t.Fatalf("time limit line: %q", line)
	}
	if got := util.S(util.Get(sp, "trial", "workspace_root")); got != spec.Resolve("/tmp") {
		t.Fatalf("workspace_root changed: %s", got)
	}
}

func TestScaffoldSaysWhenTheHarnessCannotEnforceASpendCap(t *testing.T) {
	for _, h := range Harnesses(false) {
		if EnforcesBudget(h.Name) || plugin.Source("harness", h.Name) != "builtin" {
			continue
		}
		reporter := ""
		if !h.CanReport {
			reporter = "claude-code"
		}
		text, sp := scaffold(t, Options{Harness: h.Name, Reporter: reporter})
		if got := util.Get(sp, "trial", "max_budget_usd"); got != nil {
			t.Fatalf("%s: a cap nothing enforces was written: %v", h.Name, got)
		}
		line := lineWith(t, text, "max_budget_usd")
		if !strings.HasPrefix(line, "# max_budget_usd = ") || !strings.Contains(line, "not enforced by "+h.Name+": timeout_seconds is what limits a run") {
			t.Fatalf("%s: %q", h.Name, line)
		}
		budget := 2.5
		text, sp = scaffold(t, Options{Harness: h.Name, Reporter: reporter, MaxBudgetUSD: &budget})
		line = lineWith(t, text, "max_budget_usd")
		if got, _ := util.Num(util.Get(sp, "trial", "max_budget_usd")); got != 2.5 || !strings.Contains(line, "not enforced by "+h.Name) {
			t.Fatalf("%s: an explicit budget is kept and still labeled: %q", h.Name, line)
		}
	}
}

// A plugin harness may or may not forward the cap (one that wraps claude-code does), so the
// scaffold does not claim either way.
func TestScaffoldDoesNotGuessForAPluginHarness(t *testing.T) {
	text, sp := scaffold(t, Options{Harness: "team-agent"})
	line := lineWith(t, text, "max_budget_usd")
	if util.Get(sp, "trial", "max_budget_usd") != nil || !strings.HasPrefix(line, "# max_budget_usd = 5 ") ||
		!strings.Contains(line, "ajx cannot tell whether team-agent enforces this") || strings.Contains(line, "not enforced") {
		t.Fatalf("plugin harness: %q", line)
	}
	o := Options{Product: "demo", Harness: "team-agent"}
	if err := Resolve(&o); err != nil {
		t.Fatal(err)
	}
	if summary := Summary(o, false); !strings.Contains(summary, "ajx cannot tell whether team-agent enforces one") {
		t.Fatalf("summary guesses for a plugin harness:\n%s", summary)
	}
}

func TestInitFlagsOverrideTheDefaultLimits(t *testing.T) {
	budget := 12.5
	text, sp := scaffold(t, Options{Timeout: 3600, TimeoutSet: true, MaxBudgetUSD: &budget})
	if util.Int(util.Get(sp, "trial", "timeout_seconds"), 0) != 3600 {
		t.Fatalf("--timeout ignored: %s", lineWith(t, text, "timeout_seconds"))
	}
	if got, _ := util.Num(util.Get(sp, "trial", "max_budget_usd")); got != 12.5 {
		t.Fatalf("--max-budget-usd ignored: %s", lineWith(t, text, "max_budget_usd"))
	}
	if line := lineWith(t, text, "timeout_seconds"); !strings.Contains(line, "# ") {
		t.Fatalf("an explicit time limit keeps its comment: %q", line)
	}
}

// Trial files written before these defaults omit or set the keys themselves; they load as before.
func TestOlderTrialsKeepTheirLimits(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "task-prompt.md"), []byte("x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for body, want := range map[string]int{"": 1800, "timeout_seconds = 1800\n": 1800, "timeout_seconds = 300\n": 300} {
		path := filepath.Join(dir, "trial.toml")
		text := "[trial]\nid = \"old\"\nproduct = \"p\"\n" + body + "[task]\nprompt_file = \"task-prompt.md\"\n[[cells]]\nid = \"c\"\nharness = \"claude-code\"\n"
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		sp, err := spec.Load(path, spec.LoadOpts{SkipReadiness: true})
		if err != nil {
			t.Fatal(err)
		}
		if util.Int(util.Get(sp, "trial", "timeout_seconds"), 0) != want || util.Get(sp, "trial", "max_budget_usd") != nil {
			t.Fatalf("%q: %v %v", body, util.Get(sp, "trial", "timeout_seconds"), util.Get(sp, "trial", "max_budget_usd"))
		}
	}
}

func TestSummaryShowsTheDefaultLimits(t *testing.T) {
	o := Options{Product: "demo"}
	if err := Resolve(&o); err != nil {
		t.Fatal(err)
	}
	summary := Summary(o, false)
	if !strings.Contains(summary, "900s") || !strings.Contains(summary, "$5 per worker run, enforced by claude-code; excludes reporting") {
		t.Fatalf("summary hides the default limits:\n%s", summary)
	}
	o = Options{Product: "demo", Harness: "codex"}
	if err := Resolve(&o); err != nil {
		t.Fatal(err)
	}
	if summary = Summary(o, false); !strings.Contains(summary, "900s") || !strings.Contains(summary, "not enforced by codex") {
		t.Fatalf("summary hides that codex has no spend cap:\n%s", summary)
	}
	budget := 2.5
	o.MaxBudgetUSD = &budget
	if summary = Summary(o, false); !strings.Contains(summary, "$2.5 per worker run, recorded only: not enforced by codex") {
		t.Fatalf("summary presents a budget codex ignores as a cap:\n%s", summary)
	}
}
