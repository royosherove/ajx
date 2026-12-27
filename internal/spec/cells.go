package spec

import (
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"

	"github.com/royosherove/ajx/internal/plugin"
	"github.com/royosherove/ajx/internal/util"
)

// cellKeys are the keys of a [[cells]] table that ajx reads. "group" is ajx's
// own, for a models list.
var cellKeys = []string{"id", "harness", "model", "models", "effort", "config", "args", "env", "auth", "runner", "environment",
	"agent_configuration", "shell_startup", "permission_mode", "permission_args", "group"}

// limitKeys: where a misspelt key is refused, because the worker would start
// with other rights or signed in otherwise. The keys that say where it runs are
// SettingProblems' own.
var limitKeys = []string{"permission_mode", "permission_args", "auth", "config"}

func levenshtein(a, b []rune) int {
	row := make([]int, len(b)+1)
	for j := range row {
		row[j] = j
	}
	for i, x := range a {
		last := row[0]
		row[0] = i + 1
		for j, y := range b {
			cost := 1
			if x == y {
				cost = 0
			}
			last, row[j+1] = row[j+1], min(row[j+1]+1, row[j]+1, last+cost)
		}
	}
	return row[len(b)]
}

// nearKey is the cell key that key looks like a misspelling of, or "".
func nearKey(key string) string {
	plain := []rune(strings.ReplaceAll(strings.ToLower(key), "-", "_"))
	best, found := 3, ""
	for _, k := range cellKeys {
		most := 2
		if len(k) < 6 {
			most = 1
		}
		if d := levenshtein(plain, []rune(k)); k != "group" && d <= most && d < best {
			best, found = d, k
		}
	}
	return found
}

func unknownKeys(cell M) []string {
	var out []string
	for _, key := range util.SortedKeys(cell) {
		if !util.Contains(cellKeys, key) {
			out = append(out, key)
		}
	}
	return out
}

func declared(sp M, name string) bool {
	_, ok := util.MapOr(sp["adapters"])[name]
	return ok
}

// shipped: ajx knows how this agent is started, a built-in one or one declared
// in the trial.
func shipped(sp M, name string) bool {
	return declared(sp, name) || plugin.Source("harness", name) == "builtin"
}

// Takes reports whether the worker's command depends on this cell key (model,
// effort, permission_mode, permission_args). True also where ajx cannot tell:
// an agent added by a plugin.
func Takes(sp, cell M, key string) bool {
	name := util.S(cell["harness"])
	h, err := HarnessFor(sp, name)
	if err != nil || h.Base().Takes == nil || util.Contains(h.Base().Takes, key) {
		return true
	}
	return declared(sp, name) && slices.ContainsFunc(util.Strings(cell["args"]),
		func(a string) bool { return strings.Contains(a, "{"+key+"}") })
}

// promptArgument is what can go wrong with the task text as an argument of the
// cell's agent (builtin.Declarative.PromptArgument).
func promptArgument(sp, cell M) (kind, problem string) {
	h, err := HarnessFor(sp, util.S(cell["harness"]))
	if err != nil {
		return "", ""
	}
	if asked, ok := h.(interface {
		PromptArgument(string, []string) (string, string)
	}); ok {
		return asked.PromptArgument(util.S(util.Get(sp, "task", "prompt_text")), util.Strings(cell["args"]))
	}
	return "", ""
}

// cellProblem is why a run of this cell must not start, or nil: a key that
// limits the worker and would do nothing, a misspelt key, or a task text that
// cannot be passed. A finished folder can still be read.
func cellProblem(sp, cell M) error {
	id, name := PyStr(cell["id"]), util.S(cell["harness"])
	if shipped(sp, name) {
		for _, key := range unknownKeys(cell) {
			if near := nearKey(key); util.Contains(limitKeys, near) {
				return Errorf("cell %s: %s is not a cell key, so it would do nothing; did you mean %s?", id, Repr(key), Repr(near))
			}
		}
	}
	mode, args := cell["permission_mode"], cell["permission_args"]
	if _, ok := mode.(string); !ok && mode != nil {
		return Errorf("cell %s: permission_mode must be a string", id)
	}
	if args != nil {
		list, ok := args.([]any)
		for _, a := range list {
			if _, isText := a.(string); !isText {
				ok = false
			}
		}
		if !ok {
			return Errorf("cell %s: permission_args must be a list of strings", id)
		}
	}
	for _, key := range []string{"permission_mode", "permission_args"} {
		if v := cell[key]; v == nil || v == "" || v == "bypassPermissions" || Takes(sp, cell, key) { // full approval is what it gets
			continue
		}
		if declared(sp, name) {
			return Errorf("cell %s: [adapters.%s] has no place for %s, so it would not limit the worker; put the options "+
				"in execute or in the cell's args", id, name, key)
		}
		other, example := "permission_args", "a list of its own options"
		if key == "permission_args" {
			other, example = "permission_mode", `for example "plan"`
		}
		return Errorf("cell %s: %s does not take %s, so the worker would get full approval; for %s set %s "+
			"(%s), or remove the key", id, name, key, name, other, example)
	}
	if kind, problem := promptArgument(sp, cell); kind == "code" {
		return Errorf("cell %s: %s", id, problem)
	} else if kind == "long" {
		return Errorf(`cell %s: %s; set prompt_via = "stdin" or use {prompt_file} in [adapters.%s]`, id, problem, name)
	}
	return nil
}

// workerCommand is what decides the command a cell's worker is started with,
// without what its agent does not take.
func workerCommand(sp, cell M) string {
	given := func(key string, def any) any {
		if v := cell[key]; v != nil && v != "" && Takes(sp, cell, key) {
			return v
		}
		return def
	}
	var config, auth any
	auth = cell["auth"]
	if h, err := HarnessFor(sp, util.S(cell["harness"])); err == nil {
		if h.Base().CleanSupported || EnvironmentFor(sp, cell) != nil {
			config = cell["config"]
		}
		if !util.Truthy(auth) {
			auth = h.Base().DefaultAuthName()
		}
	}
	runner := util.Or(util.Or(cell["runner"], sp["runner"]), "local")
	if name, ok := runner.(string); ok {
		runner = M{"type": name}
	}
	env := M{}
	for _, table := range []any{sp["env"], cell["env"]} {
		for k, v := range util.MapOr(table) {
			env[k] = PyStr(v)
		}
	}
	text, _ := json.Marshal([]any{cell["harness"], given("model", nil), given("effort", nil), given("permission_mode", "bypassPermissions"),
		given("permission_args", nil), config, cell["args"], env, auth, runner, cell["environment"], cell["agent_configuration"],
		cell["shell_startup"]})
	return string(text)
}

// groups keeps the cells of each text in the order the texts came up.
type groups struct {
	order []string
	cells map[string][]string
}

func (g *groups) add(text, id string) {
	if g.cells == nil {
		g.cells = map[string][]string{}
	}
	if g.cells[text] == nil {
		g.order = append(g.order, text)
	}
	g.cells[text] = append(g.cells[text], id)
}

func namedCells(ids []string) string {
	if len(ids) > 1 {
		return "cells " + strings.Join(ids, ", ")
	}
	return "cell " + strings.Join(ids, ", ")
}

// CellWarnings names cell settings that change nothing: a key the agent does
// not take, an unknown key, cells that start the same command, and a task text
// that a declared agent may read as an option.
func CellWarnings(sp M, plan []PlanItem) []string {
	planned := map[string]bool{}
	for _, it := range plan {
		planned[util.Str(it.Cell["id"])] = true
	}
	var ignored, unknown, options groups
	var same []string
	byCommand := map[string][]M{}
	for _, c := range util.Maps(sp["cells"]) {
		id, name := util.Str(c["id"]), util.S(c["harness"])
		if !planned[id] {
			continue
		}
		for _, key := range []string{"model", "effort"} {
			if !util.Truthy(c[key]) || Takes(sp, c, key) {
				continue
			}
			why := fmt.Sprintf("%s takes no %s setting", name, key)
			if declared(sp, name) {
				why = fmt.Sprintf("[adapters.%s] has no %s_args", name, key)
			}
			ignored.add(key+" has no effect in %s: "+why, id)
		}
		if shipped(sp, name) {
			for _, key := range unknownKeys(c) {
				if !misspelt(key, "environment") && !misspelt(key, "agent_configuration") && !misspelt(key, "runner") {
					unknown.add(key, id)
				}
			}
		}
		if kind, problem := promptArgument(sp, c); kind == "option" {
			options.add(fmt.Sprintf(`%s; give it the text another way in [adapters.%s]: prompt_via = "stdin" without {prompt}, `+
				`or {prompt_file}`, problem, name), id)
		}
		command := workerCommand(sp, c)
		if byCommand[command] == nil {
			same = append(same, command)
		}
		byCommand[command] = append(byCommand[command], c)
	}
	var out []string
	for _, text := range ignored.order {
		out = append(out, strings.Replace(text, "%s", namedCells(ignored.cells[text]), 1))
	}
	for _, key := range unknown.order {
		hint := ""
		if near := nearKey(key); near != "" {
			hint = "; did you mean " + Repr(near) + "?"
		}
		out = append(out, fmt.Sprintf("%s in %s is not a cell key that ajx knows, so it has no effect%s", Repr(key),
			namedCells(unknown.cells[key]), hint))
	}
	for _, text := range options.order {
		out = append(out, namedCells(options.cells[text])+": "+text)
	}
	for _, command := range same {
		group := byCommand[command]
		if len(group) < 2 {
			continue
		}
		var ids, keys []string
		for _, c := range group {
			ids = append(ids, util.Str(c["id"]))
		}
		for _, key := range []string{"model", "effort", "config"} {
			if slices.ContainsFunc(group, func(c M) bool { return util.S(c[key]) != util.S(group[0][key]) }) {
				keys = append(keys, key)
			}
		}
		why := ""
		if len(keys) > 0 {
			verb := "differs"
			if len(keys) > 1 {
				verb = "differ"
			}
			why = fmt.Sprintf(" (%s %s, and %s does not take that)", strings.Join(keys, " and "), verb, util.S(group[0]["harness"]))
		}
		out = append(out, fmt.Sprintf("%s start the same command%s: a difference between their results is chance, not a setting",
			namedCells(ids), why))
	}
	return append(append(out, TextWarnings(sp, plan)...), keyWarning(sp, plan)...)
}

var (
	envText = regexp.MustCompile(`\$(?:\{([A-Za-z_]\w*)\}|([A-Za-z]\w*|_\w+))`)
	// A shell reads these again and fills them in then; of CODEX_HOME ajx does it.
	filledLater = regexp.MustCompile(`^(?:BASH_ENV|ENV|PS[0-4]|LESSOPEN|LESSCLOSE|(?:\w*_)?(?:COMMAND|CMD|EDITOR)|VISUAL|\w*PAGER|CODEX_HOME)$`)
	// ajx or the agent sets, drops or moves these: a line that is left out does not leave the shell's value there.
	notAsInShell = regexp.MustCompile(`^(?:GIT_|CLAUDE|AJX_|COMPOSE_PROJECT_NAME$|ZDOTDIR$|PWD$|(?:BASH_)?ENV$)`)
	otherInside  = []string{"HOME", "PATH", "PWD", "TMPDIR", "USER", "SHELL"}
)

// TextWarnings names values under [env] with a variable that a person expects
// to be filled in, as under [auth]: the worker gets the text.
func TextWarnings(sp M, plan []PlanItem) (out []string) {
	known := util.Environ()
	for _, name := range plugin.EnvRefs(util.Compact(sp["auth"])) {
		known[name] = ""
	}
	isolated := util.Get(sp, "trial", "cache") == "isolated" // ajx sets the cache folders
	var said groups
	seen := map[string]bool{}
	for _, it := range plan {
		cell, id := it.Cell, util.Str(it.Cell["id"])
		auth, err := AuthFor(sp, cell, "")
		if seen[id] || err != nil {
			continue
		}
		seen[id] = true
		values, own, filled := util.StrMap(sp["env"]), util.MapOr(cell["env"]), auth.Env()
		for k, v := range own {
			values[k] = PyStr(v)
		}
		for _, name := range util.SortedKeys(values) {
			value := values[name]
			whole := value == "$"+name || value == "${"+name+"}"
			var texts, braced []string
			others := false
			for _, m := range envText.FindAllStringSubmatchIndex(value, -1) {
				ref := strings.Trim(value[m[0]:m[1]], "${}")
				if _, ok := known[ref]; ok && (m[0] == 0 || value[m[0]-1] != '\\' && value[m[0]-1] != '$') {
					texts, braced = append(texts, value[m[0]:m[1]]), append(braced, "${"+ref+"}")
					others = others || slices.Contains(otherInside, ref)
				}
			}
			if _, over := filled[name]; len(texts) == 0 || over || isolated && slices.Contains(CacheVars, name) || filledLater.MatchString(name) && !whole {
				continue
			}
			kind := auth.Name()
			if !auth.Base().Named && (kind == "cursor-login" || kind == "github-login") {
				kind = "inherit" // written in the trial, these mean the login alone: a key of the shell would pay no more
			}
			place := fmt.Sprintf(`a table of its own such as [auth.mine], with type = "%s", and auth = "mine" in the cell`, kind)
			if util.MapOr(sp["auth"])[auth.Base().Profile] != nil {
				place = "[auth." + auth.Base().Profile + "]"
			}
			cure := fmt.Sprintf("Set %s in the env of %s: there ajx fills in %s", name, place, strings.Join(util.Uniq(braced), ", "))
			// One that this agent signs in with: named in the table, it would pay in place of what pays today (payers.go).
			signsIn := plugin.SignsIn(auth, name)
			if signsIn {
				cure = fmt.Sprintf("Named in an [auth.*] table, %s can be what the agent signs in with, in place of another sign-in. When only the task needs it, set it under another name, "+
					"such as TASK_%s, in the env of %s, and set %s from that in the commands that need it", name, name, place, name)
			}
			_, inShell := os.LookupEnv(name)
			_, forAll := util.MapOr(sp["env"])[name]
			_, mine := own[name]
			r, err := RunnerFor(sp, cell) // of the environment profile, if any
			if err == nil && others && (EnvironmentFor(sp, cell) != nil || r.Name() == "docker") {
				cure = "Write the value itself: the place where the agent runs has another one than your shell"
			} else if err == nil && whole && EnvironmentFor(sp, cell) == nil && r.Name() == "local" && inShell && !(mine && forAll) &&
				!slices.Contains(auth.Base().RequiredEnv, name) && // left out, it is not named: another credential can come first
				!notAsInShell.MatchString(name) && !util.Dropped(name, auth.Unset()) &&
				!slices.Contains(plugin.Withheld(auth, sp, cell, auth.Env(), nil, nil), name) {
				if signsIn { // ajx knows these names, and hides their values
					cure = "Leave the line out: on this machine the agent and the checks get " + name + " from your shell. " +
						"The agent can sign in with it, as it can without this line; named in an [auth.*] table, it can do so in place of another sign-in"
				} else {
					cure += ". Or leave the line out: on this machine the agent and the checks get " + name + " from your shell"
					if !util.Contains(util.Strings(auth.Base().Conf["required_env"]), name) {
						cure += ". But ajx hides only what the trial gives, so its value can then be shown"
					}
				}
			}
			said.add(fmt.Sprintf("%s in %s is taken as written, so the agent and the checks get the text %s, not the value. %s",
				name, map[bool]string{true: "its env", false: "[env]"}[mine], strings.Join(util.Uniq(texts), ", "), cure), id)
		}
	}
	for _, text := range said.order {
		out = append(out, namedCells(said.cells[text])+": "+text)
	}
	return out
}

// AccountWarnings names cells whose args reach the worker and not the call that
// resumes its session for its own account of the work. An [adapters.*] agent
// passes them on, copilot-cli has no such call, and of a plugin ajx cannot tell.
func AccountWarnings(sp M, plan []PlanItem) (out []string) {
	var lost groups
	for _, it := range plan {
		h, err := HarnessFor(sp, util.S(it.Cell["harness"]))
		if err != nil || declared(sp, util.S(it.Cell["harness"])) || !shipped(sp, util.S(it.Cell["harness"])) ||
			!h.Base().CanResume || h.Base().Takes == nil || len(util.List(it.Cell["args"])) == 0 {
			continue
		}
		if auth, err := AuthFor(sp, it.Cell, ""); err == nil && !util.Contains(lost.cells[auth.Base().Profile+"\n"+auth.Name()], util.Str(it.Cell["id"])) {
			lost.add(auth.Base().Profile+"\n"+auth.Name(), util.Str(it.Cell["id"]))
		}
	}
	for _, key := range lost.order {
		profile, typ, _ := strings.Cut(key, "\n")
		out = append(out, fmt.Sprintf("%s: args go to the worker only, not to the call in which the agent then tells how the work went: "+
			"a model, provider or account that they choose does not hold there. Write a model as model = \"...\" in the cell, and options that choose a provider or an "+
			"account as args = [...] in [auth.%s] (type = %q): each cell and reporter with that auth gets those", namedCells(lost.cells[key]), profile, typ))
	}
	return out
}
