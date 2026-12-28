package spec

import (
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/royosherove/ajx/internal/plugin"
	"github.com/royosherove/ajx/internal/util"
)

// InputDiff is how the files that two output folders' attempts were made with differ.
type InputDiff struct {
	Known         bool     // both folders recorded them
	Before, After []string // the files that differ, each with a short digest: "expected.csv: 3f2a90b1c2d3", "x.json: not there"
	Unsure        []string // files whose records cannot be compared, or that a saved output or a command of a trial explains
	Came          []string // files that came, and logs that grew, while attempts ran: a check can have read them, and most are output only
}

// inputSide is the record of one output folder.
type inputSide struct {
	key           any
	during        M
	exported      any
	output        map[string]bool      // "<folder>/<file>" that held ajx's output, or was just made for it
	trial, starts map[string]inputMark // nil: not known
	inner         map[string]inputMark // the starting files that lie in the trial folder, by their name there
	around        bool                 // the starting files hold the trial folder
	fixture       bool                 // there are starting files
	under         string               // where they are in the record: "trial/<folder>/"
	inside        string               // what stands for the trial's folder when it is one of them
}

type inputMark struct {
	mark, key string // key is the file's name in the record, "<folder>/<file>"
	early     string // what it was as the [[setup]] of the attempt began
	loose     bool   // a command of the trial may have written it
}

const movedMark = "moved" // changed from before the checks to after them

// CompareInputs compares the records of the files (input-files.json) in two
// output folders: those of the trial folder, which a check can read, and the
// starting files, each as the attempts themselves got them (TrialFiles, StartedFrom). It reads nothing else.
func CompareInputs(before, after SettingsSide) (checked, starting InputDiff) {
	b, a := readSide(before.Out), readSide(after.Out)
	for _, s := range []inputSide{b, a} { // `ajx export --dest`: the other side does not know whose these files are
		for _, key := range util.Strings(s.exported) {
			for _, side := range []inputSide{b, a} {
				if side.output != nil {
					side.output["trial/"+key] = true
				}
			}
		}
	}
	noted := map[string]bool{}
	was, wasNew := b.readBy(before, noted)
	is, isNew := a.readBy(after, noted)
	for _, side := range []struct {
		files, inner map[string]inputMark
	}{{was, b.inner}, {is, a.inner}} {
		for name := range noted { // a starting file is compared below: here only when it changed after an attempt had copied it
			if mark, in := side.inner[name]; in && side.files != nil && side.files[name].key == "" {
				mark.loose = true
				side.files[name] = mark
			}
		}
	}
	checked = b.compare(a, was, is)
	for _, name := range util.SortedKeys(isNew) {
		wasNew[name] += "" // named once, also when only one side has it
	}
	for _, name := range util.SortedKeys(wasNew) {
		if x, y := wasNew[name], isNew[name]; x != y || strings.HasPrefix(x, movedMark) {
			checked.Came = append(checked.Came, name)
		}
	}
	own := [2]map[string]inputMark{b.startsOf(before), a.startsOf(after)}
	b.during, a.during = nil, nil // what a file was when a run ended says nothing about how an attempt began
	return checked, b.compare(a, own[0], own[1])
}

// readBy are the files of the trial folder as the commands of this side's attempts found them; nil when one of them did not
// record it. An attempt without a verdict has none that they decided. noted gets the names that are not as recorded.
// came: those of InputDiff.Came, with what they were.
func (s inputSide) readBy(side SettingsSide, noted map[string]bool) (files map[string]inputMark, came map[string]string) {
	came = map[string]string{}
	if s.trial == nil {
		return nil, came
	}
	files, notes := map[string]inputMark{}, []M{}
	for name, mark := range s.trial {
		files[name] = mark
	}
	own := map[string]bool{}
	for _, attempt := range side.Attempts {
		dir := filepath.Join(side.Out, "runs", attempt)
		if len(util.ReadMap(filepath.Join(dir, "verify.json"))) == 0 {
			continue
		}
		state := util.ReadMap(filepath.Join(dir, "state.json"))
		got, copied := util.MapOr(state["trial_files"]), util.MapOr(state["starting_files"])
		if util.Map(got["before_checks"]) == nil || util.Map(got["after_checks"]) == nil {
			return nil, came
		}
		if notes = append(notes, got); got["before_setup"] == nil { // it had none
			got["before_setup"] = got["before_checks"]
		}
		for _, at := range got {
			for key, now := range util.MapOr(at) {
				start, known := copied[key]
				if name := strings.TrimPrefix(key, "trial/"); s.inner[name].key == "" || !known || start != util.List(now)[0] {
					own[name] = true
				}
			}
		}
	}
	for name := range own {
		recorded, known := s.trial[name]
		known = known && recorded.mark != "" // else it came later, and only the record of the end has it
		if inner, in := s.inner[name]; in {
			recorded, known = inner, true
		}
		at := func(note M, when string) (mark string, loose bool) {
			if now := util.List(util.MapOr(note[when])["trial/"+name]); len(now) == 2 {
				return util.S(now[0]), now[1] == "unsure"
			}
			return recorded.mark, false
		}
		var all inputMark
		for i, note := range notes {
			before, wrote := at(note, "before_checks")
			after, wroteToo := at(note, "after_checks")
			early, wroteEarly := at(note, "before_setup")
			if wrote = wrote || wroteToo; before != after {
				after = movedMark
			}
			one := inputMark{after, "trial/" + name, early, wrote || wroteEarly || s.inner[name].key != ""}
			if loose := all.loose || one.loose; i > 0 && (one.mark != all.mark || one.early != all.early) {
				all.mark, all.loose = "other", loose // than another attempt of this side
			} else {
				all, all.loose = one, loose
			}
		}
		if s.inner[name].key == "" && (all.loose || all.mark == movedMark) && (!known || logFile(filepath.Base(name))) {
			came[name] = all.mark
			continue
		}
		noted[name], files[name] = true, all
		if all.mark == "" && all.early == "" && !known {
			delete(files, name)
		}
	}
	for _, note := range notes {
		made := 0
		for key, now := range util.MapOr(note["after_checks"]) {
			if s.trial[strings.TrimPrefix(key, "trial/")].mark == "" && util.List(now)[1] == "unsure" {
				made++
			}
		}
		if made >= maxMadeFiles {
			came["more files than ajx notes"] = movedMark
		}
	}
	for key, end := range s.during { // from then on its digests are of another key
		if name, here := strings.CutPrefix(key, "trial/"); here && len(util.List(end)) == 2 && util.List(end)[1] == lostKey && s.inner[name].key == "" {
			files[name] = plainMark(lostKey, key)
		}
	}
	return files, came
}

// startName is a file of the record by its way from the folder of the starting files, so that two trials can be compared. With
// the trial's folder inside them, a file there is not the one of the same name beside it.
func (s inputSide) startName(key string) string {
	if name, own := strings.CutPrefix(key, "fixture/"); own {
		return name
	}
	return s.inside + strings.TrimPrefix(key, s.under)
}

// startsOf are the starting files that the attempts of this side got; nil when one of them did not record it.
func (s inputSide) startsOf(side SettingsSide) map[string]inputMark {
	if s.starts == nil || s.around && s.trial == nil {
		return nil
	}
	files, seen := map[string]inputMark{}, map[string]string{}
	for name, mark := range s.starts {
		files[name] = mark
	}
	if s.around { // each file beside the trial is a starting file too
		for _, mark := range s.trial {
			files[s.startName(mark.key)] = mark
		}
	}
	if len(files) == 0 && !s.fixture {
		return files
	}
	for i, attempt := range side.Attempts {
		got, ok := util.ReadMap(filepath.Join(side.Out, "runs", attempt, "state.json"))["starting_files"].(M)
		if !ok {
			return nil
		}
		marks := map[string]string{}
		for key, mark := range got {
			marks[key] = util.S(mark)
		}
		for key := range seen {
			if _, here := got[key]; !here {
				marks[key] = "as recorded"
			}
		}
		for key, mark := range marks {
			name := s.startName(key)
			if before, known := seen[key]; i > 0 && (!known || before != mark) {
				mark = "other" // than another attempt of this side
			}
			seen[key] = mark
			if mark == "" {
				delete(files, name)
			} else if mark != "as recorded" {
				files[name] = plainMark(mark, key)
			}
		}
	}
	for key, end := range s.during { // from then on its digests are of another key
		if end := util.List(end); len(end) == 2 && end[1] == lostKey && (strings.HasPrefix(key, "fixture/") || strings.HasPrefix(key, s.under)) {
			files[s.startName(key)] = plainMark(lostKey, key)
		}
	}
	return files
}

// SettingsDiff is what the records say about settings that no run keeps.
type SettingsDiff struct{ Differ, Unknown, Same []string } // Same: those that not every trial sets

// The names of these settings in a compare. Their values are secret or long: only that they differ is said.
const (
	EnvValues     = "[env] values"
	WorkerCommand = "worker command"
	OwnFolders    = "own agent folders"
	OtherInputs   = "setup and task inputs"
	ShellStart    = "shell_startup"
	// What an older ajx did not record, so it cannot be named one by one.
	SignInSettings   = "[auth] and other cell settings"
	ReporterSettings = "reporter's [auth] settings"
)

// signInVar is a variable that chooses the account or the provider: no setting of the agent. See also plugin.AWSCredentialEnv.
var signInVar = regexp.MustCompile(`(_|^)(API_KEY|TOKEN|SECRET|PASSWORD|CREDENTIALS?)$|_BASE_URL$|_USE_(BEDROCK|VERTEX|FOUNDRY|VERTEXAI)$` +
	`|^CLAUDE_CODE_SKIP_\w+_AUTH$|^(CLOUD_ML|VERTEX)_REGION|^ANTHROPIC_(VERTEX_PROJECT_ID|FOUNDRY_RESOURCE)$|^GOOGLE_CLOUD_(PROJECT|LOCATION)$` +
	`|^CLOUDSDK_CORE_(ACCOUNT|PROJECT)$|^AZURE_(CLIENT|TENANT|SUBSCRIPTION)_ID$|^OPENAI_(ORG_ID|ORGANIZATION|PROJECT|PROJECT_ID)$`)

// signInOf is what an attempt recorded of its sign-in: its type, and names of variables.
func signInOf(dir string) M {
	if auth := util.Map(util.ReadMap(filepath.Join(dir, "environment.json"))["auth"]); auth != nil {
		return auth
	}
	return util.MapOr(util.ReadMap(filepath.Join(dir, "run.json"))["auth"])
}

// signInOnly: all that these variables do is to choose the account. false when they are not recorded.
func signInOnly(names []string) bool {
	return len(names) > 0 && !slices.ContainsFunc(names, func(name string) bool {
		return !signInVar.MatchString(name) && !slices.ContainsFunc(plugin.AWSCredentialEnv, func(known string) bool {
			start, open := strings.CutSuffix(known, "*")
			return name == known || open && strings.HasPrefix(name, start)
		})
	})
}

// SettingsSide is one side of a compare: an output folder ("" when it is not
// known) and the attempts of it that are compared.
type SettingsSide struct {
	Out      string
	Attempts []string
}

// CompareSettings compares the settings that the attempts of two sides were
// made with, each value with the share of attempts that had it.
func CompareSettings(before, after SettingsSide) (d SettingsDiff) {
	add := func(what string, known, same bool) {
		if !same {
			d.Differ = append(d.Differ, what)
		} else if !known {
			d.Unknown = append(d.Unknown, what)
		}
	}
	sides := [2]SettingsSide{before, after}
	var settings [2]M
	for i, side := range sides {
		if side.Out == "" {
			continue
		}
		if record := readInputs(side.Out); record["adopted_at"] == nil {
			settings[i] = util.MapOr(record["settings"])
		}
	}
	// compared tells the values of the attempts apart: nil is "not known", "" is "not set".
	compared := func(value func(side int, attempt string) any) (known, same bool) {
		known = true
		var tally [2]map[any]int
		for i, side := range sides {
			tally[i] = map[any]int{}
			for _, attempt := range side.Attempts {
				v := value(i, attempt)
				known = known && v != nil
				tally[i][v]++
			}
		}
		if !known {
			return false, true
		}
		same = len(tally[0]) == len(tally[1])
		for v, n := range tally[0] {
			same = same && n*len(after.Attempts) == tally[1][v]*len(before.Attempts)
		}
		return known, same
	}
	sameKey := util.S(settings[0]["key"]) != "" && util.S(settings[0]["key"]) == util.S(settings[1]["key"])
	// Two checkouts of one trial file: the same cells have the same settings, whatever the keys of the digests are.
	sameCells := !sameKey && util.S(settings[0]["trial_sha256"]) != "" && util.S(settings[0]["trial_sha256"]) == util.S(settings[1]["trial_sha256"])
	if sameCells {
		_, sameCells = compared(func(_ int, attempt string) any { return attemptCell(attempt) })
	}
	inPlan := func(i int, attempt string) bool { // a cell that is gone from the trial file had the settings of an earlier one
		cells := util.MapOr(util.MapOr(util.ReadMap(filepath.Join(sides[i].Out, "matrix-plan.json"))["cells_contract"])["cells"])
		return cells[attemptCell(attempt)] != nil
	}
	// digests compares one setting. sameFile: the digest of an attempt for which of gives a name says no more than that name.
	digests := func(sameFile bool, of func(i int, attempt string) string, read func(i int, attempt string) any) (known, same, set bool) {
		tag := func(i int, attempt string) any {
			value := read(i, attempt)
			switch {
			case value == nil || value == any(""):
				return value
			case sameFile && of(i, attempt) != "":
				return "of " + of(i, attempt)
			case value == any("set"): // there was no key to make a digest with
				return nil
			}
			return value
		}
		known, same = compared(tag)
		_, sameSet := compared(func(i int, attempt string) any {
			v := tag(i, attempt) != any("")
			set = set || v
			return v
		})
		if known && !sameKey && !(sameFile && same) { // only whether it is set can be told
			known, same = !set, sameSet
		}
		return known, same, set
	}
	ofCell := func(i int, attempt string) string {
		if inPlan(i, attempt) {
			return attemptCell(attempt)
		}
		return ""
	}
	tags := func(i int, attempt string) M {
		cell, _ := util.MapOr(settings[i]["cells"])[attemptCell(attempt)].(M)
		return cell
	}
	for _, setting := range [][2]string{{"env", EnvValues}, {"worker", WorkerCommand}} {
		known, same, _ := digests(sameCells, ofCell, func(i int, attempt string) any {
			if cell := tags(i, attempt); cell != nil {
				return util.S(cell[setting[0]])
			}
			return nil
		})
		add(setting[1], known, same)
	}
	contract := func(i int, attempt string) any {
		return util.ReadMap(filepath.Join(sides[i].Out, "runs", attempt, "state.json"))["cell_contract"]
	}
	reporter := func(i int, _ string) M { return util.Map(settings[i]["reporter"]) }
	sameTrial := util.S(settings[0]["trial_sha256"]) != "" && util.S(settings[0]["trial_sha256"]) == util.S(settings[1]["trial_sha256"])
	for _, who := range []struct {
		tags          func(i int, attempt string) M
		sameFile      bool
		of            func(i int, attempt string) string
		name, unknown string
	}{{tags, sameCells, ofCell, "", SignInSettings},
		{reporter, sameTrial && !sameKey, func(int, string) string { return "the reporter" }, "reporter's ", ReporterSettings}} {
		recorded, names := true, map[string]bool{}
		for i, side := range sides {
			for _, attempt := range side.Attempts {
				_, ok := who.tags(i, attempt)["auth"] // the mark of an ajx that records them
				if ok {                               // the folder's record can be newer than this attempt
					ok = contract(i, attempt) != nil
				}
				recorded = recorded && ok
				for name := range who.tags(i, attempt) {
					names[name] = true
				}
			}
		}
		if !recorded {
			d.Unknown = append(d.Unknown, who.unknown)
			continue
		}
		// No names of variables are recorded of the reporter's sign-in, nor of an attempt that was cut early: those of a cell with the same digest hold.
		noNames, variables := false, map[string][]string{}
		read := func(name, list string) func(i int, attempt string) any {
			return func(i int, attempt string) any {
				value := util.S(who.tags(i, attempt)[name])
				switch {
				case value == "" || list == "":
				case list == "codex_home" && (who.name != "" || util.MapOr(contract(i, attempt))["config"] != "user"):
					return "" // only the account is taken from it
				case len(variables[value]) == 0:
					noNames = true
				case signInOnly(variables[value]):
					return ""
				}
				return value
			}
		}
		_, sameType, _ := digests(who.sameFile, who.of, read("auth type", ""))
		for _, name := range util.SortedKeys(names) {
			what, list := "", ""
			switch key, cell := strings.CutPrefix(name, "cell "); {
			case cell:
				what = "cell key " + key
			case name == "auth args":
				what = "[auth] args"
			case name == "auth env":
				what, list = "[auth] env values", "env_names"
			case name == "auth unset":
				what, list = "[auth] unset", "unset"
			case name == "auth isolates_config" && who.name == "":
				isolates := func(field string) (known, same bool) { // as it was, also when that is the default
					return compared(func(i int, attempt string) any {
						return util.Get(signInOf(filepath.Join(sides[i].Out, "runs", attempt)), field)
					})
				}
				if known, same := isolates("type"); !known || same { // with another type it belongs to that
					known, same = isolates("isolates_config")
					add("[auth] isolates_config", known, same)
				}
				continue
			case !strings.HasPrefix(name, "auth ") || util.Contains([]string{"auth type", "auth region", "auth provider", "auth required_env"}, name):
				continue // the sign-in itself, which no compare looks at, or no setting of the agent
			case name == "auth isolates_config" && !sameType:
				continue
			default: // codex_home, or a plugin's own key: ajx cannot know what is in it
				list = strings.TrimPrefix(name, "auth ")
				what = "[auth] " + list
			}
			clear(variables)
			for i, side := range sides {
				for _, attempt := range side.Attempts {
					names := util.Strings(signInOf(filepath.Join(side.Out, "runs", attempt))[list])
					if value := util.S(tags(i, attempt)[name]); len(names) > 0 && value != "set" {
						variables[value] = names
					}
				}
			}
			known, same, set := digests(who.sameFile, who.of, read(name, ""))
			noNames = false
			if !known || !same { // is it more than the account?
				known, same, set = digests(who.sameFile, who.of, read(name, list))
			}
			if !same && noNames { // it can be the account alone
				known, same = false, true
			}
			if set {
				add(who.name+what, known, same)
				if known && same {
					d.Same = append(d.Same, who.name+what)
				}
			}
		}
	}
	known, same := compared(func(i int, attempt string) any {
		if sides[i].Out == "" {
			return nil
		}
		contract := util.MapOr(util.ReadMap(filepath.Join(sides[i].Out, "matrix-plan.json"))["cells_contract"])
		cell := util.MapOr(util.MapOr(contract["cells"])[attemptCell(attempt)])
		if value := util.S(cell["shell_startup"]); value != "" && cell["environment"] == nil {
			return value
		} else if value != "" { // an environment profile does not apply it
			return "inherit"
		}
		return nil
	})
	add(ShellStart, known, same)
	known, same = compared(func(i int, attempt string) any {
		marks := attemptFolders(sides[i].Out, attempt)
		if marks == nil || sides[i].Out == "" {
			return nil
		}
		found := M{} // a cell that looks in more folders, all of them empty, is no other one
		for folder, mark := range marks {
			if mark == nil {
				return nil
			}
			if mark != any("none") {
				found[folder] = mark
			}
		}
		return util.Compact(found)
	})
	add(OwnFolders, known, same)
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
	bi, okB := inputs(before.Out)
	ai, okA := inputs(after.Out)
	add(OtherInputs, okB && okA, !okB || !okA || util.Compact(bi) == util.Compact(ai))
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
			out[name] = plainMark(util.S(mark), label+"/"+name)
		}
		// Files that came while the attempts ran: not in the record, but a check may have read them.
		for key := range s.during {
			if name, here := strings.CutPrefix(key, label+"/"); here && marks[name] == nil {
				out[name] = plainMark("", key)
			}
		}
		return out
	}
	s.trial = list("trial")
	fixture := filepath.ToSlash(util.S(inputs["fixture_dir"]))
	if s.fixture = fixture != ""; fixture == "." {
		s.under = "trial/"
	} else if s.under = "trial/" + fixture + "/"; strings.HasPrefix(fixture, "../") || fixture == ".." {
		s.under, s.inside = "trial/", "(folder of the trial)/"
	}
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
		s.starts, s.inner = map[string]inputMark{}, map[string]inputMark{}
		for name, mark := range s.trial {
			if inner, in := strings.CutPrefix(name, fixture+"/"); in {
				s.starts[inner], s.inner[name] = mark, mark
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
		case was.mark == lostKey || is.mark == lostKey:
			d.Unsure = append(d.Unsure, name+" (not compared when its key was lost)")
		case was.mark == "other" || is.mark == "other":
			d.Unsure = append(d.Unsure, name+" (not the same for all attempts of one side)")
		case was.mark == "unreadable" || is.mark == "unreadable":
			d.Unsure = append(d.Unsure, name+" (could not be read)")
		case was.mark == movedMark || is.mark == movedMark:
			d.Unsure = append(d.Unsure, name+" (changed while the checks ran)")
		case was.mark == is.mark && was.early == is.early:
		case was.mark == is.mark:
			d.Unsure = append(d.Unsure, name+" (not the same when a [[setup]] ran)")
		case (!then || b.output[was.key]) && (!there || a.output[is.key]):
			d.Unsure = append(d.Unsure, name+" (a saved output)")
		case then && there && sameEnds(was.mark, is.mark):
			d.Unsure = append(d.Unsure, name+" (too big to compare whole)")
		case len(ended) == 2 && ended[1] == "unsure" && (there && ended[0] == any(is.mark) || !there && ended[0] == nil):
			d.Unsure = append(d.Unsure, name+" (changed while the attempts before ran)")
		case was.loose || is.loose:
			d.Unsure = append(d.Unsure, name+" (changed while the attempts ran)")
		default:
			d.Before, d.After = append(d.Before, name+": "+was.short()), append(d.After, name+": "+is.short())
		}
	}
	return d
}

func plainMark(mark, key string) inputMark { return inputMark{mark: mark, key: key, early: mark} }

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
