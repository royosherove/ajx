package runner

import "testing"

// Only a task that still has to start runs beside another one.
func TestAttemptsThatOnlyCleanUpAreNotCountedAsRunningBeside(t *testing.T) {
	stage := func(name, status string) M { return M{"stages": M{name: M{"status": status}}} }
	cut := stage("prepare", "error")
	cut["setup_started"] = true
	fresh := &Run{State: M{"stages": M{}}}
	setAtOnce([]*Run{{State: cut}, {State: stage("execute", "running")}, {State: stage("execute", "done")}, fresh}, 3)
	if fresh.atOnce != 1 {
		t.Errorf("one task to start: %d at once", fresh.atOnce)
	}
	setAtOnce([]*Run{fresh, {State: M{"stages": M{}}}, {State: M{"stages": M{}}}}, 2)
	if fresh.atOnce != 2 {
		t.Errorf("three tasks to start, parallel 2: %d at once", fresh.atOnce)
	}
}
