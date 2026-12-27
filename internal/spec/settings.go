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

// authProblems is what the worker's sign-in and the reporter's lack, for the
// stages that use it: what it names (keys), or a setting of openai-api.
func authProblems(sp, cell M, stages []string, keys bool) (out []string) {
	reporter := util.Copy(util.MapOr(sp["reporter"]))
	reporter["id"] = "reporter"
	for _, of := range []struct {
		who, stage string
		cell       M
	}{{"", "execute", cell}, {"reporter: ", "extract", reporter}} {
		calls := len(stages) == 0 || util.Contains(stages, of.stage)
		if !calls && !(keys && of.who == "" && util.Contains(stages, "prepare")) { // [[setup]] gets the same table
			continue
		}
		if made, err := AuthFor(sp, of.cell, ""); err == nil { // whoever needs it says the error
			why := ""
			auth, openai := made.(*builtin.OpenAIAPI)
			if openai && keys && calls {
				why = auth.MissingKey(nil, auth.Unset())
			} else if openai && !keys {
				why = auth.Refusal()
			}
			if keys && why == "" && (!openai || auth.Refusal() == "") { // SettingProblems says that one
				env := made.Env()
				if of.who == "" {
					env = WorkerEnv(sp, cell, made)
				}
				why = plugin.NamedButMissing(made, env)
			}
			if why != "" && !(keys && util.Contains(out, why)) { // a key: once for both
				out = append(out, of.who+why)
			}
		}
	}
	return out
}

// MissingKeys is what a start lacks and `ajx validate` only warns of: the key
// or another variable that a sign-in names.
func MissingKeys(sp, cell M, stages []string) []string {
	return authProblems(sp, cell, stages, true)
}

// callOf is the call of a cell's agent, or of the reporter.
func callOf(sp, cell M, reporter bool) (c builtin.Call, h plugin.Harness, ok bool) {
	h, err := HarnessFor(sp, util.S(cell["harness"]))
	if err != nil {
		return c, h, false
	}
	auth, err := AuthFor(sp, cell, "")
	if err != nil { // whoever needs it says the error
		return c, h, false
	}
	c = builtin.Call{Cell: cell, Auth: auth, Drop: auth.Unset(), Direct: true}
	if reporter {
		c.Env = plugin.AuthEnv(auth)
		return builtin.NewCall(sp, c, h), h, true
	}
	rn, err := RunnerFor(sp, cell)
	c.Env, c.Direct = WorkerEnv(sp, cell, auth), EnvironmentFor(sp, cell) != nil || err == nil && rn.Name() == "local"
	c.Boxed = !SharesHome(sp, cell)
	return builtin.NewCall(sp, c, h), h, true
}

// keyProblem is why the key of the worker would go to an address that is not its
// own, and a line for what ajx cannot tell.
func keyProblem(sp, cell M) (why, note string) {
	c, h, ok := callOf(sp, cell, false)
	if !ok {
		return "", ""
	}
	if _, codex := h.(*builtin.Codex); codex {
		if why := builtin.KeyWithoutProvider(cell, c.Auth, c.Env, c.Drop); why != "" {
			return why, ""
		}
	}
	if why, note = c.KeyElsewhere(); why == "" && !declared(sp, util.S(cell["harness"])) { // the args of an [adapters.*] agent reach each of its calls
		why, _ = c.KeyOfAnother(c.Uses(), "")
	}
	return why, note
}

// addressUses are the addresses that the trial names for its workers, but for
// the cell but. One can be out of this run, so a plugin's sign-in is not asked.
func addressUses(sp M, but any) (uses []builtin.Use) {
	for _, cell := range util.Maps(sp["cells"]) {
		if auth, err := AuthFor(sp, cell, ""); err != nil || cell["id"] == but || plugin.Source("auth", auth.Name()) != "builtin" {
			continue
		}
		if c, _, ok := callOf(sp, cell, false); ok {
			uses = append(uses, c.Uses()...)
		}
	}
	return uses
}

// ReporterKeyProblem is why no report call may start with this trial; "" for
// none, and for stages without one. A run whose worker is done asks it too.
// note is a line for what ajx cannot tell.
func ReporterKeyProblem(sp M, stages []string) (why, note string) {
	if len(stages) > 0 && !util.Contains(stages, "extract") {
		return "", ""
	}
	reporter := util.Copy(util.MapOr(sp["reporter"]))
	reporter["id"], reporter["config"] = "reporter", "clean" // reporter.reporterCtx
	c, _, ok := callOf(sp, reporter, true)
	if !ok {
		return "", ""
	}
	if why, note = c.KeyElsewhere(); why == "" {
		of, doubt := c.KeyOfAnother(addressUses(sp, nil), "the reporter")
		why, note = of, util.OrStr(note, doubt)
	}
	if why != "" {
		return "reporter: " + why, ""
	}
	return "", note
}

// keyWarning is the one line about addresses that may or may not be for a key,
// and one for each sign-in whose payer changes, or that no key of the shell helps.
func keyWarning(sp M, plan []PlanItem) (out []string) {
	first, seen := "", map[string]bool{}
	add := func(note string) {
		if about, _, _ := strings.Cut(note, " Earlier calls"); strings.HasPrefix(note, builtin.PayerChanges) || strings.Contains(note, builtin.LoginAlone) || strings.Contains(note, builtin.TokenFirst) {
			if !seen[about] {
				out = append(out, note)
			}
			seen[about] = true
		} else if first == "" {
			first = note
		}
	}
	_, note := ReporterKeyProblem(sp, nil)
	add(note)
	for _, it := range plan {
		_, note = keyProblem(sp, it.Cell)
		add(note)
		if c, _, ok := callOf(sp, it.Cell, false); ok && first == "" {
			_, first = c.KeyOfAnother(addressUses(sp, it.Cell["id"]), "another cell")
		}
	}
	if first != "" {
		out = append(out, first)
	}
	return out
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
	out = append(out, authProblems(sp, cell, nil, false)...)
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
