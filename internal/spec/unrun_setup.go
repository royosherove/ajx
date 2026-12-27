package spec

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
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

	commandEnds = regexp.MustCompile(`&&|;|\n`)
	withVolumes = regexp.MustCompile(` (?:-v|--volumes)\b`)
	namedVolume = regexp.MustCompile(`(?ms)^["']?volumes["']?:.*?\bname["']?[ \t]*:|^["']?include["']?:`)
	quietEnd    = regexp.MustCompile(`[ \t]*(?:\|\|[ \t]*(?:true|:)|\d?>+[ \t]*/dev/null|2>&1)`)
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

// ownSettings is the one warning before the start: a [[teardown]] that can reach more than the attempt's own runs with a settings file
// of the project. When there are [[setup]] commands only they can tell whether they change it (see OwnSettingsLeft), but for a file that
// gives a name of [env] another value and that none of them names.
func ownSettings(sp M, plan []PlanItem) []string {
	fixture, run, env := util.S(util.Get(sp, "task", "fixture_dir")), "", map[string]string{}
	for _, item := range plan {
		if fixture == "" || !StartsHere(sp, item.Cell) {
			continue
		}
		if found := reaches(sp, item.Cell, fixture); found != "" {
			run = util.OrStr(run, found)
			maps.Copy(env, trialEnv(sp, item.Cell))
		}
	}
	if run == "" {
		return nil
	}
	files, differs, setups := []string{}, map[string][]string{}, setupTexts(sp)
	if len(env) > 0 {
		for rel := range smallFiles(Resolve(fixture)) {
			if names := differing(fixture, rel, env); len(names) > 0 && !strings.Contains(setups, filepath.Base(rel)) {
				files, differs[rel] = append(files, rel), names
			}
		}
	}
	if len(util.Maps(sp["setup"])) == 0 {
		files = append(files, settingsOf(fixture, fixture)...)
	}
	slices.Sort(files)
	if line := ownSettingsLine(run, slices.Compact(files), differs); line != "" {
		return []string{line}
	}
	return nil
}

// OwnNotes is the calm line for a [[teardown]] that can reach more than the attempt's own, where ownSettings has no file to name:
// validate, doctor and the Plan page say it. No [[setup]] ran yet, so it leaves open what they change.
func OwnNotes(sp M, plan []PlanItem) []string {
	fixture := util.S(util.Get(sp, "task", "fixture_dir"))
	for _, item := range plan {
		if fixture == "" {
			break
		}
		if said := ownNote(sp, item.Cell, fixture, len(util.Maps(sp["setup"])) > 0); said != "" {
			if len(ownSettings(sp, plan)) > 0 {
				break
			}
			return []string{said}
		}
	}
	return nil
}

// ownNote is "" when the trial itself tells the attempt's things apart: a [[setup]], [env] or the command has the run token, or [env]
// has an address that is no web page's.
func ownNote(sp, cell M, folder string, changed bool) string {
	const token = "AJX_RUN_TOKEN"
	for name, value := range trialEnv(sp, cell) {
		if strings.Contains(value, token) || slices.ContainsFunc(places(name+"="+value), noPage) {
			return ""
		}
	}
	if strings.Contains(setupTexts(sp), token) || !StartsHere(sp, cell) {
		return ""
	}
	loose, teardown := maps.Clone(sp), []any{}
	for _, cmd := range util.Maps(sp["teardown"]) {
		if !strings.Contains(util.S(cmd["run"]), token) {
			teardown = append(teardown, cmd)
		}
	}
	loose["teardown"] = teardown
	run := reaches(loose, cell, folder)
	if run == "" {
		return ""
	}
	unless, short := "", []rune(strings.Join(strings.Fields(run), " "))
	if changed {
		unless = ", unless a [[setup]] changes them"
	}
	return fmt.Sprintf("The cleanup `%s` works with your project's own settings%s. What they lead to (a database, a server) is not a copy.",
		string(short[:min(80, len(short))]), unless)
}

var toldHere sync.Map // where no mark can be written

// FirstTold: a run says the calm line for the first time for this trial, with these commands. The mark lies beside the console's own.
func FirstTold(sp M) bool {
	path := Resolve(util.S(sp["path"]))
	texts := []string{filepath.Base(path)}
	for _, key := range []string{"setup", "teardown"} {
		text := key
		for _, cmd := range util.Maps(sp[key]) {
			text += "\x00" + util.S(cmd["run"])
		}
		texts = append(texts, text)
	}
	key := SettingsKey(path, true) // a command can hold a password
	mark := filepath.Join(filepath.Dir(path), consoleState, "seen", "own-settings."+KeyedDigest(key, strings.Join(texts, "\x01"))[:16])
	if _, told := toldHere.LoadOrStore(mark, true); told {
		return false
	}
	_ = os.Mkdir(filepath.Dir(mark), 0o755)
	f, err := os.OpenFile(mark, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err == nil {
		f.Close()
	}
	return !errors.Is(err, os.ErrExist)
}

// OwnSettingsLeft is the same after the last [[setup]], for the files that were not told before: the warning, else the calm line.
// Neither when one of them put settings of the attempt somewhere, the run token or a place that no file of the project had. A .env that
// is a copy of .env.example is the project's own still.
func OwnSettingsLeft(sp, cell M, left *Left, workspace, fixture string) (said, note string) {
	run := reaches(sp, cell, workspace)
	if run == "" || !StartsHere(sp, cell) {
		return "", ""
	}
	root, from := Resolve(workspace), util.OrStr(fixture, workspace)
	files, known := settingsOf(root, from), map[string]bool{}
	for rel := range left.was {
		if left.token != "" && strings.Contains(textOf(root, rel), left.token) {
			return "", ""
		}
	}
	if moved := slices.DeleteFunc(slices.Clone(files), func(rel string) bool { return left.was[rel] == nil }); len(moved) > 0 {
		if fixture != "" {
			for rel := range smallFiles(Resolve(fixture)) {
				if !quietFile(rel) {
					for _, m := range anyValue.FindAllStringSubmatch(textOf(fixture, rel), -1) {
						known[m[1]+"="+m[2]], known[m[1]] = true, true
					}
				}
			}
		}
		for _, rel := range moved {
			text := textOf(root, rel)
			at := places(text)
			whole := slices.ContainsFunc(at, func(place string) bool { return strings.Contains(place, "://") && noPage(place) })
			for _, m := range anyValue.FindAllStringSubmatch(text, -1) { // beside a host alone any other value can be the name of the database
				if !known[m[1]+"="+m[2]] && (slices.Contains(at, m[2]) || !whole && known[m[1]]) {
					return "", ""
				}
			}
		}
	}
	env, setups := trialEnv(sp, cell), setupTexts(sp)
	files = slices.DeleteFunc(files, func(rel string) bool {
		return !strings.Contains(setups, filepath.Base(rel)) && len(differing(root, rel, env)) > 0
	})
	if len(util.Maps(sp["setup"])) > 0 { // without one it was told before the start
		said = ownSettingsLine(run, files, nil)
	}
	if said == "" && fixture != "" {
		note = ownNote(sp, cell, workspace, len(left.was) > 0)
	}
	if note != "" {
		plan := []PlanItem{{Cell: cell, Rep: 1}}
		for _, one := range util.Maps(sp["cells"]) {
			plan = append(plan, PlanItem{Cell: one, Rep: 1})
		}
		if len(ownSettings(sp, plan)) > 0 {
			note = ""
		}
	}
	return said, note
}

func ownSettingsLine(run string, files []string, differs map[string][]string) string {
	if len(files) == 0 {
		return ""
	}
	also, cure, names := "", "", []string{}
	for _, rel := range files {
		if of := differs[rel]; len(of) > 0 {
			if names = append(names, of...); cure == "" {
				cure = fmt.Sprintf(`: run = '''printf '\n%%s\n' "%s=$%s" >> %s'''`, of[0], of[0], util.ShellQuote(rel))
			}
		}
	}
	if slices.Sort(names); len(names) > 0 {
		also = fmt.Sprintf(" It does so though [env] sets %s, when it reads the file itself (`source`, `include`, override=True).", strings.Join(slices.Compact(names), ", "))
	}
	short := []rune(strings.Join(strings.Fields(run), " "))
	return util.AsksFirst(fmt.Sprintf("[[teardown]] `%s` runs with your project's own %s: if that leads to a database or server of yours, it works on that one.%s "+
		"To keep it apart, add a [[setup]] that puts the trial's own settings there%s", string(short[:min(80, len(short))]), FewOf(files), also, cure))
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
// one with an address that is no web page's.
func settingsOf(root, fixture string) (sure []string) {
	root = Resolve(root)
	var ask []string
	for rel := range smallFiles(root) {
		if quietFile(rel) || realThings().Skip.MatchString(rel) || slices.ContainsFunc(nameWords(rel), func(word string) bool { return slices.Contains(sampleWords, word) }) {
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

// places are the values that lead to a place out of the workspace: an address, this machine by its name, or a full path.
func places(text string) (out []string) {
	for _, m := range anyValue.FindAllStringSubmatch(text, -1) {
		if (strings.Contains(m[2], "://") || hereValue.MatchString(m[2]) || pathValue.MatchString(m[2])) && !insideValue.MatchString(m[2]) {
			out = append(out, m[2])
		}
	}
	return out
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

// smallFiles are the small files below root, each with what tells that it was written again.
func smallFiles(root string) map[string]string {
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
			if name := d.Name(); path != root && (name == ".git" || name == "node_modules" || isVenv(path) || pastFiles.MatchString(rel+"/") || knownCache.MatchString(path)) {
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
