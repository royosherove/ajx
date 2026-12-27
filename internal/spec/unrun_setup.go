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
	"time"

	"github.com/royosherove/ajx/internal/util"
)

// A [[setup]] can take out of the workspace what leads to the person's own servers or data. When it did not run, or git
// brought the file back, a [[teardown]] would work on the person's. So before the first command ajx writes down each file
// that leads there and that a [[setup]] changes. No teardown starts while one still does and such a [[setup]] has not ended
// well, unless the person gave the file the date that says it may stay (Stays). What they edit in the trial or in the starting
// files changes nothing.
// (Python: unrun_setup.py.)

// Leads are these files in the folder at, a fresh workspace (or the starting files): each with the commands that change it
// (open), and marks of what leads there (short and with a salt: they tell no value).
func Leads(sp, cell M, at, salt string) (out []any) {
	fixture, setup, text := util.S(util.Get(sp, "task", "fixture_dir")), []string{}, ""
	for _, cmd := range util.Maps(sp["setup"]) {
		setup = append(setup, runsAll([]string{at, fixture}, util.S(cmd["run"])))
		text += setup[len(setup)-1] + "\n"
	}
	if fixture == "" || len(setup) == 0 {
		return nil
	}
	l := leadingIn(sp, cell, fixture, at, salt)
	named := func(rel string) bool { // else the whole workspace is read, and links in a ring make very many ways
		return strings.Contains(text, filepath.Base(rel)) || removedBy(text, rel)
	}
	l.b.inner = named
	l.b.leaveOut = func(path string) bool { rel, _ := filepath.Rel(l.b.root, path); return !named(filepath.ToSlash(rel)) }
	l.b.seen = func(path, rel string) {
		if realThings().Skip.MatchString(rel) && !stackFile.MatchString(rel) { // a sample
			return
		}
		parts, open := l.parts(path, rel), []any{}
		for i, run := range setup {
			if l.changes(run, rel, parts) {
				plain := besideCd(run)
				open = append(open, M{"run": util.Maps(sp["setup"])[i]["run"], "remove": removedIn(plain, rel) || removedBy(plain, rel) && !settledIn(plain, rel)})
			}
		}
		marks := []any{}
		for _, part := range parts {
			marks = append(marks, l.mark(part))
		}
		server := serversIn(path, rel, l.working) > 0
		if len(open) > 0 && (len(marks) > 0 || server || realThings().Dotenv.MatchString(rel)) { // git can bring an older .env
			out = append(out, M{"file": rel, "open": open, "marks": marks, "server": server})
		}
	}
	l.b.look(l.b.root)
	return out
}

// LeadsAfter goes over them when the [[setup]] run ended well: what it left there is as the trial wants it. From then on the file
// is watched, for git can bring an older one back, and so is one that only an override takes there no more.
func LeadsAfter(sp, cell M, leads []any, run, fixture, workspace, salt string) {
	l := leadingIn(sp, cell, fixture, workspace, salt)
	for _, one := range util.Maps(leads) {
		open, rel, at := util.List(one["open"]), util.S(one["file"]), time.Now().Add(-time.Second) // the clock of files is not that fine
		wrote := slices.ContainsFunc(strings.Split(runsAll([]string{l.b.root, fixture}, run), "\n"), func(line string) bool { return writes(line, rel) != "" })
		if i := slices.IndexFunc(open, func(cmd any) bool { return cmd.(M)["run"] == run }); i >= 0 {
			one["did"], one["open"] = util.Or(one["did"], open[i]), slices.Delete(slices.Clone(open), i, i+1)
			wrote = true
		}
		if path := filepath.Join(l.b.root, rel); isFile(path) {
			at = wroteAt(path).Add(time.Millisecond)
		}
		if has := l.has(one); has && !l.still(one, leads) {
			one["overridden"] = true
			delete(one, "gone")
		} else if wrote || !has && one["gone"] == nil {
			one["gone"] = util.FormatTS(at)
		}
	}
}

// Stays is what the person types for a file that may stay as it is: a date that nothing else gives a file.
const Stays = "touch -t 0102030405"

var stays = time.Date(2001, 2, 3, 4, 5, 0, 0, time.UTC)

// StillLeads are those of them that hold a teardown now.
func StillLeads(sp, cell M, leads []any, fixture, workspace, salt string) (out []M) {
	l := leadingIn(sp, cell, fixture, workspace, salt)
	for _, one := range util.Maps(leads) {
		rel := util.S(one["file"])
		path := filepath.Join(l.b.root, rel)
		if wroteAt(path).Sub(stays).Abs() < 24*time.Hour || stackFile.MatchString(rel) && stopsOwnStack(sp) { // in any time zone
			continue
		}
		gone, err := util.ParseTS(util.S(one["gone"]))
		if (len(util.List(one["open"])) > 0 || one["overridden"] == true) && l.still(one, leads) ||
			one["server"] == true && serversIn(path, rel, l.working) > 0 || err == nil && len(l.parts(path, rel)) > 0 && l.b.cameBack(path, gone) {
			out = append(out, one)
		}
	}
	return out
}

type leading struct {
	b       waysBack
	own     map[string]string // what the trial sets
	working map[int]int       // the person's processes, see workingIn
	salt    string
}

func leadingIn(sp, cell M, fixture, at, salt string) *leading {
	l := &leading{b: waysBack{fixture: Resolve(fixture), typed: fixture, root: Resolve(at), copied: true}, own: map[string]string{}, salt: salt}
	if auth, err := AuthFor(sp, cell, ""); err == nil {
		l.own = WorkerEnv(sp, cell, auth)
	}
	l.working = workingIn(l.b.fixture)
	if l.b.root != l.b.fixture {
		its := workingIn(l.b.root)
		maps.DeleteFunc(l.working, func(pid, _ int) bool { return its[pid] != 0 })
	}
	return l
}

// has: what led there is in the file still.
func (l *leading) has(one M) bool {
	rel := util.S(one["file"])
	path, was := filepath.Join(l.b.root, rel), util.List(one["marks"])
	return one["server"] == true && serversIn(path, rel, l.working) > 0 ||
		slices.ContainsFunc(l.parts(path, rel), func(part string) bool { return slices.Contains(was, any(l.mark(part))) })
}

// still: the file leads there as it did. An override gives a Terraform file another backend, if it is not the person's.
func (l *leading) still(one M, all []any) bool {
	rel := util.S(one["file"])
	path := filepath.Join(l.b.root, rel)
	entries, _ := os.ReadDir(filepath.Dir(path))
	return l.has(one) && (!terraformFile.MatchString(rel) || overrideFile.MatchString(filepath.Base(rel)) || !slices.ContainsFunc(entries, func(e os.DirEntry) bool {
		beside := filepath.Join(filepath.Dir(path), e.Name())
		return overrideFile.MatchString(e.Name()) && saysBackend.MatchString(smallText(beside)) && !slices.ContainsFunc(util.Maps(all), func(other M) bool {
			return filepath.Join(l.b.root, util.S(other["file"])) == beside && l.has(other)
		})
	}))
}

// mark is a short sign of a part: without a password, for that could be guessed from it.
func (l *leading) mark(part string) string {
	words := strings.FieldsFunc(userInfo.ReplaceAllString(part, "//"), func(r rune) bool { return strings.ContainsRune(" \t\r\n\v\f", r) })
	sum := sha256.Sum256([]byte(l.salt + "\x00" + strings.Join(words, " ")))
	return hex.EncodeToString(sum[:4])
}

// parts are the texts of what leads to the person's things in this file.
func (l *leading) parts(path, rel string) (out []string) {
	list, text := realThings(), smallText(path)
	mark := func(part string) { out = append(out, part) }
	if stackFile.MatchString(rel) {
		if id := supabaseID(text); id != "" && !strings.HasPrefix(id, "env(") {
			mark(id)
		}
		return out
	}
	if store := bigDatabase(path); store != "" {
		if place := l.b.artifacts(store + smallText(path+"-wal")); place != "" {
			mark(place)
		}
		return out
	}
	for _, f := range list.Files {
		if part := f.Holds.FindString(text); part != "" && f.Name.MatchString(rel) {
			if strings.HasSuffix("/"+rel, "/.terraform/terraform.tfstate") { // what `terraform init` wrote, and the workspace
				part = initConfig.FindString(text) + smallText(filepath.Dir(path)+"/environment")
			} else if f.What != "Terraform backend" {
				part = util.OrStr(lineage.FindString(text), text)
			}
			mark(part)
		}
	}
	beside := func(line string) string { // DB_HOST: DB_NAME beside it says which database
		if strings.Contains(line, "://") {
			return ""
		}
		return "\n" + strings.Join(sameServer.FindAllString(text, -1), "\n")
	}
	for _, line := range list.StoreHere.FindAllString(text, -1) {
		if m := list.Assignment.FindStringSubmatch(line); m == nil || l.own[m[1]] == "" {
			mark(line + beside(line))
		}
	}
	for _, m := range list.Assignment.FindAllStringSubmatch(text, -1) {
		if _, own := l.own[m[1]]; !own && list.Dotenv.MatchString(rel) && leadsElsewhere(m[1], m[2]) {
			mark(m[1] + "=" + m[2])
			if names := beside(m[2]); names != "" {
				mark(m[1] + "=" + m[2] + names)
			}
		}
	}
	return out
}

// runsAll is a command and the scripts that it runs: of make only the named targets, of npm and its like the named script.
func runsAll(roots []string, run string) string {
	run = strings.ReplaceAll(run, "\\\n", " ")
	text := run
	for _, root := range roots {
		for _, file := range filesRun(root, run) {
			more := smallText(file)
			if strings.HasSuffix(strings.ToLower(file), "makefile") {
				all := more
				more = ""
				for _, m := range recipe.FindAllStringSubmatch(all, -1) {
					if slices.Contains(strings.Fields(run), m[1]) {
						more += m[2]
					}
				}
			}
			text += "\n" + lineComment.ReplaceAllString(more, "$1")
		}
		for _, m := range runsScript.FindAllStringSubmatch(run, -1) {
			if script := util.S(util.Get(util.ReadMap(filepath.Join(root, "package.json")), "scripts", m[1])); script != "" {
				text += "\n" + script
			}
		}
	}
	return text
}

// changes: these commands remove the file, put another in its place that has not all of these parts too, or edit what one of
// them names. A .env.local stands before the .env beside it.
func (l *leading) changes(run, rel string, parts []string) bool {
	plain, base := besideCd(run), filepath.Base(rel)
	if removedBy(plain, rel) || settledIn(plain, rel) || stackFile.MatchString(rel) && strings.Contains(run, base) && strings.Contains(run, "project_id") {
		return true
	}
	if !strings.Contains(run, base) && !(base == ".env" && strings.Contains(run, ".env")) {
		return false
	}
	names := []string{rel}
	for _, line := range strings.Split(onlyIfMissing(run, base), "\n") {
		line = subshellCd.ReplaceAllString(line, "") // (cd web && npm ci) && cp a .env
		here := names
		if m := toFolder.FindStringSubmatch(line); otherFolder.MatchString(line) && !strings.Contains(line, "cd ..") {
			if here = nil; m != nil && filepath.Clean(m[1]) == "." {
				here = names
			} else if m != nil && strings.HasPrefix(rel, filepath.Clean(m[1])+"/") {
				here = []string{rel[len(filepath.Clean(m[1]))+1:]}
				names = append(names, here[0])
			}
		}
		for _, name := range here {
			switch how := writes(line, name); how {
			case "removes":
				return true
			case "replaces":
				if !slices.ContainsFunc(pathWord.FindAllString(line, -1), func(word string) bool { // a file named there has it all too
					file := filepath.Join(l.b.root, strings.TrimSuffix(rel, name), word)
					if word == name || !isFile(file) || file == filepath.Join(l.b.root, rel) {
						return false
					}
					has := l.parts(file, rel)
					return len(parts) > 0 && !slices.ContainsFunc(parts, func(part string) bool { return !slices.Contains(has, part) })
				}) {
					return true
				}
			case "edits", "appends":
				for _, part := range parts {
					for _, word := range words.FindAllString(part, -1) {
						if slices.Contains(words.FindAllString(line, -1), word) && !commonWord.MatchString(word) && (word > "9" || base == ".env") && (how == "edits" || strings.Contains(line, word+"=")) {
							return true
						}
					}
				}
			}
		}
	}
	return false
}

// onlyIfMissing is the text without what runs only when the file is not there.
func onlyIfMissing(run, base string) string {
	name := `["']?(?:[\w./$-]*/)?` + literal(base) + `["']?`
	then := `(?:\{[^}]*\}|[^;&|\n]*)`
	test := `(?:\[\[?|\btest)[ \t]+`
	return regexp.MustCompile(`(?s)\bif[ \t]+`+test+`![ \t]*-[efs][ \t]+`+name+`.*?\bthen\b.*?\bfi\b|`+test+`-[efs][ \t]+`+name+`[ \t]*\]?\]?[ \t]*\|\|[ \t]*`+then+
		`|`+test+`![ \t]*-[efs][ \t]+`+name+`[ \t]*\]?\]?[ \t]*&&[ \t]*`+then+`|exists\([ \t]*`+name+`[ \t]*\)[ \t]*\|\|[^;\n]*|\bcp[ \t]+(?:-\w*n\w*|--no-clobber|--update=none)[ \t][^;&|\n]*`).ReplaceAllString(run, "")
}

// writes is what the line does to the file: "removes", "replaces" it, "edits" it or "appends", "" for nothing.
func writes(line, name string) string {
	dir, base := name[:strings.LastIndex(name, "/")+1], filepath.Base(name)
	if !strings.Contains(line, base) && !(base == ".env" && strings.Contains(line, ".env")) {
		return ""
	}
	begin, end := `["']?(?:\$\{?\w+\}?["']?/|\./)?`+literal(dir), `["']?(?:[\s;&|),]|$)`
	exact := begin + literal(base) + end
	wide := exact
	if base == ".env" {
		wide = begin + `\.env(?:(?:\.[\w-]+)*\.local)?` + end
	}
	is := func(pattern string) bool { return regexp.MustCompile(pattern).MatchString(line) }
	switch last := strings.TrimSuffix(wide, `(?:[\s;&|),]|$)`) + `[ \t]*(?:[;&|)#]|\d?>|$)`; {
	case is(`\b(?:rm|unlink)\b[^;&|<]*[ \t]` + exact), is(`\bmv\b[^;&|<]*[ \t]` + exact + `[ \t]*[^\s;&|)#]`), is(`-name[ \t]+` + exact + `.*-delete`), is(`\bgit\b[^;&|]*[ \t](?:rm|mv|checkout|restore|clean)\b[^;&|]*[ \t]` + exact):
		return "removes"
	case is(`(?:^|[^>])>\|?[ \t]*` + wide), is(`\bcat\b[^;&|]*>>[ \t]*` + wide), is(`\b(?:cp|mv|ln|install|rsync)\b[^;&|]*[ \t]` + last), is(`\b(?:cp|install|rsync)\b[^;&|]*/` + literal(base) + `["']?[ \t]+["']?(?:\./)?` + strings.TrimSuffix(literal(dir), "/") + `(?:\.|/)?["']?[ \t]*(?:[;&|)#]|$)`),
		is(`\b(?:tee|pull|truncate)\b[^;&|<]*[ \t]`+exact) && !is(`\btee[ \t]+-a`), is(`[ \t](?:-\w*o|--output)[ \t=]*` + exact), is(`(?i:writ|replac|copy|open\()\w*\W.*` + exact + `.*`):
		return "replaces"
	case is(`>>[ \t]*` + wide), is(`\btee[ \t]+-a.*[ \t]` + exact):
		return "appends"
	case is(`\b(?:patch|ed|ex)\b[^;&|<]*[ \t]` + exact), is(`\b(?:sed|perl|ruby|yq)\b.*[ \t](?:-\w*i|--in-place).*[ \t]` + exact):
		return "edits"
	}
	return ""
}

// cameBack: the file was written after that time, and the person's git has these bytes for it, in the index, a commit, a branch or a
// stash. Or it tracks the file, and it is as in the person's folder (a filter can stand between).
func (b *waysBack) cameBack(path string, ended time.Time) bool {
	data, err := os.ReadFile(path)
	rel, _ := filepath.Rel(b.root, Resolve(path))
	ask := func(input string, args ...string) string {
		said, _ := askGit(b.fixture, time.Now().Add(20*time.Second), input, args...)
		return strings.TrimSpace(said)
	}
	if err != nil || !wroteAt(path).After(ended) {
		return false
	}
	tracked := ask("", "--literal-pathspecs", "ls-files", "-s", "--", rel)
	yours, _ := os.ReadFile(filepath.Join(b.fixture, rel))
	return tracked != "" && string(yours) == string(data) ||
		slices.ContainsFunc([]string{string(data), strings.ReplaceAll(string(data), "\r\n", "\n")}, func(text string) bool {
			id := ask(text, "hash-object", "--stdin")
			return id != "" && (strings.Contains(tracked, id) ||
				ask("", "--literal-pathspecs", "log", "--all", "--reflog", "--full-history", "-m", "-1", "--format=%H", "--no-show-signature", "--find-object="+id, "--", rel) != "")
		})
}

// stopsOwnStack: each [[teardown]] only stops the Supabase stack with the attempt's own name.
func stopsOwnStack(sp M) bool {
	return !slices.ContainsFunc(util.Maps(sp["teardown"]), func(cmd M) bool { return !stopsOwn.MatchString(util.S(cmd["run"])) })
}

func wroteAt(path string) time.Time {
	st, err := os.Stat(path)
	if err != nil {
		return time.Now()
	}
	return st.ModTime()
}

// besideCd is a command without its lines that can work in another folder.
func besideCd(run string) string {
	lines := strings.Split(run, "\n")
	return strings.Join(slices.DeleteFunc(lines, otherFolder.MatchString), "\n")
}

// leadsElsewhere: the variable of a .env leads to another machine.
func leadsElsewhere(name, value string) bool {
	list := realThings()
	for _, v := range list.Variables {
		if value != "" && v.Name.MatchString(name) && v.Leads.MatchString(value) && !v.Harmless.MatchString(value) {
			if host := v.Remote.FindStringSubmatch(value); len(host) > 1 && !list.Here.MatchString(host[1]) {
				return true
			}
		}
	}
	return false
}

var (
	userInfo     = regexp.MustCompile(`(?i)//[^/\s@]*@|pass\w*=[^&\s"';]*`)
	commonWord   = regexp.MustCompile(`^(?i:\w|\w\w|localhost|postgres\w*|mysql\w*|redis|mongodb|database|host|http|https|default)$`)
	sameServer   = regexp.MustCompile(`(?im)^[ \t]*(?:export[ \t]+)?(?:db|database|pg|postgres|mysql|mongo)(?:\w*(?:database|_name|dbname|_db)|name)[ \t]*[:=][^\n]*`)
	subshellCd   = regexp.MustCompile(`\([ \t]*(?:cd|pushd)\b[^()]*\)`)
	words        = regexp.MustCompile(`\w+`)
	toFolder     = regexp.MustCompile("(?:^|[\\s;&|(\"'`])(?:cd|pushd)[ \\t]+[\"']?([\\w./@-]+)")
	recipe       = regexp.MustCompile(`(?m)^([\w.-]+)[ \t]*:(?:[^=].*)?\n((?:\t.*(?:\n|$))+)`)
	runsScript   = regexp.MustCompile(`\b(?:npm|pnpm|yarn|bun)[ \t]+(?:run[ \t]+)?(?:-\S+[ \t]+)*([\w:.-]+)`)
	stopsOwn     = regexp.MustCompile("^\\s*supabase stop(?: --no-backup)? --project-id[ =][\"']?[\\w-]*\\$(?:AJX_RUN_TOKEN(?:-[\\w-]*)?|\\{AJX_RUN_TOKEN\\}[\\w-]*)[\"']?(?: --no-backup)?(?: \\|\\| true)?\\s*$")
	lineage      = regexp.MustCompile(`"lineage":\s*"[^"]+"`) // each new Terraform state has its own
	initConfig   = regexp.MustCompile(`"config":\s*\{(?:[^{}]|\{(?:[^{}]|\{[^{}]*\})*\})*\}`)
	saysBackend  = regexp.MustCompile(`(?m)^[^#/\n]*(?:\bbackend\b|(?:^|[{\s])cloud\s*\{|"cloud"\s*:)`)
	overrideFile = regexp.MustCompile(`^(?:\w*_)?override\.(?:tf|tofu)(?:\.json)?$`)
)

// StepFor is what the person can do in the workspace in place of these [[setup]] commands.
func StepFor(leads []M, workspace, token string) string {
	remove, steps := "", []string{}
	for _, one := range leads {
		cmd := util.MapOr(one["did"])
		if open := util.Maps(one["open"]); len(open) > 0 {
			cmd = open[len(open)-1]
		}
		if cmd["remove"] == true {
			remove += " " + util.ShellQuote("./"+util.S(one["file"]))
			continue
		}
		steps = append(steps, fmt.Sprintf("In %s do only that part of `%s` which changes %s", workspace,
			strings.NewReplacer("${AJX_RUN_TOKEN}", token, "$AJX_RUN_TOKEN", token).Replace(util.S(cmd["run"])), util.S(one["file"])))
	}
	if remove != "" {
		steps = append([]string{fmt.Sprintf("Type `(cd %s && rm -f%s)`", util.ShellQuote(workspace), remove)}, steps...)
	}
	return strings.Join(steps, ". ")
}
