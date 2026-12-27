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

	"github.com/royosherove/ajx/internal/util"
)

// What the workspace holds can lead a [[teardown]] to the person's own servers or data: an address in a .env, a note of servers. A
// [[setup]] can take that out, in more ways than its text can tell. So before the first command ajx writes down what leads there.
// Until every [[setup]] ended well, no teardown starts while any of it is still in its file. After that, only when something that
// a [[setup]] had taken out is back. A file with the date that says it may stay (Stays) holds nothing.
// All of it stands in the attempt's own record: what the person edits, moves or removes later changes nothing.
// (Python: unrun_setup.py.)

// Leads adds to known the files below at, a workspace, that lead there: each with marks of what does (short and with a salt: they
// tell no value). sample: a tool does not read it, but a [[setup]] can make a file from it.
func Leads(sp, cell M, known []any, from M, at, salt string) []any {
	later := from["later"] == true // a [[setup]] made what is new
	l := leadingIn(sp, cell, from, at, salt)
	l.b.leaveOut = func(path string) bool {
		rel, _ := filepath.Rel(l.b.root, path)
		return pastFiles.MatchString(filepath.ToSlash(rel)+"/") || knownCache.MatchString(path)
	}
	l.b.inner = func(rel string) bool { return !isDir(filepath.Join(l.b.root, rel)) } // what a link to a folder leads to is looked at in its place
	quiet := map[string][2]int64{}
	if kept, ok := ledNowhere.LoadAndDelete(at + "\x00" + salt); ok { // a look that a stop left alone has its own
		quiet = kept.(map[string][2]int64)
	}
	known, had := slices.Clone(known), map[string]int{}
	for i, one := range util.Maps(known) {
		had[util.S(one["file"])] = i
	}
	l.b.seen = func(path, rel string) {
		if pastFiles.MatchString(rel) {
			return
		}
		st, err := os.Stat(path)
		if err != nil || quiet[rel] == [2]int64{st.ModTime().UnixNano(), st.Size()} {
			return
		}
		if i, ok := had[rel]; ok {
			if one := maps.Clone(known[i].(M)); len(util.List(one["marks"])) == 0 && from["ended"] != true { // a [[setup]] put it there
				one["marks"], one["all"] = l.marks(path, rel, false), l.marks(path, rel, true)
				known[i] = one
			}
			return
		}
		sample := realThings().Skip.MatchString(rel) && !stackFile.MatchString(rel)
		marks, server := l.marks(path, rel, false), !sample && serversIn(path, rel, l.working) > 0
		if len(marks) > 0 || server || !sample && realThings().Dotenv.MatchString(rel) { // git can bring an older .env
			one := M{"text": l.text(path), "file": rel, "marks": marks, "server": server, "sample": sample, "all": l.marks(path, rel, true), "at": util.FormatTS(wroteAt(path))}
			if later {
				one["gone"], one["left"] = util.FormatTS(wroteAt(path).Add(time.Millisecond)), one["all"]
			}
			had[rel], known = len(known), append(known, one)
		} else {
			quiet[rel] = [2]int64{st.ModTime().UnixNano(), st.Size()}
		}
	}
	l.b.look(l.b.root)
	if from["ended"] != true {
		ledNowhere.Store(at+"\x00"+salt, quiet)
	}
	return known
}

// ledNowhere are, for each attempt of this process, the files that led nowhere, with their time and size: only what a [[setup]]
// changed since is read again.
var ledNowhere sync.Map

// LeadsFrom is what the look at them needs of the starting files: the folder, and the person's processes that work there.
func LeadsFrom(fixture string) M {
	working := []any{}
	if fixture != "" {
		for pid := range workingIn(Resolve(fixture)) {
			working = append(working, pid)
		}
	}
	return M{"from": fixture, "working": working, "files": []any{}, "ended": false}
}

// LeadsAfter goes over them when one more [[setup]] ended well. Of a file that was changed: lost are the marks that are out of it, left
// what it holds now, gone is since when.
func LeadsAfter(sp, cell, leads M, workspace, salt string) {
	leads["later"] = true
	files := util.List(leads["files"])
	l := leadingIn(sp, cell, leads, workspace, salt)
	for _, one := range util.Maps(files) {
		rel := util.S(one["file"])
		path, was, at := filepath.Join(l.b.root, rel), util.List(one["all"]), time.Now().Add(-time.Second) // the clock of files is not that fine
		now := l.marks(path, rel, true)
		missing := without(was, now)
		one["removed"] = !isFile(path)
		changed := true
		if isFile(path) {
			at, changed = wroteAt(path).Add(time.Millisecond), len(missing) > 0 || one["at"] != util.FormatTS(wroteAt(path)) || one["text"] != l.text(path)
		}
		if one["server"] == true && serversIn(path, rel, l.working) == 0 {
			one["stopped"] = true
		}
		if one["overridden"] = len(missing) < len(was) && l.overridden(rel, files); changed {
			one["gone"], one["lost"], one["left"], one["left_text"] = util.FormatTS(at), missing, now, l.text(path)
			one["commit"] = len(missing) == 0 && l.b.fixture != l.b.root && l.b.cameBack(path, time.Time{}, true) // it took another of the person's, and cured nothing
		}
	}
}

// Stays is what the person types for a file that may stay as it is: a date that nothing else gives a file.
const Stays = "touch -t 0102030405"

var stays = time.Date(2001, 2, 3, 4, 5, 0, 0, time.UTC)

// StillLeads are those of them that hold a teardown now.
func StillLeads(sp, cell, leads M, workspace, salt string) (out []M) {
	if onlyItsOwn(sp, cell, workspace) {
		return nil
	}
	l, files := leadingIn(sp, cell, leads, workspace, salt), util.List(leads["files"])
	samples, first := []any{}, []any{} // a [[setup]] can carry an address to another file
	for _, one := range util.Maps(files) {
		if first = append(first, util.List(one["marks"])...); one["sample"] == true {
			samples = append(samples, util.List(one["marks"])...)
		}
	}
	yoursIsThere := l.b.fixture != l.b.root && isDir(l.b.fixture)
	for _, one := range util.Maps(files) {
		rel := util.S(one["file"])
		path := filepath.Join(l.b.root, rel)
		if one["sample"] == true || wroteAt(path).Sub(stays).Abs() < 24*time.Hour { // in any time zone
			continue
		}
		now := l.marks(path, rel, true)
		server := one["server"] == true && serversIn(path, rel, l.working) > 0
		holds := server || len(without(now, first)) < len(now) && !l.overridden(rel, files) ||
			leads["ended"] != true && yoursIsThere && len(without(now, util.List(one["all"]))) > 0 && l.b.cameBack(path, time.Time{}, true) // another commit of the person's
		if leads["ended"] == true {
			gone, err := util.ParseTS(util.S(one["gone"]))
			lost, left, older := util.List(one["lost"]), util.List(one["left"]), leads["older"] == true
			if older && err == nil && wroteAt(path).After(gone) {
				lost = util.List(one["marks"])
			}
			fresh, since := without(now, left), time.Time{}
			if older {
				since = gone
			}
			named := slices.DeleteFunc(slices.Clone(now), func(mark any) bool { return strings.HasSuffix(util.S(mark), "?") })
			// Source code is written anew in right work, and so is what a build makes: there only the very bytes of the person's git tell.
			again := len(without(named, lost)) < len(named) && (!yoursIsThere || !older && !realThings().Code.MatchString(rel) && (one["removed"] != true || l.b.cameBack(path, time.Time{}, false)))
			if one["removed"] == true && realThings().Code.MatchString(rel) { // a build, or the worker, made it again
				now, named, fresh, again = nil, nil, nil, false
			}
			holds = server && one["stopped"] == true || one["overridden"] == true && holds || again ||
				err == nil && len(left) > 0 && len(without(without(named, left), samples)) < len(without(named, left)) || // from an example, over what a [[setup]] had left
				err == nil && len(fresh) > 0 && yoursIsThere && l.b.cameBack(path, since, true) ||
				// As it began, though a [[setup]] had changed it, in what no mark tells.
				err == nil && !older && len(now) > 0 && !l.overridden(rel, files) && one["commit"] != true && one["left_text"] != one["text"] && l.text(path) == one["text"] && (!yoursIsThere || l.b.cameBack(path, since, true))
		}
		if holds {
			out = append(out, one)
		}
	}
	return out
}

// without are the marks of a that are not in b.
func without(a, b []any) []any {
	in := map[any]bool{}
	for _, mark := range b {
		in[mark] = true
	}
	return slices.DeleteFunc(slices.Clone(a), func(mark any) bool { return in[mark] })
}

type leading struct {
	b       waysBack
	own     map[string]string // what the trial sets
	cleans  string            // the [[teardown]] commands
	working map[int]int       // the person's processes, see workingIn
	salt    string
}

func leadingIn(sp, cell, from M, at, salt string) *leading {
	fixture := util.OrStr(util.S(from["from"]), at)
	l := &leading{b: waysBack{fixture: Resolve(fixture), typed: fixture, root: Resolve(at), copied: true}, own: map[string]string{}, working: map[int]int{}, salt: salt}
	for _, cmd := range util.Maps(sp["teardown"]) {
		l.cleans += util.S(cmd["run"]) + "\n"
	}
	if auth, err := AuthFor(sp, cell, ""); err == nil {
		l.own = WorkerEnv(sp, cell, auth)
	}
	if l.b.root != l.b.fixture {
		l.working = workingIn(l.b.fixture)
		its := workingIn(l.b.root)
		for _, pid := range util.List(from["working"]) { // the folder can be gone, or have another name
			if pid := util.Int(pid, 0); pid > 1 && syscall.Kill(pid, 0) == nil {
				l.working[pid] = pid
			}
		}
		for pid := range its {
			delete(l.working, pid)
		}
	}
	return l
}

// overridden: a file beside this Terraform file gives it another backend, and that is not the person's.
func (l *leading) overridden(rel string, all []any) bool {
	folder := filepath.Dir(filepath.Join(l.b.root, rel))
	entries, _ := os.ReadDir(folder)
	return terraformFile.MatchString(rel) && !overrideFile.MatchString(filepath.Base(rel)) && slices.ContainsFunc(entries, func(e os.DirEntry) bool {
		beside := filepath.Join(folder, e.Name())
		return overrideFile.MatchString(e.Name()) && saysBackend.MatchString(smallText(beside)) && !slices.ContainsFunc(util.Maps(all), func(other M) bool {
			return filepath.Join(l.b.root, util.S(other["file"])) == beside && slices.ContainsFunc(l.marks(beside, util.S(other["file"]), false), func(mark any) bool { return slices.Contains(util.List(other["marks"]), mark) })
		})
	})
}

// marks: whole asks for those of a host alone or with its port too. The first count only where no name of a database stands beside
// it, the others only for what a [[setup]] took out.
func (l *leading) marks(path, rel string, whole bool) []any {
	marks, had := []any{}, map[string]bool{}
	for _, part := range l.parts(path, rel, whole) {
		if had[part] || l.salt != "" && strings.Contains(part, l.salt) || strings.Contains(part, "AJX_RUN_TOKEN") { // the attempt's own
			continue
		}
		had[part] = true
		if mark := l.mark(part); !had["\x00"+mark] {
			had["\x00"+mark] = true
			marks = append(marks, mark)
		}
	}
	return marks
}

// mark is a short sign of a part: without a password, for that could be guessed from it.
func (l *leading) mark(part string) string {
	words := strings.FieldsFunc(userInfo.ReplaceAllString(part, "//"), func(r rune) bool { return strings.ContainsRune(" \t\r\n\v\f", r) })
	sum := sha256.Sum256([]byte(l.salt + "\x00" + strings.Join(words, " ")))
	if part[0] == '~' { // no name of a database: many have the same
		return hex.EncodeToString(sum[:4]) + "?"
	}
	return hex.EncodeToString(sum[:4])
}

// text is a mark of the whole file, but for secrets and the port of an app.
func (l *leading) text(path string) string {
	return l.mark("text" + realThings().IdleLine.ReplaceAllString(realThings().SecretValue.ReplaceAllString(smallText(path), ""), ""))
}

// parts are the texts of what leads to the person's things in this file.
func (l *leading) parts(path, rel string, whole bool) (out []string) {
	list := realThings()
	if store := bigDatabase(path); store != "" {
		if place := l.b.artifacts(store + smallText(path+"-wal")); place != "" {
			out = append(out, place)
		}
		return out
	}
	text := smallText(path)
	if stackFile.MatchString(rel) {
		if id := supabaseID(text); id != "" && !strings.HasPrefix(id, "env(") {
			out = append(out, id)
		}
		return out
	}
	for _, f := range list.Files {
		if !f.Name.MatchString(rel) {
			continue
		}
		if part := f.Holds.FindString(text); part != "" {
			if strings.HasSuffix("/"+rel, "/.terraform/terraform.tfstate") { // what `terraform init` wrote, and the workspace
				part = initConfig.FindString(text) + smallText(filepath.Dir(path)+"/environment")
			} else if f.What != "Terraform backend" {
				part = util.OrStr(lineage.FindString(text), text)
			} else {
				part = plain(block(text[strings.Index(text, part):]))
			}
			out = append(out, part)
		}
	}
	return append(out, l.stores(text, rel, whole)...)
}

// stores are the data stores of the person's that the text has an address of: on this machine, or on another that is no example.
// Not: one that code puts together from pieces, and one that only its port tells (http://localhost:9200 with no word of a store beside it).
func (l *leading) stores(text, rel string, whole bool) (out []string) {
	list := realThings()
	if len(text) > 1<<20 || strings.Contains(text, "\x00") || list.Aside.MatchString(rel) {
		return nil
	}
	named := func(text string) []string {
		values, had := []string{}, map[string]bool{}
		for _, m := range list.Names.FindAllStringSubmatch(text, -1) {
			if value := plain(m[1]); !list.NotName.MatchString(m[0]) && !had[value] {
				had[value] = true
				values = append(values, value)
			}
		}
		return values
	}
	names, ports := sync.OnceValue(func() []string { return named(text) }), sync.OnceValue(func() []string {
		return slices.DeleteFunc(list.Ports.FindAllString(text, -1), func(port string) bool { return !list.Store.MatchString(port) })
	})
	storeNamed := sync.OnceValue(func() bool { return list.StoreNamed.MatchString(text) })
	own := l.own
	if strings.Contains(l.cleans, filepath.Base(rel)) { // the teardown reads it itself
		own = nil
	}
	// with adds the host with each name of a database, so that one more name in the file changes no other mark, and an address in
	// parts has the mark of a whole one. Once for each host of a line: a file can hold thousands on one.
	with := func(key, host string, on *storeLine) {
		if on.had[key+"@"+host] {
			return
		}
		on.had[key+"@"+host] = true
		all, beside := on.names(), on.ports()
		if len(out)+len(all) > mostMarks {
			all = nil
		}
		if whole || len(all) == 0 {
			out = append(out, "~"+key+"@"+host)
		}
		for _, name := range all {
			out = append(out, lower(host)+"/"+name)
		}
		if !whole || len(out)+len(beside) > mostMarks { // a [[setup]] can change only the port
			return
		}
		for _, port := range beside {
			out = append(out, "~"+host+"|"+plain(port))
		}
	}
	code, small := list.Code.MatchString(rel), lower(text)
	each := func(words string, pattern *regexp.Regexp, found func(on *storeLine, m []string) string) {
		lines := map[int]bool{}
		for _, word := range list.Words[words] {
			for from := 0; ; {
				i := strings.Index(small[from:], word)
				if i < 0 {
					break
				}
				lines[strings.LastIndexByte(text[:from+i], '\n')+1] = true
				if from = lineEnd(text, from+i); from == len(text) {
					break
				}
			}
		}
		for _, begin := range slices.Sorted(maps.Keys(lines)) {
			end := lineEnd(text, begin)
			line := text[begin:end]
			all := [][]int{}
			if pattern == list.StoreHost {
				all = hostsIn(line, small[begin:end])
			} else {
				all = pattern.FindAllStringSubmatchIndex(line, -1)
			}
			if len(all) == 0 || said.MatchString(line) {
				continue
			}
			given := list.Assignment.FindStringSubmatch(line) // NAME=value of a shell or a .env
			if given != nil && strings.ToUpper(given[1]) != given[1] {
				given = nil
			} else if given != nil && own[given[1]] != "" {
				continue
			}
			around := func(far bool) string { // the lines around it, but not for NAME=value; if not far, only those of its own block
				from, to, deep := begin, end, len(line)-len(strings.TrimLeft(line, " \t"))
				inBlock := func(line string) bool {
					return far || strings.TrimSpace(line) != "" && len(line)-len(strings.TrimLeft(line, " \t")) >= deep && line[0] != '['
				}
				for range 8 {
					if up := strings.LastIndexByte(text[:max(0, from-1)], '\n') + 1; given == nil && from > 0 && inBlock(text[up:from-1]) {
						from = up
					}
					if down := min(len(text), to+1); given == nil && down < len(text) && inBlock(text[down:lineEnd(text, down)]) {
						to = lineEnd(text, down)
					}
				}
				return text[from:to]
			}
			// What is the same for each find on the line is looked for once: the line can be the whole file.
			on := &storeLine{text: line, given: given != nil, had: map[string]bool{}, first: map[string]int{}, names: names, ports: ports,
				far: sync.OnceValue(func() string { return around(true) }), store: sync.OnceValue(func() bool { return list.Store.MatchString(line) })}
			on.farHost = sync.OnceValue(func() bool { return list.EngineHost.MatchString(on.far()) })
			on.farStore = sync.OnceValue(func() bool { return list.Store.MatchString(on.far()) })
			if given == nil {
				near := sync.OnceValue(func() string { return around(false) })
				on.names = sync.OnceValue(func() []string { return named(near()) })
				on.ports = sync.OnceValue(func() []string { return list.Ports.FindAllString(near(), -1) })
			}
			lead := len(line) - len(strings.TrimLeft(line, " \t"))
			note := strings.Index(line[lead:], " #")
			for _, at := range all {
				m := []string{}
				for i := 0; i < len(at); i += 2 {
					m = append(m, line[max(0, at[i]):max(0, at[i+1])])
				}
				if _, had := on.first[m[0]]; !had {
					on.first[m[0]] = at[0]
				}
				if part := found(on, m); part != "" && (note < 0 || lead+note+2 > at[0]) {
					out = append(out, part)
				}
			}
		}
	}
	each("url", list.StoreURL, func(on *storeLine, m []string) string {
		rest := m[2] + m[3] + m[4]
		rest = rest[strings.LastIndexByte(strings.SplitN(rest, "/", 2)[0], '@')+1:]
		host := urlHost.FindString(rest)
		if m[1] != "" && list.NoStore.MatchString(m[1]) || !yours(host) && !(host == "" && noHost.MatchString(rest)) ||
			m[1] != "" && !local.MatchString(host) && !list.StoreScheme.MatchString(m[1]) {
			return ""
		}
		place, params, _ := strings.Cut(rest[len(host):], "?")
		place = sameHost(host) + strings.TrimRight(usualPort.ReplaceAllString(place, ""), "/}),;")
		for _, param := range strings.Split(params, "&") {
			if list.StoreParam.MatchString(param) {
				place += "&" + param
			}
		}
		if !strings.ContainsAny(place, "/&;") || strings.ContainsAny(rest, "${%") {
			with("", place, on)
			return ""
		}
		return lower(place)
	})
	each("engine", list.StoreEngine, func(on *storeLine, m []string) string {
		if !on.farHost() { // then it is this machine
			with("django", "localhost", on)
		}
		return ""
	})
	each("dbname", list.StoreDBName, func(on *storeLine, m []string) string {
		if strings.Contains(on.text, "host=") {
			return ""
		}
		return "localhost/" + plain(m[1])
	})
	each("file", list.StoreFile, func(_ *storeLine, m []string) string {
		if place := m[1] + m[2]; inside(filepath.Clean(place), l.b.root) || m[2] != "" && !isFile(place) {
			return ""
		}
		return m[1] + m[2]
	})
	each("host", list.StoreHost, func(on *storeLine, m []string) string {
		here := yours(m[2]) && !strings.Contains(m[2], "/") || strings.ContainsAny(m[2][:1], "(./") || strings.Contains(m[2], "\\")
		if !here || code && m[1] == "" && !on.given && codeName.MatchString(m[2]) && !local.MatchString(m[2]) || !on.farStore() { // config.db.host in code
			return ""
		}
		at := on.first[m[0]]
		from := at
		for from > 0 && (on.text[from-1] == '_' || '0' <= on.text[from-1] && on.text[from-1] <= '9' || 'a' <= on.text[from-1]|32 && on.text[from-1]|32 <= 'z') {
			from--
		}
		with(plain(on.text[from:at]+urlHost.FindString(m[0])), sameHost(m[2]), on)
		return ""
	})
	each("http", list.StoreHTTP, func(on *storeLine, m []string) string {
		if !on.given && !local.MatchString(m[1]) && !strings.HasSuffix(m[1], ".supabase.co") || !yours(m[1]) || !on.store() {
			return ""
		}
		return sameHost(m[1]) + m[0][strings.Index(m[0], m[1])+len(m[1]):]
	})
	each("name", list.StoreName, func(_ *storeLine, m []string) string {
		if code && m[1] == "" || !storeNamed() || strings.Contains(m[2], "/") || strings.HasSuffix(m[2], ".sqlite3") {
			return ""
		}
		return plain(m[0])
	})
	if list.Dotenv.MatchString(rel) && !list.EnvHost.MatchString(text) {
		for _, name := range list.EnvName.FindAllString(text, -1) {
			if own[list.Assignment.FindStringSubmatch(name)[1]] == "" {
				out = append(out, plain(name))
			}
		}
	}
	return out
}

// hostsIn is what StoreHost finds in the line; small is the line in small letters. It looks only where one of its words stands, for the
// pattern is slow and most lines with a word have no host.
func hostsIn(line, small string) (found [][]int) {
	begins, end := []int{}, 0
	for _, word := range realThings().Words["host"] {
		for at := 0; ; at += len(word) {
			next := strings.Index(small[at:], word)
			if next < 0 {
				break
			}
			at += next
			begins = append(begins, at)
		}
	}
	slices.Sort(begins)
	for _, begin := range begins {
		if begin < end {
			continue
		}
		if m := hostHere().FindStringSubmatchIndex(line[begin:]); m != nil {
			for i := range m {
				m[i] += begin // no group is without a find
			}
			found, end = append(found, m), m[1]
		}
	}
	return found
}

var hostHere = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile("^(?:" + realThings().StoreHost.String() + ")") })

// storeLine is a line with an address, and what stands around it, each looked for when it is first asked.
type storeLine struct {
	text         string
	given        bool // NAME=value of a shell or a .env
	had          map[string]bool
	first        map[string]int // where each find stands first
	far          func() string
	store        func() bool // the line has a word of a store
	farStore     func() bool // or one of those around it
	farHost      func() bool // these name the host of Django's database
	names, ports func() []string
}

// mostMarks: a file of more hosts and names of databases than this gets one mark for each further host, not one for each of its names.
const mostMarks = 20000

// lineEnd is where the line that at is in ends.
func lineEnd(text string, at int) int {
	if i := strings.IndexByte(text[at:], '\n'); i >= 0 {
		return at + i
	}
	return len(text)
}

// lower is the text in small letters, each at its place.
func lower(text string) string {
	small := []byte(text)
	for i, b := range small {
		if 'A' <= b && b <= 'Z' {
			small[i] = b + 32
		}
	}
	return string(small)
}

// block is the text up to the end of its first { }.
func block(text string) string {
	deep := 0
	for i, r := range text {
		if r == '{' {
			deep++
		} else if r == '}' {
			if deep--; deep <= 0 {
				return text[:i+1]
			}
		}
	}
	return text
}

// plain is a name with its value, however it is written.
func plain(text string) string {
	return plainText.Replace(lower(text))
}

var plainText = strings.NewReplacer(" ", "", "\t", "", "\r", "", "\n", "", `"`, "", "'", "", "`", "", "=>", "=", ":=", "=", ":", "=", "{", "", "(", "", ",", "", ";", "")

func sameHost(host string) string {
	if local.MatchString(host) {
		return "localhost"
	}
	return lower(host)
}

// yours: the host is this machine, or another by its full name that is no example.
func yours(host string) bool {
	return local.MatchString(host) || strings.Count(host, ":") > 1 || strings.Contains(host, ".") && !realThings().Here.MatchString(host) && fullName.MatchString(host)
}

// cameBack: the file was written after that time, and the person's git has these bytes for it, in the index, a commit, a branch or a
// stash. Or it tracks the file, and it is as in the person's folder (a filter can stand between). Without bytes: git has or had the file.
func (b *waysBack) cameBack(path string, ended time.Time, bytes bool) bool {
	data, err := os.ReadFile(path)
	rel, _ := filepath.Rel(b.root, Resolve(path))
	top := b.fixture
	for in := filepath.Join(top, filepath.Dir(rel)); in != b.fixture && inside(in, b.fixture); in = filepath.Dir(in) { // a submodule has a git of its own
		if _, err := os.Lstat(filepath.Join(in, ".git")); err == nil && top == b.fixture {
			top = in
		}
	}
	rel, _ = filepath.Rel(top, filepath.Join(b.fixture, rel))
	ask := func(input string, args ...string) string {
		said, _ := askGit(top, time.Now().Add(20*time.Second), input, args...)
		return strings.TrimSpace(said)
	}
	if err != nil || !wroteAt(path).After(ended) {
		return false
	}
	tracked := ask("", "--literal-pathspecs", "ls-files", "-s", "--", rel)
	if !bytes {
		return tracked != "" || ask("", "--literal-pathspecs", "log", "--all", "--reflog", "-1", "--format=%H", "--no-show-signature", "--", rel) != ""
	}
	yours, _ := os.ReadFile(filepath.Join(top, rel))
	return tracked != "" && string(yours) == string(data) ||
		slices.ContainsFunc([]string{string(data), strings.ReplaceAll(string(data), "\r\n", "\n")}, func(text string) bool {
			id := ask(text, "hash-object", "--stdin")
			return id != "" && (strings.Contains(tracked, id) ||
				ask("", "--literal-pathspecs", "log", "--all", "--reflog", "--full-history", "-m", "-1", "--format=%H", "--no-show-signature", "--find-object="+id, "--", rel) != "")
		})
}

// onlyItsOwn: each [[teardown]] can only reach what the attempt made: its command names that by the run token, by compose's project
// name of ajx, or as a thing in the folder. `down -v` deletes a volume with a name of its own too.
func onlyItsOwn(sp, cell M, workspace string) bool {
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

func wroteAt(path string) time.Time {
	st, err := os.Stat(path)
	if err != nil {
		return time.Now()
	}
	return st.ModTime()
}

var (
	userInfo     = regexp.MustCompile(`(?i)//[^/\s@]*@|pass\w*=[^&\s"';]*`)
	lineage      = regexp.MustCompile(`"lineage":\s*"[^"]+"`) // each new Terraform state has its own
	initConfig   = regexp.MustCompile(`"config":\s*\{(?:[^{}]|\{(?:[^{}]|\{[^{}]*\})*\})*\}`)
	saysBackend  = regexp.MustCompile(`(?m)^[^#/\n]*(?:\bbackend\b|(?:^|[{\s])cloud\s*\{|"cloud"\s*:)`)
	overrideFile = regexp.MustCompile(`^(?:\w*_)?override\.(?:tf|tofu)(?:\.json)?$`)
	urlHost      = regexp.MustCompile(`^(?:\[[^\]]*\]|[\w.-]*)`)
	noHost       = regexp.MustCompile(`^(?:/\w|:\d)`) // postgres:///shop
	local        = regexp.MustCompile(`(?i)^(?:localhost|127\.[\d.]+|0\.0\.0\.0|\[?::1\]?|host\.docker\.internal)$`)
	codeName     = regexp.MustCompile(`^[\w-]*[A-Za-z][\w-]*(?:\.[\w-]+)+$`)
	usualPort    = regexp.MustCompile(`^:(?:5432|3306|27017|6379|1433|5672)\b`)
	fullName     = regexp.MustCompile(`^[\w-]+(?:\.[\w-]+)+$`)
	said         = regexp.MustCompile(`^[ \t]*(?:#|//|\*|/\*|--|<!--)`)
	commandEnds  = regexp.MustCompile(`&&|;|\n`)
	withVolumes  = regexp.MustCompile(` (?:-v|--volumes)\b`)
	namedVolume  = regexp.MustCompile(`(?ms)^["']?volumes["']?:.*?\bname["']?[ \t]*:|^["']?include["']?:`)
	quietEnd     = regexp.MustCompile(`[ \t]*(?:\|\|[ \t]*(?:true|:)|\d?>+[ \t]*/dev/null|2>&1)`)
)

// StepFor is what the person can do in the workspace first.
func StepFor(held []M, workspace string) string {
	remove, change := "", []string{}
	for _, one := range held {
		if len(util.List(one["marks"])) == 0 { // a note of servers
			remove += " " + util.ShellQuote("./"+util.S(one["file"]))
		} else {
			change = append(change, util.S(one["file"]))
		}
	}
	steps := []string{}
	if remove != "" {
		steps = append(steps, fmt.Sprintf("Type `(cd %s && rm -f%s)`", util.ShellQuote(workspace), remove))
	}
	if len(change) > 0 {
		steps = append(steps, fmt.Sprintf("In %s take what leads to your own servers or data out of %s", workspace, FewOf(change)))
	}
	return strings.Join(steps, ". ")
}

// FewOf names the files, the first three when they are many.
func FewOf(files []string) string {
	if len(files) > 4 {
		files = append(slices.Clone(files[:3]), fmt.Sprintf("%d more files", len(files)-3))
	}
	return strings.Join(files, " and ")
}
