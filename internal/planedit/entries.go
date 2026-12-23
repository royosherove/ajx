package planedit

import (
	"slices"
	"strings"
)

// entry is one [[name]] or [name.<label>] table with its label: the table's
// own name, or the "name" or "id" inside an array's.
type entry struct {
	label any
	table *Dict
}

func (e entry) equal(o entry) bool { return Equal(e.label, o.label) && Equal(e.table, o.table) }

func entriesOf(d *Dict) []entry {
	var out []entry
	for _, k := range d.keys {
		out = append(out, entry{k, asDict(d.vals[k])})
	}
	return out
}

func entriesBy(key string, list []any) []entry {
	var out []entry
	for _, x := range list {
		out = append(out, entry{get(x, key), dictOf(x)})
	}
	return out
}

// pairs is, for each new entry, the index of the old one it comes from, or
// -1: the same entry, else the one with the same label, else (in an array) one
// that was only renamed, or the one in the same place.
func pairs(olds, news []entry, array bool) []int {
	nameless := func(e entry) *Dict {
		d := e.table.Copy()
		d.Delete("name")
		d.Delete("id")
		return d
	}
	out, taken := make([]int, len(news)), make([]bool, len(olds))
	for n := range out {
		out[n] = -1
	}
	for _, same := range []func(n, i int) bool{
		func(n, i int) bool { return olds[i].equal(news[n]) },
		func(n, i int) bool { return truthy(news[n].label) && Equal(olds[i].label, news[n].label) },
		func(n, i int) bool { return array && Equal(nameless(olds[i]), nameless(news[n])) },
		func(n, i int) bool { return array && i == n && len(olds) <= len(news) },
	} {
		for n := range news {
			for i := range olds {
				if out[n] < 0 && !taken[i] && same(n, i) {
					out[n], taken[i] = i, true
				}
			}
		}
	}
	return out
}

// target is the table to write for an entry of the file (raw) that the edit
// changes from old to new: what the edit does not change stays as the file has it.
func target(raw, old, new *Dict) *Dict {
	if Equal(old, new) {
		return raw
	}
	if !Equal(old.Get("type"), new.Get("type")) {
		return new
	}
	out := NewDict()
	for _, k := range raw.keys {
		if !old.Has(k) || new.Has(k) {
			out.Set(k, raw.vals[k])
		}
	}
	for _, k := range new.keys {
		if !Equal(old.Get(k), new.vals[k]) {
			out.Set(k, new.vals[k])
		}
	}
	return out
}

// editTable is the text with the first [table] changed from old to new, key by key.
func editTable(text, table string, old, new *Dict) string {
	names := map[string]bool{}
	for _, s := range Sections(strings.Split(text, "\n")) {
		names[s.Name] = true
	}
	keys := slices.Clone(new.keys)
	for _, k := range old.keys {
		if !new.Has(k) {
			keys = append(keys, k)
		}
	}
	for _, k := range keys {
		if new.Has(k) && old.Has(k) && Equal(old.vals[k], new.vals[k]) {
			continue
		}
		if !names[table+"."+k] {
			text = setValue(text, table, k, new.Get(k), 0)
			continue
		}
		a, okA := old.Get(k).(*Dict)
		b, okB := new.Get(k).(*Dict)
		if !okA || !okB {
			fail("%s.%s is a table of its own", table, k)
		}
		text = editTable(text, table+"."+k, a, b)
	}
	return text
}

// editEntry is the lines of one entry changed from old to new, with its comments.
func editEntry(lines []string, header string, old, new *Dict, array bool) []string {
	if Equal(old, new) {
		return lines
	}
	var text string
	err := catch(func() { text = editTable(strings.Join(lines, "\n"), header, old, new) })
	if err == nil {
		return strings.Split(text, "\n")
	}
	if _, ok := err.(*Error); !ok {
		panic(err)
	}
	// written anew; the comments stay, below its header
	fresh := block(header, new, array)
	out := []string{fresh[0]}
	_, comments := scan(lines)
	for _, c := range comments {
		if c != "" {
			out = append(out, c)
		}
	}
	return append(out, fresh[1:len(fresh)-1]...)
}

// editEntries is text with the entries of name changed from olds to news: the
// [[name]] tables, or (array false) the [name.<label>] tables. raws are the
// entries as the file has them, in file order. Entries the edit does not
// touch keep their lines, and so their comments.
func editEntries(text, name string, raws, olds, news []entry, array bool) string {
	if result, ok := editInPlace(text, name, raws, olds, news, array); ok {
		return result
	}
	// an unusual layout: every entry is written anew, and the comments come first
	lines := strings.Split(text, "\n")
	belongs := group(name)
	if !array {
		belongs = func(n string, _ bool) bool { return n == name || strings.HasPrefix(n, name+".") }
	}
	_, comments := scan(lines)
	var fresh []string
	for _, s := range Sections(lines) {
		if s.Root || !belongs(s.Name, s.Array) {
			continue
		}
		for _, c := range comments[s.Header : lastLine(lines, s.Header, s.End)+1] {
			if c != "" {
				fresh = append(fresh, c)
			}
		}
	}
	for _, e := range news {
		fresh = append(fresh, block(headerOf(name, e.label, array), e.table, array)...)
	}
	result := ReplaceSections(text, belongs, fresh)
	if !readsAs(result, name, news, array) {
		fail("could not write %s safely; edit trial.toml directly", name)
	}
	return result
}

func headerOf(name string, label any, array bool) string {
	if array {
		return name
	}
	return name + "." + Key(pyStr(label))
}

// readsAs reports whether the entries of name in the text are want.
func readsAs(text, name string, want []entry, array bool) bool {
	parsed, err := ParseTOML(text)
	if err != nil {
		return false
	}
	var found []entry
	if array {
		found = entriesBy("", orList(parsed.Get(name)))
	} else {
		found = entriesOf(items(orDict(parsed.Get(name))))
	}
	return slices.EqualFunc(found, want, func(a, b entry) bool {
		return (array || Equal(a.label, b.label)) && Equal(a.table, b.table)
	})
}

// lastLine is the last line of a section that is not blank and not a comment.
func lastLine(lines []string, start, end int) int {
	quoted, last := StringLines(lines), start
	for i := start + 1; i < end; i++ {
		if quoted[i] || (!isBlank(lines[i]) && !isComment(lines[i])) {
			last = i
		}
	}
	return last
}

// entryEnd is the line after an entry whose last section is
// lines[below:end]: with the comments right below it when a blank line
// follows them, for otherwise they introduce what comes next.
func entryEnd(lines []string, below, end int) int {
	stop := lastLine(lines, below, end) + 1
	after := stop
	for after < end && isComment(lines[after]) {
		after++
	}
	if after == end || isBlank(lines[after]) {
		return after
	}
	return stop
}

type span struct {
	label             any
	start, below, end int // the header, the header of its last subtable, the line after it
}

// spansOf finds the usual layout: one section for each entry, its subtables below it.
func spansOf(lines []string, name string, array bool) ([]span, bool) {
	var spans []span
	for _, s := range Sections(lines) {
		if s.Root || !(s.Name == name || strings.HasPrefix(s.Name, name+".")) {
			continue
		}
		switch {
		case array && s.Name == name && s.Array:
			spans = append(spans, span{nil, s.Header, s.Header, s.End})
		case !array && s.Name != name && strings.Count(s.Name, ".") == strings.Count(name, ".")+1 && !s.Array:
			spans = append(spans, span{s.Name[len(name)+1:], s.Header, s.Header, s.End})
		case len(spans) > 0 && spans[len(spans)-1].end == s.Header:
			last := &spans[len(spans)-1]
			last.below, last.end = s.Header, s.End
		default:
			return nil, false
		}
	}
	return spans, true
}

// editInPlace is editEntries for the usual layout; false for another.
func editInPlace(text, name string, raws, olds, news []entry, array bool) (string, bool) {
	lines := strings.Split(text, "\n")
	spans, ok := spansOf(lines, name, array)
	if !ok || len(spans) != len(raws) || len(olds) != len(raws) || len(raws) == 0 {
		return "", false
	}
	for i, s := range spans {
		if !array && !Equal(s.label, raws[i].label) {
			return "", false
		}
	}
	from := pairs(olds, news, array)
	first, last, moved := 0, -1, false
	for _, p := range from {
		if p >= 0 {
			if last < 0 {
				first = p
			}
			moved = moved || p < last
			last = p
		}
	}
	stops, leads := make([]int, len(spans)), make([]int, len(spans))
	for i, s := range spans {
		stops[i], leads[i] = entryEnd(lines, s.below, s.end), s.start
		if !moved || !slices.Contains(from, i) {
			continue
		}
		above := 0
		if i > 0 {
			above = stops[i-1]
		}
		for leads[i] > above && isComment(lines[leads[i]-1]) { // the comment right above an entry moves along with it
			leads[i]--
		}
	}
	if moved {
		first = 0
	}
	want := make([]entry, len(news))      // each new entry as the file will have it
	slots := make([][]string, len(spans)) // the lines that go in the place of each old one
	for n, p := range from {
		want[n] = news[n]
		header := headerOf(name, news[n].label, array)
		var made []string
		if p < 0 {
			made = block(header, news[n].table, array)
			made = made[:len(made)-1]
		} else {
			start := spans[p].start
			want[n].table = target(raws[p].table, olds[p].table, news[n].table)
			made = append(slices.Clone(lines[leads[p]:start]), editEntry(lines[start:stops[p]], header, raws[p].table, want[n].table, array)...)
			if !moved {
				first = p
			}
		}
		if len(slots[first]) > 0 {
			slots[first] = append(slots[first], "")
		}
		slots[first] = append(slots[first], made...)
	}
	var out []string
	done := 0
	for i, slot := range slots {
		out = append(append(out, lines[done:leads[i]]...), slot...)
		done = stops[i]
		if len(slot) == 0 && done < spans[i].end && isBlank(lines[done]) {
			done++ // an entry that goes takes its blank line along
		}
	}
	result := strings.TrimRight(strings.Join(append(out, lines[done:]...), "\n"), "\n") + "\n"
	return result, readsAs(result, name, want, array)
}
