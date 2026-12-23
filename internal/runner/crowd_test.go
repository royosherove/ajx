package runner

import "testing"

// Whatever another attempt does in the call beside a task counts, whatever its records said before.
func TestATaskKnowsHowManyAttemptsWereAtWorkBesideIt(t *testing.T) {
	c, a, b, third := newCrowd(3), &Run{}, &Run{}, &Run{}
	c.starts(a, "execute")
	if n := c.taskEnded(a); n != 1 {
		t.Errorf("alone: %d", n)
	}
	c.starts(a, "verify")
	c.starts(b, "execute") // beside a's checks
	c.leaves(a)
	if n := c.taskEnded(b); n != 2 {
		t.Errorf("beside the checks of another: %d", n)
	}
	c.leaves(b)
	c.starts(a, "execute")
	c.starts(b, "extract") // a report that is redone, started during the task and over before it ends
	c.leaves(b)
	c.starts(third, "prepare")
	if n := c.taskEnded(a); n != 2 {
		t.Errorf("one after the other beside a task: %d", n)
	}
	c.leaves(a)
	c.starts(b, "execute")
	c.leaves(third)
	c.starts(a, "execute")
	if n, m := c.taskEnded(a), c.taskEnded(b); n != 2 || m != 2 {
		t.Errorf("two tasks: %d and %d", n, m)
	}
}
