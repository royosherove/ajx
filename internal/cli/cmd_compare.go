package cli

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/royosherove/ajx/internal/compare"
	"github.com/royosherove/ajx/internal/runner"
	"github.com/royosherove/ajx/internal/spec"
	"github.com/royosherove/ajx/internal/util"
)

// Field limits of `ajx compare`: an ask's words are shown whole enough to judge a doubtful pair.
const (
	compareTitleMax    = 200
	compareBehaviorMax = 600
	compareSeenMax     = 20
)

// compareRun is one run of a side: what its folder recorded, and where it stands.
type compareRun struct {
	compare.Run
	state     string
	verified  any
	problem   string // why the worker did not end well ("" = it did)
	doubt     string // what must stand beside the outcome
	noted     bool   // a check of it is in doubt
	untrusted bool   // its checks hit credential errors
}

// compareSide reads the runs of one input: a run folder
// (<output>/runs/<run_id>) is one attempt; a trial.toml, its folder or a
// trial output folder is every attempt in it. gone: those that it plans and does not hold.
func compareSide(name, path string) (runs []compareRun, gone []string, err error) {
	if _, err := os.Stat(path); err != nil {
		return nil, nil, spec.Errorf("the %s input does not exist or is not readable: %s; pass a run folder (<output>/runs/<run_id>), a trial.toml or a trial output folder", name, cut(path, 4096))
	}
	var dirs []string
	folder := ""
	isRun := func(file string) bool { return isFile(filepath.Join(path, file)) }
	if isDir(path) && !isDir(filepath.Join(path, "runs")) && !isRun("trial.toml") && (isRun("state.json") || isRun("run.json") || isRun("asks.json")) {
		at, _ := filepath.Abs(path) // `.`, or a link to it, is the attempt of its output folder too
		if filepath.Base(filepath.Dir(at)) != "runs" {
			at = realDir(path)
		}
		dirs, folder = []string{at}, filepath.Dir(filepath.Dir(at))
	} else {
		out, sp, err := outputOf(path)
		if err != nil {
			return nil, nil, spec.Errorf("the %s input is not a run folder, a trial or a trial output folder: %s (%s)", name, cut(path, 4096), cut(err.Error(), 2*compareBehaviorMax))
		}
		folder = out
		if dirs, err = statusRunDirs(out, sp); err != nil {
			return nil, nil, spec.Errorf("cannot read the runs of the %s input: %s", name, cut(path, 4096))
		}
		gone = slices.DeleteFunc(util.Strings(util.ReadMap(filepath.Join(out, "matrix-plan.json"))["order"]), func(id string) bool {
			return slices.ContainsFunc(dirs, func(dir string) bool { return filepath.Base(dir) == id })
		})
	}
	if err := runner.Question(folder, false); err != nil { // else an attempt is told from ajx's copy and from another one in the folder
		return nil, nil, err
	}
	for _, dir := range dirs {
		r := compareRun{Run: compare.ReadRun(lastWord(dir)), state: "unknown"} // from where readRun has the verdict
		r.Dir = dir
		if len(dirs) == 1 && r.RecordedID != "" { // one run: the name it recorded says more than a copied folder's name
			r.ID = r.RecordedID
			for i := range r.Asks {
				r.Asks[i].Run = r.ID
			}
		}
		if row, _, err := readRun(dir); err == nil {
			r.state, _ = runState(util.M{"stages": row.stages, "stage_errors": stageErrors(row.state), "started": row.started})
			r.verified, r.problem, r.doubt, r.untrusted, r.noted = row.outcome, row.problem, row.doubt, len(row.authErrs) > 0, len(row.notes) > 0
		}
		runs = append(runs, r)
	}
	return runs, gone, nil
}

// compareCondition is a recorded condition for the document; nil when not recorded.
func compareCondition(key string) any {
	if key == "" {
		return nil
	}
	return cut(compare.Label(key), resultsIDMax)
}

// The files the attempts of a side were made with: conditions of the output folder, not of a run.
const (
	compareCheckFiles    = "files in the trial folder"
	compareStartingFiles = "starting files"
	compareFilesMax      = 5
	// What a runner has beside its image: its arguments, for example.
	compareRunnerSettings = "runner settings"
)

// outputFolderOf is the output folder of a side: <output>/runs/<run_id>. A
// run folder that was copied out of it has none, and so no record of its files.
func outputFolderOf(runs []compareRun) string {
	if dir := filepath.Dir(realDir(runs[0].Dir)); filepath.Base(dir) == "runs" {
		return filepath.Dir(dir)
	}
	return ""
}

func compareFiles(files []string) []any {
	out := []any{}
	for i, file := range files {
		if i == compareFilesMax {
			out = append(out, fmt.Sprintf("%d more", len(files)-i))
			break
		}
		out = append(out, cut(file, resultsTitleMax))
	}
	return out
}

// realDir is a folder's path with links resolved, so one folder has one name.
func realDir(dir string) string {
	if abs, err := filepath.Abs(dir); err == nil {
		dir = abs
	}
	if real, err := filepath.EvalSymlinks(dir); err == nil {
		dir = real
	}
	return dir
}

func attemptsText(n int) string {
	if n == 1 {
		return "1 attempt"
	}
	return fmt.Sprintf("%d attempts", n)
}

// compareAsk is one ask of the document: the first report of it and where else it was seen.
func compareAsk(g compare.Group) util.M {
	seen := []any{}
	for i, ref := range g.Seen {
		if i == compareSeenMax {
			break
		}
		seen = append(seen, util.M{"run_id": cut(ref.Run, resultsTitleMax), "id": cut(ref.ID, resultsIDMax)})
	}
	runsSeen := map[string]bool{}
	for _, ref := range g.Seen {
		runsSeen[ref.Run] = true
	}
	return util.M{"id": cut(g.Ask.ID, resultsIDMax), "run_id": cut(g.Ask.Run, resultsTitleMax), "title": cut(g.Ask.Title, compareTitleMax),
		"requested_behavior": cut(g.Ask.Behavior, compareBehaviorMax), "recheck": cut(g.Ask.Recheck, compareBehaviorMax),
		"attempts": len(runsSeen), "seen_in": seen}
}

func comparePair(p compare.Pair, doubtful bool) util.M {
	doc := util.M{"before": compareAsk(p.Before), "after": compareAsk(p.After),
		"title_similarity": util.Round(p.Title, 2), "behavior_similarity": util.Round(p.Behavior, 2), "overall_similarity": util.Round(p.Overall, 2)}
	if doubtful {
		doc["before_also_still_there"], doc["after_also_still_there"] = p.BeforeAlsoStillThere, p.AfterAlsoStillThere
	}
	return doc
}

// compareDoc compares the asks and the measured values of two sides from
// saved files only. It calls no model and writes nothing. Exit code 1 means
// a side cannot say what its asks were, so no ask is called gone or new.
func compareDoc(beforePath, afterPath string) (int, util.M, error) {
	paths := map[string]string{"before": beforePath, "after": afterPath}
	sides, gone := map[string][]compareRun{}, map[string][]string{}
	for _, name := range []string{"before", "after"} {
		runs, away, err := compareSide(name, paths[name])
		if err != nil {
			return 2, nil, err
		}
		sides[name], gone[name] = runs, away
	}
	inBefore := map[string]bool{}
	for _, r := range sides["before"] {
		inBefore[realDir(r.Dir)] = true
	}
	for _, r := range sides["after"] {
		if inBefore[realDir(r.Dir)] {
			return 2, nil, spec.Errorf("before and after both hold the run folder %s: a run compared with itself shows no change; pass two different runs or trial output folders", cut(r.Dir, 4096))
		}
	}

	doc := util.M{"schema_version": SchemaVersion, "command": "compare"}
	unsure := []string{} // recorded, and what is recorded cannot be compared
	warnings, reasons, verified := []any{}, []string{}, util.M{}
	asks := map[string][]compare.Ask{}
	plain := map[string][]compare.Run{}
	for _, name := range []string{"before", "after"} {
		runs := []any{}
		succeeded, recorded, inDoubt := 0, 0, 0
		var unknown []string
		for _, r := range sides[name] {
			id := cut(r.ID, resultsTitleMax)
			plain[name] = append(plain[name], r.Run)
			row := util.M{"run_id": id, "state": r.state, "asks_known": r.AsksKnown, "asks": nil, "verified": field(r.verified), "verified_doubt": nilIfEmpty(r.doubt),
				"harness": compareCondition(r.Harness), "model": compareCondition(r.Model), "product_version": field(nilIfEmpty(r.ProductVersion))}
			if r.AsksKnown {
				row["asks"] = len(r.Asks)
				asks[name] = append(asks[name], r.Asks...)
			} else {
				unknown = append(unknown, id+": "+r.AsksProblem)
			}
			if r.verified != nil {
				recorded++
			}
			if r.verified == "succeeded" && !r.untrusted {
				succeeded++
				if r.noted {
					inDoubt++
				}
			}
			if r.state != "finished" {
				warnings = append(warnings, fmt.Sprintf("%s: %s is %s: asks from later in the task may be missing.", name, id, r.state))
			}
			if r.verified == "worker_failed" {
				why := r.problem
				if r.doubt != "" {
					why += "; " + r.doubt
				}
				warnings = append(warnings, fmt.Sprintf("%s: %s is not verified (%s): asks from steps it never reached may be missing.", name, id, why))
			} else if r.verified == "check_cut" {
				warnings = append(warnings, fmt.Sprintf("%s: %s is not verified: its last check has not finished.", name, id))
			} else if r.verified != "succeeded" {
				outcome := "no verified outcome"
				if r.verified != nil {
					outcome = cut(r.verified, resultsIDMax)
				}
				if r.doubt != "" {
					outcome += "; " + r.doubt
				}
				warnings = append(warnings, fmt.Sprintf("%s: %s did not pass its checks (%s): asks from steps it never reached may be missing.", name, id, outcome))
			} else if r.untrusted {
				warnings = append(warnings, fmt.Sprintf("%s: %s is not verified: %s, so passed checks measured ajx's access and not only the product.", name, id, r.doubt))
			} else if r.doubt != "" {
				warnings = append(warnings, fmt.Sprintf("%s: %s passed its checks, but %s.", name, id, r.doubt))
			}
			runs = append(runs, row)
		}
		if len(gone[name]) > 0 && len(runs) > 0 {
			warnings = append(warnings, fmt.Sprintf("%s: planned, but not in this folder: %s. It did not begin, or its folder was deleted or renamed.", name, cut(spec.InputList(gone[name]), resultsTitleMax)))
		}
		switch {
		case len(sides[name]) == 0:
			reasons = append(reasons, name+": no runs in this folder.")
		case len(unknown) > 0:
			// One attempt that cannot say its asks could hold any of them: nothing is called gone or new.
			reasons = append(reasons, cut(name+": "+strings.Join(unknown, "; ")+".", 2*compareBehaviorMax))
		}
		var distinct any
		if len(sides[name]) > 0 && len(unknown) == 0 {
			distinct = compare.Distinct(asks[name])
		}
		doc[name] = util.M{"path": cut(paths[name], 4096), "attempts": len(sides[name]), "asks": distinct, "runs": runs}
		verified[name] = util.M{"attempts": len(sides[name]), "recorded": recorded, "succeeded": succeeded}
		if inDoubt > 0 {
			verified[name].(util.M)["in_doubt"] = inDoubt
		}
	}

	var came []string
	differ, unchecked, same := compare.Conditions(plain["before"], plain["after"])
	differences := []any{}
	for _, d := range differ {
		clean := func(values []string, mark bool) []any {
			out := []any{}
			for _, v := range values {
				shown := cut(v, resultsTitleMax)
				if mark { // what cannot be shown is told apart by a fingerprint of the whole value
					shown += " [sha256 " + util.Clip(util.Sha256Bytes([]byte(v)), 12) + "]"
				}
				out = append(out, shown)
			}
			return out
		}
		alike := util.Compact(clean(d.Before, false)) == util.Compact(clean(d.After, false))
		differences = append(differences, util.M{"what": d.What, "before": clean(d.Before, alike), "after": clean(d.After, alike)})
	}
	if len(sides["before"]) > 0 && len(sides["after"]) > 0 {
		before, after := outputFolderOf(sides["before"]), outputFolderOf(sides["after"])
		attempts := func(runs []compareRun) (ids []string) {
			for _, r := range runs {
				ids = append(ids, filepath.Base(realDir(r.Dir)))
			}
			return ids
		}
		was, is := spec.SettingsSide{Out: before, Attempts: attempts(sides["before"])}, spec.SettingsSide{Out: after, Attempts: attempts(sides["after"])}
		settings := spec.CompareSettings(was, is)
		differs := map[string]bool{}
		for _, d := range differ {
			differs[d.What] = true
		}
		rest, known, other := compare.RunnerRest(plain["before"], plain["after"])
		switch {
		case !known:
			unchecked = append(unchecked, compareRunnerSettings)
		case len(rest) > 0:
			names := strings.Join(rest, ", ")
			differences = append(differences, util.M{"what": compareRunnerSettings, "before": []any{cut(names+" as recorded", resultsTitleMax)}, "after": []any{"another"}})
		case other:
			same = append(same, compareRunnerSettings)
		}
		all := append(slices.Clone(plain["before"]), plain["after"]...)
		if !differs[compare.Mounts] && !slices.Contains(unchecked, compare.Mounts) && slices.ContainsFunc(all, func(r compare.Run) bool { return r.MountsOpen }) {
			unchecked = append(unchecked, compare.Mounts)
		}
		// Without a name at all it is one more condition that was not recorded.
		if slices.Contains(unchecked, compare.Image) && !slices.ContainsFunc(all, func(r compare.Run) bool { return r.Image == "" }) {
			unsure = append(unsure, compare.Image)
			warnings = append(warnings, "ajx cannot tell whether the image was the same: for some attempt only its name is recorded, and a name can be given to another image. Name it by its sha256 id to be sure.")
		}
		if slices.Contains(unchecked, compare.HarnessVersion) && slices.ContainsFunc(all, compare.Run.VersionInPart) {
			unsure = append(unsure, compare.HarnessVersion)
			warnings = append(warnings, "ajx cannot tell whether the harness version was the same: for some attempt only a part of it is on record, as ajx holds back what could be a key or password. "+
				"Before: "+cut(compare.VersionNumbers(plain["before"]), compareBehaviorMax)+". After: "+cut(compare.VersionNumbers(plain["after"]), compareBehaviorMax)+".")
		}
		clean := func(names []string) (out []string) { // a cell's key is a word of the trial file
			for _, name := range names {
				out = append(out, cut(name, resultsTitleMax))
			}
			return out
		}
		same = append(same, clean(settings.Same)...)
		for _, what := range clean(settings.Differ) {
			differences = append(differences, util.M{"what": what, "before": []any{"as recorded"}, "after": []any{"another"}})
		}
		unchecked = append(unchecked, clean(settings.Unknown)...)
		checked, starting := spec.CompareInputs(was, is)
		came = checked.Came
		for _, d := range []struct {
			what string
			spec.InputDiff
		}{{compareCheckFiles, checked}, {compareStartingFiles, starting}} {
			switch {
			case len(d.Before) > 0:
				differences = append(differences, util.M{"what": d.what, "before": compareFiles(d.Before), "after": compareFiles(d.After)})
			case !d.Known || len(d.Unsure) > 0:
				unchecked = append(unchecked, d.what)
			}
			if len(d.Unsure) > 0 {
				unsure = append(unsure, d.what)
				warnings = append(warnings, "ajx cannot tell whether these "+d.what+" were the same: "+spec.InputList(d.Unsure)+".")
			}
		}
	}
	// true: no condition differs or is open. false: one is another. null: ajx cannot tell.
	doc["fair"], doc["differences"], doc["not_checked"] = len(differences) == 0, differences, strs(unchecked)
	open := slices.ContainsFunc(unchecked, func(what string) bool {
		// your own agent settings are never compared, and these folders are a part of them that ajx looks at where it can
		return what != spec.OwnFolders && !(what == compare.HarnessVersion && slices.Contains(same, compare.Image) && !slices.Contains(unsure, what))
	})
	if len(differences) == 0 && (open || len(sides["before"]) == 0 || len(sides["after"]) == 0) {
		doc["fair"] = nil
	}
	// shortcut: any command can read what ajx does not see, so each check with one is named; tell them apart when a run records what it read.
	outside := "files outside the trial folder that a command of the trial reads"
	var commands []string
	for _, r := range append(slices.Clone(plain["before"]), plain["after"]...) {
		for _, check := range r.CheckCommands {
			commands = append(commands, cut(check, resultsTitleMax))
		}
	}
	slices.Sort(commands)
	if commands = slices.Compact(commands); len(commands) > 0 {
		outside += " (checks: " + strings.Join(commands, ", ") + ")"
	}
	if len(came) > 0 {
		outside += ", and files that came into the trial folder, or logs that grew there, while the attempts ran (" + spec.InputList(came) + ")"
	}
	doc["_checks"], doc["_came"] = len(commands), len(came)
	doc["not_compared"] = strs(append(slices.Clone(compare.NotCompared), outside))

	code := 0
	group := util.M{"compared": len(reasons) == 0, "counts": nil, "gone": []any{}, "still_there": []any{}, "may_be_same": []any{}, "new": []any{}}
	if len(reasons) > 0 {
		code = 1
		for i := len(reasons) - 1; i >= 0; i-- {
			warnings = append([]any{"Asks not compared. " + reasons[i]}, warnings...)
		}
	} else {
		m := compare.Match(asks["before"], asks["after"])
		group["counts"] = util.M{
			"before": util.M{"gone": m.Counts.Before.Gone, "still_there": m.Counts.Before.StillThere, "may_be_same": m.Counts.Before.MayBeSame},
			"after":  util.M{"new": m.Counts.After.New, "still_there": m.Counts.After.StillThere, "may_be_same": m.Counts.After.MayBeSame}}
		for _, g := range m.Gone {
			group["gone"] = append(group["gone"].([]any), compareAsk(g))
		}
		for _, g := range m.New {
			group["new"] = append(group["new"].([]any), compareAsk(g))
		}
		for _, p := range m.StillThere {
			group["still_there"] = append(group["still_there"].([]any), comparePair(p, false))
		}
		for _, p := range m.MayBeSame {
			group["may_be_same"] = append(group["may_be_same"].([]any), comparePair(p, true))
		}
	}
	doc["asks"], doc["warnings"] = group, warnings

	hasTime := func(r compare.Run) bool { return r.Elapsed != nil }
	timesDiffer, timesUnknown := false, slices.Contains(unchecked, compare.AttemptsAtOnce)
	for _, d := range differ {
		timesDiffer = timesDiffer || d.What == compare.AttemptsAtOnce
	}
	metrics := []any{}
	for _, m := range compare.Measured(plain["before"], plain["after"]) {
		side := func(values []float64) util.M {
			list := []any{}
			for _, v := range values {
				list = append(list, v)
			}
			if median, ok := compare.Median(values); ok {
				return util.M{"values": list, "median": median}
			}
			return util.M{"values": list, "median": nil}
		}
		rec := util.M{"name": m.Name, "before": side(m.Before), "after": side(m.After), "change": nil}
		b, okB := compare.Median(m.Before)
		a, okA := compare.Median(m.After)
		if change := a - b; okB && okA && !math.IsInf(change, 0) && !(timesDiffer && m.Name == "elapsed_seconds") {
			rec["change"] = util.Round(change, 3)
		}
		metrics = append(metrics, rec)
	}
	nb, na := len(sides["before"]), len(sides["after"])
	doc["measured"] = util.M{"attempts": util.M{"before": nb, "after": na}, "verified": verified, "metrics": metrics}

	sample := "One attempt on each side is not proof: an agent can take another path on the same product. Run more attempts before you trust a change."
	if nb != 1 || na != 1 {
		sample = fmt.Sprintf("%s before and %d after are a small sample: a difference can still be chance.", attemptsText(nb), na)
	}
	caveats := []any{sample}
	switch {
	case timesDiffer:
		caveats = append(caveats, "The times cannot be compared: attempts that run at the same time can slow each other down, and the sides did not run the same number at once.")
	case timesUnknown && slices.ContainsFunc(plain["before"], hasTime) && slices.ContainsFunc(plain["after"], hasTime):
		caveats = append(caveats, "It is not recorded how many attempts ran at the same time (an older ajx does not say), so the times may not be comparable.")
	case slices.ContainsFunc(plain["before"], func(r compare.Run) bool { return hasTime(r) && r.AtOnce != "" && compare.Label(r.AtOnce) != "1" }):
		caveats = append(caveats, "Attempts ran at the same time on both sides: they can slow each other down, so read the times with care.")
	}
	for _, r := range append(append([]compareRun{}, sides["before"]...), sides["after"]...) {
		if r.ToolsPartial {
			caveats = append(caveats, "Tool calls were recorded only in part in some attempts: those counts are a lower bound.")
			break
		}
	}
	doc["caveats"] = append(caveats,
		"Gone means the ask was not reported again, not that it was fixed: this command sees asks, not causes.",
		"Asks are matched by rule on the words of their title and requested behavior; no model is called. An ask written again in all new words shows as one gone and one new.")
	doc["ok"], doc["exit_code"] = code == 0, code
	doc["_unsure"], doc["_same"] = strs(unsure), strs(same) // for the text only
	return code, doc, nil
}

// compareHash is a sha256 in hex, as the task text and the checks are recorded.
var compareHash = regexp.MustCompile(`\b[0-9a-f]{64}\b`)

func shortHash(hash string) string { return hash[:12] }

// compareNumber prints a measured value: whole numbers without a fraction.
func compareNumber(v any, unit string) string {
	f, ok := util.Num(v)
	if !ok {
		return "unknown"
	}
	return strconv.FormatFloat(util.Round(f, 1)+0, 'f', -1, 64) + unit // +0: a rounded -0 prints as 0
}

func cmdCompare(ns *Namespace) (int, error) {
	code, doc, err := compareDoc(ns.Str("before"), ns.Str("after"))
	if err != nil {
		return code, err
	}
	unsure := util.Strings(doc["_unsure"])
	equal := util.Strings(doc["_same"])
	delete(doc, "_unsure")
	commands := util.Int(doc["_checks"], 0)
	delete(doc, "_same")
	came := util.Int(doc["_came"], 0)
	delete(doc, "_checks")
	delete(doc, "_came")
	if ns.Bool("json") {
		emitJSON(doc)
		return code, nil
	}
	if doc["fair"] == false {
		var what []string
		for _, d := range util.Maps(doc["differences"]) {
			what = append(what, util.S(d["what"]))
		}
		outln("Not a fair compare: the sides differ in " + strings.Join(what, ", ") + ".")
		for _, d := range util.Maps(doc["differences"]) {
			before, after := strings.Join(util.Strings(d["before"]), ", "), strings.Join(util.Strings(d["after"]), ", ")
			// a hash is shown by its start, unless two different hashes of this line start alike
			starts, clash := map[string]string{}, false
			for _, hash := range compareHash.FindAllString(before+" "+after, -1) {
				if seen, ok := starts[shortHash(hash)]; ok && seen != hash {
					clash = true
				}
				starts[shortHash(hash)] = hash
			}
			if !clash {
				before, after = compareHash.ReplaceAllStringFunc(before, shortHash), compareHash.ReplaceAllStringFunc(after, shortHash)
			}
			outf("  %s: %s -> %s\n", util.S(d["what"]), before, after)
		}
		outln("  A change below may come from that difference and not from the product.")
		outln()
	} else if doc["fair"] == true {
		never := util.Strings(doc["not_compared"])
		outln("Fair only as far as ajx looked. Not compared: " + never[len(never)-1] + ".")
		outln()
	}
	many := map[string]bool{}
	for _, name := range []string{"before", "after"} {
		side := util.MapOr(doc[name])
		n := util.Int(side["attempts"], 0)
		many[name] = n > 1
		asks := "asks unknown"
		if side["asks"] != nil {
			asks = fmt.Sprintf("%d asks", util.Int(side["asks"], 0))
			if util.Int(side["asks"], 0) == 1 {
				asks = "1 ask"
			}
		}
		versions := map[string]bool{}
		for _, r := range util.Maps(side["runs"]) {
			if v := util.S(r["product_version"]); v != "" {
				versions[v] = true
			}
		}
		version := ""
		if len(versions) > 0 {
			version = "; product version " + strings.Join(util.SortedKeys(versions), ", ")
		}
		outf("%-7s %s (%s, %s%s)\n", strings.ToUpper(name[:1])+name[1:]+":", util.S(side["path"]), attemptsText(n), asks, version)
	}
	settled := map[string]bool{} // conditions that differ or were not checked
	for _, d := range util.Maps(doc["differences"]) {
		settled[util.S(d["what"])] = true
	}
	unchecked := util.Strings(doc["not_checked"])
	for _, what := range unchecked {
		settled[what] = true
	}
	var same, conditions []string
	oneOf := func(kinds ...string) bool {
		return slices.ContainsFunc(util.Maps(doc["differences"]), func(d util.M) bool {
			return slices.ContainsFunc(kinds, func(kind string) bool { return strings.HasPrefix(util.S(d["what"]), kind) })
		})
	}
	differs := func(what string) bool {
		return settled[what] && (util.Contains(unsure, what) || !util.Contains(unchecked, what))
	}
	for _, what := range append(equal, compareCheckFiles, compareStartingFiles, spec.EnvValues, spec.WorkerCommand, spec.ShellStart,
		spec.OwnFolders, spec.OtherInputs) {
		// A check whose file is another one is not the same check, and settings with another skill are not the same settings.
		if !settled[what] && !(what == "checks" && differs(compareCheckFiles)) &&
			!(what == "agent settings" && (differs(compare.SkillsAndProfile) || differs(spec.OwnFolders) || oneOf("[auth] ", "cell key "))) &&
			!(what == "reporter" && oneOf("reporter's ")) {
			if what == "checks" && commands > 0 { // what their commands read elsewhere can be another
				what = "checks as the trial file has them"
			}
			if what == compareCheckFiles && came > 0 {
				what = "the other " + what
			}
			same = append(same, what)
		}
	}
	if len(same) > 0 {
		conditions = append(conditions, "Same on both sides: "+strings.Join(same, ", ")+".")
	}
	if lacking := slices.DeleteFunc(slices.Clone(unchecked), func(what string) bool { return util.Contains(unsure, what) }); len(lacking) > 0 {
		conditions = append(conditions, "Not recorded, so not checked: "+strings.Join(lacking, ", ")+".")
	}
	if maybe := slices.DeleteFunc(unsure, func(what string) bool { return !util.Contains(unchecked, what) }); len(maybe) > 0 {
		conditions = append(conditions, "Not known, see below: "+strings.Join(maybe, ", ")+".")
	}
	if len(conditions) > 0 && util.Int(util.Get(doc, "before", "attempts"), 0) > 0 && util.Int(util.Get(doc, "after", "attempts"), 0) > 0 {
		outln(strings.Join(conditions, " "))
		outln("Never compared: " + strings.Join(util.Strings(doc["not_compared"]), ", ") + ".")
	}
	for _, w := range util.Strings(doc["warnings"]) {
		outln("! " + w)
	}
	outln()

	group := util.MapOr(doc["asks"])
	label := func(a util.M, side string) string {
		if many[side] {
			return util.S(a["run_id"]) + "/" + util.S(a["id"])
		}
		return util.S(a["id"])
	}
	seen := func(a util.M, side string) string {
		if !many[side] {
			return ""
		}
		return fmt.Sprintf(" (in %d of %d attempts)", util.Int(a["attempts"], 0), util.Int(util.Get(doc, side, "attempts"), 0))
	}
	title := func(a util.M) string { return util.OrStr(util.S(a["title"]), "(no title)") }
	percent := func(v any) int {
		f, _ := util.Num(v)
		return int(f*100 + 0.5)
	}
	gone, still, maybe, fresh := util.Maps(group["gone"]), util.Maps(group["still_there"]), util.Maps(group["may_be_same"]), util.Maps(group["new"])
	switch {
	case group["compared"] != true:
		outln("Asks: not compared. A side cannot say what its asks were, so no ask is called gone or new.")
	case len(gone)+len(still)+len(maybe)+len(fresh) == 0:
		outln("Asks: none on either side.")
	default:
		count := func(path ...string) int { return util.Int(util.Get(group["counts"], path...), 0) }
		outf("Asks before: %d gone, %d still there, %d may be the same (%d in all).\n", count("before", "gone"), count("before", "still_there"),
			count("before", "may_be_same"), util.Int(util.Get(doc, "before", "asks"), 0))
		outf("Asks after:  %d new, %d still there, %d may be the same (%d in all).\n", count("after", "new"), count("after", "still_there"),
			count("after", "may_be_same"), util.Int(util.Get(doc, "after", "asks"), 0))
		if len(util.List(doc["warnings"])) > 0 {
			outln("Read the warnings above first.")
		}
	}
	if len(gone) > 0 {
		outf("\nGone (%d): reported before, and nothing like it after\n", len(gone))
		for _, a := range gone {
			outf("  %s  %s%s\n", label(a, "before"), title(a), seen(a, "before"))
		}
	}
	if len(still) > 0 {
		outf("\nStill there (%d): reported on both sides in the same words\n", len(still))
		for _, p := range still {
			b, a := util.MapOr(p["before"]), util.MapOr(p["after"])
			where := ""
			if many["before"] || many["after"] {
				where = fmt.Sprintf(" (before: in %d of %d attempts; after: in %d of %d)", util.Int(b["attempts"], 0), util.Int(util.Get(doc, "before", "attempts"), 0),
					util.Int(a["attempts"], 0), util.Int(util.Get(doc, "after", "attempts"), 0))
			}
			outf("  %s -> %s  %s%s\n", label(b, "before"), label(a, "after"), title(b), where)
		}
	}
	if len(maybe) > 0 {
		outf("\nMay be the same (%d): the words differ; read both and judge\n", len(maybe))
		for i, p := range maybe {
			if i > 0 {
				outln()
			}
			for _, side := range []string{"before", "after"} {
				a := util.MapOr(p[side])
				outf("  %-6s %s  %s%s\n", side, label(a, side), title(a), seen(a, side))
				if behavior := util.S(a["requested_behavior"]); behavior != "" {
					outln("         asks for: " + behavior)
				}
				if p[side+"_also_still_there"] == true {
					outln("         (this " + side + " ask is also listed under Still there)")
				}
			}
			outf("         alike: title %d%%, request %d%%, both together %d%%\n", percent(p["title_similarity"]), percent(p["behavior_similarity"]), percent(p["overall_similarity"]))
		}
	}
	if len(fresh) > 0 {
		outf("\nNew (%d): reported after, and nothing like it before\n", len(fresh))
		for _, a := range fresh {
			outf("  %s  %s%s\n", label(a, "after"), title(a), seen(a, "after"))
			if behavior := util.S(a["requested_behavior"]); behavior != "" {
				outln("         asks for: " + behavior)
			}
		}
	}

	measured := util.MapOr(doc["measured"])
	nb, na := util.Int(util.Get(measured, "attempts", "before"), 0), util.Int(util.Get(measured, "attempts", "after"), 0)
	middle := ""
	if nb > 1 || na > 1 {
		middle = "; the middle value of each side"
	}
	outf("\nMeasured change (%s before, %d after%s)\n", attemptsText(nb), na, middle)
	row := func(name, before, after, change string) {
		outln(strings.TrimRight(fmt.Sprintf("%-15s %-9s %-9s %s", name, before, after, change), " "))
	}
	row("", "before", "after", "change")
	names := map[string][2]string{"elapsed_seconds": {"time", "s"}, "tool_calls": {"tool calls", ""}, "failed_tool_calls": {"failed calls", ""}}
	for _, m := range util.Maps(measured["metrics"]) {
		name := names[util.S(m["name"])]
		change := "unknown"
		if c, ok := util.Num(m["change"]); ok {
			change = compareNumber(c, name[1])
			if util.Round(c, 1) > 0 {
				change = "+" + change
			}
		} else if name[0] == "time" && settled[compare.AttemptsAtOnce] && !slices.Contains(unchecked, compare.AttemptsAtOnce) {
			change = "not comparable"
		}
		value := func(side string, attempts int) string {
			text := compareNumber(util.Get(m, side, "median"), name[1])
			if n := len(util.List(util.Get(m, side, "values"))); n > 0 && n < attempts {
				text += fmt.Sprintf(" (%d of %d recorded)", n, attempts)
			}
			return text
		}
		row(name[0], value("before", nb), value("after", na), change)
	}
	count := func(side string) string {
		if util.Int(util.Get(measured, "verified", side, "recorded"), 0) == 0 {
			return "unknown"
		}
		text := fmt.Sprintf("%d of %d", util.Int(util.Get(measured, "verified", side, "succeeded"), 0), util.Int(util.Get(measured, "verified", side, "attempts"), 0))
		if n := util.Int(util.Get(measured, "verified", side, "in_doubt"), 0); n > 0 {
			text += fmt.Sprintf(" (%d in doubt)", n)
		}
		return text
	}
	row("verified", count("before"), count("after"), "")
	outln()
	for _, caveat := range util.Strings(doc["caveats"]) {
		outln(caveat)
	}
	return code, nil
}
