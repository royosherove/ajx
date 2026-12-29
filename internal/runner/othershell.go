package runner

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/royosherove/ajx/internal/cloudauth"
	"github.com/royosherove/ajx/internal/plugin"
	"github.com/royosherove/ajx/internal/res"
	"github.com/royosherove/ajx/internal/spec"
	"github.com/royosherove/ajx/internal/util"
)

// Owed checks and cleanups in another shell: a variable that leads to a database or an account can be gone there, have another value, or be
// set where it was not. The attempt keeps a keyed mark of each variable of the shell that began it, and each difference counts, whatever its
// name: libraries join names (ConnectionStrings__Default, SHOP_DB_NAME), so no search in the project finds them all. Only what a terminal sets
// anew by itself does not, unless a command names it (assets/another-terminal.json). other_shell.py is the twin.

var (
	terminals = sync.OnceValue(func() (list struct {
		Never, Job, Before string
		Names              map[string]string
		anew               []string
	}) {
		if err := json.Unmarshal([]byte(res.MustText("assets/another-terminal.json")), &list); err != nil {
			panic("invalid bundled list of a terminal's variables: " + err.Error())
		}
		for _, group := range list.Names {
			list.anew = append(list.anew, strings.Fields(group)...)
		}
		return list
	})
	// Told, not asked: temporary AWS keys and the token of a GitHub job are new each time.
	eachDay     = []string{"AWS_SESSION_TOKEN", "AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_SECURITY_TOKEN", "AWS_CREDENTIAL_EXPIRATION", "AWS_SESSION_EXPIRATION"}
	eachJob     = []string{"GITHUB_TOKEN", "GH_TOKEN"}
	renewed     = []string{"CLAUDE_CODE_OAUTH_TOKEN", "CODEX_ACCESS_TOKEN"} // short-lived, and only an agent signs in with them
	leadsAnyway = regexp.MustCompile("(?:^|_)(?:DB|DATABASE|HOME)(?:_|$)")  // KIRO_HOME, KITTY_DB: no prefix of the list takes it
	likelyLeads = regexp.MustCompile("(?i)DB|DATA|URL|CONN|HOST|ENV")       // it is named first in a question
)

const namedInQuestion = 6

// terminalSets: the list has the name, or a prefix of it.
func terminalSets(name string, list []string) bool {
	return slices.Contains(list, name) || cloudauth.Matches(name, list) && !leadsAnyway.MatchString(name)
}

// notAsked: ajx gives the variable or takes it away, or the trial sets it itself; valuesProblem compares that.
func (r *Run) notAsked(auth plugin.Auth, name string) bool {
	return r.keptOut(auth, name) && !slices.Contains(addressNames(util.Maps(r.Spec["verify"])), name) // no table reaches an address
}

func (r *Run) keptOut(auth plugin.Auth, name string) bool {
	_, keys := plugin.AgentsOwn(r.Spec)
	in := func(table any) bool { _, set := util.MapOr(table)[name]; return set }
	return !utf8.ValidString(name) || strings.ContainsFunc(name, func(c rune) bool { return !unicode.IsPrint(c) }) || cloudauth.Matches(name, strings.Fields(terminals().Never)) ||
		!slices.Contains(plugin.TableNames(auth), name) && !slices.Contains(keys, name) && (in(r.Spec["env"]) || in(r.Cell["env"]) || auth != nil && (in(auth.Base().Conf["env"]) || cloudauth.Matches(name, plugin.ForCommands(auth, auth.Unset()))))
}

// namedVariables are those of the shell that these commands and the sign-in table name.
func (r *Run) namedVariables(auth plugin.Auth, commands []M) []string {
	names := r.shellNames(commands)
	if slices.ContainsFunc(commands, func(cmd M) bool { return cmd["type"] != "http" }) { // no sign-in reaches an address
		names = append(names, plugin.TableNames(auth)...)
	}
	slices.Sort(names)
	return slices.Compact(slices.DeleteFunc(names, func(name string) bool { return r.notAsked(auth, name) }))
}

func shellMark(key, name string, value ...string) string {
	return spec.KeyedDigest(key, strings.Join(append([]string{name}, value...), "\x00"))[:16]
}

// recordShell comes before the first command of an attempt.
func (r *Run) recordShell() {
	key, sign := spec.SettingsKey(spec.Resolve(util.S(r.Spec["path"])), true), ""
	if key != "" {
		sign = spec.KeyedDigest(key, "key")
	}
	auth, _ := spec.AuthFor(r.Spec, r.Cell, "") // an attempt that is only looked at has none
	values := M{}
	for name, value := range util.Environ() {
		if !r.notAsked(auth, name) {
			values[name] = "unknown" // without a key a mark would give a short value away
			if key != "" {
				values[name] = shellMark(key, name, value)
			}
		}
	}
	r.State["shell_values"] = M{"key": sign, "at": time.Now().Unix(), "addresses": true, "agent_keys": true, "ajx_names": true, "type_names": true, "values": values}
}

// noMarks is what a person must know before an attempt begins whose shell cannot be told from another one later; "" when it can.
func noMarks(sp M) string {
	path := spec.Resolve(util.S(sp["path"]))
	asks := func(check M) bool { // as otherShell does for a check that is due
		return canReach(check) && (check["type"] != "shell" || slices.ContainsFunc(util.Maps(sp["cells"]), func(cell M) bool {
			return spec.CheckReaches(sp, cell, util.OrStr(util.S(util.Get(sp, "task", "fixture_dir")), "/nowhere"), check)
		}))
	}
	if len(util.List(sp["teardown"])) == 0 && !slices.ContainsFunc(util.Maps(sp["verify"]), asks) || spec.SettingsKey(path, true) != "" {
		return ""
	}
	folder := filepath.Join(filepath.Dir(path), ".ajx-console")
	return fmt.Sprintf("ajx cannot write and read %s, so it cannot tell later whether a shell is this one. What this call leaves owed (checks, a cleanup) then waits and asks first. "+
		"Make that a folder which you can read and write; if `sudo ajx` or a container made it: `sudo chown -R \"$(id -u)\" %s`", folder, util.ShellQuote(folder))
}

// yesFile is the file of ajx's own folder with which the person says yes, or that of the attempt when ajx cannot use its own.
func (r *Run) yesFile(name string) string {
	path := spec.Resolve(util.S(r.Spec["path"]))
	folder := filepath.Join(filepath.Dir(path), ".ajx-console")
	if spec.SettingsKey(path, true) == "" || syscall.Access(folder, 2|1) != nil {
		return filepath.Join(r.RunDir, name)
	}
	return filepath.Join(folder, name)
}

// otherShell: how each variable differs for what is due now, those that the due commands name, and which are told and not asked. known: false for
// an older ajx's attempt. With a lost key each one counts: nobody can compare it.
func (r *Run) otherShell(cleans bool, checks []M) (found map[string]string, due, told []string, known bool) {
	saved := util.MapOr(r.State["shell_values"])
	key := spec.SettingsKey(spec.Resolve(util.S(r.Spec["path"])), false)
	was, listed := saved["values"].(M)
	if !listed {
		return nil, nil, nil, false
	}
	lost := r.marksLost()
	auth, _ := spec.AuthFor(r.Spec, r.Cell, "")
	reaches := r.EnvironmentProfile == nil && (cleans || slices.ContainsFunc(checks, func(check M) bool { return spec.CheckReaches(r.Spec, r.Cell, r.workspaceNow(), check) }))
	if cleans {
		checks = slices.Concat(checks, util.Maps(r.Spec["teardown"]), util.Maps(r.Spec["setup"]))
	}
	due, env := r.namedVariables(auth, checks), util.Environ()
	names, others := slices.Concat(due, plugin.PaysWith(auth)), util.MapOr(saved["others"]) // others: as that ajx kept them
	if reaches {
		names = slices.Concat(util.SortedKeys(was), due, util.SortedKeys(env))
	}
	found = map[string]string{}
	home, keys := plugin.AgentsOwn(r.Spec)
	anew, job := slices.Concat(terminals().anew, home), strings.Fields(terminals().Job)
	inFiles := sync.OnceValues(func() (sets, named []string) {
		return spec.KeysInFiles(r.Spec, r.workspaceNow(), append(plugin.AgentKeys(), keys...))
	})
	leads := func(name string, set bool) bool { // a missing key leads on where a file has another one, a renewed one where a script reads it
		sets, named := inFiles()
		return slices.Contains(sets, name) || set && slices.Contains(named, name)
	}
	for _, name := range names {
		value, set := env[name]
		then := util.OrStr(util.S(was[name]), util.S(others[shellMark(key, name)]))
		if set && then == shellMark(key, name, value) || !set && then == "" || r.keptOut(auth, name) && (!slices.Contains(addressNames(checks), name) || then == "" && saved["addresses"] == nil) { // an older ajx kept no mark of the last ones
			continue
		} else if then == "" && saved["type_names"] == nil && auth != nil && cloudauth.Matches(name, auth.Unset()) {
			continue // an older ajx kept no mark of what the sign-in type keeps from the agent, and gave it to no command
		} else if isKey := plugin.AgentKey(name) || slices.Contains(keys, name); isKey && (saved["agent_keys"] == nil || (!set || then != "" && !lost && slices.Contains(renewed, name)) && !slices.Contains(due, name) && !leads(name, set)) {
			continue // a key that is only missing leads nowhere else, and a new token is that of the same person. An older ajx kept no mark of them
		} else if itsOwn := terminalSets(name, anew) && !isKey; !slices.Contains(due, name) && (itsOwn || set && then != "" && env["CI"] != "" && terminalSets(name, job)) ||
			then == "" && saved["others"] != nil && cloudauth.Matches(name, strings.Fields(terminals().Before)) {
			continue
		} else if !set {
			found[name] = "is not set, and was when this attempt began"
		} else if then != "" && lost || then == "" && strings.HasPrefix(name, "AJX_") && saved["ajx_names"] == nil { // an older ajx kept no mark of these
			found[name] = "cannot be compared with how it was when this attempt began"
		} else if then != "" {
			found[name] = "has another value than when this attempt began"
		} else {
			found[name] = "is set, and was not when this attempt began"
		}
	}
	if !slices.ContainsFunc(eachDay[:3], func(name string) bool {
		return env[name] == "" || was[name] == nil || was[name] == shellMark(key, name, "")
	}) {
		told = slices.Clone(eachDay) // temporary ones then and now
	}
	for _, name := range eachJob {
		if env["GITHUB_ACTIONS"] != "" && found["GITHUB_ACTIONS"] == "" && strings.HasPrefix(found[name], "has") {
			told = append(told, name)
		}
	}
	if lost {
		told = nil
	}
	return found, due, told, true
}

const (
	keyLost = "`.ajx-console/settings.key` is gone or another one, so ajx cannot tell what "
	noKey   = "ajx could not write and read `.ajx-console` when this attempt began, so it cannot tell what "
)

// marksLost: the attempt has marks of the shell, and the key that they were made with is not there.
func (r *Run) marksLost() bool {
	saved := util.MapOr(r.State["shell_values"])
	return saved["values"] != nil && saved["key"] != spec.KeyedDigest(spec.SettingsKey(spec.Resolve(util.S(r.Spec["path"])), false), "key")
}

func (r *Run) workspaceNow() string {
	if saved := util.S(r.archived()["workspace"]); isDir(saved) { // else the person may have put it back at its first place
		return saved
	}
	return util.OrStr(util.S(r.paths()["workspace"]), "/nowhere")
}

// askShell is why what is due waits for the person, "" when it does not. Without its folder no command runs. The name of the file that says yes is
// made from today's values: made for one value, it says nothing of another. It holds for each attempt of the trial that differs in the same way
// and began before it.
func (r *Run) askShell(cleans bool, checks []M) string {
	found, due, told, known := r.otherShell(cleans, checks)
	if !isDir(r.workspaceNow()) {
		return ""
	}
	asked := slices.DeleteFunc(util.SortedKeys(found), func(name string) bool { return slices.Contains(told, name) })
	r.shellTold = r.tellShell(cleans, checks, slices.DeleteFunc(util.SortedKeys(found), func(name string) bool { return !slices.Contains(told, name) }), known)
	if len(asked) == 0 {
		return ""
	}
	path, today, lost, never := spec.Resolve(util.S(r.Spec["path"])), []string{}, r.marksLost(), util.Get(r.State, "shell_values", "key") == ""
	key := spec.SettingsKey(path, lost)
	if lost {
		today = append(today, r.workspaceNow()) // that yes is for its files, too
	}
	for _, name := range asked {
		today = append(today, name+" "+found[name]+" "+os.Getenv(name))
	}
	mark := shellMark(util.OrStr(key, util.S(r.State["run_token"])), filepath.Base(path), strings.Join(today, "\n"))
	if key == "" { // so short that nobody can test a guess with it, and another shell has another one: 4095 times of 4096
		mark = mark[:3]
	}
	yes := r.yesFile("right-" + mark)
	st, err := os.Stat(yes)
	if r.saidRight = err == nil && st.ModTime().Unix() >= int64(util.Int(util.MapOr(r.State["shell_values"])["at"], 0)); r.saidRight {
		r.saidLost = lost && !never
		if r.saidOnce = ""; key == "" {
			r.saidOnce = yes
		}
		return ""
	}
	later := func(name string) int { // what is likely to lead somewhere comes first
		return map[bool]int{true: 0, false: 2}[slices.Contains(due, name)] + map[bool]int{true: 4, false: 0}[strings.HasPrefix(found[name], "cannot")] + map[bool]int{true: 0, false: 1}[likelyLeads.MatchString(name)]
	}
	slices.SortStableFunc(asked, func(a, b string) int { return later(a) - later(b) })
	rest := strings.Join(asked[1:min(len(asked), namedInQuestion)], ", ")
	if len(asked) > namedInQuestion {
		rest += fmt.Sprintf(" and %d more", len(asked)-namedInQuestion)
	}
	if rest != "" {
		rest = map[bool]string{true: ". These differ too, or cannot be compared: ", false: ". These differ too: "}[lost || strings.HasPrefix(found[asked[len(asked)-1]], "cannot")] + rest // those stand last
	}
	once := map[bool]string{true: ". That holds for one call, while ajx cannot use its folder"}[key == ""]
	if never {
		return fmt.Sprintf("%s%s. %sdiffers in this shell. So the commands could reach another database, server or account. The attempt stays as it is. "+
			"Look where this shell leads them. If it is right as it is today, first type `touch %s`%s", asked[0]+" "+found[asked[0]], rest, noKey, util.ShellQuote(yes), once)
	}
	if lost {
		return fmt.Sprintf("%s%s. %sdiffers in this shell and in the files of %s. So the commands could reach another database, server or account. The attempt stays as it is. "+
			"Put that file back, or look where both lead. If it is right as it is today, first type `touch %s`%s", asked[0]+" "+found[asked[0]], rest, keyLost, r.workspaceNow(), util.ShellQuote(yes), once)
	}
	return fmt.Sprintf("%s%s. So the commands could reach another database, server or account. The attempt stays as it is. Repeat this command where it is as it was then. "+
		"If it is right as it is today, first type `touch %s`", asked[0]+" "+found[asked[0]], rest, util.ShellQuote(yes))
}

// acceptShell: today's values are those of the attempt from now on.
func (r *Run) acceptShell() error {
	if r.shellTold != "" {
		r.Log(r.shellTold)
	}
	if !r.saidRight {
		return nil
	}
	r.recordShell()
	if r.saidOnce != "" { // there is no mark for the next call to look at, so it holds for this one alone
		_ = os.Remove(r.saidOnce)
	}
	if r.saidLost {
		r.State["files_right"] = true
	}
	return r.save()
}

// tellShell names what differs where askShell does not ask: temporary keys are other ones each day; or nobody can tell.
func (r *Run) tellShell(cleans bool, checks []M, names []string, known bool) string {
	what := "variables that had another value when this attempt was made"
	if !known {
		if cleans {
			checks = util.Maps(r.Spec["teardown"])
		}
		auth, _ := spec.AuthFor(r.Spec, r.Cell, "")
		names = r.namedVariables(auth, checks)
		what = "variables, and ajx cannot tell whether they had the same value when this attempt was made (an older ajx made it)"
	}
	if len(names) == 0 {
		return ""
	}
	if !cleans {
		return fmt.Sprintf("[%s] WARNING the checks use %s: %s. If one leads to another server or account now, the checks look there", r.RunID, what, strings.Join(names, ", "))
	}
	return fmt.Sprintf("[%s] WARNING the cleanup uses %s: %s. If one names what is removed, what this attempt made can stay, also when the cleanup ends well: "+
		"look for it, and remove it yourself", r.RunID, what, strings.Join(names, ", "))
}

// keysMissing: the agent's own keys that the attempt began with and this shell lacks, for a failed check that can use one. They hold no cleanup.
func (r *Run) keysMissing(ctx *plugin.Ctx, check M) []string {
	names := slices.DeleteFunc(r.goneValues(), func(name string) bool {
		return !plugin.AgentKey(name) || strings.TrimSpace(os.Getenv(name)) != "" || cloudauth.Matches(name, ctx.CommandsUnset())
	})
	if len(names) == 0 || !slices.ContainsFunc(names, func(name string) bool { return strings.Contains(util.S(check["run"]), name) }) && !spec.CheckReaches(r.Spec, r.Cell, ctx.Workspace, check) {
		return nil
	}
	return slices.DeleteFunc(names, func(name string) bool { return slices.Contains(spec.OwnKeys(ctx.Workspace), name) })
}
