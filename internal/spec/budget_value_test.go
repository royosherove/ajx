package spec

import (
	"strings"
	"testing"
)

const budgetProblem = "trial.max_budget_usd must be a finite positive number; remove the line for no cap"

func TestASpendCapThatIsNoAmountIsRefused(t *testing.T) {
	for _, value := range []string{"0", "0.0", "-1", "nan", "inf", "-inf", "true", "false", `"5"`, `""`, "[1]", "{}", "2026-01-01"} {
		if _, _, err := loadProduct(t, "demo", "max_budget_usd = "+value); err == nil || err.Error() != budgetProblem {
			t.Errorf("%s: got %v", value, err)
		}
	}
	for _, line := range []string{"", "max_budget_usd = 5", "max_budget_usd = 0.01", "max_budget_usd = 2.5"} {
		if _, _, err := loadProduct(t, "demo", line); err != nil {
			t.Errorf("%q: got %v", line, err)
		}
	}
}

// A trial that already ran with such a value can still be read and cleaned up.
func TestASpendCapThatIsNoAmountStopsNoReportAndNoCleanup(t *testing.T) {
	for _, opts := range []LoadOpts{{Reads: true}, {CleanupOnly: true}} {
		if _, _, err := loadProductWith(t, "demo", "max_budget_usd = 0", opts); err != nil {
			t.Errorf("%+v: got %v", opts, err)
		}
	}
	if _, _, err := loadProductWith(t, "demo", "max_budget_usd = 0", LoadOpts{SkipReadiness: true}); err == nil ||
		!strings.Contains(err.Error(), "max_budget_usd") {
		t.Errorf("a console edit: got %v", err)
	}
}
