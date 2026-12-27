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
	Skip, Dotenv, Assignment, Here   *regexp.Regexp
	Aside, Code, Store, Names, Ports *regexp.Regexp // from here to OwnOnly: see leading.stores
	StoreURL                         *regexp.Regexp `json:"store_url"`
	IdleLine                         *regexp.Regexp `json:"idle_line"`
	SecretValue                      *regexp.Regexp `json:"secret_value"`
	NotName                          *regexp.Regexp `json:"not_name"`
	StoreScheme                      *regexp.Regexp `json:"store_scheme"`
	NoStore                          *regexp.Regexp `json:"no_store"`
	StoreParam                       *regexp.Regexp `json:"store_param"`
	StoreEngine                      *regexp.Regexp `json:"store_engine"`
	EngineHost                       *regexp.Regexp `json:"engine_host"`
	StoreDBName                      *regexp.Regexp `json:"store_dbname"`
	StoreFile                        *regexp.Regexp `json:"store_file"`
	StoreHost                        *regexp.Regexp `json:"store_host"`
	StoreHTTP                        *regexp.Regexp `json:"store_http"`
	StoreName                        *regexp.Regexp `json:"store_name"`
	StoreNamed                       *regexp.Regexp `json:"store_named"`
	EnvName                          *regexp.Regexp `json:"env_name"`
	EnvHost                          *regexp.Regexp `json:"env_host"`
	OwnOnly                          *regexp.Regexp `json:"own_only"`
	Words                            map[string][]string
	Files, Variables                 []struct {
		What                                               string
		Name, Holds, Words, Files, Leads, Harmless, Remote *regexp.Regexp
		Beside                                             bool `json:"beside_files"`
		Copy                                               bool `json:"copy_leads"`
	}
}) {
	if err := json.Unmarshal([]byte(res.MustText("assets/real-things.json")), &list); err != nil {
		panic("invalid bundled list of real things: " + err.Error())
	}
	return list
})

var (
	terraformFile = regexp.MustCompile(`\.(?:tf|tofu)(?:\.json)?$`)
	otherFolder   = regexp.MustCompile("(?m)^(?:.*[\\s;&|()\\\\\"'`])?(?:cd|pushd)(?:[ \\t;&|)<>\\\\$].*)?$") // a command, not a name: ci-cd/a
	otherPlace    = regexp.MustCompile(`\b(?:ssh|sudo|su|doas|docker|podman)\b`)
)

// settledIn reports whether setup removes the file rel or a folder that it is in, or writes a backend's override beside it.
func settledIn(setup, rel string) bool {
	override := regexp.MustCompile(`>[ \t]*["']?(?:\./)?` + literal(rel[:strings.LastIndex(rel, "/")+1]) + `\w*override\.(?:tf|tofu)\b`)
	return removedIn(setup, rel) || terraformFile.MatchString(rel) && strings.Contains(setup, "backend") && override.MatchString(setup)
}

// removedIn reports whether setup removes the file rel or a folder that it is in.
func removedIn(setup, rel string) bool {
	if top, _, _ := strings.Cut(rel, "/"); !strings.Contains(setup, top) { // most files: no pattern is made for them
		return false
	}
	parts := strings.ReplaceAll(literal(rel), "/", "(?:/") + `\*?` + strings.Repeat(")?", strings.Count(rel, "/")) + "/?"
	return regexp.MustCompile(`(?m)(?:^|[;&|])[ \t]*rm[ \t](?:[^;&|\n]*[ \t])?["']?(?:\./)?` + parts + `["']?(?:[\s;&|]|$)`).MatchString(setup)
}

// RealThings is the one warning about what leads the planned attempts to real things, none for nothing.
// shortcut: a database on this machine that only source code reads and a file above 8 MB are not seen; a [[setup]] with cd settles nothing.
func RealThings(sp M, plan []PlanItem) []string {
	list, typed := realThings(), util.S(util.Get(sp, "task", "fixture_dir"))
	fixture, names, files, setup := Resolve(typed), []string{}, []string{}, ""
	var given [][3]string // what a .env gives: the file, the variable, its value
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
			if list.Dotenv.MatchString(rel) && !settledIn(setup, rel) {
				for _, m := range list.Assignment.FindAllStringSubmatch(smallText(path), -1) {
					given = append(given, [3]string{rel, m[1], m[2]})
				}
			}
			for _, f := range list.Files {
				if f.Name.MatchString(rel) && f.Holds.MatchString(smallText(path)) && !settledIn(setup, rel) {
					files = append(files, rel+" ("+f.What+")")
				}
			}
		}
		b.look(fixture)
	}
	named := map[string][]string{}  // the files of given that count, with their variables
	var inShell, variables []string // the shell's variables that count, those of both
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
		if err != nil {
			continue
		}
		set, shell := WorkerEnv(sp, item.Cell, auth), util.Environ()
		led, all := ShellLeadsBack(sp, "/workspace", shell), slices.Clone(given)
		for _, name := range util.SortedKeys(shell) {
			if strings.TrimSpace(text) != "" && !util.Dropped(name, auth.Unset()) {
				all = append(all, [3]string{"", name, shell[name]})
			}
		}
		for _, one := range all {
			file, name, value := one[0], one[1], one[2]
			for _, v := range list.Variables {
				if _, own := set[name]; own || value == "" || !v.Name.MatchString(name) || !v.Leads.MatchString(value) || v.Harmless.MatchString(value) {
					continue
				}
				host := v.Remote.FindStringSubmatch(value)
				elsewhere := len(host) > 1 && !list.Here.MatchString(host[1]) // then no tool has to be in play
				if file != "" && elsewhere {
					named[file], variables = append(named[file], name), append(variables, name)
				} else if file == "" && (v.Copy || !slices.Contains(led, name)) && (!v.Beside || len(files) > 0) &&
					(elsewhere || v.Words.MatchString(text) || slices.ContainsFunc(names, v.Files.MatchString)) {
					inShell, variables = append(inShell, name), append(variables, name)
				}
			}
		}
	}
	var cures []string
	if len(files) > 0 {
		cures = append(cures, "start from files without them (or override a backend in a first [[setup]] of its own)")
	}
	for _, file := range util.SortedKeys(named) {
		files = append(files, file+" ("+strings.Join(util.Uniq(named[file]), ", ")+")")
	}
	if len(files) > 3 {
		files = append(files[:3], fmt.Sprintf("%d more files", len(files)-3))
	}
	if len(inShell) > 0 {
		files = append(files, strings.Join(util.Uniq(inShell), ", ")+" of your shell")
	}
	if len(variables) > 0 {
		cures = append(cures, "set "+strings.Join(util.Uniq(variables), ", ")+" under [env] to something you can lose")
	}
	if len(named) > 0 {
		cures[len(cures)-1] += " (most .env loaders keep that one; else start without the file)"
	}
	if len(files) == 0 {
		return nil
	}
	return []string{util.AsksFirst(fmt.Sprintf("commands in the workspace can reach real things outside it through %s: what they change or delete there is changed for real, "+
		"and ajx does not stop them. To avoid that, %s", strings.Join(files, ", "), strings.Join(cures, ", and ")))}
}
