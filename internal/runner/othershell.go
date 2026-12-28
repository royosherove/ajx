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
// set where it was not. Then the same command works on something else. The attempt keeps a keyed mark of each such variable of the shell that
// began it. Which ones: those that the text of the commands and the sign-in table name; those that a settings file of the project sets, for
// the shell's value stands before the file's; those whose value is an address. The Python CLI's other_shell.py is the same code.

const rightTouch = "touch -t 0203040506" // typed when today's values are right: another date than spec.Stays, one yes is not two

var (
	rightAt = time.Unix(1015218360, 0)
	eachDay = []string{"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN"} // told, not asked: a new token each day
	keptOut = []string{"HOME", "USER", "TERM", "PATH", "PWD", "OLDPWD", "SHLVL", "_"}
)

// setHere: the trial sets the variable itself; valuesProblem compares that.
func (r *Run) setHere(auth plugin.Auth, name string) bool {
	in := func(table any) bool { _, set := util.MapOr(table)[name]; return set }
	return in(r.Spec["env"]) || in(r.Cell["env"]) || auth != nil && (in(auth.Base().Conf["env"]) || cloudauth.Matches(name, auth.Unset()))
}

// namedVariables are those of the shell that these commands and the sign-in table name.
func (r *Run) namedVariables(auth plugin.Auth, commands []M) []string {
	names := slices.DeleteFunc(r.shellNames(commands), func(name string) bool { return r.setHere(auth, name) })
	names = append(names, plugin.TableNames(auth)...)
	return slices.DeleteFunc(names, func(name string) bool { return slices.Contains(keptOut, name) })
}

// leads: the variable of the shell counts though nothing of the trial names it.
func (r *Run) leads(auth plugin.Auth, name string) bool {
	return r.EnvironmentProfile == nil && !strings.HasPrefix(name, "AJX_") && !slices.Contains(keptOut, name) && !plugin.AgentKey(name) && !r.setHere(auth, name)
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
	env, files := util.Environ(), map[string][]string{}
	if fixture := util.S(util.Get(r.Spec, "task", "fixture_dir")); fixture != "" && r.EnvironmentProfile == nil {
		files = spec.SettingsValues(fixture)
	}
	others := util.SortedKeys(files)
	for name, value := range env {
		if spec.IsAddress(value) {
			others = append(others, name)
		}
	}
	names := append(r.namedVariables(auth, commands), slices.DeleteFunc(others, func(name string) bool { return !r.leads(auth, name) })...)
	// "unset": as if not set, so also the value that the file has too (direnv). Its names are marks: a .env can have many, and the reports are shared.
	values, unset := M{}, []string{}
	for _, name := range names {
		value, set := env[name]
		if set {
			values[name] = shellMark(key, name, value)
		}
		if one := len(files[name]) == 1; !set || one && files[name][0] == value {
			if unset = append(unset, shellMark(key, name)); one {
				unset = append(unset, shellMark(key, name, files[name][0]))
			}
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
	env, commands := util.Environ(), slices.Clone(checks)
	if cleans {
		commands = append(commands, util.Maps(r.Spec["teardown"])...)
	}
	named, at := r.namedVariables(auth, commands), r.workspaceNow()
	reaches := r.EnvironmentProfile == nil && (cleans && !spec.OnlyItsOwn(r.Spec, r.Cell, at) ||
		slices.ContainsFunc(checks, func(check M) bool { return spec.CheckReaches(r.Spec, r.Cell, at, check) }))
	found = map[string]string{}
	was, unset := util.MapOr(saved["values"]), util.Strings(saved["unset"])
	for name, mark := range was {
		if !reaches && !slices.Contains(named, name) {
			continue
		}
		if value, set := env[name]; !set && !slices.Contains(unset, shellMark(key, name)) {
			found[name] = "is not set, and was when this attempt began"
		} else if set && mark != shellMark(key, name, value) {
			found[name] = "has another value than when this attempt began"
		}
	}
	for name, value := range env {
		if _, there := was[name]; !there && (reaches && spec.IsAddress(value) && r.leads(auth, name) || (reaches || slices.Contains(named, name)) && slices.Contains(unset, shellMark(key, name))) && !slices.Contains(unset, shellMark(key, name, value)) {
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
	if at := r.workspaceNow(); spec.Touched(at, rightAt) {
		_ = os.Chtimes(at, time.Now(), time.Now())
		r.recordShell()
		return r.save()
	}
	return nil
}

// askShell is why the checks and the cleanup that are due wait for the person, "" when they do not.
func (r *Run) askShell(cleans bool, checks []M) string {
	found, told, _ := r.otherShell(cleans, checks)
	said := slices.DeleteFunc(util.SortedKeys(found), func(name string) bool { return slices.Contains(told, name) })
	for i, name := range said {
		said[i] = name + " " + found[name]
	}
	if len(said) == 0 || spec.Touched(r.workspaceNow(), rightAt) {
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
		names = slices.DeleteFunc(r.shellNames(util.Maps(r.Spec["teardown"])), func(name string) bool { return slices.Contains(keptOut, name) })
		what = "the cleanup uses variables, and ajx cannot tell whether they had the same value when this attempt was made (an older ajx made it, or its key is gone from .ajx-console)"
	}
	if len(names) > 0 {
		r.Log(fmt.Sprintf("[%s] WARNING %s: %s. If one names what is removed, what this attempt made can stay, also when the cleanup ends well: "+
			"look for it, and remove it yourself", r.RunID, what, strings.Join(names, ", ")))
	}
}

// keysMissing are the agent's own keys that the attempt began with and this shell lacks, for a check that failed: the product can need the same one.
// They hold no cleanup. Not for a check that only reads or never gets the key, nor when the workspace has its own.
func (r *Run) keysMissing(ctx *plugin.Ctx, check M) []string {
	names := slices.DeleteFunc(r.goneValues(), func(name string) bool {
		return !plugin.AgentKey(name) || strings.TrimSpace(os.Getenv(name)) != "" || cloudauth.Matches(name, ctx.UnsetEnv)
	})
	if len(names) == 0 || !spec.CheckReaches(r.Spec, r.Cell, ctx.Workspace, check) {
		return nil
	}
	own := spec.SettingsValues(ctx.Workspace)
	return slices.DeleteFunc(names, func(name string) bool { return own[name] != nil })
}
