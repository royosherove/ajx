package spec

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/royosherove/ajx/internal/builtin"
	"github.com/royosherove/ajx/internal/plugin"
	"github.com/royosherove/ajx/internal/util"
)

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
				if misspelt(key, want) {
					out = append(out, fmt.Sprintf("%s has no setting %s, so ajx would not use it: write %s", table.name, key, want))
				}
			}
		}
	}
	if EnvironmentFor(sp, cell) != nil {
		return out
	}
	conf, _ := util.Or(cell["runner"], sp["runner"]).(M)
	if name, ok := util.Or(cell["runner"], sp["runner"]).(string); ok {
		conf = M{"type": name}
	}
	if _, typed := conf["type"]; !typed && conf["image"] != nil {
		out = append(out, `runner names an image but no type, so the worker would run on this machine: write type = "docker"`)
	}
	if ownDocker(conf) {
		out = append(out, builtin.DockerProblems(conf, filepath.Dir(util.S(sp["path"])))...)
	}
	return out
}

// MissingMounts are the folders a docker cell mounts that are not there now.
func MissingMounts(sp, cell M) []string { return ofDocker(sp, cell, builtin.MissingMounts) }

// MountLines say what each mount of a docker cell is on this machine.
func MountLines(sp, cell M) []string { return ofDocker(sp, cell, builtin.MountLines) }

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

// misspelt: key is want but for its case, its separators or up to two letters
// (one in a short name).
func misspelt(key, want string) bool {
	if key == want {
		return false
	}
	plain := strings.NewReplacer("_", "", "-", "", " ", "")
	a, b := []rune(plain.Replace(strings.ToLower(key))), []rune(plain.Replace(want))
	row := make([]int, len(b)+1)
	for j := range row {
		row[j] = j
	}
	for i := range a {
		last := row[0]
		row[0] = i + 1
		for j := range b {
			cost := last
			if a[i] != b[j] {
				cost++
			}
			last = row[j+1]
			row[j+1] = min(cost, row[j]+1, last+1)
		}
	}
	return row[len(b)] <= min(2, len(b)/6)
}
