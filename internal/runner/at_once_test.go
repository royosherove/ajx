package runner

import "testing"

// Whatever an attempt still has to do in this call can slow the task of another one down.
func TestAttemptsWithWorkLeftCountAsAtWorkAtOnce(t *testing.T) {
	made := func(open ...string) *Run {
		stages := M{}
		for _, s := range Stages {
			stages[s] = M{"status": "done"}
		}
		for _, s := range open {
			delete(stages, s)
		}
		return &Run{State: M{"stages": stages}}
	}
	fresh, finished, unchecked := &Run{State: M{"stages": M{}}}, made(), made("verify", "render")
	cut := made("execute", "verify", "narrate")
	cut.State["setup_started"], cut.stages()["prepare"] = true, M{"status": "error"}
	for name, c := range map[string]struct {
		beside []*Run
		stages []string
		want   int
	}{
		"alone":                       {nil, nil, 1},
		"beside a finished one":       {[]*Run{finished}, nil, 1},
		"beside one to check":         {[]*Run{unchecked}, nil, 2},
		"checks not wanted":           {[]*Run{unchecked}, []string{"prepare", "execute"}, 1},
		"beside one with a cut setup": {[]*Run{cut}, nil, 1},
		"never above parallel":        {[]*Run{unchecked, made("verify"), made("verify")}, nil, 3},
	} {
		setAtOnce(append(c.beside, fresh), 3, c.stages)
		if fresh.atOnce != c.want {
			t.Errorf("%s: %d at once, want %d", name, fresh.atOnce, c.want)
		}
	}
}
