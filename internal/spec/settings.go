package spec

import (
	"fmt"
	"path/filepath"
	"sort"
	"strings"

	"github.com/royosherove/ajx/internal/builtin"
	"github.com/royosherove/ajx/internal/plugin"
	"github.com/royosherove/ajx/internal/util"
)

// openaiProblems is what ask says of the auth type openai-api, of the worker's
// profile and of the reporter's, for the stages that use it.
func openaiProblems(sp, cell M, stages []string, ask func(*builtin.OpenAIAPI) string) (out []string) {
	reporter := util.Copy(util.MapOr(sp["reporter"]))
	reporter["id"] = "reporter"
	for _, of := range []struct {
		who, stage string
		cell       M
	}{{"", "execute", cell}, {"reporter: ", "extract", reporter}} {
		if len(stages) > 0 && !util.Contains(stages, of.stage) {
			continue
		}
		if made, err := AuthFor(sp, of.cell, ""); err == nil { // whoever needs it says the error
			if auth, ok := made.(*builtin.OpenAIAPI); ok && ask(auth) != "" {
				out = append(out, of.who+ask(auth))
			}
		}
	}
	return out
}

// MissingKeys is what a start lacks and `ajx validate` does not ask for: the
// key of the auth type openai-api.
func MissingKeys(sp, cell M, stages []string) []string {
	return openaiProblems(sp, cell, stages, func(auth *builtin.OpenAIAPI) string { return auth.MissingKey(nil, auth.Unset()) })
}

// keyProblem is why the key of the worker would go to an address that is not its
// own, and a settings file that ajx cannot read.
func keyProblem(sp, cell M) (why, unread string) {
	h, err := HarnessFor(sp, util.S(cell["harness"]))
	if err != nil {
		return "", ""
	}
	auth, err := AuthFor(sp, cell, "")
	if err != nil { // whoever needs it says the error
		return "", ""
	}
	env, drop := WorkerEnv(sp, cell, auth), auth.Unset()
	if !SharesHome(sp, cell) { // the caller's own does not get there
		drop = builtin.NoCallersKey
	}
	if _, codex := h.(*builtin.Codex); codex {
		if why := builtin.KeyWithoutProvider(cell, auth, env, drop); why != "" {
			return why, ""
		}
	}
	return builtin.KeyElsewhere(cell, h, auth, env, drop)
}

// ReporterKeyProblem is why no report call may start with this trial; "" for
// none, and for stages without one. A run whose worker is done asks it too.
func ReporterKeyProblem(sp M, stages []string) (why, unread string) {
	if len(stages) > 0 && !util.Contains(stages, "extract") {
		return "", ""
	}
	reporter := util.Copy(util.MapOr(sp["reporter"]))
	reporter["id"], reporter["config"] = "reporter", "clean" // reporter.reporterCtx
	h, err := HarnessFor(sp, util.S(reporter["harness"]))
	if err != nil {
		return "", ""
	}
	auth, err := AuthFor(sp, reporter, "")
	if err != nil {
		return "", ""
	}
	why, unread = builtin.KeyElsewhere(reporter, h, auth, plugin.AuthEnv(auth), auth.Unset())
	if _, claude := h.(*builtin.ClaudeCode); claude && why == "" {
		why = workersKeyElsewhere(sp, reporter, auth)
	}
	if why != "" {
		why = "reporter: " + why
	}
	return why, unread
}

// workersKeyElsewhere asks builtin.WorkersKeyElsewhere for each Claude Code cell.
func workersKeyElsewhere(sp, reporter M, auth plugin.Auth) string {
	for _, c := range util.Maps(sp["cells"]) {
		if h, err := HarnessFor(sp, util.S(c["harness"])); err == nil {
			if _, claude := h.(*builtin.ClaudeCode); claude {
				if of, err := AuthFor(sp, c, ""); err == nil {
					drop := of.Unset()
					if !SharesHome(sp, c) { // shortcut: a docker runner that mounts ~/.claude does read it, until one asks for more
						drop = builtin.NoCallersKey
					}
					if why := builtin.WorkersKeyElsewhere(reporter, auth, plugin.AuthEnv(auth), auth.Unset(), WorkerEnv(sp, c, of), drop,
						SharesHome(sp, c) && (c["config"] == "user" || !of.Base().IsolatesConfig)); why != "" {
						return why
					}
				}
			}
		}
	}
	return ""
}

// SettingProblems names what a cell asks for and ajx would drop, so the worker
// would run somewhere else, or with other limits, than the trial file says. A
// trial with one loads (its recorded results stay readable), but `ajx
// validate`, `ajx doctor` and every start refuse it. The Python CLI's
// setting_problems says the same.
func SettingProblems(sp, cell M) []string {
	var out []string
	for _, table := range []struct {
		name  string
		items M
	}{{"cell", cell}, {"[trial]", util.MapOr(sp["trial"])}} {
		for _, key := range util.SortedKeys(table.items) {
			for _, want := range []string{"environment", "agent_configuration", "runner"} {
				if inTrial := table.name == "[trial]"; inTrial && want == "runner" && (key == want || misspelt(key, want)) {
					out = append(out, fmt.Sprintf("[trial] has no setting %s, so ajx would not use it: write a [runner] table, or runner in the cell", key))
				} else if misspelt(key, want) {
					out = append(out, fmt.Sprintf("%s has no setting %s, so ajx would not use it: write %s", table.name, key, want))
				}
			}
		}
	}
	out = append(out, util.Strings(sp["_misspelt_tables"])...)
	out = append(out, openaiProblems(sp, cell, nil, (*builtin.OpenAIAPI).Refusal)...)
	if why, _ := keyProblem(sp, cell); why != "" {
		out = append(out, why)
	}
	sort.Strings(out)
	if EnvironmentFor(sp, cell) != nil {
		return out
	}
	given := util.Or(cell["runner"], sp["runner"])
	conf, isTable := given.(M)
	if name, ok := given.(string); ok {
		conf = M{"type": name}
	} else if !isTable && util.Truthy(given) {
		out = append(out, `runner must be a table, as in runner = { type = "docker", image = "..." }`)
	}
	if _, typed := conf["type"]; !typed {
		for _, key := range []string{"image", "mounts", "args", "prefix"} {
			if kind := map[bool]string{true: "wrapper", false: "docker"}[key == "prefix"]; conf[key] != nil {
				out = append(out, fmt.Sprintf(`runner has %s but no type, so the worker would run on this machine: write type = "%s"`, key, kind))
				break
			}
		}
	}
	if ownDocker(conf) {
		out = append(out, builtin.DockerProblems(conf, filepath.Dir(util.S(sp["path"])))...)
	}
	return out
}

// misspeltTables names top-level tables that are close to one ajx reads.
func misspeltTables(raw M) []any {
	out := []any{}
	for _, key := range util.SortedKeys(raw) {
		for _, want := range []string{"environments", "agent_configurations", "runner"} {
			if misspelt(key, want) {
				out = append(out, fmt.Sprintf("the trial file has no table [%s], so ajx would not use it: write [%s]", key, want))
			}
		}
	}
	return out
}

// MissingMounts are the folders a docker cell mounts that are not there now.
func MissingMounts(sp, cell M) []string { return ofDocker(sp, cell, builtin.MissingMounts) }

// MountLines say what each mount of a docker cell is on this machine.
func MountLines(sp, cell M) []string { return ofDocker(sp, cell, builtin.MountLines) }

// MountsBeside: a docker cell mounts a folder named from trial.toml, which an
// older ajx gave docker as something else.
func MountsBeside(sp, cell M) bool {
	conf, _ := util.Or(cell["runner"], sp["runner"]).(M)
	return EnvironmentFor(sp, cell) == nil && ownDocker(conf) && builtin.MountsBeside(conf)
}

func ofDocker(sp, cell M, ask func(conf M, base string) []string) []string {
	conf, _ := util.Or(cell["runner"], sp["runner"]).(M)
	if EnvironmentFor(sp, cell) != nil || !ownDocker(conf) {
		return nil
	}
	return ask(conf, filepath.Dir(util.S(sp["path"])))
}

// ownDocker: the docker runner is ajx's own, not a plugin of that name.
func ownDocker(conf M) bool {
	return conf["type"] == "docker" && plugin.Source("runner", "docker") == "builtin"
}

// misspelt: key is want but for its case, its separators or up to two slips of
// a letter (one in a short name).
func misspelt(key, want string) bool {
	if key == want {
		return false
	}
	plain := strings.NewReplacer("_", "", "-", "", " ", "")
	a, b := []rune(plain.Replace(strings.ToLower(key))), []rune(plain.Replace(want))
	rows := make([][]int, len(a)+1)
	for i := range rows {
		rows[i] = make([]int, len(b)+1)
		rows[i][0] = i
	}
	for j := range b {
		rows[0][j+1] = j + 1
	}
	for i := range a {
		for j := range b {
			cost := rows[i][j]
			if a[i] != b[j] {
				cost++
			}
			cost = min(cost, rows[i+1][j]+1, rows[i][j+1]+1)
			if i > 0 && j > 0 && a[i] == b[j-1] && a[i-1] == b[j] {
				cost = min(cost, rows[i-1][j-1]+1) // two letters swapped
			}
			rows[i+1][j+1] = cost
		}
	}
	return rows[len(a)][len(b)] <= min(2, len(b)/5)
}
