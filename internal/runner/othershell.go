package runner

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/royosherove/ajx/internal/cloudauth"
	"github.com/royosherove/ajx/internal/plugin"
	"github.com/royosherove/ajx/internal/spec"
	"github.com/royosherove/ajx/internal/util"
)

// Owed checks and cleanups in another shell: a variable that leads to a database or an account can be gone there, have another value, or be
// set where it was not. The attempt keeps a keyed mark of each variable of the shell that began it. One counts when the commands, the sign-in
// table or any text file of the project has its name, when its value is an address, or when a tool reads it. other_shell.py is the twin.

var (
	// keptOut is what another terminal, or the next step of a CI job, has of its own.
	keptOut = strings.Fields("HOME USER LOGNAME HOSTNAME SHELL TERM* PATH PWD OLDPWD SHLVL _ TMPDIR TMP TEMP EDITOR VISUAL PAGER LANG LC_* COLUMNS LINES DISPLAY SSH_AGENT_PID SSH_ASKPASS " +
		"SSH_AUTH_SOCK SSH_CLIENT SSH_CONNECTION SSH_TTY XDG_* CI DEBUG NO_COLOR FORCE_COLOR COLORTERM ALL_PROXY FTP_PROXY HTTP_PROXY HTTPS_PROXY NO_PROXY RSYNC_PROXY all_proxy ftp_proxy http_proxy " +
		"https_proxy no_proxy VIRTUAL_ENV* CONDA_* BASH_ENV TMUX* NVIM* INIT_CWD JAVA_HOME CLAUDE_PROJECT_DIR RUNNER_* GITHUB_ACTION* GITHUB_ENV GITHUB_JOB GITHUB_OUTPUT GITHUB_PATH GITHUB_RUN_* " +
		"GITHUB_SHA GITHUB_STEP_SUMMARY AJX_*")
	eachDay = []string{"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN"} // told, not asked: a new token each day
	// toolsOwn: read by a tool or a framework itself, the project does not have to name them.
	toolsOwn = strings.Fields("APP_ENV ASPNETCORE_ENVIRONMENT AWS_DEFAULT_REGION AWS_ENDPOINT_URL* AWS_PROFILE AWS_REGION CLOUDSDK_* COMPOSE_FILE COMPOSE_PROJECT_NAME DJANGO_SETTINGS_MODULE DOCKER_CONTEXT " +
		"DOCKER_HOST DOTNET_ENVIRONMENT GOOGLE_CLOUD_PROJECT KUBECONFIG MIX_ENV MYSQL_* NODE_ENV PG* PULUMI_STACK RACK_ENV RAILS_ENV REDISCLI_* SPRING_PROFILES_ACTIVE TF_*")
)

// notAsked: another terminal has its own, or the trial sets the variable itself; valuesProblem compares that.
func (r *Run) notAsked(auth plugin.Auth, name string) bool {
	in := func(table any) bool { _, set := util.MapOr(table)[name]; return set }
	return cloudauth.Matches(name, keptOut) || plugin.AgentKey(name) || !slices.Contains(plugin.TableNames(auth), name) &&
		(in(r.Spec["env"]) || in(r.Cell["env"]) || auth != nil && (in(auth.Base().Conf["env"]) || cloudauth.Matches(name, auth.Unset())))
}

// namedVariables are those of the shell that these commands and the sign-in table name.
func (r *Run) namedVariables(auth plugin.Auth, commands []M) []string {
	names := append(r.shellNames(commands), plugin.TableNames(auth)...)
	slices.Sort(names)
	return slices.Compact(slices.DeleteFunc(names, func(name string) bool { return r.notAsked(auth, name) }))
}

// leading: those of these that lead somewhere though no command names them.
func (r *Run) leading(names []string, workspace string) (sure []string) {
	if r.EnvironmentProfile != nil {
		return nil
	}
	var others []string
	for _, name := range names {
		if value := os.Getenv(name); cloudauth.Matches(name, toolsOwn) || spec.IsAddress(value) && !strings.Contains(value, "unix:") {
			sure = append(sure, name)
		} else {
			others = append(others, name)
		}
	}
	folders := []string{util.S(util.Get(r.Spec, "task", "fixture_dir")), workspace}
	return append(sure, spec.Mentions(filepath.Dir(spec.Resolve(util.S(r.Spec["path"]))), folders, others)...)
}

func shellMark(key, name string, value ...string) string {
	return spec.KeyedDigest(key, strings.Join(append([]string{name}, value...), "\x00"))[:16]
}

// recordShell comes before the first command of an attempt, and after its [[setup]] commands.
func (r *Run) recordShell(workspace string) {
	delete(r.State, "shell_values")
	commands := slices.DeleteFunc(append(util.Maps(r.Spec["verify"]), util.Maps(r.Spec["teardown"])...), func(cmd M) bool { return util.S(cmd["run"]) == "" })
	key := spec.SettingsKey(spec.Resolve(util.S(r.Spec["path"])), len(commands) > 0)
	if key == "" || len(commands) == 0 {
		return
	}
	auth, _ := spec.AuthFor(r.Spec, r.Cell, "")     // an attempt that is only looked at has none
	env, values, others := util.Environ(), M{}, M{} // the names of the others are marks too: the reports are shared
	names := slices.DeleteFunc(util.SortedKeys(env), func(name string) bool { return r.notAsked(auth, name) })
	leads := append(r.namedVariables(auth, commands), r.leading(names, workspace)...)
	for _, name := range names {
		if mark := shellMark(key, name, env[name]); slices.Contains(leads, name) {
			values[name] = mark
		} else {
			others[shellMark(key, name)] = mark
		}
	}
	r.State["shell_values"] = M{"key": spec.KeyedDigest(key, "key"), "values": values, "others": others}
}

// otherShell: how each variable differs for what is due now, and which are told and not asked. known: false for an older ajx's attempt, or a lost key.
func (r *Run) otherShell(cleans bool, checks []M) (found map[string]string, told []string, known bool) {
	saved := util.MapOr(r.State["shell_values"])
	key := spec.SettingsKey(spec.Resolve(util.S(r.Spec["path"])), false)
	if saved["others"] == nil || key == "" || saved["key"] != spec.KeyedDigest(key, "key") {
		return nil, nil, false
	}
	auth, _ := spec.AuthFor(r.Spec, r.Cell, "")
	reaches := r.EnvironmentProfile == nil && (cleans || slices.ContainsFunc(checks, func(check M) bool { return spec.CheckReaches(r.Spec, r.Cell, r.workspaceNow(), check) }))
	if cleans {
		checks = append(slices.Clone(checks), util.Maps(r.Spec["teardown"])...)
	}
	due, was, others, env := r.namedVariables(auth, checks), util.MapOr(saved["values"]), util.MapOr(saved["others"]), util.Environ()
	found = map[string]string{}
	for _, name := range slices.Concat(util.SortedKeys(was), due, util.SortedKeys(env)) {
		value, set := env[name]
		then := util.OrStr(util.S(was[name]), util.S(others[shellMark(key, name)]))
		if set && then == shellMark(key, name, value) || !set && then == "" || !reaches && !slices.Contains(due, name) || r.notAsked(auth, name) {
			continue
		} else if !set {
			found[name] = "is not set, and was when this attempt began"
		} else if then != "" {
			found[name] = "has another value than when this attempt began"
		} else {
			found[name] = "is set, and was not when this attempt began"
		}
	}
	// Nothing named these when it began: do they lead somewhere now?
	more := slices.DeleteFunc(util.SortedKeys(found), func(name string) bool { return was[name] != nil || slices.Contains(due, name) })
	lead := r.leading(more, r.workspaceNow())
	maps.DeleteFunc(found, func(name, _ string) bool { return slices.Contains(more, name) && !slices.Contains(lead, name) })
	if found["AWS_SESSION_TOKEN"] != "" || was["AWS_SESSION_TOKEN"] != nil {
		told = eachDay
	}
	return found, told, true
}

func (r *Run) workspaceNow() string {
	return util.OrStr(util.S(r.archived()["workspace"]), util.OrStr(util.S(r.paths()["workspace"]), "/nowhere"))
}

// askShell is why what is due waits for the person, "" when it does not. Without its folder no command runs. The date in the printed touch (from
// 2002-03-04 on; spec.Stays is in 2001) is made from today's values: typed for one value, it says nothing of another.
func (r *Run) askShell(cleans bool, checks []M) string {
	found, told, _ := r.otherShell(cleans, checks)
	asked := slices.DeleteFunc(util.SortedKeys(found), func(name string) bool { return slices.Contains(told, name) })
	st, err := os.Stat(r.workspaceNow())
	if len(asked) == 0 || err != nil {
		return ""
	}
	key, said, values := spec.SettingsKey(spec.Resolve(util.S(r.Spec["path"])), false), []string{}, []string{}
	for _, name := range asked {
		said, values = append(said, name+" "+found[name]), append(values, os.Getenv(name))
	}
	n, _ := strconv.ParseInt(spec.KeyedDigest(key, strings.Join(slices.Concat(said, values), "\n"))[:8], 16, 64)
	today := time.Unix(1015218360+60*(n%400_000), 0).Format("0601021504")
	if r.saidRight = st.ModTime().Format("0601021504") == today; r.saidRight {
		return ""
	}
	return fmt.Sprintf("%s. So the commands could reach another database, server or account. The attempt stays as it is. Repeat this command where it is as it was then. "+
		"If it is right as it is today, first type `touch -t %s %s`", strings.Join(said, "; "), today, util.ShellQuote(r.workspaceNow()))
}

// acceptShell: what the person said is used up, and today's values are those of the attempt.
func (r *Run) acceptShell() error {
	if !r.saidRight {
		return nil
	}
	_ = os.Chtimes(r.workspaceNow(), time.Now(), time.Now())
	r.recordShell(r.workspaceNow())
	return r.save()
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
	inText := func(name string) bool { return strings.Contains(util.S(check["run"]), name) }
	if len(names) == 0 || !slices.ContainsFunc(names, inText) && !spec.CheckReaches(r.Spec, r.Cell, ctx.Workspace, check) {
		return nil
	}
	own := spec.OwnKeys(ctx.Workspace)
	return slices.DeleteFunc(names, func(name string) bool { return slices.Contains(own, name) })
}
