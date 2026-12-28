package runner

import (
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/royosherove/ajx/internal/cloudauth"
	"github.com/royosherove/ajx/internal/plugin"
	"github.com/royosherove/ajx/internal/spec"
	"github.com/royosherove/ajx/internal/util"
)

// Owed checks and cleanups in another shell: a variable that leads to a database or an account can be gone there, have another value, or be
// set where it was not. The attempt keeps a keyed mark of each such variable of the shell that began it: those that the commands and the
// sign-in table name, that a settings file of the project sets, whose value is an address, and a few that tools read. other_shell.py is the twin.

const rightTouch = "touch -t 0203040506" // typed when today's values are right: another date than spec.Stays, one yes is not two

var (
	rightAt  = time.Unix(1015218360, 0)
	eachDay  = []string{"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN"} // told, not asked: a new token each day
	keptOut  = []string{"HOME", "USER", "TERM", "PATH", "PWD", "OLDPWD", "SHLVL", "_"}
	toolsOwn = []string{"AWS_PROFILE", "DOCKER_CONTEXT", "DOCKER_HOST", "KUBECONFIG", "MYSQL_HOST", "PGDATABASE", "PGHOST", "PGPORT", "PGSERVICE"}
)

// setHere: the trial sets the variable itself; valuesProblem compares that.
func (r *Run) setHere(auth plugin.Auth, name string) bool {
	in := func(table any) bool { _, set := util.MapOr(table)[name]; return set }
	return in(r.Spec["env"]) || in(r.Cell["env"]) || auth != nil && (in(auth.Base().Conf["env"]) || cloudauth.Matches(name, auth.Unset()))
}

// namedVariables are those of the shell that these commands and the sign-in table name.
func (r *Run) namedVariables(auth plugin.Auth, commands []M) []string {
	names := slices.DeleteFunc(r.shellNames(commands), func(name string) bool { return r.setHere(auth, name) })
	names = slices.DeleteFunc(append(names, plugin.TableNames(auth)...), func(name string) bool { return slices.Contains(keptOut, name) || plugin.AgentKey(name) })
	slices.Sort(names)
	return slices.Compact(names)
}

// leading: these, and the others of the shell that lead somewhere though nothing of the trial names them.
func (r *Run) leading(auth plugin.Auth, names []string) []string {
	if r.EnvironmentProfile != nil {
		return nil
	}
	names = append(names, toolsOwn...)
	for name, value := range util.Environ() {
		if spec.IsAddress(value) && !strings.HasPrefix(value, "unix:") {
			names = append(names, name)
		}
	}
	return slices.DeleteFunc(names, func(name string) bool {
		return strings.HasPrefix(name, "AJX_") || slices.Contains(keptOut, name) || plugin.AgentKey(name) || r.setHere(auth, name)
	})
}

func shellMark(key, name string, value ...string) string {
	return spec.KeyedDigest(key, strings.Join(append([]string{name}, value...), "\x00"))[:16]
}

// recordShell comes before the first command of an attempt.
func (r *Run) recordShell() {
	delete(r.State, "shell_values")
	commands := slices.DeleteFunc(append(util.Maps(r.Spec["verify"]), util.Maps(r.Spec["teardown"])...), func(cmd M) bool { return util.S(cmd["run"]) == "" })
	key := spec.SettingsKey(spec.Resolve(util.S(r.Spec["path"])), len(commands) > 0)
	if key == "" || len(commands) == 0 {
		return
	}
	auth, _ := spec.AuthFor(r.Spec, r.Cell, "") // an attempt that is only looked at has none
	var files []string
	if fixture := util.S(util.Get(r.Spec, "task", "fixture_dir")); fixture != "" {
		files = spec.SettingsNames(fixture)
	}
	// The names of those that were not set are marks too: a .env can have many, and the reports are shared.
	values, unset, env := M{}, []string{}, util.Environ()
	for _, name := range append(r.namedVariables(auth, commands), r.leading(auth, files)...) {
		if value, set := env[name]; set {
			values[name] = shellMark(key, name, value)
		} else {
			unset = append(unset, shellMark(key, name))
		}
	}
	slices.Sort(unset)
	r.State["shell_values"] = M{"key": spec.KeyedDigest(key, "key"), "values": values, "unset": anyList(slices.Compact(unset))}
}

// otherShell: how each variable differs for what is due now, and which are told and not asked. known: false for an older ajx's attempt, or a lost key.
func (r *Run) otherShell(cleans bool, checks []M) (found map[string]string, told []string, known bool) {
	saved := util.MapOr(r.State["shell_values"])
	key := spec.SettingsKey(spec.Resolve(util.S(r.Spec["path"])), false)
	if saved["unset"] == nil || key == "" || saved["key"] != spec.KeyedDigest(key, "key") {
		return nil, nil, false
	}
	auth, _ := spec.AuthFor(r.Spec, r.Cell, "")
	reaches := r.EnvironmentProfile == nil && (cleans || slices.ContainsFunc(checks, func(check M) bool { return spec.CheckReaches(r.Spec, r.Cell, r.workspaceNow(), check) }))
	if cleans {
		checks = append(slices.Clone(checks), util.Maps(r.Spec["teardown"])...)
	}
	due, leading, env := r.namedVariables(auth, checks), r.leading(auth, nil), util.Environ()
	was, unset := util.MapOr(saved["values"]), util.Strings(saved["unset"])
	found = map[string]string{}
	for name, mark := range was {
		if value, set := env[name]; !reaches && !slices.Contains(due, name) {
			continue
		} else if !set {
			found[name] = "is not set, and was when this attempt began"
		} else if mark != shellMark(key, name, value) {
			found[name] = "has another value than when this attempt began"
		}
	}
	for name := range env {
		if _, there := was[name]; !there && (reaches && slices.Contains(leading, name) || (reaches || slices.Contains(due, name)) && slices.Contains(unset, shellMark(key, name))) {
			found[name] = "is set, and was not when this attempt began"
		}
	}
	if found["AWS_SESSION_TOKEN"] != "" || was["AWS_SESSION_TOKEN"] != nil {
		told = eachDay
	}
	return found, told, true
}

func (r *Run) workspaceNow() string {
	return util.OrStr(util.S(r.archived()["workspace"]), util.OrStr(util.S(r.paths()["workspace"]), "/nowhere"))
}

// acceptShell: what the person said with the touch holds for today's values alone.
func (r *Run) acceptShell() error {
	at := r.workspaceNow()
	if !spec.Touched(at, rightAt) {
		return nil
	}
	_ = os.Chtimes(at, time.Now(), time.Now())
	r.recordShell()
	return r.save()
}

// askShell is why what is due waits for the person, "" when it does not. Without its folder no command runs.
func (r *Run) askShell(cleans bool, checks []M) string {
	found, told, _ := r.otherShell(cleans, checks)
	said := slices.DeleteFunc(util.SortedKeys(found), func(name string) bool { return slices.Contains(told, name) })
	for i, name := range said {
		said[i] = name + " " + found[name]
	}
	if len(said) == 0 || !exists(r.workspaceNow()) || spec.Touched(r.workspaceNow(), rightAt) {
		return ""
	}
	return fmt.Sprintf("%s. So the commands could reach another database, server or account. The attempt stays as it is. Repeat this command where it is as it was then. "+
		"If it is right as it is today, first type `%s %s`", strings.Join(said, "; "), rightTouch, util.ShellQuote(r.workspaceNow()))
}

// tellOtherShell names what differs where variableGone did not ask: a session token is another one each day; or nobody can tell.
func (r *Run) tellOtherShell() {
	found, _, known := r.otherShell(true, nil)
	names, what := util.SortedKeys(found), "the cleanup uses variables that had another value when this attempt was made"
	if !known {
		auth, _ := spec.AuthFor(r.Spec, r.Cell, "")
		names = r.namedVariables(auth, util.Maps(r.Spec["teardown"]))
		what = "the cleanup uses variables, and ajx cannot tell whether they had the same value when this attempt was made (an older ajx made it, or its key is gone from .ajx-console)"
	}
	if len(names) > 0 {
		r.Log(fmt.Sprintf("[%s] WARNING %s: %s. If one names what is removed, what this attempt made can stay, also when the cleanup ends well: "+
			"look for it, and remove it yourself", r.RunID, what, strings.Join(names, ", ")))
	}
}

// keysMissing: the agent's own keys that the attempt began with and this shell lacks, for a failed check that can use one. They hold no cleanup.
func (r *Run) keysMissing(ctx *plugin.Ctx, check M) []string {
	names := slices.DeleteFunc(r.goneValues(), func(name string) bool {
		return !plugin.AgentKey(name) || strings.TrimSpace(os.Getenv(name)) != "" || cloudauth.Matches(name, ctx.UnsetEnv)
	})
	if len(names) == 0 || !spec.CheckReaches(r.Spec, r.Cell, ctx.Workspace, check) {
		return nil
	}
	own := spec.SettingsNames(ctx.Workspace)
	return slices.DeleteFunc(names, func(name string) bool { return slices.Contains(own, name) })
}
