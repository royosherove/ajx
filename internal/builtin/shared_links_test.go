package builtin

import (
	"os"
	"slices"
	"testing"

	"github.com/royosherove/ajx/internal/plugin"
	"github.com/royosherove/ajx/internal/util"
)

// What several links lead to lies beside the workspace: a container is given it
// too, and a runner that can hide it is known. The Python suite has the same
// (test_own_workspace.py).
func TestARunnerShowsWhatLiesBesideTheWorkspace(t *testing.T) {
	ws := t.TempDir() + "/ws"
	docker := &DockerRunner{RunnerBase: runnerBase(M{"image": "i"})}
	for _, there := range []bool{false, true} {
		if there {
			if err := os.Mkdir(util.SharedLinks(ws), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		argv, err := docker.Wrap([]string{"x"}, &plugin.Ctx{Workspace: ws}, nil)
		if err != nil || slices.Contains(argv, util.SharedLinks(ws)+":"+util.SharedLinks(ws)) != there {
			t.Errorf("there %v: %v %v", there, argv, err)
		}
	}
	for _, c := range []struct {
		prefix []any
		word   string
	}{{[]any{"nice", "-n", "5"}, ""}, {[]any{"ssh", "h", "cd {workspace} &&"}, ""}, {[]any{"env", "ROOT={workspace}"}, ""}, {[]any{"env", "-C", "{workspace}"}, ""}, {[]any{"docker", "exec", "-v", "{workspace}:/w"}, "{workspace}:/w"}, {[]any{"/usr/bin/bwrap", "--dev", "/dev"}, "/usr/bin/bwrap"},
		{[]any{"box", "--bind={workspace}"}, "--bind={workspace}"}, {[]any{"devcontainer", "exec", "--workspace-folder", "{workspace}"}, "devcontainer"}, {[]any{"/x/box.sh", "{workspace}"}, ""}} {
		r := &WrapperRunner{RunnerBase: runnerBase(M{"prefix": c.prefix})}
		if got := r.ShowsOnly(); got != c.word {
			t.Errorf("%v: %q", c.prefix, got)
		}
	}
	for _, c := range []struct {
		prefix []any
		word   string
	}{{[]any{"/x/box.sh", "{workspace}"}, "/x/box.sh"}, {[]any{"nice", "/x/box.sh", "{workspace}"}, "/x/box.sh"}, {[]any{"/x/box.sh"}, ""}, {[]any{"env", "-C", "{workspace}"}, ""}, {[]any{"ssh", "h", "cd {workspace} &&"}, ""}} {
		r := &WrapperRunner{RunnerBase: runnerBase(M{"prefix": c.prefix})}
		if got := r.MayShowOnly(); got != c.word {
			t.Errorf("%v: %q", c.prefix, got)
		}
	}
}
