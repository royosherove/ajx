package runner

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/royosherove/ajx/internal/util"
)

// TestDockerMadeItWhileACommandOfTheWorkerRan: the table is that of test_docker_guard.py.
func TestDockerMadeItWhileACommandOfTheWorkerRan(t *testing.T) {
	var table struct {
		Calls []struct {
			Name, Made string
			Calls      []M
			Want       bool
		}
	}
	data, _ := os.ReadFile("../../skills/ajx/tests/docker_guard.json")
	if err := json.Unmarshal(data, &table); err != nil || len(table.Calls) == 0 {
		t.Fatal(err)
	}
	for _, c := range table.Calls {
		made, _ := util.ParseTS(c.Made)
		if got := workerMade(c.Calls, made, "w1", ""); got != c.Want {
			t.Errorf("%s: %v", c.Name, got)
		}
	}
}
