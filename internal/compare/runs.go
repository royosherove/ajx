package compare

import (
	"math"
	"path/filepath"
	"regexp"
	"slices"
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
	CheckCommands                          []string // the names of the recorded checks that run a command, or a plugin
	Asked                                  string   // the model that was asked for: it counts where Model is not recorded
	HarnessVersion, Settings               string
	Profile, TimeLimit, Permissions        string
	// Where the worker ran. Image is the image's name; see sameImage.
	Runner, Image, Network, Limits, Mounts, Caches, Machine string
	imageRan                                                string // the id of the image that the [runner]'s name led to then
	// MountsOpen: the content of a mounted folder or volume is not recorded.
	MountsOpen bool
	// RunnerRest are the runner's other settings, each as compact JSON; nil: not recorded.
	RunnerRest map[string]string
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
	if ran := util.Get(run, "agent", "model_id"); !strings.Contains(text(ran), " default (unrecorded)") { // an adapter's word for "not recorded"
		r.Model = condition(ran)
	}
	r.Asked = asked(run, util.ReadMap(filepath.Join(dir, "state.json")))
	r.HarnessVersion = condition(util.Get(run, "agent", "harness_version"))
	r.Settings = condition(util.Get(run, "agent", "settings"))
	if manifest, recorded := run["agent_configuration"]; recorded {
		r.Profile = "s:" + profile(util.MapOr(manifest))
	}
	r.TimeLimit = condition(util.Get(run, "constraints", "time_limit_seconds"))
	r.Permissions = condition(util.Get(run, "constraints", "authorized_operations"))
	if one, ok := util.Get(run, "constraints", "authorized_operations").([]any); ok && len(one) == 1 {
		r.Permissions = condition(one[0])
	}
	r.readRunner(run)
	r.Task = condition(util.Get(run, "task_prompt", "sha256"))
	r.Reporter = condition(run["reporter"])
	if checks, ok := util.ReadMap(filepath.Join(dir, "verify.json"))["checks"].([]any); ok {
		var lines []string
		for _, c := range util.Maps(checks) {
			lines = append(lines, util.Compact(util.M{"name": c["name"], "type": c["type"], "definition": c["definition"],
				"scope": c["scope"], "location": c["location"]}))
			if c["type"] != "file_exists" && c["type"] != "http" {
				r.CheckCommands = append(r.CheckCommands, util.OrStr(text(c["name"]), "(no name)"))
			}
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

// noModel: the attempt named no model, so the agent used its default.
const noModel = "s:(none: the agent's default)"

// asked is the model an attempt asked for, also of one that has no run.json; ""
// when that is not recorded.
func asked(run, state util.M) string {
	model, recorded := util.MapOr(run["agent"])["model_requested"]
	if !recorded {
		model, recorded = util.MapOr(util.Get(state, "execute", "requested"))["model"]
	}
	if model = condition(model); recorded && model == "" {
		return noModel
	}
	return model.(string)
}

// notSet is a setting that this kind of runner does not have.
const notSet = "s:(not set)"

// imageHex is an image given by its id, whole or by its start.
var imageHex = regexp.MustCompile(`^(?:sha256:([0-9a-f]+)|([0-9a-f]{12,64}))$`)

// imageTag ends the name of an image: "reg:5000/img" has none.
var imageTag = regexp.MustCompile(`:[^/:]*$`)

// volumeFlag is Docker's -v, also behind other short flags: -iv.
var volumeFlag = regexp.MustCompile(`^-[A-Za-z]*v`)

// readRunner reads where the worker ran: a [runner] or an environment profile.
func (r *Run) readRunner(run util.M) {
	starting := util.MapOr(run["starting_conditions"])
	r.Caches = condition(starting["cache_state"])
	if system := strings.Fields(text(starting["os"])); len(system) > 0 { // without the release: that is no other kind of machine
		r.Machine = "s:" + strings.Join(util.Uniq([]string{system[0], system[len(system)-1]}), " ")
	}
	runner := util.MapOr(run["runner"])
	kind, backend := text(runner["type"]), text(runner["backend"])
	if kind == "" && backend == "" {
		return
	}
	r.Runner, r.Network, r.Limits, r.Mounts = condition(kind), notSet, notSet, notSet
	own := []string{"type", "image"}
	report := util.MapOr(run["execution_environment"])
	image, _ := util.Get(report, "image", "id").(string)
	if kind == "" {
		// Its name says nothing about it: a renamed profile is no other one.
		own = []string{"backend", "id", "image", "network", "limits", "mounts"}
		r.Runner, r.Network = "s:"+backend+" environment", condition(runner["network"])
		r.Limits, r.Mounts = limits(runner["limits"]), mounts(runner, report)
	} else if given := listed(runner["mounts"]); set(given) { // [runner] mounts: only the paths are recorded
		own = append(own, "mounts")
		if list, ok := given.([]any); ok { // their order says nothing
			lines := []string{}
			for _, mount := range list {
				lines = append(lines, util.Compact(mount))
			}
			sort.Strings(lines)
			given = strings.Join(lines, ", ")
		}
		r.Mounts, r.MountsOpen = condition(given), true
	}
	for _, arg := range append(util.Strings(listed(runner["args"])), util.Strings(listed(runner["prefix"]))...) {
		flag, _, _ := strings.Cut(arg, "=")
		if util.Contains([]string{"--volume", "--mount", "--volumes-from", "--env-file"}, flag) || volumeFlag.MatchString(arg) {
			r.MountsOpen = true
		}
	}
	switch image = util.OrStr(image, text(runner["image"])); {
	case image != "":
		r.Image = condition(image)
	case runner["image"] != nil:
		r.Image = condition(runner["image"])
	default:
		r.Image = notSet
	}
	if kind == "docker" {
		if ran := util.ReadMap(filepath.Join(r.Dir, "runner.image.json")); text(ran["image"]) == text(runner["image"]) {
			r.imageRan = condition(ran["id"])
		}
	}
	r.RunnerRest = map[string]string{}
	for key, value := range runner {
		// false is the default of what docker and wrapper know; a plugin's default is its own.
		off := value == false && (kind == "docker" || kind == "wrapper")
		if value = listed(value); !util.Contains(own, key) && set(value) && !off {
			r.RunnerRest[key] = util.Compact(value)
		}
	}
}

// sameness is what two attempts' records say about one condition.
type sameness int

const (
	other sameness = iota
	mayBeSame
	same
)

// sameImage compares two attempts' images: by id when both ids are recorded,
// else by name. A digest is one image, whatever repository it was taken from. A
// name can be given to another image, and a tag, a digest and an id do not tell
// two images apart: then it is not known.
func sameImage(a, b Run) sameness {
	switch {
	case a.Image == "" || b.Image == "":
		return mayBeSame
	case a.Image == notSet || b.Image == notSet:
		return likely(a.Image == b.Image, same)
	}
	idA, idB := a.imageID(), b.imageID()
	switch {
	case idA != "" && idB != "": // the start of an id fits more than one
		if idA == idB && len(idA) == 64 {
			return same
		}
		return likely(strings.HasPrefix(idA, idB) || strings.HasPrefix(idB, idA), mayBeSame)
	case imageHex.MatchString(a.Image[2:]) || imageHex.MatchString(b.Image[2:]):
		return mayBeSame
	}
	repoA, tagA, digestA := reference(a.Image[2:])
	repoB, tagB, digestB := reference(b.Image[2:])
	switch {
	case digestA != "" && digestB != "":
		return likely(digestA == digestB, same)
	case digestA != "" || digestB != "":
		return likely(repoA == repoB, mayBeSame)
	}
	return likely(repoA == repoB && tagA == tagB, mayBeSame)
}

// imageID is the hex part of the id of the attempt's image, or its start; "" when only a name is known.
func (r Run) imageID() string {
	for _, id := range []string{r.imageRan, r.Image} {
		if len(id) > 2 {
			if m := imageHex.FindStringSubmatch(id[2:]); m != nil {
				return m[1] + m[2]
			}
		}
	}
	return ""
}

// reference splits an image's name as docker reads it: "node" is docker.io/library/node:latest.
func reference(name string) (repository, tag, digest string) {
	repository, digest, _ = strings.Cut(name, "@")
	tag = ":latest"
	if at := imageTag.FindStringIndex(repository); at != nil {
		repository, tag = repository[:at[0]], repository[at[0]:]
	}
	for _, usual := range []string{"index.docker.io/", "docker.io/", "library/"} {
		repository = strings.TrimPrefix(repository, usual)
	}
	return repository, tag, digest
}

// versions compares the harness versions of the two sides when some attempt
// recorded only a part of its own: agent by agent, unless the agents differ.
func versions(before, after []Run) sameness {
	harness := func(r Run) string { return r.Harness }
	if !sameShares(tally(before, harness), tally(after, harness), len(before), len(after)) {
		harness = func(Run) string { return "" }
	}
	whole := func(runs []Run) map[string][]string {
		out := map[string][]string{}
		for _, r := range runs {
			if r.HarnessVersion != "" && !r.VersionInPart() {
				out[harness(r)] = append(out[harness(r)], r.HarnessVersion)
			}
		}
		return out
	}
	b, a := whole(before), whole(after)
	for name := range b {
		if len(a[name]) > 0 && !slices.ContainsFunc(b[name], func(v string) bool { return slices.Contains(a[name], v) }) {
			return other // what is whole says it; the rest could only be alike if both sides had changed places meanwhile
		}
	}
	key := func(r Run) string {
		return strings.Join([]string{r.Harness, r.HarnessVersion, r.Image, r.imageRan}, "\x00")
	}
	return alikeAs(before, after, key, func(b, a Run) sameness {
		if harness(b) != harness(a) {
			return other
		}
		how := sameVersion(b, a)
		switch {
		case how == same && b.HarnessVersion == "":
			return mayBeSame // neither recorded one
		case how == mayBeSame && b.Harness == a.Harness && b.Image != notSet && sameImage(b, a) == same:
			return same // the same image has the same one
		}
		return how
	})
}

// sameVersion compares what two attempts recorded of the agent's version. ajx
// keeps only a part of the text while a key of an earlier attempt is missing:
// then another number tells two versions apart, and the same one says nothing.
func sameVersion(a, b Run) sameness {
	x, y := a.HarnessVersion, b.HarnessVersion
	switch {
	case x == "" || y == "" || !a.VersionInPart() && !b.VersionInPart():
		return likely(x == y, same)
	case strings.HasPrefix(x, "j:") || strings.HasPrefix(y, "j:"):
		return other
	}
	x, y = x[2:], y[2:]
	if held := func(text string) bool {
		return strings.HasPrefix(text, util.NotKept) || strings.HasSuffix(text, util.RestNotKept)
	}; !held(x) && !held(y) { // a value is hidden in one: what stands around it counts
		startX, endX := around(x)
		startY, endY := around(y)
		return likely((strings.HasPrefix(startX, startY) || strings.HasPrefix(startY, startX)) &&
			(strings.HasSuffix(endX, endY) || strings.HasSuffix(endY, endX)), mayBeSame)
	}
	numberX, knownX := versionNumber(x)
	numberY, knownY := versionNumber(y)
	return likely(!knownX || !knownY || numberX == numberY, mayBeSame)
}

// around is what a version says before its first and after its last hidden value; without one, both are all of it.
func around(text string) (start, end string) {
	parts := strings.Split(text, util.Redacted)
	return parts[0], parts[len(parts)-1]
}

// VersionInPart: the attempt recorded only a part of what the agent said of its version.
func (r Run) VersionInPart() bool {
	return strings.HasPrefix(r.HarnessVersion, "s:") && util.VersionInPart(r.HarnessVersion[2:])
}

// VersionNumbers are the agents of a side, each with the number of its version. Not the
// text: beside a partial version, a whole one of an older ajx can hold the value.
func VersionNumbers(runs []Run) string {
	out := []string{}
	for _, r := range runs {
		number := ""
		if strings.HasPrefix(r.HarnessVersion, "s:") {
			number, _ = versionNumber(r.HarnessVersion[2:])
		}
		out = append(out, Label(r.Harness)+" "+util.OrStr(number, "without a number"))
	}
	slices.Sort(out)
	return strings.Join(slices.Compact(out), ", ")
}

// versionNumber is the number in a recorded version, "" for none; not known when what is not kept can be it.
func versionNumber(text string) (number string, known bool) {
	if strings.HasPrefix(text, util.NotKept) {
		return "", false
	}
	before, _, hidden := strings.Cut(text, util.Redacted)
	if hidden { // the word that it ends in can be longer
		before = before[:strings.LastIndexAny(before, " \t")+1]
	}
	number = util.VersionNumber(before)
	return number, !hidden || number != ""
}

func likely(alike bool, how sameness) sameness {
	if alike {
		return how
	}
	return other
}

// pairUp: every attempt of one side can stand for one of the other side, in
// equal shares, when only attempts that match stand for each other. before and
// after say how many attempts of each kind a side has.
func pairUp(before, after []int, match func(b, a int) bool) bool {
	// Each side is counted len(other side) times, so that both are as long.
	left, open := make([]int, len(before)), make([]int, len(after))
	paired := make([][]int, len(before))
	for b, n := range before {
		left[b], paired[b] = n*total(after), make([]int, len(after))
	}
	for a, n := range after {
		open[a] = n * total(before)
	}
	for start := range left {
		for left[start] > 0 {
			// A way from start to an open place, also by moving pairs made before.
			fromA, fromB := make([]int, len(after)), make([]int, len(before))
			for a := range fromA {
				fromA[a] = -1
			}
			for b := range fromB {
				fromB[b] = -1
			}
			end := -1
			for queue := []int{start}; len(queue) > 0 && end < 0; queue = queue[1:] {
				b := queue[0]
				for a := 0; a < len(after) && end < 0; a++ {
					if fromA[a] >= 0 || !match(b, a) {
						continue
					}
					fromA[a] = b
					if open[a] > 0 {
						end = a
						break
					}
					for next := range paired {
						if next != start && fromB[next] < 0 && paired[next][a] > 0 {
							fromB[next] = a
							queue = append(queue, next)
						}
					}
				}
			}
			if end < 0 {
				return false
			}
			n := min(left[start], open[end])
			for b := fromA[end]; b != start; b = fromA[fromB[b]] {
				n = min(n, paired[b][fromB[b]])
			}
			left[start] -= n
			open[end] -= n
			for a := end; ; {
				b := fromA[a]
				paired[b][a] += n
				if b == start {
					break
				}
				a = fromB[b]
				paired[b][a] -= n
			}
		}
	}
	return true
}

func total(counts []int) (n int) {
	for _, c := range counts {
		n += c
	}
	return n
}

// kinds gives one run of each kind and how many there are of it.
func kinds(runs []Run, key func(Run) string) (one []Run, counts []int) {
	at := map[string]int{}
	for _, r := range runs {
		i, known := at[key(r)]
		if !known {
			i = len(one)
			at[key(r)], one, counts = i, append(one, r), append(counts, 0)
		}
		counts[i]++
	}
	return one, counts
}

// alikeAs tells how surely the sides are the same, by what as says of two attempts.
func alikeAs(before, after []Run, key func(Run) string, as func(b, a Run) sameness) sameness {
	b, countB := kinds(before, key)
	a, countA := kinds(after, key)
	for _, want := range []sameness{same, mayBeSame} {
		if pairUp(countB, countA, func(i, j int) bool { return as(b[i], a[j]) >= want }) {
			return want
		}
	}
	return other
}

// images compares the images of the two sides: what they show, and whether they
// are the same.
func images(before, after []Run) (show func(Run) string, how sameness) {
	key := func(r Run) string { return r.Image + "\x00" + r.imageRan }
	b, _ := kinds(before, key)
	a, _ := kinds(after, key)
	how = alikeAs(before, after, key, sameImage)
	nameOnly := func(r Run) bool { return r.Image != notSet && r.imageID() == "" }
	names := slices.ContainsFunc(b, nameOnly) || slices.ContainsFunc(a, nameOnly)
	return func(r Run) string {
		switch {
		case r.Image == "" || r.Image == notSet || r.imageRan == "" || r.imageRan == r.Image:
			return r.Image
		case names: // beside an image that only has a name: the name, and the id it had
			return r.Image + " = " + r.imageRan[2:]
		}
		return r.imageRan
	}, how
}

// set: an empty setting is none.
func set(v any) bool {
	switch t := v.(type) {
	case nil:
		return false
	case string:
		return t != ""
	case []any:
		return len(t) > 0
	case util.M:
		return len(t) > 0
	}
	return true
}

// listed is a runner's setting with a single text as the list it stands for.
func listed(v any) any {
	if s, ok := v.(string); ok && s != "" {
		return []any{s}
	}
	return v
}

func limits(v any) string {
	m, ok := v.(util.M)
	if !ok {
		return ""
	}
	parts := []string{}
	for _, key := range util.SortedKeys(m) {
		value := util.Compact(m[key])
		if f, ok := util.Num(m[key]); ok { // 1 and 1.0 are one limit
			value = strconv.FormatFloat(f, 'f', -1, 64)
		}
		parts = append(parts, key+" "+value)
	}
	return "s:" + util.OrStr(strings.Join(parts, ", "), "none")
}

// mounts are the folders given to a container, by content: the same folder in
// another checkout is the same mount. "" when the content is not recorded.
func mounts(runner, report util.M) string {
	seen, isList := report["mounts"].([]any)
	if !isList {
		if given, ok := runner["mounts"].([]any); ok && len(given) == 0 {
			return "s:none"
		}
		return ""
	}
	parts := []string{}
	for _, entry := range seen {
		m := util.MapOr(entry)
		if text(m["sha256"]) == "" {
			return ""
		}
		parts = append(parts, text(m["target"])+" "+text(m["access"])+" "+text(m["sha256"]))
	}
	sort.Strings(parts)
	return "s:" + util.OrStr(strings.Join(parts, ", "), "none")
}

// profile is the skills, plugins and hooks that ajx gave the worker, each with
// the digest of its content.
func profile(manifest util.M) string {
	if len(manifest) == 0 {
		return "no agent profile"
	}
	out := []string{}
	for _, kind := range []string{"skills", "plugins", "hooks"} {
		part := util.MapOr(manifest[kind])
		line := kind + " " + util.OrStr(text(part["mode"]), "unknown")
		for _, e := range util.Maps(part["entries"]) {
			line += " " + util.OrStr(text(e["name"]), text(e["id"])) + " " + util.OrStr(text(e["sha256"]), "(no digest)")
			for _, key := range []string{"enabled", "automatic_invocation", "user_invocable"} {
				if e[key] == false {
					line += " " + key + "=false"
				}
			}
		}
		out = append(out, line)
	}
	return strings.Join(out, "; ")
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

// HarnessVersion is not recorded for an agent in an image: the same image has the same one.
const HarnessVersion = "harness version"

// SkillsAndProfile: agent settings with another skill in them are not the same settings.
const SkillsAndProfile = "skills and agent profile"

// RunnerKind and Image are where the worker ran.
const (
	RunnerKind = "runner"
	Image      = "image"
	Mounts     = "mounted folders"
)

var conditions = []struct {
	what string
	get  func(Run) string
	open bool // an attempt that did not record it could have had any value
}{
	{"product", func(r Run) string { return r.Product }, false},
	{"harness", func(r Run) string { return r.Harness }, false},
	{HarnessVersion, func(r Run) string { return r.HarnessVersion }, false},
	{"model", func(r Run) string { return r.Model }, false},
	{"agent settings", func(r Run) string { return r.Settings }, false},
	{"tool permissions", func(r Run) string { return r.Permissions }, true},
	{SkillsAndProfile, func(r Run) string { return r.Profile }, true},
	{"time limit", func(r Run) string { return r.TimeLimit }, true},
	{RunnerKind, func(r Run) string { return r.Runner }, true},
	{Image, func(r Run) string { return r.Image }, true},
	{"network", func(r Run) string { return r.Network }, true},
	{"memory and other limits", func(r Run) string { return r.Limits }, true},
	{Mounts, func(r Run) string { return r.Mounts }, true},
	{"package caches", func(r Run) string { return r.Caches }, true},
	{"kind of machine ajx ran on", func(r Run) string { return r.Machine }, true},
	{"task text", func(r Run) string { return r.Task }, false},
	{"checks", func(r Run) string { return r.Checks }, false},
	{"reporter", func(r Run) string { return r.Reporter }, false},
	{AttemptsAtOnce, func(r Run) string { return r.AtOnce }, false},
}

// AttemptsAtOnce is the condition that decides whether times can be compared.
const AttemptsAtOnce = "attempts at once"

// NotCompared is what a compare never looks at, though it can change a result.
var NotCompared = []string{"the sign-in and its provider", "the spending limit", "the ajx version", "tool versions, system release, processors and memory of the machine",
	"variables of the shell that started ajx", "your own agent settings and MCP servers", "plugin code and settings that a plugin does not record", "what the command of a wrapper runner reaches",
	".git, caches, editor files, other trial files and ajx's own folders in the trial folder"}

// RunnerRest names the settings of a runner that differ between the sides.
// It gives no value: arguments can hold a secret. known is false when some run
// did not record its runner; other is true when a side has such settings.
func RunnerRest(before, after []Run) (differ []string, known, other bool) {
	names := map[string]bool{}
	for _, r := range append(append([]Run{}, before...), after...) {
		if r.RunnerRest == nil {
			return nil, false, true
		}
		for name := range r.RunnerRest {
			names[name] = true
		}
	}
	for _, name := range util.SortedKeys(names) {
		get := func(r Run) string { return r.RunnerRest[name] }
		if !sameShares(tally(before, get), tally(after, get), len(before), len(after)) {
			differ = append(differ, name)
		}
	}
	return differ, true, len(names) > 0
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
// other condition that some run did not record. A cut attempt recorded
// nothing about where it ran: that alone is no difference. The rest are the same, but a
// setting that no run has is in no list.
func Conditions(before, after []Run) (differ []Difference, unchecked, equal []string) {
	if len(before) == 0 || len(after) == 0 {
		return nil, nil, nil // a side without runs recorded nothing to compare
	}
	for _, c := range conditions {
		if c.what == AttemptsAtOnce {
			continue // about the times only: see below
		}
		get := c.get
		how := other
		if c.what == Image {
			get, how = images(before, after)
		} else if c.what == HarnessVersion && slices.ContainsFunc(append(slices.Clone(before), after...), Run.VersionInPart) {
			how = versions(before, after)
		}
		b, a := tally(before, get), tally(after, get)
		switch {
		case how == mayBeSame:
			unchecked = append(unchecked, c.what)
		case how == same:
			if b[notSet] < len(before) {
				equal = append(equal, c.what)
			}
		case c.what == Image:
			differ = append(differ, Difference{c.what, shown(b, len(before), false), shown(a, len(after), false)})
		case c.open && b[""]+a[""] > 0 && mayBeAlike(before, after, get):
			unchecked = append(unchecked, c.what)
		case !sameShares(b, a, len(before), len(after)):
			alike := strings.Join(shown(b, len(before), false), "\x00") == strings.Join(shown(a, len(after), false), "\x00")
			differ = append(differ, Difference{c.what, shown(b, len(before), alike), shown(a, len(after), alike)})
		case b[""] > 0: // some attempt, in the same share on both sides, did not record it
			unchecked = append(unchecked, c.what)
		case b[notSet] < len(before):
			equal = append(equal, c.what)
		}
	}
	if slices.Contains(unchecked, "model") {
		differ = askedModel(differ, before, after)
	}
	return atOnce(differ, unchecked, equal, before, after)
}

// AskedModel is the model that was asked for, where the one that ran is not recorded.
const AskedModel = "model asked for"

// askedModel compares the models that were asked for, of the attempts that did
// not record which one ran. One that does not say could have asked for any.
func askedModel(differ []Difference, before, after []Run) []Difference {
	unknown := func(runs []Run) []Run {
		return slices.DeleteFunc(slices.Clone(runs), func(r Run) bool { return r.Model != "" })
	}
	get := func(r Run) string { return r.Asked }
	before, after = unknown(before), unknown(after)
	if mayBeAlike(before, after, get) {
		return differ
	}
	return append(differ, Difference{AskedModel, shown(tally(before, get), len(before), false), shown(tally(after, get), len(after), false)})
}

// atOnce adds how many attempts ran at the same time, for the attempts that
// have a time. An attempt that does not record it (an older ajx made it) could
// have any number: the sides differ only when no number would make them alike.
func atOnce(differ []Difference, unchecked, equal []string, before, after []Run) ([]Difference, []string, []string) {
	get := func(r Run) string { return r.AtOnce }
	timed := func(runs []Run) []Run {
		var out []Run
		for _, r := range runs {
			if r.Elapsed != nil {
				out = append(out, r)
			}
		}
		if len(out) == 0 {
			return runs
		}
		return out
	}
	before, after = timed(before), timed(after)
	b, a := tally(before, get), tally(after, get)
	if !mayBeAlike(before, after, get) {
		return append(differ, Difference{AttemptsAtOnce, shown(b, len(before), false), shown(a, len(after), false)}), unchecked, equal
	}
	if b[""]+a[""] > 0 {
		return differ, append(unchecked, AttemptsAtOnce), equal
	}
	return differ, unchecked, append(equal, AttemptsAtOnce)
}

// mayBeAlike: the attempts that recorded none ("") could have had values that
// make the sides alike. One attempt may stand for parts of several here: that
// says "not known" too often, never "different".
func mayBeAlike(before, after []Run, get func(Run) string) bool {
	b, countB := kinds(before, get)
	a, countA := kinds(after, get)
	return pairUp(countB, countA, func(i, j int) bool {
		x, y := get(b[i]), get(a[j])
		return x == "" || y == "" || x == y
	})
}

// sameShares: each value was recorded by the same share of attempts on both sides.
func sameShares(before, after map[string]int, runsBefore, runsAfter int) bool {
	same := len(before) == len(after)
	for v, n := range before {
		same = same && n*runsAfter == after[v]*runsBefore
	}
	return same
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
