package runner

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/royosherove/ajx/internal/spec"
	"github.com/royosherove/ajx/internal/util"
)

// The cases are shared with the Python suite (test_outside_links.py).
func TestLinksToOnePlaceOutsideAreTold(t *testing.T) {
	data, err := os.ReadFile("../../skills/ajx/tests/fixtures/outside_links.json")
	if err != nil {
		t.Fatal(err)
	}
	var shared struct {
		Cases []struct {
			Name, Make, First, Setup, Worker, Check, Note, Outcome, Hooks string
			Warn                                                   []string
			Env                                                    map[string]string
		}
	}
	if err := json.Unmarshal(data, &shared); err != nil || len(shared.Cases) != 58 {
		t.Fatal(err, len(shared.Cases))
	}
	for name, value := range map[string]string{"GIT_CONFIG_GLOBAL": os.DevNull, "GIT_CONFIG_NOSYSTEM": "1", "GIT_AUTHOR_NAME": "t",
		"GIT_AUTHOR_EMAIL": "t@example.com", "GIT_COMMITTER_NAME": "t", "GIT_COMMITTER_EMAIL": "t@example.com"} {
		t.Setenv(name, value)
	}
	quote := func(s string) string { data, _ := json.Marshal(s); return string(data) }
	for _, c := range shared.Cases {
		t.Run(c.Name, func(t *testing.T) {
			root := spec.Resolve(t.TempDir())
			sh := func(command string) {
				cmd := exec.Command("sh", "-c", command)
				cmd.Dir = root
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("%s: %v %s", command, err, out)
				}
			}
			sh(c.Make)
			sp := loadSpec(t, writeTrial(t, root, "fixture_dir = \"proj\"\n[[setup]]\nrun = "+quote(util.OrStr(c.First, "true"))+"\n[[setup]]\nrun = "+quote(c.Setup)+"\n[[verify]]\nname = \"c\"\nrun = "+quote(c.Check)+"\n"+
				"[adapters.sh1]\nversion = [\"true\"]\nexecute = [\"/bin/sh\", \"-c\", "+quote(c.Worker)+"]\n", "[[cells]]\nid = \"a\"\nharness = \"sh1\"\n"))
			for name, value := range c.Env {
				t.Setenv(name, strings.ReplaceAll(value, "@R@", root))
			}
			warned := spec.OutsideLinkWarnings(sp)
			if len(warned) != len(c.Warn) {
				t.Fatalf("warnings: %q", warned)
			}
			for i, want := range c.Warn {
				if !strings.Contains(warned[i], want) {
					t.Errorf("no %q in %q", want, warned[i])
				}
			}
			if told := spec.LeftOutNotes(sp); len(told) > 1 || (len(told) == 1) != (c.Hooks != "") || !strings.Contains(strings.Join(told, ""), c.Hooks) {
				t.Errorf("about hooks: %q", told)
			}
			r := newRun(t, sp, nil)
			state, err := r.Go(context.Background(), []string{"prepare", "execute", "verify", "teardown", "archive"}, false)
			if err != nil {
				t.Fatal(err)
			}
			verify, _ := r.readMap("verify.json")
			outcome, note := util.S(verify["outcome"]), strings.Join(util.Strings(verify["check_notes"]), "\n")
			if outcome != c.Outcome || !strings.Contains(note, c.Note) || (note == "") != (c.Note == "") {
				t.Errorf("%s, note %q, state %v", outcome, note, state["link_copies_before"])
			}
		})
	}
}
