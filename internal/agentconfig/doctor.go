package agentconfig

import (
	"path/filepath"
	"time"

	"github.com/royosherove/ajx/internal/plugin"
	"github.com/royosherove/ajx/internal/util"
)

// unprepared is a local environment that prepare has not made: the same
// commands in the same variables, without the record that prepare keeps.
type unprepared struct{ plugin.ManagedRunner }

func (unprepared) Backend() string { return "local" }

func (r unprepared) Shell(command string, ctx *plugin.Ctx, timeout int, env map[string]string) util.M {
	return util.RunShell(ctx.Context(), command, ctx.Workspace, time.Duration(timeout)*time.Second,
		util.ShellOpts{Env: r.ChildEnv(env, ctx.UnsetEnv)})
}

// Check asks what prepare asks before it installs the agent configuration of a
// local cell: nothing around the workspace that the agent would read too, and
// a program of a supported version. It returns the program's path and version.
func Check(ctx *plugin.Ctx, h plugin.Harness, workspaceRoot, fixture string) (binary, version string, err error) {
	defer catch(&err)
	name := harnessName(h)
	places := ctx.Clone()
	places.Runner = nil // look at the folders themselves: there is no attempt yet
	for _, dir := range []string{filepath.Join(workspaceRoot, "attempt"), fixture} {
		if dir != "" {
			places.Workspace = dir
			scopeGuard(places, name, dir != fixture)
		}
	}
	asked := ctx.Clone()
	asked.Runner = unprepared{ctx.Runner.(plugin.ManagedRunner)}
	found := probeFn(name, asked)
	return util.S(found["binary"]), util.S(found["version"]), nil
}
