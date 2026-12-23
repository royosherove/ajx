package runner

import "testing"

// 0 always meant "no cap" to the worker, so removing the line changes nothing for a folder that ran with it.
func TestARecordedBudgetOfZeroIsNoCap(t *testing.T) {
	contract := func(budget any) M { return M{"limits": M{"max_budget_usd": budget}} }
	for _, tc := range []struct {
		before, after any
		changed       bool
	}{{int64(0), nil, false}, {0.0, nil, false}, {nil, int64(0), false}, {int64(0), int64(0), false}, {nil, nil, false},
		{int64(0), int64(5), true}, {int64(5), nil, true}, {int64(-1), nil, true}} {
		if got := ContractChanges(contract(tc.before), contract(tc.after)); (len(got) > 0) != tc.changed {
			t.Errorf("%v -> %v: %q", tc.before, tc.after, got)
		}
	}
}
