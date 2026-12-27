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
	"syscall"
	"time"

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
	setting      = regexp.MustCompile(`(?m)^[ \t{,-]*(?:export )?["']?[A-Za-z][\w.\[\]-]*["']?[ \t]*(?:=>|[?:+]?=|:)[ \t]*[^\s=].*|^[ \t]*\w+(?:[ \t]+"[^"\n]*")*[ \t]*\{.*`)
	givenValue   = regexp.MustCompile(`(?m)^[ \t]*(?:export[ \t]+)?(\w+)[ \t]*:?=[ \t]*["']?([^"'\s]+)`)
	anyValue     = regexp.MustCompile(`(?m)^[ \t]*(?:export[ \t]+)?["']?[\w.-]+["']?[ \t]*(?::=|=|:)[ \t]*["']?([^"'\s]+)`)
	addressValue = regexp.MustCompile(`^([\w.+-]+:)(?:[\w.+-]+:)*//\S`)
	pathValue    = regexp.MustCompile(`^(?:file:)?~?/\S*\w`)
	insideValue  = regexp.MustCompile(`^\w*sqlite[\w+]*://(?:/?[^/\s]|$)`) // a file beside the settings
	noPlace      = regexp.MustCompile("^(?:[$`]|(?:\\d+|true|false)$)")    // not a place that a command goes to
	inQuotes     = regexp.MustCompile(`"[^"\n]*"|'[^'\n]*'|` + "`[^`\\n]*`")
	plainText    = strings.NewReplacer(" ", "", "\t", "", "\n", "", "\v", "", "\f", "", "\r", "", `"`, "", "'", "", "`", "", ";", "", ",", "")
	wordEnds     = func(r rune) bool { return r == '.' || r == '_' || r == '-' }

	commandEnds = regexp.MustCompile(`&&|;|\n`)
	withVolumes = regexp.MustCompile(` (?:-v|--volumes)\b`)
	namedVolume = regexp.MustCompile(`(?ms)^["']?volumes["']?:.*?\bname["']?[ \t]*:|^["']?include["']?:`)
	quietEnd    = regexp.MustCompile(`[ \t]*(?:\|\|[ \t]*(?:true|:)|\d?>+[ \t]*/dev/null|2>&1)`)
)

const bigFile = 1 << 20

// Left is how the [[setup]] commands leave the files of a workspace. Only marks are kept, short and with a salt: they tell no value.
type Left struct {
	root, fixture, token string
	dates                map[string]string
	ids                  map[string]string
	was                  M // file -> what it was at each moment: false for no file
}

func NewLeft(workspace, fixture, token string) *Left {
	l := &Left{root: Resolve(workspace), fixture: fixture, token: token, ids: map[string]string{}, was: M{}}
	l.dates = smallFiles(l.root)
	for rel := range l.dates {
		l.ids[rel] = markOf(token, readSmall(l.root, rel))
	}
	return l
}

// After: one more [[setup]] ended well.
func (l *Left) After() {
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
			id = markOf(l.token, data)
		}
		if id == l.ids[rel] {
			continue
		}
		var state any = false
		if id != "" {
			state = told(l.token, rel, data)
		}
		if !began || util.MapOr(state)["token"] == true {
			states := util.List(l.was[rel])
			if len(states) == 0 {
				states = append(states, l.first(rel))
			}
			l.was[rel] = append(states, state)
		}
		if l.ids[rel] = id; id == "" {
			delete(l.ids, rel)
		}
	}
	l.dates = now
}

// first is what the file was before the first [[setup]]: the person's folder has it still.
func (l *Left) first(rel string) any {
	id := l.ids[rel]
	if id == "" {
		return false
	}
	if l.fixture != "" {
		if data := readSmall(l.fixture, rel); markOf(l.token, data) == id {
			return told(l.token, rel, data)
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

// Changed is what is not as the [[setup]] commands left it: each such file with what is different, in words without a value.
func Changed(left M, workspace, fixture, token string) (out []string) {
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
	built := func(rel string) bool { // it is in a folder that git leaves out: a build makes it again
		folder := filepath.Dir(rel)
		return folder != "." && git(folder, "/", "check-ignore", "--no-index")
	}
	list := realThings()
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
			if id = markOf(token, data); id != was["id"] {
				new = told(token, rel, data)
			}
		}
		if id == util.S(was["id"]) {
			continue
		}
		what, quiet, there := "", quietFile(rel), len(was) > 0
		mine, its := util.List(was["set"]), util.List(new["set"])
		back := slices.IndexFunc(had, func(state M) bool { return state["id"] == id && id != was["id"] })
		switch {
		case was["token"] == true && new["token"] != true:
			if what = "has no more what a [[setup]] had put in"; id == "" {
				what = "is gone"
			}
		case id == "":
			if was["settings"] == true && (!quiet || list.Code.MatchString(rel) && git(rel, "", "check-ignore", "--no-index")) && !built(rel) {
				what = "is gone"
			}
		case new["token"] == true || list.Skip.MatchString(rel):
		case back >= 0 && !there:
			if !quiet && !built(rel) {
				what = "is back, though a [[setup]] had removed it"
			}
		case back >= 0:
			if had[back]["set"] == nil || len(without(new["quoted"], was["quoted"])) > 0 || !quiet && len(without(its, mine))+len(without(mine, its)) > 0 {
				what = "is as it was before a [[setup]] changed it"
			}
		case !quiet && (there || !built(rel)):
			old, fresh := []any{}, without(its, mine)
			for _, state := range had {
				old = append(old, util.List(state["set"])...)
			}
			if len(without(fresh, old)) < len(fresh) {
				what = "has a line again that a [[setup]] had taken out"
			} else if len(mine) > 0 && len(without(mine, its)) == len(mine) && len(had) == 0 && git(rel, "", "--literal-pathspecs", "log", "--all", "--reflog", "-1", "--format=%H", "--no-show-signature") {
				what = "has nothing left of what a [[setup]] had put there, and your git has an older one"
			} else if !there || len(without(mine, its)) > 0 {
				for _, other := range names {
					if other != rel && now[other] != "" && madeFrom(rel, other) && len(without(fresh, told(token, other, readSmall(root, other))["set"])) < len(fresh) {
						what = "has lines of " + other + " that no [[setup]] had put there"
						break
					}
				}
			}
		}
		if what != "" {
			out = append(out, rel+" "+what)
		}
	}
	return out
}

func isThere(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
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

// OwnSettingsLeft is the same after the last [[setup]], for the files that were not told before: "" when one of them put settings of
// the attempt somewhere.
func OwnSettingsLeft(sp, cell M, left *Left, workspace, fixture string) string {
	run := reaches(sp, cell, workspace)
	if run == "" || len(util.Maps(sp["setup"])) == 0 || !StartsHere(sp, cell) {
		return ""
	}
	root, files, env, setups := Resolve(workspace), []string{}, trialEnv(sp, cell), setupTexts(sp)
	for rel := range left.was {
		if text := textOf(root, rel); left.token != "" && strings.Contains(text, left.token) || !quietFile(rel) && len(places(text)) > 0 {
			return ""
		}
	}
	for _, rel := range settingsOf(root, util.OrStr(fixture, root)) {
		if _, changed := left.was[rel]; !changed && (strings.Contains(setups, filepath.Base(rel)) || len(differing(root, rel, env)) == 0) {
			files = append(files, rel)
		}
	}
	return ownSettingsLine(run, files, nil)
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
		if quietFile(rel) || realThings().Skip.MatchString(rel) {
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

// places are the values that lead to a place out of the workspace: an address or a full path.
func places(text string) (out []string) {
	for _, m := range anyValue.FindAllStringSubmatch(text, -1) {
		if (strings.Contains(m[1], "://") || pathValue.MatchString(m[1])) && !insideValue.MatchString(m[1]) {
			out = append(out, m[1])
		}
	}
	return out
}

func noPage(value string) bool {
	at := addressValue.FindStringSubmatch(value)
	return at != nil && !strings.EqualFold(at[1], "http:") && !strings.EqualFold(at[1], "https:")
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

// madeFrom: other can be the sample of rel, by its name: .env.example of .env, database.yml.dist of database.yml.
func madeFrom(rel, other string) bool {
	a, b := strings.FieldsFunc(filepath.Base(rel), wordEnds), strings.FieldsFunc(filepath.Base(other), wordEnds)
	return filepath.Dir(rel) == filepath.Dir(other) && len(a) > 0 && len(b) > 0 && a[0] == b[0] && (realThings().Skip.MatchString(other) ||
		!slices.ContainsFunc(a, func(word string) bool { return !slices.Contains(b, word) }) && slices.ContainsFunc(b, func(word string) bool { return !slices.Contains(a, word) }))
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

// told is what the record has of a file at one moment.
func told(salt, rel string, data []byte) M {
	text := string(data)
	if strings.Contains(text, "\x00") {
		text = ""
	}
	marks := func(lines []string) []any {
		out := []string{}
		for _, line := range lines {
			if strings.TrimSpace(line) != "" {
				out = append(out, markOf(salt, []byte(plainText.Replace(line)))[:8])
			}
		}
		slices.Sort(out)
		return anyList(slices.Compact(out))
	}
	settings, quoted := setting.FindAllString(text, -1), []any{}
	if realThings().Code.MatchString(rel) {
		quoted = marks(inQuotes.FindAllString(text, -1))
	}
	lines := settings
	if len(settings) == 0 {
		lines = strings.Split(text, "\n")
	}
	return M{"id": markOf(salt, data), "token": salt != "" && strings.Contains(text, salt), "set": marks(lines), "settings": len(settings) > 0, "quoted": quoted}
}

// OnlyItsOwn: each [[teardown]] can only reach what the attempt made: its command names that by the run token, by compose's project
// name of ajx, or as a thing in the folder. `down -v` deletes a volume with a name of its own too.
func OnlyItsOwn(sp, cell M, workspace string) bool {
	_, named := util.MapOr(sp["env"])[ComposeName]
	fixed := slices.ContainsFunc(ComposeIn(workspace), func(file string) bool {
		return namedVolume.MatchString(smallText(filepath.Join(workspace, filepath.Base(file))))
	}) || strings.Contains(smallText(filepath.Join(workspace, ".env")), "COMPOSE_FILE")
	for _, cmd := range util.Maps(sp["teardown"]) {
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
