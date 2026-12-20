package compare

import (
	"path/filepath"
	"sort"
	"strings"

	"github.com/royosherove/ajx/internal/util"
)

// Run is what one run folder recorded, as far as a compare needs it. An
// empty string or a nil number means "not recorded".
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
	Elapsed, ToolCalls, FailedCalls        *float64
}

// ReadRun reads a run folder's saved files. It never writes.
func ReadRun(dir string) Run {
	r := Run{ID: filepath.Base(dir), Dir: dir}
	run := util.ReadMap(filepath.Join(dir, "run.json"))
	r.RecordedID = text(run["run_id"])
	register, err := util.ReadMapStrict(filepath.Join(dir, "asks.json"))
	list, isList := register["asks"].([]any)
	status := util.S(register["extraction_status"])
	switch {
	case err != nil || !isList:
		r.AsksProblem = "asks.json is missing or unreadable"
	case status != "" && status != "ok":
		r.AsksProblem = "the reporter did not produce asks (" + status + ")"
	default:
		r.AsksKnown = true
		for _, a := range list {
			m, ok := a.(util.M)
			if !ok {
				r.AsksKnown, r.Asks, r.AsksProblem = false, nil, "asks.json holds an entry that is not an ask"
				break
			}
			r.Asks = append(r.Asks, Ask{Run: r.ID, ID: text(m["id"]), Title: text(m["title"]),
				Behavior: text(m["requested_behavior"]), Recheck: text(m["verification"])})
		}
	}
	r.Product = text(util.Get(run, "product", "name"))
	r.ProductVersion = text(util.Get(run, "product", "version"))
	r.Harness = text(util.Get(run, "agent", "harness_name"))
	r.Model = text(util.Get(run, "agent", "model_id"))
	r.Task = text(util.Get(run, "task_prompt", "sha256"))
	if rep := util.MapOr(run["reporter"]); len(rep) > 0 {
		r.Reporter = strings.TrimSpace(text(rep["harness"]) + " " + text(rep["model"]) + " " + text(rep["effort"]))
	}
	if checks, ok := util.ReadMap(filepath.Join(dir, "verify.json"))["checks"].([]any); ok {
		var lines []string
		for _, c := range util.Maps(checks) {
			lines = append(lines, util.Compact(util.M{"name": c["name"], "type": c["type"], "definition": c["definition"]}))
		}
		sort.Strings(lines)
		r.Checks = util.Sha256Bytes([]byte(strings.Join(lines, "\n")))
	}
	summary := util.MapOr(util.ReadMap(filepath.Join(dir, "measurements.json"))["task_summary"])
	r.Elapsed = number(summary["elapsed_seconds"])
	// A harness without tool telemetry records 0 calls with status "unavailable": that is not a count.
	if util.S(summary["tool_status"]) != "unavailable" {
		r.ToolCalls = number(summary["tool_calls"])
	}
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

func number(v any) *float64 {
	if _, isBool := v.(bool); isBool || !util.IsNum(v) {
		return nil
	}
	f, _ := util.Num(v)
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
	{"model", func(r Run) string { return r.Model }},
	{"task text", func(r Run) string { return short(r.Task) }},
	{"checks", func(r Run) string { return short(r.Checks) }},
	{"reporter", func(r Run) string { return r.Reporter }},
}

// short is the start of a hash: enough to see that two differ.
func short(hash string) string { return util.Clip(hash, 12) }

func values(runs []Run, get func(Run) string) []string {
	seen := map[string]bool{}
	for _, r := range runs {
		v := get(r)
		if v == "" {
			v = NotRecorded
		}
		seen[v] = true
	}
	return util.SortedKeys(seen)
}

// Conditions compares what the runs of each side recorded about how they
// ran. differ lists each condition whose values are not the same on both
// sides; unchecked names each condition no run recorded.
func Conditions(before, after []Run) (differ []Difference, unchecked []string) {
	for _, c := range conditions {
		b, a := values(before, c.get), values(after, c.get)
		switch {
		case strings.Join(b, "\x00") != strings.Join(a, "\x00"):
			differ = append(differ, Difference{c.what, b, a})
		case len(b) == 1 && b[0] == NotRecorded:
			unchecked = append(unchecked, c.what)
		}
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
	return (s[len(s)/2-1] + s[len(s)/2]) / 2, true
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
