package spec

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"

	"github.com/royosherove/ajx/internal/plugin"
	"github.com/royosherove/ajx/internal/util"
)

// When a [[teardown]] asks first. It works on whatever the workspace leads to, and that can be the person's own database. ajx does
// not look for addresses: no list of them is ever whole. It asks when the workspace is not as the [[setup]] commands left it, in a
// file that they set apart, or when not all of them ended well (runner.protect). (Python: unrun_setup.py.)

// Stays is what the person types for a workspace that a teardown may use as it is: a date that nothing else gives a folder.
const Stays = "touch -t 0102030405"

var (
	stays = time.Date(2001, 2, 3, 4, 5, 0, 0, time.UTC)
	// setting is a line that gives a name a value (NAME=value, name: value, "name": value, name "x" {), inQuotes a text in quotes.
	lineOfComment = regexp.MustCompile(`(?m)^[ \t]*(?:#|//|--|;|\*|/\*|<!--).*`)
	onlySample    = regexp.MustCompile(`(?i)(?:^|[/._-])(?:example|sample)(?:[._-][^/]*)?$|(?:^|/)\.env\.(?:[^/]*[._-])?(?:template|tpl|tmpl|dist)(?:\.[^/]*)?$`) // for a key: template.yaml and config.default.js are read for real
	onlySetting   = regexp.MustCompile(`(?i)\.(?:env|ya?ml|json[c5]?|toml|ini|cfg|conf|config|properties|xml|example|sample)$|(?:^|/)\.env(?:\.[^/]*)?$`)         // only of these the name says that it is a sample or for tests
	testName      = regexp.MustCompile(`[._-](?:test|spec)(\.\w+)$`)
	someWord      = regexp.MustCompile(`[\w-]{3,}`)
	setting       = regexp.MustCompile(`(?m)^[ \t{,-]*(?:export )?["']?[A-Za-z](?:[\w.-]|\[[^\]\n]*\])*["']?[ \t]*(?:=>|[?:+]?=|:)[ \t]*[^\s=].*|^[ \t]*\w+(?:[ \t]+"[^"\n]*")*[ \t]*\{.*`)
	givenValue    = regexp.MustCompile(`(?m)^[ \t]*(?:export[ \t]+)?(\w+)[ \t]*:?=[ \t]*["']?([^"'\s]+)`)
	anyValue      = regexp.MustCompile(`(?m)^[ \t]*(?:export[ \t]+)?["']?([\w.-]+)["']?[ \t]*(?::=|=|:)[ \t]*["']?([^"'\s]+)`)
	addressValue  = regexp.MustCompile(`^([\w.+-]+:)(?:[\w.+-]+:)*//\S`)
	pathValue     = regexp.MustCompile(`^(?:file:)?~?/\S*\w`)
	hereValue     = regexp.MustCompile(`(?i)(?:^|[=@/(;,])(?:localhost|\d{1,3}(?:\.\d{1,3}){3})(?:$|[:/);,\\])`)
	insideValue   = regexp.MustCompile(`^\w*sqlite[\w+]*://(?:/?[^/\s]|$)`) // a file beside the settings
	noPlace       = regexp.MustCompile("^(?:[$`]|(?:\\d+|true|false)$)")    // not a place that a command goes to
	inQuotes      = regexp.MustCompile(`"[^"\n]*"|'[^'\n]*'|` + "`[^`\\n]*`")
	plainText     = strings.NewReplacer(" ", "", "\t", "", "\n", "", "\v", "", "\f", "", "\r", "", `"`, "", "'", "", "`", "", ";", "", ",", "")
	sampleWords   = []string{"example", "sample", "template", "tpl", "tmpl", "dist", "default", "defaults"}

	commandEnds  = regexp.MustCompile(`&&|;|\n`)
	withVolumes  = regexp.MustCompile(` (?:-v|--volumes)\b`)
	namedVolume  = regexp.MustCompile(`(?ms)^["']?volumes["']?:.*?\bname["']?[ \t]*:|^["']?include["']?:`)
	isUp         = regexp.MustCompile(`^https?://[^/?#\s$]+(?:\$\{\w+\})?(?:/|/(?:api/)?(?:health|healthz|healthcheck|ready|readyz|live|livez|ping|status|up)/?)?$`)
	heredocWord  = regexp.MustCompile(`^<<-?[ \t]*["']?(\w+)`)
	inBraces     = regexp.MustCompile(`\$\{[^}]*\}`)
	inAddress    = regexp.MustCompile(`([?&;][^=&;\s]*=)[^&;#\s]+`)
	userInURL    = regexp.MustCompile(`(://)[^\s/?#]+@`)
	quotedValue  = regexp.MustCompile(`=\$?(?:"(?:\\.|[^"\\])*"|'[^']*')`)
	beforeSecret = regexp.MustCompile(`^(?:-[aPpkw]|--[\w-]*(?:pass|pw|token|key|secret|auth)[\w-]*)$`)
	longInPath   = regexp.MustCompile(`/[^\s/?#]{20,}`)
	secretURL    = regexp.MustCompile(`(://)[^\s:/@]{16,}@|(://[^\s:/@]*:)[^\s"']*@`)
	secretIn     = regexp.MustCompile(`((?i:[\w-]*(?:pass|pwd|secret|token|key|authorization)[\w-]*(?:["']?=|["']: ?|: )(?:(?:bearer|basic|token) )?|--[\w-]*(?:pass|pwd|secret|token|key)[\w-]* )|\b(?:mysql|mariadb)\w*(?: [^|;&]*)? -p|\b(?:sshpass|mongo\w*|docker login)(?: [^|;&]*)? -p ?|\bredis-cli(?: [^|;&]*)? -a | (?:-u|--user) ?["']?[^\s:"']+:)(?:"[^"]*"|'[^']*'|[^\s"'$][^\s"']*)`)
	quotedPart   = regexp.MustCompile(`((?:^|\s)#[^\n]*)|\\.|"((?:\\.|[^"\\])*)"|'([^']*)'`)
	commandIn    = regexp.MustCompile("[$<>]\\(([^()`]*)\\)|`([^`]*)`")
	longComment  = regexp.MustCompile(`#[^\n]*\\\n`) // to a shell the next line is none
	plainWord    = regexp.MustCompile(`^[\w.@=:,%+/~$-]+$`)
	quietOutput  = regexp.MustCompile(`\d?>&\d|&>[ \t]*/dev/null|\d?>+[ \t]*/dev/null|<[ \t]*[^\s<>(;&|]+`)
	commandCut   = regexp.MustCompile(`&&|\|\||[;|&\n(){}]`)
	beforeWord   = regexp.MustCompile(`^(?:(?:!|if|then|else|elif|do|while|until|\w+=\S*) )+`)
	quietEnd     = regexp.MustCompile(`[ \t]*(?:\|\|[ \t]*(?:true|:)|\d?>+[ \t]*/dev/null|2>&1)`)
)

const bigFile = 1 << 20

// Left is how the [[setup]] commands leave the files of a workspace. Only marks are kept, short and with a salt: they tell no value.
type Left struct {
	root, fixture, token, salt string
	dates                      map[string]string
	ids                        map[string]string
	was                        M // file -> what it was at each moment: false for no file
}

func NewLeft(workspace, fixture, token, salt string) *Left {
	l := &Left{root: Resolve(workspace), fixture: fixture, token: token, salt: salt, ids: map[string]string{}, was: M{}}
	l.dates = smallFiles(l.root)
	for rel := range l.dates {
		l.ids[rel] = markOf(salt, readSmall(l.root, rel))
	}
	return l
}

// After is how it is when one more [[setup]] ended well. A stopped look goes on alone (util.While), so l itself stays as it is.
func (l *Left) After() *Left {
	next := *l
	l = &next
	l.dates, l.ids, l.was = maps.Clone(l.dates), maps.Clone(l.ids), maps.Clone(l.was)
	now, began := smallFiles(l.root), len(l.dates) == 0 // then it brings the project: only what has the token was put there for the attempt
	for rel := range now {
		if _, was := l.dates[rel]; !was {
			l.dates[rel] = ""
		}
	}
	for rel, date := range l.dates {
		if now[rel] == date {
			continue
		}
		data, id := []byte(nil), ""
		if now[rel] != "" {
			data = readSmall(l.root, rel)
			id = markOf(l.salt, data)
		}
		if id == l.ids[rel] {
			continue
		}
		var state any = false
		if id != "" {
			state = told(l.token, l.salt, rel, data)
		}
		if !began || util.Int(util.MapOr(state)["token"], 0) > 0 {
			states := util.List(l.was[rel])
			if len(states) == 0 {
				states = append(states, l.first(rel))
			}
			l.was[rel] = slices.Concat(states, []any{state})
		}
		if l.ids[rel] = id; id == "" {
			delete(l.ids, rel)
		}
	}
	l.dates = now
	return l
}

// first is what the file was before the first [[setup]]: the person's folder has it still.
func (l *Left) first(rel string) any {
	id := l.ids[rel]
	if id == "" {
		return false
	}
	if l.fixture != "" {
		if data := readSmall(l.fixture, rel); markOf(l.salt, data) == id {
			return told(l.token, l.salt, rel, data)
		}
	}
	return M{"id": id}
}

func (l *Left) Record() M {
	names := []any{}
	for _, rel := range util.SortedKeys(l.ids) {
		if !quietFile(rel) {
			names = append(names, rel)
		}
	}
	return M{"files": l.was, "names": names}
}

// HasNotes: the record is whole.
func HasNotes(left M) bool {
	files, ok := left["files"].(M)
	_, named := left["names"].([]any)
	for _, of := range files {
		states, _ := of.([]any)
		ok = ok && len(states) > 1 && !slices.ContainsFunc(states, func(state any) bool { return state != false && util.S(util.MapOr(state)["id"]) == "" })
	}
	return ok && named
}

// Changed is what is not as the [[setup]] commands left it: each such file with what is different, in words without a value.
func Changed(left M, workspace, fixture, token, salt string) (out []string) {
	root, files, names := Resolve(workspace), util.MapOr(left["files"]), util.Strings(left["names"])
	at, now, known := root, smallFiles(root), map[string]bool{}
	for _, name := range names {
		known[name] = true
	}
	if fixture != "" && isDir(fixture) {
		at = Resolve(fixture)
	}
	top, above := repositoryOf(at)
	git := func(rel, end string, args ...string) bool { // whether the person's git says something of it
		if top == "" {
			return false
		}
		said, _ := askGit(top, time.Now().Add(20*time.Second), "", append(args, "--", filepath.Join(above, rel)+end)...)
		return said != ""
	}
	folders := map[string]bool{}
	built := func(rel string) bool { // it is in a folder that git leaves out: a build makes it again
		folder := filepath.Dir(rel)
		if _, asked := folders[folder]; !asked {
			folders[folder] = folder != "." && git(folder, "/", "check-ignore", "--no-index")
		}
		return folders[folder]
	}
	byWord := map[string][]string{} // for there can be many
	for _, name := range names {
		for _, word := range slices.Compact(slices.Sorted(slices.Values(nameWords(name)))) {
			byWord[word] = append(byWord[word], name)
		}
	}
	linesOf := func(rel string) M { // of a file, or of a text behind a \x00
		if text, is := strings.CutPrefix(rel, "\x00"); is {
			return util.MapOr(told(token, salt, "", []byte(text))["set"])
		}
		return util.MapOr(told(token, salt, rel, readSmall(root, rel))["set"])
	}
	list, made := realThings(), map[string]bool{}
	cleaned := sync.OnceValue(func() bool { // `git clean`, `git stash -u`: nothing that they made is left, but for what git leaves out
		for rel := range made {
			if now[rel] != "" && !git(rel, "", "check-ignore", "--no-index") {
				return false
			}
		}
		return true
	})
	for rel, of := range files {
		states := util.List(of)
		if last := util.MapOr(states[len(states)-1]); states[0] == false && (last["settings"] == true || len(util.List(last["quoted"])) > 0) && !built(rel) {
			made[rel] = true
		}
	}
	look := util.SortedKeys(files)
	for rel := range now {
		if _, changed := files[rel]; !changed && !known[rel] && !quietFile(rel) {
			look = append(look, rel)
		}
	}
	slices.Sort(look)
	for _, rel := range look {
		states := util.List(files[rel])
		was, had := M{}, []M{}
		for i, state := range states {
			if one := util.MapOr(state); i == len(states)-1 {
				was = one
			} else if len(one) > 0 {
				had = append(had, one)
			}
		}
		id, new := "", M{}
		if now[rel] != "" {
			data := readSmall(root, rel)
			if id = markOf(salt, data); id != was["id"] {
				new = told(token, salt, rel, data)
			}
		}
		if id == util.S(was["id"]) {
			continue
		}
		what, quiet, there, code := "", quietFile(rel), len(was) > 0, list.Code.MatchString(rel)
		mine, its := util.MapOr(was["set"]), util.MapOr(new["set"])
		old, texts, whole, back := M{}, []any{}, true, -1
		for i, state := range had {
			maps.Copy(old, util.MapOr(state["set"]))
			texts, whole = append(texts, without(state["quoted"], was["quoted"])...), whole && state["set"] != nil
			if state["id"] == id && id != was["id"] {
				back = i
			}
		}
		samples := func() (out []string) {
			for _, other := range byWord[strings.Join(nameWords(rel)[:min(1, len(nameWords(rel)))], "")] {
				if other != rel && now[other] != "" && sampleOf(rel, other) {
					out = append(out, other)
				}
			}
			return out
		}
		switch {
		case util.Int(new["token"], 0) < util.Int(was["token"], 0):
			if what = "has less of the run token than a [[setup]] had put in"; id == "" {
				what = "is gone"
			}
		case id == "":
			if (was["settings"] == true && !quiet || code && (made[rel] && cleaned() || was["settings"] == true && git(rel, "", "check-ignore", "--no-index"))) && !built(rel) {
				what = "is gone"
			}
		case list.Skip.MatchString(rel):
		case back >= 0 && !there:
			if !quiet {
				what = "is back, though a [[setup]] had removed it"
			}
		case back >= 0:
			differ := len(without(new["quoted"], was["quoted"]))+len(without(was["quoted"], new["quoted"])) > 0
			if had[back]["set"] == nil || differ || !quiet && !maps.Equal(its, mine) {
				what = "is as it was before a [[setup]] changed it"
			}
		case furtherDown(was, new, old, samples(), linesOf):
			what = "gives a name of a [[setup]] another value further down"
		case code:
			back := slices.ContainsFunc(had, func(state M) bool {
				return swappedBack(util.MapOr(state["framed"]), util.MapOr(was["framed"]), util.MapOr(new["framed"]))
			})
			if back || util.Int(was["token"], 0) > 0 && len(without(texts, new["quoted"])) < len(texts) {
				what = "has a text again that a [[setup]] had taken out"
			}
		case !quiet:
			what = settingsDiffer(was, new, had, old, whole, textOf(root, rel), rel, samples(), linesOf)
			if what == "" && len(mine) > 0 && len(had) == 0 && !slices.ContainsFunc(util.SortedKeys(mine), func(mark string) bool { return its[mark] != nil }) &&
				git(rel, "", "--literal-pathspecs", "log", "--all", "--reflog", "-1", "--format=%H", "--no-show-signature") {
				what = "has nothing left of what a [[setup]] had put there, and your git has an older one"
			}
		}
		if what != "" && (there || !built(rel)) {
			out = append(out, rel+" "+what)
		}
	}
	return out
}

// swappedBack: `git checkout` and one more edit in source code: a line of a setup's is out, and the one in which it had changed only a
// text is back. Only when the setups took out no line in another way: what is written anew in place of a stub has some line of the old file.
func swappedBack(before, own, there M) bool {
	out, put, gone := 0, map[any]bool{}, map[any]bool{}
	for line, frame := range own {
		if before[line] == nil {
			out--
			put[frame] = true
			gone[frame] = gone[frame] || there[line] == nil
		}
	}
	back := false
	for line, frame := range before {
		if own[line] == nil {
			if out++; !put[frame] {
				return false
			}
			back = back || there[line] != nil && gone[frame]
		}
	}
	return back && out <= 0
}

// furtherDown: a line of a setup's stands there still, but it is not the last one of its name any more.
func furtherDown(was, new, old M, samples []string, linesOf func(string) M) bool {
	its, last := util.MapOr(new["set"]), util.MapOr(new["last"])
	for name, line := range util.MapOr(was["last"]) {
		line := util.S(line)
		if its[line] != nil && old[line] == nil && last[name] != line && !slices.ContainsFunc(samples, func(other string) bool { return linesOf(other)[line] != nil }) {
			return true
		}
	}
	return false
}

// settingsDiffer compares the lines of a file as the setups left it (was) and now (new) with what it was before (had, old: its lines).
func settingsDiffer(was, new M, had []M, old M, whole bool, text, rel string, samples []string, linesOf func(string) M) string {
	mine, its := util.MapOr(was["set"]), util.MapOr(new["set"])
	fresh, kept, again, words, half := map[string]bool{}, map[string]bool{}, []string{}, []any{}, len(its)
	for mark := range its {
		if mine[mark] == nil {
			if fresh[util.S(its[mark])] = true; old[mark] != nil {
				again = append(again, mark)
			}
		}
	}
	for _, state := range had {
		words, half = append(words, without(state["words"], was["words"])...), min(half, len(util.MapOr(state["set"])))
	}
	if len(again) > 0 { // a solution that is written anew has some line of the old one: then it takes half of either, or one that leads to a place
		leading := []string{}
		for _, line := range strings.Split(text, "\n") {
			if len(places(line)) > 0 {
				leading = append(leading, line)
			}
		}
		lead := linesOf("\x00" + strings.Join(leading, "\n"))
		if len(was) > 0 || realThings().Dotenv.MatchString(rel) || len(again)*2 >= half || slices.ContainsFunc(again, func(mark string) bool { return lead[mark] != nil }) {
			return "has a line again that a [[setup]] had taken out"
		}
	}
	if len(was) > 0 && len(without(words, new["words"])) < len(words) { // in another spelling
		return "has something again that a [[setup]] had taken out"
	}
	for _, name := range mine {
		kept[util.S(name)] = true
	}
	lost, sampled := false, M{}
	for mark := range mine {
		lost = lost || its[mark] == nil
	}
	leads := len(was) > 0 || len(places(text)) > 0
	for _, other := range samples {
		lines := linesOf(other)
		maps.Copy(sampled, lines)
		for mark, name := range its {
			if leads && mine[mark] == nil && lines[mark] != nil && (len(was) == 0 || lost || kept[util.S(name)]) {
				return "has lines of " + other + " that no [[setup]] had put there"
			}
		}
	}
	for mark, name := range mine {
		if whole && was["settings"] == true && its[mark] == nil && old[mark] == nil && sampled[mark] == nil && !fresh[util.S(name)] {
			return "lacks a line that a [[setup]] had put there"
		}
	}
	return ""
}

// ownSettings is the one warning before the first command: a [[teardown]] that can reach more than the attempt's own runs with a settings
// file of the project. Whether a [[setup]] changes that, only the run can tell, so the line leaves it open. Where they use the run token
// it is said only when no file has it afterwards (OwnSettingsLeft).
func ownSettings(sp M, plan []PlanItem) []string {
	fixture, setups, run, envs := util.S(util.Get(sp, "task", "fixture_dir")), setupTexts(sp), "", []map[string]string{}
	if fixture == "" || strings.Contains(setups, runToken) {
		return nil
	}
	for _, item := range plan {
		if !StartsHere(sp, item.Cell) {
			continue
		}
		if found := reaches(sp, item.Cell, fixture); found != "" {
			run, envs = util.OrStr(run, found), append(envs, trialEnv(sp, item.Cell))
		}
	}
	if run == "" {
		return nil
	}
	if line := ownSettingsLine(run, fixture, fixture, envs, setups); line != "" {
		return []string{line}
	}
	return nil
}

// CommandKeyNotes: the commands get a key that the sign-in type keeps from the agent, so a command that starts the agent itself is paid with it.
// No pattern finds each such command (make, npx, a script of a script), so it is said to all who have the key in the shell.
func CommandKeyNotes(sp M, plan []PlanItem) (out []string) {
	commands := slices.Concat(util.Maps(sp["setup"]), util.Maps(sp["preflight"]), util.Maps(sp["verify"]), util.Maps(sp["teardown"]))
	if !slices.ContainsFunc(commands, func(cmd M) bool { return util.S(cmd["run"]) != "" }) {
		return nil
	}
	cells, order := map[string][]string{}, []string{}
	for _, item := range plan {
		auth, err := AuthFor(sp, item.Cell, "")
		if err != nil || EnvironmentFor(sp, item.Cell) != nil {
			continue
		}
		env, words := WorkerEnv(sp, item.Cell, auth), plugin.RunnerWords(util.MapOr(util.Or(item.Cell["runner"], sp["runner"])))
		if len(plugin.ForCommandsAlone(auth, env, nil)) == 0 {
			continue
		}
		names := plugin.ForCommandsAlone(auth, env, plugin.Withheld(auth, sp, item.Cell, env, nil, words)) // each that can pay in place of the sign-in
		said := fmt.Sprintf("setup, checks and cleanup get %s of your shell, the agent does not (auth %s). If one of them starts an agent itself, that call can be paid with it: "+
			"to keep it on your sign-in, write `env -u %s` before it", strings.Join(names, ", "), auth.Base().Profile, strings.Join(names, " -u "))
		if cells[said] == nil {
			order = append(order, said)
		}
		if id := util.S(item.Cell["id"]); !slices.Contains(cells[said], id) {
			cells[said] = append(cells[said], id)
		}
	}
	for _, said := range order {
		out = append(out, namedCells(cells[said])+": "+said)
	}
	return out
}

// ReportPayer: the cells name a sign-in, the reporter names none, so a key of the shell pays the report calls. "" else.
func ReportPayer(sp M, plan []PlanItem) string {
	rep := util.MapOr(sp["reporter"])
	auth, err := AuthFor(sp, M{"id": "reporter", "harness": rep["harness"], "auth": rep["auth"]}, "")
	if err != nil {
		return ""
	}
	payer, cells, way, apart := plugin.ShellPayer(auth), []string{}, "", []string{}
	for _, item := range plan {
		id := util.S(item.Cell["id"])
		if payer == "" || item.Cell["harness"] != rep["harness"] || slices.Contains(cells, id) {
			continue
		}
		own, err := AuthFor(sp, item.Cell, "")
		if err != nil {
			continue
		}
		env := WorkerEnv(sp, item.Cell, own)
		kept := plugin.Withheld(own, sp, item.Cell, env, nil, plugin.RunnerWords(util.MapOr(util.Or(item.Cell["runner"], sp["runner"]))))
		value, given := env[payer]
		table := own.Env() // with another key in its [auth.*] table the cell does not pay with the one of the shell
		if !given && (util.Dropped(payer, own.Unset()) || slices.Contains(kept, payer)) || given && plugin.AgentKey(payer) && value != "" && table[payer] == value && value != os.Getenv(payer) {
			if cells = append(cells, id); len(cells) == 1 {
				way = own.Base().Profile
				for _, name := range util.SortedKeys(util.MergeEnv(util.StrMap(sp["env"]), util.StrMap(item.Cell["env"]))) {
					if _, in := table[name]; !in {
						apart = append(apart, name)
					}
				}
			}
		}
	}
	if len(cells) == 0 {
		return ""
	}
	said := fmt.Sprintf("The report calls are paid with %s of your shell, the agent of %s is not. To put them on the sign-in of cell %s too, write `auth = \"%s\"` under [reporter]", payer, namedCells(cells), cells[0], way)
	if len(apart) > 0 {
		said += fmt.Sprintf(". The reporter gets no [env] and no env of a cell: when that account needs %s, give it in an [auth.*] table and name that table there", strings.Join(apart, " or "))
	}
	return said
}

// PayerNotes is CommandKeyNotes, and in the same line who pays the report calls of the attempts in reported.
func PayerNotes(sp M, plan, reported []PlanItem) []string {
	out, said := CommandKeyNotes(sp, plan), ReportPayer(sp, reported)
	if said == "" {
		return out
	}
	if len(out) == 0 {
		return []string{said}
	}
	out[len(out)-1] += ". " + said
	return out
}

const runToken = "AJX_RUN_TOKEN"

// OwnNotes is the one line before the first command that names what runs as the person and can do more than read. ajx does not judge
// whether that is safe: a run token in one place says nothing of the next command, and the worker can change a setting.
func OwnNotes(sp M, plan []PlanItem) []string {
	folder, token, me, program, cut := util.OrStr(util.S(util.Get(sp, "task", "fixture_dir")), "/nowhere"), false, false, false, false
	named, all := []string{}, 0
	list := map[string][]string{}
	for _, kind := range []string{"teardown", "verify", "preflight", "setup"} { // what most often deletes comes first
		for _, cmd := range util.Maps(sp[kind]) {
			run, reaches := util.S(cmd["run"]), false
			token = token || strings.Contains(run, runToken)
			items := plan
			if away := awayFromHere(cmd); away != "" && len(plan) > 0 {
				run, reaches, me, items = away, true, true, nil
			} else if util.OrStr(util.S(cmd["type"]), "shell") != "shell" || harmless(run) {
				continue
			}
			for _, item := range items {
				env, one := trialEnv(sp, item.Cell), maps.Clone(sp)
				one["teardown"] = []any{M{"run": run, "location": cmd["location"]}}
				unseen := strings.Contains(run, "compose") && (env[ComposeName] != "" || (folder == "/nowhere" || env["COMPOSE_FILE"] != "") && withVolumes.MatchString(run))
				box := EnvironmentFor(sp, item.Cell)
				inside := box["backend"] == "container" && cmd["location"] != "host"
				if !OnlyItsOwn(one, item.Cell, folder) || unseen && !(inside && box["network"] == "none") {
					reaches, program, me = true, true, me || !inside
				}
			}
			if reaches && !slices.Contains(list[kind], run) {
				list[kind] = append(list[kind], run)
				all++
			}
		}
	}
	if all == 0 {
		return nil
	}
	room := 80
	if all > 8 { // each is named still
		room = 40
	}
	for _, kind := range []string{"teardown", "verify", "preflight", "setup"} {
		said := []string{}
		for _, run := range list[kind] {
			short := inShort(run, room)
			said, cut = append(said, "`"+short+"`"), cut || isCut(run, short)
		}
		if len(said) > 0 {
			named = append(named, "[["+kind+"]] "+strings.Join(said, ", "))
		}
	}
	who, way := "as you", "Give each its own with $AJX_RUN_TOKEN in the name, or use a container without a network."
	if !me {
		who = "in a container with a network"
	}
	if !program { // no token and no container leads an address elsewhere
		way = "Look that each leads to a server of the trial's own."
	}
	if token {
		way = "The trial has $AJX_RUN_TOKEN, but ajx cannot see whether each command uses it, also after the worker changed a setting. Look that each has its own."
	}
	if cut {
		way += cutSays
	}
	if me && SpeaksOfDocker(sp) { // not by the form of a command: a script can have each
		way += " If they use docker, ajx holds back only some plain `docker` commands that would remove what is yours. Do not count on it for `sudo docker`, docker by its full path, podman, or a program that talks to docker itself, also in a script."
	}
	return []string{fmt.Sprintf("These commands run %s: %s. Which database, server or account they use, ajx cannot see. %s", who, strings.Join(named, "; "), way)}
}

// awayFromHere is what a check that is no command asks for, on this machine: an address, or a plugin's check by its type. "" for a
// command, for a file, and for an address that only says whether a server is up.
func awayFromHere(check M) string {
	switch kind := util.OrStr(util.S(check["type"]), "shell"); {
	case kind == "shell" || kind == "file_exists" || kind == "http" && isUp.MatchString(util.S(check["url"])):
		return ""
	case kind == "http": // the values of a query can be anything, and a long part with a digit can be a webhook's secret
		return "GET " + longInPath.ReplaceAllStringFunc(inAddress.ReplaceAllString(userInURL.ReplaceAllString(util.S(check["url"]), "$1***@"), "$1***"), func(part string) string {
			if strings.ContainsAny(part, "0123456789") {
				return "/***"
			}
			return part
		})
	default:
		return kind
	}
}

// harmless: each program of the command only reads, or makes files in the workspace. What this does not surely know is not harmless.
func harmless(run string) bool {
	if len(run) > 20_000 || strings.Contains(run, "$'") || longComment.MatchString(run) {
		return false
	}
	makes := false
	for part := commandIn.FindStringSubmatch(run); part != nil; part = commandIn.FindStringSubmatch(run) {
		if in := part[1] + part[2]; strings.Count(in, `"`)%2 > 0 || strings.Count(in, "'")%2 > 0 || !harmless(in) { // a bracket in quotes
			return false
		}
		run, makes = strings.Replace(run, part[0], "\x02", 1), true // it can make files too
	}
	if strings.ContainsAny(run, "`") || strings.Contains(run, "$(") || strings.Contains(run, "<<") {
		return false
	}
	run = quotedPart.ReplaceAllStringFunc(strings.ReplaceAll(run, "\\\n", " "), func(text string) string {
		if m := quotedPart.FindStringSubmatch(text); m[1] != "" {
			return " "
		} else if plainWord.MatchString(m[2] + m[3]) {
			return m[2] + m[3]
		}
		return "\x02"
	})
	list, away := realThings(), false
	for _, part := range commandCut.Split(quietOutput.ReplaceAllString(run, " "), -1) {
		to := list.IntoFile.ReplaceAllString(strings.Join(strings.Fields(part), " ")+" ", " ")
		makes = makes || to != strings.Join(strings.Fields(part), " ")+" "
		part = strings.TrimSpace(beforeWord.ReplaceAllString(to, ""))
		word, _, _ := strings.Cut(part, " ")
		switch {
		case strings.Contains(part, ">"):
			return false
		case part == "" || beforeWord.MatchString(part+" "):
		case list.InFolder.MatchString(part):
			makes = makes || word != "cd"
		case word == "cd":
			away = true
		case slices.Contains([]string{"curl", "wget", "sort", "uniq"}, word) || !slices.Contains(sameOnBothSides, word) && !slices.Contains([]string{"fi", "done", "jq", "tr"}, word):
			return false
		}
	}
	return !makes || !away
}

const fixedNamesSay = " No [[setup]] has $AJX_RUN_TOKEN in it: when the worker undoes its change, the cleanup can reach your own data."

const (
	cutMark = " [...] "
	cutSays = " The trial file has what [...] leaves out."
)

// inShort shows the start of a long command and, after a mark, the last one in it that can do more than read: a reset often stands there.
func inShort(run string, room int) string {
	long := []rune(run)
	short := []rune(secretIn.ReplaceAllString(secretURL.ReplaceAllString(strings.Join(strings.Fields(string(long[:min(2000, len(long))])), " "), "$1$2***@"), "$1***"))
	if len(long) <= 2000 && len(short) <= room {
		return string(short)
	}
	return strings.TrimSpace(string(short[:min(room, len(short))]) + cutMark + lastCommand(run, room/2))
}

// lastCommand shows the last command with a program of a short list (plain_program): of its words those of another (plain_word), all else is
// ***, for a password can stand in any place. A mark behind it says that more follows. "" when there is none, or it cannot tell.
func lastCommand(run string, room int) string {
	if i := strings.LastIndex(run, "<<"); i >= 0 { // a text for a command: go on behind it
		word := heredocWord.FindStringSubmatch(run[i:])
		if word == nil {
			return ""
		}
		_, after, _ := strings.Cut(run[i:], "\n")
		_, run, _ = strings.Cut("\n"+after+"\n", "\n"+word[1]+"\n")
	}
	if len(run) > 20_000 || strings.HasPrefix(run, "GET ") {
		return ""
	}
	more := false
	run = commandIn.ReplaceAllStringFunc(run, func(text string) string {
		m := commandIn.FindStringSubmatch(text)
		more = more || !harmless(m[1]+m[2])
		return "$"
	})
	run = quotedPart.ReplaceAllStringFunc(quotedValue.ReplaceAllString(run, "=?"), func(text string) string {
		if m := quotedPart.FindStringSubmatch(text); m[1] != "" {
			return " "
		} else if text[0] == '\\' {
			return "?"
		} else {
			return commandCut.ReplaceAllString(m[2]+m[3], " ? ")
		}
	})
	if strings.ContainsAny(run, "\"'`") {
		return ""
	}
	run = quietOutput.ReplaceAllString(inBraces.ReplaceAllString(strings.ReplaceAll(run, "\\\n", " "), "$$"), " ")
	for _, part := range slices.Backward(commandCut.Split(run, -1)) {
		words := strings.Fields(beforeWord.ReplaceAllString(strings.Join(strings.Fields(part), " ")+" ", ""))
		if len(words) == 0 {
			continue
		}
		if !realThings().PlainProgram.MatchString(words[0]) {
			more = more || !harmless(strings.Join(words, " "))
			continue
		}
		said := words[0]
		for i, word := range words[1:] {
			if !realThings().PlainWord.MatchString(word) || beforeSecret.MatchString(words[i]) {
				word = "***"
			}
			if len(said)+len(word) >= room {
				said += " ***"
				break
			} else if word != "***" || !strings.HasSuffix(said, "***") {
				said += " " + word
			}
		}
		if more {
			said += cutMark
		}
		return said
	}
	return ""
}

func isCut(run, short string) bool {
	return strings.Contains(short, strings.TrimSpace(cutMark)) && !strings.Contains(run, strings.TrimSpace(cutMark))
}

// OwnSettingsLeft is the same after the last [[setup]], where nothing was said before the start: the setups use the run token, but no
// file has it, or they bring the project.
func OwnSettingsLeft(sp, cell M, left *Left, workspace, fixture string) string {
	run, setups := reaches(sp, cell, workspace), setupTexts(sp)
	if run == "" || setups == "" || fixture != "" && !strings.Contains(setups, runToken) || !StartsHere(sp, cell) {
		return ""
	}
	for rel := range left.was {
		if left.token != "" && strings.Contains(textOf(left.root, rel), left.token) {
			return ""
		}
	}
	if fixture != "" && !StillOwn(left.was, workspace, fixture) {
		return ""
	}
	return ownSettingsLine(run, left.root, util.OrStr(fixture, left.root), []map[string]string{trialEnv(sp, cell)}, "")
}

// StillOwn: ajx sees no [[setup]] that led the workspace away from what the project works with: none put the run token in a file, changed a
// text in source code, gave a name another value (a number alone is no place), or wrote a file that is no copy of the own settings or a
// sample.
func StillOwn(files M, workspace, fixture string) bool {
	root, base, list := Resolve(workspace), Resolve(fixture), realThings()
	own, names := map[[2]string]bool{}, map[string]bool{}
	for rel := range smallFiles(base) {
		if name := filepath.Base(rel); quietFile(rel) || list.Dotenv.MatchString(rel) && !isSample(rel) && name != ".env" && name != ".env.local" {
			continue
		}
		for _, pair := range pairsOf(base, rel) {
			if leads(pair[1]) {
				own[pair], names[pair[0]] = true, true
			}
		}
	}
	for rel, of := range files {
		states := util.List(of)
		first, last := util.MapOr(states[0]), util.MapOr(states[len(states)-1])
		code, dotenv := list.Code.MatchString(rel), list.Dotenv.MatchString(rel)
		if util.Int(last["token"], 0) > 0 || code && len(last) > 0 && len(without(last["quoted"], first["quoted"]))+len(without(first["quoted"], last["quoted"])) > 0 {
			return false
		}
		if code || quietFile(rel) && !dotenv {
			continue
		}
		var was, now [][2]string
		if len(last) > 0 {
			now = pairsOf(root, rel)
		}
		if len(first) == 0 {
			copied := slices.ContainsFunc(now, func(pair [2]string) bool { return own[pair] })
			if dotenv && len(now) > 0 && !copied || slices.ContainsFunc(now, func(pair [2]string) bool { return names[pair[0]] && !own[pair] && !noPlace.MatchString(pair[1]) }) {
				return false
			}
			continue
		}
		was = pairsOf(base, rel)
		count, lastNow, lastWas := map[[2]string]int{}, map[string]string{}, map[string]string{}
		for _, pair := range now {
			count[pair]++
			lastNow[pair[0]] = pair[1]
		}
		for _, pair := range was {
			count[pair]--
			lastWas[pair[0]] = pair[1]
		}
		if len(was) == 0 || slices.ContainsFunc(was, func(pair [2]string) bool {
			return !noPlace.MatchString(pair[1]) && (count[pair] < 0 || lastNow[pair[0]] != lastWas[pair[0]])
		}) {
			return false
		}
	}
	return true
}

// pairsOf are the names of a file with their values.
func pairsOf(root, rel string) (out [][2]string) {
	for _, m := range anyValue.FindAllStringSubmatch(textOf(root, rel), -1) {
		out = append(out, [2]string{m[1], m[2]})
	}
	return out
}

func ownSettingsLine(run, root, fixture string, envs []map[string]string, setups string) string {
	own := settingsOf(root, fixture, setups)
	look := own
	if slices.ContainsFunc(envs, func(env map[string]string) bool { return len(env) > 0 }) {
		look = slices.Sorted(maps.Keys(smallFiles(Resolve(root))))
	}
	files, sets, each := []string{}, []string{}, []string{}
	for _, rel := range look {
		names := []string{}
		for _, env := range envs {
			names = append(names, differing(root, rel, env)...)
		}
		sets = append(sets, names...)
		if slices.Contains(own, rel) {
			names = append(names, leading(textOf(root, rel))...)
		}
		slices.Sort(names)
		if names = slices.Compact(names); len(names) > 3 {
			names = append(names[:3], "more")
		}
		if len(names) > 0 {
			files, each = append(files, rel), append(each, strings.Join(names, ", ")+" in "+rel)
		}
	}
	if len(files) == 0 {
		return ""
	}
	also, unless, fixed := "", "", ""
	if slices.Sort(sets); len(sets) > 0 {
		also = fmt.Sprintf(" It does so though [env] sets %s, when it reads the file itself (`source`, `include`, override=True).", strings.Join(slices.Compact(sets), ", "))
	}
	if setups != "" {
		unless, fixed = ", unless a [[setup]] changes it", fixedNamesSay
		if len(files) > 1 {
			unless = ", unless a [[setup]] changes them"
		}
	}
	return util.AsksFirst(fmt.Sprintf("[[teardown]] `%s` runs with your project's own %s%s: if that leads to a database or server of yours, it works on that one.%s%s "+
		"To keep it apart, a [[setup]] must lead each of these to a database or server of the trial, with $AJX_RUN_TOKEN in its name: %s", inShort(run, 80), FewOf(files), unless, also, fixed, FewOf(each)))
}

func setupTexts(sp M) (all string) {
	for _, cmd := range util.Maps(sp["setup"]) {
		all += util.S(cmd["run"]) + "\n"
	}
	return all
}

func trialEnv(sp, cell M) map[string]string {
	env := util.StrMap(sp["env"])
	for name, value := range util.MapOr(cell["env"]) {
		env[name] = PyStr(value)
	}
	return env
}

// reaches is the first [[teardown]] command that can reach more than the attempt's own things.
func reaches(sp, cell M, folder string) string {
	for _, cmd := range util.Maps(sp["teardown"]) {
		one := maps.Clone(sp)
		if one["teardown"] = []any{cmd}; !OnlyItsOwn(one, cell, folder) {
			return util.S(cmd["run"])
		}
	}
	return ""
}

// differing are the names of env that the file gives another value. It compares names: which of the two a command takes, ajx does not know.
func differing(root, rel string, env map[string]string) (names []string) {
	if quietFile(rel) || realThings().Skip.MatchString(rel) {
		return nil
	}
	text := textOf(root, rel)
	if !slices.ContainsFunc(slices.Collect(maps.Keys(env)), func(name string) bool { return strings.Contains(text, name) }) {
		return nil
	}
	for _, m := range givenValue.FindAllStringSubmatch(text, -1) {
		if value, ok := env[m[1]]; ok && value != m[2] && !noPlace.MatchString(m[2]) {
			names = append(names, m[1])
		}
	}
	slices.Sort(names)
	return slices.Compact(names)
}

// settingsOf are the files with settings of the person's machine that lead somewhere: a .env, a file that git leaves out by its name,
// one with an address that is no web page's. A sample only when a [[setup]] names it, as `cp .env.example .env` does.
func settingsOf(root, fixture, setups string) (sure []string) {
	root = Resolve(root)
	var ask []string
	for rel := range smallFiles(root) {
		if quietFile(rel) || (realThings().Skip.MatchString(rel) || isSample(rel)) && !strings.Contains(setups, filepath.Base(rel)) {
			continue
		}
		if at := places(textOf(root, rel)); len(at) == 0 {
			continue
		} else if realThings().Dotenv.MatchString(rel) || slices.ContainsFunc(at, noPage) {
			sure = append(sure, rel)
		} else {
			ask = append(ask, rel)
		}
	}
	if top, above := repositoryOf(fixture); top != "" && len(ask) > 0 {
		input := ""
		for _, rel := range ask {
			input += above + "/" + rel + "\x00" + above + "/" + filepath.Dir(rel) + "/\x00"
		}
		out, _ := askGit(top, time.Now().Add(20*time.Second), input, "check-ignore", "--no-index", "-z", "--stdin")
		said := map[string]bool{}
		for _, one := range strings.Split(out, "\x00") {
			said[one] = true
		}
		for _, rel := range ask {
			if said[above+"/"+rel] && !said[above+"/"+filepath.Dir(rel)+"/"] {
				sure = append(sure, rel)
			}
		}
	}
	slices.Sort(sure)
	return sure
}

// isSample: .env.example, database.default.yml; config/default.json is what node-config reads.
func isSample(rel string) bool {
	words := nameWords(rel)
	return slices.ContainsFunc(words, func(word string) bool { return slices.Contains(sampleWords, word) }) && !strings.HasPrefix(words[0], "default")
}

// places are the values that lead to a place out of the workspace: an address, this machine by its name, or a full path.
func places(text string) (out []string) {
	for _, m := range anyValue.FindAllStringSubmatch(text, -1) {
		if leads(m[2]) {
			out = append(out, m[2])
		}
	}
	return out
}

// leading are the names with such a value; web pages only when there is nothing else.
func leading(text string) []string {
	found, sure := map[string]string{}, []string{}
	for _, m := range anyValue.FindAllStringSubmatch(text, -1) {
		if leads(m[2]) {
			found[m[1]] = m[2]
		}
	}
	for name, value := range found {
		if noPage(value) {
			sure = append(sure, name)
		}
	}
	if len(sure) == 0 {
		return slices.Sorted(maps.Keys(found))
	}
	slices.Sort(sure)
	return sure
}

func leads(value string) bool {
	return (strings.Contains(value, "://") || hereValue.MatchString(value) || pathValue.MatchString(value)) && !insideValue.MatchString(value)
}

func noPage(value string) bool {
	at := addressValue.FindStringSubmatch(value)
	return !strings.Contains(value, "://") && hereValue.MatchString(value) || at != nil && !strings.EqualFold(at[1], "http:") && !strings.EqualFold(at[1], "https:") && !strings.EqualFold(at[1], "ssh:") && !strings.HasPrefix(strings.ToLower(at[1]), "git")
}

func textOf(root, rel string) string {
	if text := string(readSmall(root, rel)); !strings.Contains(text, "\x00") {
		return text
	}
	return ""
}

// repositoryOf is the top of the repository that folder is in, "" for none, and the way from there.
func repositoryOf(folder string) (top, above string) {
	folder = Resolve(folder)
	for top = folder; !isThere(filepath.Join(top, ".git")); top = filepath.Dir(top) {
		if top == filepath.Dir(top) {
			return "", ""
		}
	}
	above, _ = filepath.Rel(top, folder)
	return top, above
}

func without(a, b any) []any {
	return slices.DeleteFunc(slices.Clone(util.List(a)), func(mark any) bool { return slices.Contains(util.List(b), mark) })
}

// StaysAsItIs: the person says that a [[teardown]] may use the workspace as it is.
func StaysAsItIs(workspace string) bool {
	st, err := os.Stat(workspace)
	return err == nil && st.ModTime().Sub(stays).Abs() < 24*time.Hour // in any time zone
}

// OwnKeys are the names that the .env of the project gives a value as long as a key. That of .env.test is made up.
func OwnKeys(root string) (names []string) {
	for rel := range smallFiles(root) {
		for _, found := range givenValue.FindAllStringSubmatch(textOf(root, rel), -1) {
			if (filepath.Base(rel) == ".env" || filepath.Base(rel) == ".env.local") && len(found[2]) >= 16 && strings.ContainsAny(found[2], "0123456789") {
				names = append(names, found[1])
			}
		}
	}
	return names
}

// KeysInFiles: which of these variables a file of the project, or one beside the trial, has by the name, whatever it does with it: no list of
// the ways to give a value is ever whole. Also openai_api_key and openai.api-key, from which libraries make the name. Tests and scripts too. No
// prose, no sample, no trial file, no reports.
func KeysInFiles(sp M, workspace string, names []string) (named []string) {
	past := []string{util.S(util.Get(sp, "trial", "output_dir")), util.S(util.Get(sp, "trial", "workspace_root"))}
	for _, root := range []string{workspace, util.S(util.Get(sp, "task", "fixture_dir")), filepath.Dir(Resolve(util.S(sp["path"])))} {
		if root == "" || slices.Contains(past[2:], root) {
			continue
		}
		files := smallFiles(root, past...)
		past = append(past, root) // what lies below another one is read there
		for rel := range files {
			text := textOf(root, rel)
			setting, name := onlySetting.MatchString(rel), rel
			if !setting { // a script is run whatever it is called, in any language
				name = testName.ReplaceAllString(filepath.Base(rel), "$1")
			}
			if !realThings().Code.MatchString(rel) && realThings().Aside.MatchString(name) || setting && onlySample.MatchString(rel) || strings.HasSuffix(rel, ".toml") && strings.Contains(text, "[[cells]]") {
				continue
			}
			folded := strings.NewReplacer(".", "_", "-", "_").Replace(strings.ToLower(text)) // a quick look first
			for _, name := range names {
				if !slices.Contains(named, name) && strings.Contains(folded, strings.ToLower(name)) &&
					regexp.MustCompile(`(?i)(?:^|[^_])`+strings.ReplaceAll(name, "_", "[._-]")+`\b`).MatchString(text) { // what goes before can be \n, -e or -D
					named = append(named, name)
				}
			}
		}
	}
	return named
}

// AsksAgain: what runs in the workspace from now on is not what the person looked at.
func AsksAgain(workspace string) {
	if StaysAsItIs(workspace) {
		_ = os.Chtimes(workspace, time.Now(), time.Now())
	}
}

func nameWords(rel string) []string {
	return strings.FieldsFunc(filepath.Base(rel), func(r rune) bool { return r == '.' || r == '_' || r == '-' })
}

// sampleOf: other calls itself the sample of rel: .env.example and example.env of .env, also in another folder, database.yml.dist of
// database.yml. For a .env another one beside it counts too, such as .env.dev.
func sampleOf(rel, other string) bool {
	words, its := nameWords(rel), nameWords(other)
	in := func(a, b []string) bool {
		return !slices.ContainsFunc(a, func(word string) bool { return !slices.Contains(b, word) })
	}
	core := slices.DeleteFunc(slices.Clone(its), func(word string) bool { return slices.Contains(sampleWords, word) })
	return !in(its, words) && (len(core) < len(its) && in(core, words) || in(words, its) && filepath.Dir(rel) == filepath.Dir(other) && realThings().Dotenv.MatchString(rel))
}

// quietFile: source code is written anew in right work, and no tool reads prose for its settings.
func quietFile(rel string) bool {
	return realThings().Code.MatchString(rel) || realThings().Aside.MatchString(rel)
}

// smallFiles are the small files below root, each with what tells that it was written again. past: folders to leave out, and with them
// each one of ajx's own.
func smallFiles(root string, past ...string) map[string]string {
	out := map[string]string{}
	_ = filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		rel, _ := filepath.Rel(root, path)
		if err != nil {
			if d != nil && d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			if name := d.Name(); path != root && (len(past) > 0 && (slices.Contains(past, path) || name == ".ajx-console" || name == ".ajx-workspaces" || isFile(filepath.Join(path, "matrix-plan.json"))) || name == ".git" || name == "node_modules" || isVenv(path) || pastFiles.MatchString(rel+"/") || knownCache.MatchString(path)) {
				return filepath.SkipDir
			}
			return nil
		}
		if st, err := os.Stat(path); err == nil && st.Mode().IsRegular() && st.Size() <= bigFile && !pastFiles.MatchString(rel) {
			info := st.Sys().(*syscall.Stat_t)
			changed := changeTime(info)
			out[rel] = fmt.Sprint(st.ModTime().UnixNano(), " ", st.Size(), " ", info.Ino, " ", changed)
			if at := time.Now(); at.Sub(time.Unix(changed.Unix())) < 50*time.Millisecond { // the clock of files is not that fine: read it again the next time
				out[rel] += fmt.Sprint(" ", at.UnixNano())
			}
		}
		return nil
	})
	return out
}

func readSmall(root, rel string) []byte {
	path := filepath.Join(root, rel)
	if st, err := os.Stat(path); err != nil || !st.Mode().IsRegular() || st.Size() > bigFile {
		return nil
	}
	data, _ := os.ReadFile(path)
	return data
}

func markOf(salt string, data []byte) string {
	sum := sha256.Sum256(slices.Concat([]byte(salt), []byte{0}, data))
	return hex.EncodeToString(sum[:6])
}

// told is what the record has of a file at one moment: how often it has the token, each line that gives a name a value (all lines where
// none does) with its name, the last one of each name, the texts in quotes of source code, the words of other files. No comments.
func told(token, salt, rel string, data []byte) M {
	text := string(data)
	if strings.Contains(text, "\x00") {
		text = ""
	}
	text = lineOfComment.ReplaceAllString(text, "")
	mark := func(part string) string { return markOf(salt, []byte(plainText.Replace(part)))[:8] }
	marks := func(parts []string) []any {
		out := []string{}
		for _, part := range slices.Compact(slices.Sorted(slices.Values(parts))) {
			out = append(out, mark(part))
		}
		slices.Sort(out)
		return anyList(slices.Compact(out))
	}
	settings, set, last := setting.FindAllString(text, -1), M{}, M{}
	lines := settings
	if len(settings) == 0 {
		lines = strings.Split(text, "\n")
	}
	for _, line := range lines {
		if strings.TrimSpace(line) == "" {
			continue
		}
		at := mark(line)
		name := mark(strings.FieldsFunc(strings.TrimPrefix(line, "export ")+"\x00", func(r rune) bool { return strings.ContainsRune("=:{", r) })[0])
		if set[at] = name; len(settings) > 0 && line[0] != ' ' && line[0] != '\t' { // what stands deeper is of a block
			last[name] = at
		}
	}
	record := M{"id": markOf(salt, data), "token": 0, "set": set, "last": last, "settings": len(settings) > 0, "quoted": []any{}, "words": []any{}}
	if token != "" {
		record["token"] = strings.Count(text, token)
	}
	if realThings().Code.MatchString(rel) {
		framed := M{} // each line, beside the same line without its texts
		for _, line := range strings.Split(text, "\n") {
			if strings.TrimSpace(line) != "" {
				framed[mark(line)] = mark(inQuotes.ReplaceAllLiteralString(line, "\x00"))
			}
		}
		record["quoted"], record["framed"] = marks(inQuotes.FindAllString(text, -1)), framed
	} else if !quietFile(rel) {
		record["words"] = marks(slices.DeleteFunc(someWord.FindAllString(text, -1), func(word string) bool { return !strings.ContainsFunc(word, unicode.IsLetter) }))
	}
	return record
}

// OnlyItsOwn: each [[teardown]] can only reach what the attempt made: its command names that by the run token, by compose's project
// name of ajx, or as a thing in the folder. `down -v` deletes a volume with a name of its own too.
func OnlyItsOwn(sp, cell M, workspace string) bool {
	_, named := util.MapOr(sp["env"])[ComposeName]
	fixed := slices.ContainsFunc(ComposeIn(workspace), func(file string) bool {
		return namedVolume.MatchString(smallText(filepath.Join(workspace, filepath.Base(file))))
	}) || strings.Contains(smallText(filepath.Join(workspace, ".env")), "COMPOSE_FILE")
	box := EnvironmentFor(sp, cell)
	closed := box["backend"] == "container" && box["network"] == "none" // what runs in it reaches the workspace and copies, nothing else
	for _, cmd := range util.Maps(sp["teardown"]) {
		if closed && cmd["location"] != "host" {
			continue
		}
		for _, part := range commandEnds.Split(quietEnd.ReplaceAllString(util.S(cmd["run"]), ""), -1) {
			part = strings.Join(strings.Fields(quietEnd.ReplaceAllString(part, "")), " ")
			if part != "" && (!realThings().OwnOnly.MatchString(part) || strings.HasPrefix(part, "docker") && strings.Contains(part, "compose") && (named || !StartsHere(sp, cell) || withVolumes.MatchString(part) && (fixed || strings.Contains(part, " -f ")))) {
				return false
			}
		}
	}
	return true
}

// CheckReaches: a check can do more than read, and more than to the attempt's own: then it waits like a [[teardown]] when the workspace
// is not as the [[setup]] commands left it.
func CheckReaches(sp, cell M, workspace string, check M) bool {
	run := util.S(check["run"])
	if check["type"] != "shell" {
		return false
	}
	writes := func(p shellPart) bool {
		return len(p.words) > 0 && (!slices.Contains(sameOnBothSides, p.words[0]) || p.words[0] == "curl" || p.words[0] == "wget")
	}
	if !strings.Contains(quietEnd.ReplaceAllString(run, ""), ">") && !slices.ContainsFunc(shellParts(run), writes) {
		return false
	}
	one := maps.Clone(sp)
	one["teardown"] = []any{M{"run": run, "location": util.OrStr(util.S(check["location"]), "host")}}
	return !OnlyItsOwn(one, cell, workspace)
}

// FewOf names the files, the first three when they are many.
func FewOf(files []string) string {
	if len(files) > 4 {
		files = append(slices.Clone(files[:3]), fmt.Sprintf("%d more files", len(files)-3))
	}
	return strings.Join(files, " and ")
}

func isThere(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}
