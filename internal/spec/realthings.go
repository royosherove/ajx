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

// ajx runs a trial's commands as the person: a copied Terraform state or a variable such as KUBECONFIG leads them to
// real things outside the workspace. ajx does not prevent that, it tells before the start, by name and never by value.
// The list for both CLIs is assets/real-things.json. The Python CLI does the same (real_things.py).

var realThings = sync.OnceValue(func() (list struct {
	Skip             *regexp.Regexp
	Files, Variables []struct {
		What                                       string
		Name, Holds, Words, Files, Leads, Harmless *regexp.Regexp
		Beside                                     bool `json:"beside_files"`
		Copy                                       bool `json:"copy_leads"`
	}
}) {
	if err := json.Unmarshal([]byte(res.MustText("assets/real-things.json")), &list); err != nil {
		panic("invalid bundled list of real things: " + err.Error())
	}
	return list
})

var (
	otherFolder = regexp.MustCompile(`\b(?:cd|pushd)\b`)
	otherPlace  = regexp.MustCompile(`\b(?:ssh|sudo|su|doas|docker|podman)\b`)
)

// settledIn reports whether setup removes the file rel or a folder that it is in, or writes a backend's override beside it.
func settledIn(setup, rel string) bool {
	parts := strings.ReplaceAll(literal(rel), "/", "(?:/") + `\*?` + strings.Repeat(")?", strings.Count(rel, "/")) + "/?"
	removed := regexp.MustCompile(`(?m)(?:^|[;&|])[ \t]*rm[ \t](?:[^;&|\n]*[ \t])?["']?(?:\./)?` + parts + `["']?(?:[\s;&|]|$)`)
	override := regexp.MustCompile(`>[ \t]*["']?(?:\./)?` + literal(rel[:strings.LastIndex(rel, "/")+1]) + `\w*override\.(?:tf|tofu)\b`)
	return removed.MatchString(setup) || !strings.HasSuffix(rel, ".tfstate") && strings.Contains(setup, "backend") && override.MatchString(setup)
}

// RealThings is the one warning about what leads the planned attempts to real things, none for nothing.
// shortcut: DATABASE_URL that only source code reads, a .env and a state above 8 MB are not seen; a [[setup]] with cd settles nothing.
func RealThings(sp M, plan []PlanItem) []string {
	list, typed := realThings(), util.S(util.Get(sp, "task", "fixture_dir"))
	fixture, names, files, variables, setup := Resolve(typed), []string{}, []string{}, []string{}, ""
	for _, cmd := range util.Maps(sp["setup"]) {
		if run := util.S(cmd["run"]); !otherFolder.MatchString(run) {
			setup += run + "\n"
		}
	}
	if typed != "" && slices.ContainsFunc(plan, func(item PlanItem) bool { return StartsHere(sp, item.Cell) }) {
		b := waysBack{fixture: fixture, typed: typed, root: fixture, leaveOut: FixtureLeavesOut(sp)}
		b.seen = func(path, rel string) {
			if list.Skip.MatchString(rel) {
				return
			}
			names = append(names, rel)
			for _, f := range list.Files {
				if f.Name.MatchString(rel) && f.Holds.MatchString(smallText(path)) && !settledIn(setup, rel) {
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
		runner := util.Or(item.Cell["runner"], sp["runner"])
		kind := util.OrStr(util.S(util.MapOr(runner)["type"]), util.S(runner), "local")
		if profile == nil && (kind == "local" || kind == "wrapper" && !otherPlace.MatchString(fmt.Sprint(runner))) { // the worker has the person's variables too
			text += util.S(util.Get(sp, "task", "prompt_text")) + " " + strings.Join(util.Strings(util.Get(sp, "adapters", util.S(item.Cell["harness"]), "execute")), " ")
		}
		auth, err := AuthFor(sp, item.Cell, "")
		if err != nil || strings.TrimSpace(text) == "" {
			continue
		}
		set, shell := WorkerEnv(sp, item.Cell, auth), util.Environ()
		led := ShellLeadsBack(sp, "/workspace", shell)
		for _, name := range util.SortedKeys(shell) {
			for _, v := range list.Variables {
				if _, own := set[name]; !own && shell[name] != "" && v.Name.MatchString(name) && !util.Dropped(name, auth.Unset()) &&
					v.Leads.MatchString(shell[name]) && !v.Harmless.MatchString(shell[name]) && (v.Copy || !slices.Contains(led, name)) &&
					(!v.Beside || len(files) > 0) && (v.Words.MatchString(text) || slices.ContainsFunc(names, v.Files.MatchString)) {
					variables = append(variables, name)
				}
			}
		}
	}
	var cures []string
	if len(files) > 0 {
		cures = append(cures, "start from files without them (or override a backend in a [[setup]])")
	}
	if len(files) > 3 {
		files = append(files[:3], fmt.Sprintf("%d more files", len(files)-3))
	}
	if all := strings.Join(util.Uniq(variables), ", "); all != "" {
		files, cures = append(files, all+" of your shell"), append(cures, "set "+all+" under [env] to something you can lose")
	}
	if len(files) == 0 {
		return nil
	}
	return []string{fmt.Sprintf("commands in the workspace can reach real things outside it through %s: what they change or delete there is changed for real, "+
		"and ajx does not stop them. To avoid that, %s", strings.Join(files, ", "), strings.Join(cures, ", and "))}
}
