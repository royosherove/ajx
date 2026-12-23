package runner

import "sync"

// crowd counts the attempts of one call that are at work at the same time. An
// attempt is at work from its first stage in the call until it is through: its
// checks, its report and its clean-up slow the task of another one down too.
type crowd struct {
	mu      sync.Mutex
	limit   int // no more than this many can be at work
	working map[*Run]bool
	tasks   map[*Run]int // running tasks, each with the most attempts at work since it started
}

func newCrowd(limit int) *crowd {
	return &crowd{limit: max(1, limit), working: map[*Run]bool{}, tasks: map[*Run]int{}}
}

// starts notes that r starts a stage.
func (c *crowd) starts(r *Run, stage string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.working[r] = true
	if stage == "execute" {
		c.tasks[r] = 0
	}
	for task, most := range c.tasks {
		c.tasks[task] = max(most, len(c.working))
	}
}

// taskEnded returns the most attempts that were at work while r did its task.
func (c *crowd) taskEnded(r *Run) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	most := c.tasks[r]
	delete(c.tasks, r)
	return max(1, most)
}

// leaves notes that r is through.
func (c *crowd) leaves(r *Run) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.working, r)
	delete(c.tasks, r)
}
