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
	setting    = regexp.MustCompile(`(?m)^[ \t{,-]*(?:export )?["']?[A-Za-z][\w.\[\]-]*["']?[ \t]*(?:=>|[?:+]?=|:)[ \t]*[^\s=].*|^[ \t]*\w+(?:[ \t]+"[^"\n]*")*[ \t]*\{.*`)
	givenValue = regexp.MustCompile(`(?m)^[ \t]*(?:export[ \t]+)?(\w+)[ \t]*:?=[ \t]*["']?([^"'\s]+)`)
	noPlace    = regexp.MustCompile("^(?:[$`]|(?:\\d+|true|false)$)") // not a place that a command goes to
	inQuotes   = regexp.MustCompile(`"[^"\n]*"|'[^'\n]*'|` + "`[^`\\n]*`")
	plainText  = strings.NewReplacer(" ", "", "\t", "", "\n", "", "\v", "", "\f", "", "\r", "", `"`, "", "'", "", "`", "", ";", "", ",", "")
	wordEnds   = func(r rune) bool { return r == '.' || r == '_' || r == '-' }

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
	top := at
	for !isThere(filepath.Join(top, ".git")) && top != filepath.Dir(top) {
		top = filepath.Dir(top)
	}
	git := func(rel, end string, args ...string) bool { // whether the person's git says something of it
		if !isThere(filepath.Join(top, ".git")) {
			return false
		}
		above, _ := filepath.Rel(top, at)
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

// envBeside is the one warning about a name that [env] sets and a file of the workspace gives another value, none for nothing. It
// compares names: which of the two a command takes, ajx does not know. Not when a [[setup]] names the file, and not when no
// [[teardown]] can go there.
func envBeside(sp M, plan []PlanItem) []string {
	typed, ours, setups := util.S(util.Get(sp, "task", "fixture_dir")), map[string]string{}, ""
	fixture := Resolve(typed)
	for _, item := range plan {
		if StartsHere(sp, item.Cell) && !OnlyItsOwn(sp, item.Cell, fixture) {
			maps.Copy(ours, util.StrMap(sp["env"]))
			for name, value := range util.MapOr(item.Cell["env"]) {
				ours[name] = PyStr(value)
			}
		}
	}
	if typed == "" || len(ours) == 0 {
		return nil
	}
	for _, cmd := range util.Maps(sp["setup"]) {
		setups += util.S(cmd["run"]) + "\n"
	}
	var files, names []string
	cure := ""
	for _, rel := range util.SortedKeys(smallFiles(fixture)) {
		if quietFile(rel) || realThings().Skip.MatchString(rel) || strings.Contains(setups, filepath.Base(rel)) {
			continue
		}
		text, found := string(readSmall(fixture, rel)), []string{}
		if !slices.ContainsFunc(util.SortedKeys(ours), func(name string) bool { return strings.Contains(text, name) }) {
			continue
		}
		for _, m := range givenValue.FindAllStringSubmatch(text, -1) {
			if value, ok := ours[m[1]]; ok && value != m[2] && !noPlace.MatchString(m[2]) {
				found = append(found, m[1])
			}
		}
		if slices.Sort(found); len(found) > 0 {
			if files, names = append(files, rel), append(names, found...); cure == "" {
				cure = fmt.Sprintf(`run = '''printf '\n%%s\n' "%s=$%s" >> %s'''`, found[0], found[0], util.ShellQuote(rel))
			}
		}
	}
	if len(files) == 0 {
		return nil
	}
	slices.Sort(names)
	return []string{util.AsksFirst(fmt.Sprintf("%s: [env] gives another value than %s. A command that reads the file itself (`source`, `include`, override=True) goes where the file says, "+
		"and the [[teardown]] can then delete what is yours there. To avoid that, write it into the file in a first [[setup]] of its own: %s", strings.Join(slices.Compact(names), ", "), FewOf(files), cure))}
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
