package spec

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/royosherove/ajx/internal/res"
	"github.com/royosherove/ajx/internal/util"
)

// ajx runs a trial's commands as the person: a copied Terraform state or a
// variable such as KUBECONFIG leads them to real things outside the workspace.
// ajx does not prevent that, it tells before the start. What leads out is one
// list for both CLIs, assets/real-things.json. The Python CLI does the same (real_things.py).

type realList struct {
	Skip             string
	Files, Variables []struct {
		What, Name, Holds, Words, Files, Leads, Harmless string
		Beside                                           bool `json:"beside_files"`
		Copy                                             bool `json:"copy_leads"`
	}
}

var readRealList = sync.OnceValue(func() (list realList) {
	if err := json.Unmarshal([]byte(res.MustText("assets/real-things.json")), &list); err != nil {
		panic("invalid bundled list of real things: " + err.Error())
	}
	return list
})

func matches(pattern, text string) bool { return regexp.MustCompile(pattern).MatchString(text) }

// RealThings is the one warning about what leads the planned attempts to real things, none for nothing.
// shortcut: DATABASE_URL that only source code reads, a .env among the starting files and a state above 8 MB are not seen.
func RealThings(sp M, plan []PlanItem) []string {
	list, typed := readRealList(), util.S(util.Get(sp, "task", "fixture_dir"))
	fixture, names, files, variables, setup := Resolve(typed), []string{}, []string{}, []string{}, ""
	for _, cmd := range util.Maps(sp["setup"]) {
		setup += util.S(cmd["run"]) + "\n"
	}
	if typed != "" && slices.ContainsFunc(plan, func(item PlanItem) bool { return StartsHere(sp, item.Cell) }) {
		b := waysBack{fixture: fixture, typed: typed, root: fixture, leaveOut: FixtureLeavesOut(sp)}
		b.seen = func(path, rel string) {
			if matches(list.Skip, rel) {
				return
			}
			names = append(names, rel)
			settled := matches(`(?m)(?:^|[;&|])[ \t]*rm[ \t](?:[^;&|\n]*[ \t])?["']?(?:\./)?(?:`+literal(rel)+`\*?|`+literal(strings.TrimSuffix(rel, "/terraform.tfstate"))+`/?)["']?(?:[\s;&|]|$)`, setup) ||
				strings.HasSuffix(rel, ".tf") && strings.Contains(setup, "override.tf") && strings.Contains(setup, "backend")
			for _, f := range list.Files {
				if matches(f.Name, rel) && !settled && matches(f.Holds, smallText(path)) {
					files = append(files, rel+" ("+f.What+")")
				}
			}
		}
		b.look(fixture)
	}
	for _, item := range plan {
		profile, text := EnvironmentFor(sp, item.Cell), ""
		for _, cmd := range slices.Concat(util.Maps(sp["setup"]), util.Maps(sp["preflight"]), util.Maps(sp["verify"]), util.Maps(sp["teardown"])) {
			if run := util.S(cmd["run"]); profile == nil || cmd["location"] == "host" {
				text += run + "\n"
				for _, file := range filesRun(fixture, run) {
					text += lineComment.ReplaceAllString(smallText(file), "$1") + "\n"
				}
			}
		}
		rn, err := RunnerFor(sp, item.Cell)
		if profile == nil && err == nil && rn.Name() == "local" { // the worker has the person's variables too
			text += util.S(util.Get(sp, "task", "prompt_text")) + fmt.Sprint(" ", sp["adapters"])
		}
		auth, err := AuthFor(sp, item.Cell, "")
		if err != nil || strings.TrimSpace(text) == "" {
			continue
		}
		set, shell := WorkerEnv(sp, item.Cell, auth), util.Environ()
		led := ShellLeadsBack(sp, "/workspace", shell)
		for _, name := range util.SortedKeys(shell) {
			for _, v := range list.Variables {
				if _, own := set[name]; !own && shell[name] != "" && matches("^(?:"+v.Name+")$", name) && !util.Dropped(name, auth.Unset()) &&
					matches(v.Leads, shell[name]) && !matches(v.Harmless, shell[name]) && (v.Copy || !slices.Contains(led, name)) && (!v.Beside || len(files) > 0) &&
					(matches(`(?i)\b(?:`+v.Words+`)\b`, text) || slices.ContainsFunc(names, func(rel string) bool { return matches(v.Files, rel) })) {
					variables = append(variables, name)
				}
			}
		}
	}
	if variables = util.Uniq(variables); len(files)+len(variables) == 0 {
		return nil
	}
	var cures []string
	if len(files) > 0 {
		cures = append(cures, "start from files without them")
	}
	if len(files) > 3 {
		files = append(files[:3], fmt.Sprintf("%d more files", len(files)-3))
	}
	if len(variables) > 0 {
		all := strings.Join(variables, ", ")
		files, cures = append(files, all+" of your shell"), append(cures, "set "+all+" under [env] to something you can lose")
	}
	return []string{fmt.Sprintf("commands in the workspace can reach real things outside it through %s: what they change or delete there is changed for real, "+
		"and ajx does not stop them. To avoid that, %s", strings.Join(files, ", "), strings.Join(cures, ", and "))}
}
