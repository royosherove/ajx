package spec

import (
	"path/filepath"
	"strings"

	"github.com/royosherove/ajx/internal/util"
)

// InputDiff is how the files that two output folders' attempts were made with differ.
type InputDiff struct {
	Known         bool     // both folders recorded them
	Before, After []string // the files that differ, each with a short digest: "expected.csv: 3f2a90b1c2d3", "x.json: not there"
	Unsure        []string // files whose records cannot be compared, or that a saved log or a command of a trial explains
}

// inputSide is the record of one output folder.
type inputSide struct {
	key           any
	during        M
	trial, starts map[string]inputMark // nil: not known
	around        bool                 // the starting files hold the trial folder
}

type inputMark struct{ mark, key string } // key is the file's name in the record, "<folder>/<file>"

// CompareInputs compares the records of the files (input-files.json) in two
// output folders: those of the trial folder, which a check can read, and the
// starting files. It reads nothing else.
func CompareInputs(before, after string) (checked, starting InputDiff) {
	b, a := readSide(before), readSide(after)
	checked, starting = b.compare(a, b.trial, a.trial, false), b.compare(a, b.starts, a.starts, !b.around && !a.around)
	if b.around || a.around { // each file beside the trial is a starting file too
		starting.Known = starting.Known && checked.Known
		starting.Before, starting.After = append(starting.Before, checked.Before...), append(starting.After, checked.After...)
	}
	return checked, starting
}

func readSide(out string) inputSide {
	if out == "" {
		return inputSide{}
	}
	record := readInputs(out)
	files := util.MapOr(record["files"])
	inputs, ok := util.ReadMap(filepath.Join(out, "matrix-plan.json"))["task_inputs"].(M)
	s := inputSide{key: util.MapOr(record["settings"])["key"], during: util.MapOr(record["during"])}
	if len(files) == 0 || !ok {
		return s
	}
	printed := map[string]bool{} // held what ajx printed only: as not there
	for _, key := range util.Strings(record["opened"]) {
		printed[key] = true
	}
	list := func(label string) map[string]inputMark {
		marks, ok := files[label].(M)
		if !ok {
			return nil // more files than ajx compares
		}
		out := map[string]inputMark{}
		for name, mark := range marks {
			if key := label + "/" + name; !printed[key] {
				out[name] = inputMark{util.S(mark), key}
			}
		}
		return out
	}
	s.trial = list("trial")
	fixture := filepath.ToSlash(util.S(inputs["fixture_dir"]))
	_, outside := files["fixture"]
	switch {
	case fixture == "":
		s.starts = map[string]inputMark{}
	case outside:
		s.starts = list("fixture")
		s.around = fixture == ".." || strings.HasPrefix(fixture, "../") && strings.Trim(fixture, "./") == ""
	case fixture == ".":
		s.starts, s.around = map[string]inputMark{}, true
	case s.trial != nil:
		s.starts = map[string]inputMark{}
		for name, mark := range s.trial {
			if inner, in := strings.CutPrefix(name, fixture+"/"); in {
				s.starts[inner] = mark
				delete(s.trial, name)
			}
		}
	}
	return s
}

func (b inputSide) compare(a inputSide, before, after map[string]inputMark, only bool) InputDiff {
	d := InputDiff{Known: before != nil && after != nil}
	if !d.Known {
		return d
	}
	names := map[string]bool{}
	for name := range before {
		names[name] = true
	}
	for name := range after {
		names[name] = true
	}
	sameKey := b.key != nil && b.key == a.key
	for _, name := range util.SortedKeys(names) {
		was, then := before[name]
		is, there := after[name]
		var ended []any // what the file was when the attempts before had ended
		if ended = util.List(b.during[was.key]); !then {
			ended = util.List(b.during[is.key])
		}
		secret := strings.HasPrefix(was.mark, "keyed") || strings.HasPrefix(is.mark, "keyed")
		switch {
		case then && there && secret && (!sameKey || was.key != is.key || was.mark == "keyed" || is.mark == "keyed"):
			d.Unsure = append(d.Unsure, name+" (digests made with another key)")
		case then && there && was.mark == is.mark:
			for _, s := range []struct {
				side inputSide
				mark inputMark
			}{{b, was}, {a, is}} {
				if end := util.List(s.side.during[s.mark.key]); len(end) == 2 && (end[1] == lostKey || end[0] != any(s.mark.mark)) {
					d.Unsure = append(d.Unsure, name+" (was different when a run ended)")
					break
				}
			}
		case !only && logFile(filepath.Base(name)):
			d.Unsure = append(d.Unsure, name+" (a log)")
		case then && there && sameEnds(was.mark, is.mark):
			d.Unsure = append(d.Unsure, name+" (too big to compare whole)")
		case len(ended) == 2 && ended[1] == "unsure" && (there && ended[0] == any(is.mark) || !there && ended[0] == nil):
			d.Unsure = append(d.Unsure, name+" (changed while the attempts before ran)")
		default:
			d.Before, d.After = append(d.Before, name+": "+was.short()), append(d.After, name+": "+is.short())
		}
	}
	return d
}

func (m inputMark) short() string {
	if m.mark == "" {
		return "not there"
	}
	parts := strings.Fields(m.mark)
	if len(parts) > 1 && (parts[0] == "part" || parts[0] == "keyed") {
		parts = parts[1:]
	}
	text := util.Clip(parts[0], 12)
	if strings.HasSuffix(m.mark, " x") {
		text += " (executable)"
	}
	return text
}
