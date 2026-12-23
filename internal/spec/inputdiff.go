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
	Unsure        []string // files whose records cannot be compared, or that a saved output or a command of a trial explains
}

// inputSide is the record of one output folder.
type inputSide struct {
	key           any
	during        M
	exported      any
	output        map[string]bool      // "<folder>/<file>" that held ajx's output, or was just made for it
	trial, starts map[string]inputMark // nil: not known
	around        bool                 // the starting files hold the trial folder
}

type inputMark struct{ mark, key string } // key is the file's name in the record, "<folder>/<file>"

// CompareInputs compares the records of the files (input-files.json) in two
// output folders: those of the trial folder, which a check can read, and the
// starting files. It reads nothing else.
func CompareInputs(before, after string) (checked, starting InputDiff) {
	b, a := readSide(before), readSide(after)
	for _, s := range []inputSide{b, a} { // `ajx export --dest`: the other side does not know whose these files are
		for _, key := range util.Strings(s.exported) {
			for _, side := range []inputSide{b, a} {
				if side.output != nil {
					side.output["trial/"+key] = true
				}
			}
		}
	}
	checked, starting = b.compare(a, b.trial, a.trial), b.compare(a, b.starts, a.starts)
	if b.around || a.around { // each file beside the trial is a starting file too
		starting.Known = starting.Known && checked.Known
		starting.Unsure = append(starting.Unsure, checked.Unsure...)
		starting.Before, starting.After = append(starting.Before, checked.Before...), append(starting.After, checked.After...)
	}
	return checked, starting
}

// SettingsDiff is what the records say about settings that no run keeps.
type SettingsDiff struct{ Differ, Unknown []string }

// The names of these settings in a compare. Their values are secret or long: only that they differ is said.
const (
	EnvValues     = "[env] values"
	WorkerCommand = "worker command"
	RunnerSetting = "runner"
	OwnFolders    = "own agent folders"
	OtherInputs   = "setup and task inputs"
)

// CompareSettings compares the settings that two output folders' attempts were
// made with: for the cells that both have, and the person's own agent folders.
func CompareSettings(before, after string) (d SettingsDiff) {
	add := func(what string, known, same bool) {
		if !known {
			d.Unknown = append(d.Unknown, what)
		} else if !same {
			d.Differ = append(d.Differ, what)
		}
	}
	read := func(out string) M {
		if out == "" {
			return M{}
		}
		if record := readInputs(out); record["adopted_at"] == nil {
			return record
		}
		return M{}
	}
	b, a := read(before), read(after)
	bs, as := util.MapOr(b["settings"]), util.MapOr(a["settings"])
	bc, okB := bs["cells"].(M)
	ac, okA := as["cells"].(M)
	sameKey := bs["key"] != nil && bs["key"] == as["key"]
	for _, setting := range [][2]string{{"env", EnvValues}, {"worker", WorkerCommand}, {"runner", RunnerSetting}} {
		known, same := okB && okA, true
		for cell := range bc {
			if _, both := ac[cell]; !both {
				continue
			}
			was, is := util.MapOr(bc[cell])[setting[0]], util.MapOr(ac[cell])[setting[0]]
			switch {
			case was == nil && is == nil:
			case was == nil || is == nil:
				same = false
			case !sameKey || was == "set" || is == "set":
				known = known && bs["trial_sha256"] != nil && bs["trial_sha256"] == as["trial_sha256"]
			default:
				same = same && was == is
			}
		}
		add(setting[1], known || !same, same)
	}
	bf, okB := b["agent_folders"].(M)
	af, okA := a["agent_folders"].(M)
	known, same := okB && okA, true
	for folder, was := range bf {
		if is, both := af[folder]; both && (was == nil || is == nil) {
			known = false
		} else if both && was != is {
			same = false
		}
	}
	add(OwnFolders, known || !same, same)
	inputs := func(out string) (M, bool) {
		all, ok := util.ReadMap(filepath.Join(out, "matrix-plan.json"))["task_inputs"].(M)
		rest := M{}
		for key, value := range all {
			if key != "verify" && key != "fixture_dir" { // compared by themselves
				rest[key] = value
			}
		}
		return rest, ok && out != ""
	}
	bi, okB := inputs(before)
	ai, okA := inputs(after)
	add(OtherInputs, okB && okA, util.Compact(bi) == util.Compact(ai))
	return d
}

func readSide(out string) inputSide {
	if out == "" {
		return inputSide{}
	}
	record := readInputs(out)
	if record["adopted_at"] != nil { // made after the attempts: it says nothing about them
		return inputSide{}
	}
	files := util.MapOr(record["files"])
	inputs, ok := util.ReadMap(filepath.Join(out, "matrix-plan.json"))["task_inputs"].(M)
	s := inputSide{key: util.MapOr(record["settings"])["key"], during: util.MapOr(record["during"]), exported: record["ajx_files"]}
	if len(files) == 0 || !ok {
		return s
	}
	s.output = map[string]bool{}
	for _, name := range []string{"opened", "saved"} {
		for _, key := range util.Strings(record[name]) {
			s.output[key] = true
		}
	}
	list := func(label string) map[string]inputMark {
		marks, ok := files[label].(M)
		if !ok {
			return nil // more files than ajx compares
		}
		out := map[string]inputMark{}
		for name, mark := range marks {
			out[name] = inputMark{util.S(mark), label + "/" + name}
		}
		// Files that came while the attempts ran: not in the record, but a check may have read them.
		for key := range s.during {
			if name, here := strings.CutPrefix(key, label+"/"); here && marks[name] == nil {
				out[name] = inputMark{"", key}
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

func (b inputSide) compare(a inputSide, before, after map[string]inputMark) InputDiff {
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
		case was.mark == "unreadable" || is.mark == "unreadable":
			d.Unsure = append(d.Unsure, name+" (could not be read)")
		case was.mark == is.mark && sameEnd(b.during[was.key], a.during[is.key]):
		case was.mark == is.mark:
			for _, s := range []struct {
				side inputSide
				mark inputMark
			}{{b, was}, {a, is}} {
				if end := util.List(s.side.during[s.mark.key]); len(end) == 2 && (end[1] == lostKey || util.S(end[0]) != s.mark.mark) {
					d.Unsure = append(d.Unsure, name+" (was different when a run ended)")
					break
				}
			}
		case (!then || b.output[was.key]) && (!there || a.output[is.key]):
			d.Unsure = append(d.Unsure, name+" (a saved output)")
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

// sameEnd: the attempts of both sides ended with the same content in the file.
func sameEnd(before, after any) bool {
	x, y := util.List(before), util.List(after)
	return len(x) == 2 && len(y) == 2 && x[0] == y[0] && x[1] != lostKey && y[1] != lostKey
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
