package compare

import (
	"math"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/royosherove/ajx/internal/util"
)

// Run is what one run folder recorded, as far as a compare needs it. An
// empty string or a nil number means "not recorded". The conditions
// (Product to Reporter) are keys: show them with Label.
type Run struct {
	// ID is the folder's name: unique among the runs of one trial folder.
	// RecordedID is the name the run itself saved, which a copied or renamed
	// folder keeps.
	ID, Dir, RecordedID string
	// AsksKnown is false when asks.json is missing, unreadable or the stub
	// of a failed extraction: such a run says nothing about its asks.
	AsksKnown   bool
	AsksProblem string
	Asks        []Ask

	Product, ProductVersion                string
	Harness, Model, Task, Checks, Reporter string
	HarnessVersion, Settings               string
	// ToolsPartial: the harness recorded its tool calls only in part, so the counts are a lower bound.
	ToolsPartial                    bool
	Elapsed, ToolCalls, FailedCalls *float64
	AtOnce                          string // how many attempts ran at the same time while it did its task
}

// ReadRun reads a run folder's saved files. It never writes.
func ReadRun(dir string) Run {
	r := Run{ID: filepath.Base(dir), Dir: dir}
	run := util.ReadMap(filepath.Join(dir, "run.json"))
	r.RecordedID = text(run["run_id"])
	register, err := util.ReadMapStrict(filepath.Join(dir, "asks.json"))
	list, isList := register["asks"].([]any)
	// As the report pages read it: only "ok" means the reporter produced the asks.
	status, isText := register["extraction_status"].(string)
	switch {
	case err != nil || !isList:
		r.AsksProblem = "asks.json is missing or unreadable"
	case !isText:
		r.AsksProblem = "asks.json does not say that the reporter produced the asks"
	case status != "ok":
		r.AsksProblem = "the reporter did not produce asks (" + status + ")"
	default:
		r.AsksKnown = true
		for _, a := range list {
			m, ok := a.(util.M)
			_, titled := m["title"].(string)
			if _, isText := m["requested_behavior"].(string); !ok || !titled || (!isText && m["requested_behavior"] != nil) {
				r.AsksKnown, r.Asks, r.AsksProblem = false, nil, "asks.json holds an entry that is not an ask with a title in text"
				break
			}
			r.Asks = append(r.Asks, Ask{Run: r.ID, ID: text(m["id"]), Title: text(m["title"]),
				Behavior: text(m["requested_behavior"]), Recheck: text(m["verification"])})
		}
	}
	r.Product = condition(util.Get(run, "product", "name"))
	r.ProductVersion = text(util.Get(run, "product", "version"))
	r.Harness = condition(util.Get(run, "agent", "harness_name"))
	r.Model = condition(util.Get(run, "agent", "model_id"))
	r.HarnessVersion = condition(util.Get(run, "agent", "harness_version"))
	r.Settings = condition(util.Get(run, "agent", "settings"))
	r.Task = condition(util.Get(run, "task_prompt", "sha256"))
	r.Reporter = condition(run["reporter"])
	if checks, ok := util.ReadMap(filepath.Join(dir, "verify.json"))["checks"].([]any); ok {
		var lines []string
		for _, c := range util.Maps(checks) {
			lines = append(lines, util.Compact(util.M{"name": c["name"], "type": c["type"], "definition": c["definition"],
				"scope": c["scope"], "location": c["location"]}))
		}
		if len(lines) != len(checks) {
			lines = append(lines, util.Compact(checks)) // entries that are not checks still tell two lists apart
		}
		sort.Strings(lines)
		r.Checks = condition(util.Sha256Bytes([]byte(strings.Join(lines, "\n"))))
	}
	summary := util.MapOr(util.ReadMap(filepath.Join(dir, "measurements.json"))["task_summary"])
	r.Elapsed = number(summary["elapsed_seconds"])
	if n := util.Int(util.Get(util.ReadMap(filepath.Join(dir, "state.json")), "execute", "attempts_at_once"), 0); n > 0 {
		r.AtOnce = condition(strconv.Itoa(n))
	}
	// A harness without tool telemetry records 0 calls with status "unavailable": that is not a count.
	if util.S(summary["tool_status"]) != "unavailable" {
		r.ToolCalls = number(summary["tool_calls"])
	}
	r.ToolsPartial = summary["tool_status"] == "partial" || summary["tool_error_status"] == "partial"
	if util.S(summary["tool_error_status"]) != "unavailable" {
		r.FailedCalls = number(summary["failed_tool_calls"])
	}
	return r
}

// text is a saved string; any other value is "not recorded".
func text(v any) string {
	s, _ := v.(string)
	return s
}

// condition is a recorded condition as a key that no other value shares:
// "" for nothing or an empty value ("not recorded"), text as written behind
// "s:", any other value as compact JSON behind "j:". Label shows a key.
func condition(v any) string {
	switch t := v.(type) {
	case nil:
		return ""
	case string:
		if t == "" {
			return ""
		}
		return "s:" + t
	case util.M:
		if len(t) == 0 {
			return ""
		}
	}
	return "j:" + util.Compact(v)
}

// Label is a condition as shown to a person.
func Label(key string) string {
	switch {
	case key == "":
		return NotRecorded
	case strings.HasPrefix(key, "j:"):
		return key[2:] + " (not text)"
	}
	return key[2:]
}

// number is a recorded finite number; anything else is "not recorded".
func number(v any) *float64 {
	if _, isBool := v.(bool); isBool || !util.IsNum(v) {
		return nil
	}
	f, _ := util.Num(v)
	if math.IsInf(f, 0) || math.IsNaN(f) {
		return nil
	}
	return &f
}

// Difference is one condition whose recorded values differ between the sides.
type Difference struct {
	What          string
	Before, After []string
}

// NotRecorded stands for a run that did not record a condition.
const NotRecorded = "(not recorded)"

var conditions = []struct {
	what string
	get  func(Run) string
}{
	{"product", func(r Run) string { return r.Product }},
	{"harness", func(r Run) string { return r.Harness }},
	{"harness version", func(r Run) string { return r.HarnessVersion }},
	{"model", func(r Run) string { return r.Model }},
	{"agent settings", func(r Run) string { return r.Settings }},
	{"task text", func(r Run) string { return r.Task }},
	{"checks", func(r Run) string { return r.Checks }},
	{"reporter", func(r Run) string { return r.Reporter }},
	{AttemptsAtOnce, func(r Run) string { return r.AtOnce }},
}

// AttemptsAtOnce is the condition that decides whether times can be compared.
const AttemptsAtOnce = "attempts at once"

// ConditionNames lists the conditions Conditions compares, in its order.
func ConditionNames() []string {
	var out []string
	for _, c := range conditions {
		out = append(out, c.what)
	}
	return out
}

// tally counts the runs of a side by the value they recorded.
func tally(runs []Run, get func(Run) string) map[string]int {
	out := map[string]int{}
	for _, r := range runs {
		out[get(r)]++
	}
	return out
}

// shown lists the values of a side; when its runs do not agree, each value
// says how many attempts recorded it. With mark, each value carries a
// fingerprint of its key: two values that read the same are told apart.
func shown(counts map[string]int, runs int, mark bool) []string {
	var out []string
	for _, v := range util.SortedKeys(counts) {
		label := Label(v)
		if mark {
			label += " [sha256 " + util.Clip(util.Sha256Bytes([]byte(v)), 12) + "]"
		}
		if len(counts) > 1 {
			label += " (" + strconv.Itoa(counts[v]) + " of " + strconv.Itoa(runs) + " attempts)"
		}
		out = append(out, label)
	}
	return out
}

// Conditions compares what the runs of each side recorded about how they
// ran. differ lists each condition whose values, or the share of attempts
// with each value, are not the same on both sides; unchecked names each
// other condition that some run did not record. The rest are the same.
func Conditions(before, after []Run) (differ []Difference, unchecked []string) {
	if len(before) == 0 || len(after) == 0 {
		return nil, nil // a side without runs recorded nothing to compare
	}
	for _, c := range conditions {
		if c.what == AttemptsAtOnce {
			continue // about the times only: see below
		}
		b, a := tally(before, c.get), tally(after, c.get)
		same := len(b) == len(a)
		for v, n := range b {
			same = same && n*len(after) == a[v]*len(before) // the same share of attempts
		}
		switch {
		case !same:
			alike := strings.Join(shown(b, len(before), false), "\x00") == strings.Join(shown(a, len(after), false), "\x00")
			differ = append(differ, Difference{c.what, shown(b, len(before), alike), shown(a, len(after), alike)})
		case b[""] > 0: // some attempt, in the same share on both sides, did not record it
			unchecked = append(unchecked, c.what)
		}
	}
	return atOnce(differ, unchecked, before, after)
}

// atOnce adds how many attempts ran at the same time, for the attempts that
// have a time. An attempt that does not record it (an older ajx made it) is no
// difference: nobody knows.
func atOnce(differ []Difference, unchecked []string, before, after []Run) ([]Difference, []string) {
	known, get := true, func(r Run) string { return r.AtOnce }
	side := func(runs []Run) (timed []Run, values string) {
		var seen []string
		for _, r := range runs {
			if r.Elapsed != nil {
				timed = append(timed, r)
			}
		}
		if len(timed) == 0 {
			timed = runs
		}
		for _, r := range timed {
			if r.AtOnce == "" {
				known = false
			} else {
				seen = append(seen, r.AtOnce)
			}
		}
		return timed, strings.Join(util.Uniq(seen), " ")
	}
	b, inBefore := side(before)
	a, inAfter := side(after)
	counts, others := tally(b, get), tally(a, get)
	differs := inBefore != inAfter
	for v, n := range counts {
		differs = differs || known && n*len(a) != others[v]*len(b) // not the same share of attempts
	}
	switch {
	case inBefore != "" && inAfter != "" && differs:
		differ = append(differ, Difference{AttemptsAtOnce, shown(counts, len(b), false), shown(others, len(a), false)})
	case !known:
		unchecked = append(unchecked, AttemptsAtOnce)
	}
	return differ, unchecked
}

// Metric is one measured value of the runs of each side.
type Metric struct {
	Name          string
	Before, After []float64 // one value per run that recorded it, in run order
}

// Median is the middle value (the mean of the middle two); ok is false for no values.
func Median(v []float64) (float64, bool) {
	if len(v) == 0 {
		return 0, false
	}
	s := append([]float64(nil), v...)
	sort.Float64s(s)
	if len(s)%2 == 1 {
		return s[len(s)/2], true
	}
	return s[len(s)/2-1]/2 + s[len(s)/2]/2, true // halves first: the sum of two huge values is not a number
}

// Measured gives time, tool calls and failed calls from each run's own record.
func Measured(before, after []Run) []Metric {
	pick := func(runs []Run, get func(Run) *float64) []float64 {
		out := []float64{}
		for _, r := range runs {
			if v := get(r); v != nil {
				out = append(out, *v)
			}
		}
		return out
	}
	var out []Metric
	for _, m := range []struct {
		name string
		get  func(Run) *float64
	}{
		{"elapsed_seconds", func(r Run) *float64 { return r.Elapsed }},
		{"tool_calls", func(r Run) *float64 { return r.ToolCalls }},
		{"failed_tool_calls", func(r Run) *float64 { return r.FailedCalls }},
	} {
		out = append(out, Metric{m.name, pick(before, m.get), pick(after, m.get)})
	}
	return out
}
