// Package reportui ports lib/ajx/report_ui.py: offline HTML views of the same
// asks, narrative and recorded event evidence.
//
// Values are JSON-shaped (util.M, []any, ...). Python's str() of a value is
// pyfmt.Str, so a float stays 2.0 and a list keeps its Python spelling.
// Dictionaries iterate in sorted key order (Go maps keep no insertion order).
package reportui

import (
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"

	ajx "github.com/royosherove/ajx"
	"github.com/royosherove/ajx/internal/envcheck"
	"github.com/royosherove/ajx/internal/evidence"
	"github.com/royosherove/ajx/internal/mdlite"
	"github.com/royosherove/ajx/internal/measure"
	"github.com/royosherove/ajx/internal/render/pyfmt"
	"github.com/royosherove/ajx/internal/res"
	"github.com/royosherove/ajx/internal/spec"
	"github.com/royosherove/ajx/internal/util"
)

type M = util.M

// LabelNames is the vocabulary order (references/vocabulary.md).
var LabelNames = []string{"Wall", "Roadblock", "Detour", "Wait", "Dead End", "Fork", "Wrong Turn",
	"Misdirection", "Blind Spot", "Gate", "Trust Decision", "Cost", "Delight"}

// Labels maps a label to [icon, tone]. Labels are observations, not severity scores.
var Labels = map[string][2]string{
	"Wall": {"🧱", "bad"}, "Roadblock": {"🚧", "bad"}, "Detour": {"↩️", "warn"},
	"Wait": {"⏳", "warn"}, "Dead End": {"🚫", "bad"}, "Fork": {"🔀", "warn"},
	"Wrong Turn": {"❓", "warn"}, "Misdirection": {"🔴", "bad"}, "Blind Spot": {"👁️", "warn"},
	"Gate": {"🚪", "warn"}, "Trust Decision": {"🧭", "info"}, "Cost": {"💸", "info"},
	"Delight": {"✅", "good"},
}

// StatusNames is the Python STATUSES order.
var StatusNames = []string{"verified_defect", "observed_friction", "untested_risk", "feature_request",
	"succeeded", "partial", "failed", "not_run", "worker_failed", "check_cut"}

// Statuses maps an evidence or verification status to [text, tone].
var Statuses = map[string][2]string{
	"verified_defect": {"Verified defect", "bad"}, "observed_friction": {"Observed friction", "warn"},
	"untested_risk": {"Untested risk", "info"}, "feature_request": {"Feature request", "info"},
	"succeeded": {"Verified success", "good"}, "partial": {"Partially verified", "warn"},
	"failed": {"Verification failed", "bad"}, "not_run": {"Not verified", "warn"},
	"worker_failed": {"Not verified: the worker failed", "warn"}, "check_cut": {"Not verified: the last check has not finished", "warn"},
}

// ExtensionHeadings are the extension-state table headings.
var ExtensionHeadings = []string{"Category / entry", "Version / content hash", "Installed", "Discoverable", "Enabled",
	"Loaded into context", "Invoked / executed"}

// ConsistencyKeys is the order render.matrix_report builds its consistency record in.
var ConsistencyKeys = []string{"prompt_sha256", "product_versions", "harness_versions", "environment_profiles",
	"environment_backends", "agent_configuration_profiles", "wall_clock_comparable", "attempts_at_once", "configuration_note",
	"token_note", "cost_note"}

var eventID = regexp.MustCompile(`^E-` + pyfmt.Digit + `{3,}$`)

// IsEventID is EVENT_ID.fullmatch for a string value.
func IsEventID(v any) bool {
	s, ok := v.(string)
	return ok && eventID.MatchString(s)
}

// ---------------------------------------------------------------- primitives

// Esc is html.escape(str(value if value is not None else ""), quote=True).
func Esc(v any) string {
	if v == nil {
		return ""
	}
	return pyfmt.Escape(pyfmt.Str(v), true)
}

// Number formats a count or measurement; None is "Unavailable".
func Number(v any) string {
	switch t := v.(type) {
	case nil:
		return "Unavailable"
	case bool:
		if t {
			return "1"
		}
		return "0"
	case float64:
		return pyfmt.FormatG(t, 6, true)
	case float32:
		return pyfmt.FormatG(float64(t), 6, true)
	}
	if pyfmt.IsInt(v) {
		return pyfmt.Commas(pyfmt.Str(v))
	}
	return pyfmt.Str(v)
}

// Duration is "1m 05s" from 60 seconds up, else "<g>s"; None is "Unavailable".
func Duration(v any) string {
	if v == nil {
		return "Unavailable"
	}
	f, ok := pyfmt.Number(v)
	if !ok {
		return pyfmt.Str(v)
	}
	if f >= 60 {
		return fmt.Sprintf("%sm %02ds", pyfmt.IntStr(pyfmt.FloorDiv(f, 60)), int64(pyfmt.Mod(f, 60)))
	}
	return pyfmt.FormatG(f, 6, false) + "s"
}

// Badge is a status pill.
func Badge(text, tone string) string {
	return `<span class="badge ` + Esc(tone) + `">` + Esc(text) + `</span>`
}

// Verdict is the badge for a verified outcome. Checks that hit credential
// errors measured ajx's access: neither a pass nor a failure is shown for them.
func Verdict(outcome any, authErrors bool) string {
	if authErrors {
		return Badge("Not verified: credential errors", "warn")
	}
	return Status(outcome)
}

// InDoubt is what stands beside a verdict when n of its checks have a note that
// makes their answer doubtful; "" for none.
func InDoubt(n int) string {
	if n == 0 {
		return ""
	}
	return " " + Badge(fmt.Sprintf("%d check(s) in doubt", n), "warn")
}

// Status is the badge for an evidence or verification status.
func Status(v any) string {
	if s, ok := v.(string); ok {
		if st, known := Statuses[s]; known {
			return Badge(st[0], st[1])
		}
	}
	if !util.Truthy(v) {
		return Badge("Unknown", "")
	}
	return Badge(pyfmt.Str(v), "")
}

// LabelBadges is report_ui.labels(): a badge per known label.
func LabelBadges(names []any) string {
	var b strings.Builder
	for _, n := range names {
		name, ok := n.(string)
		if !ok {
			continue
		}
		if l, known := Labels[name]; known {
			b.WriteString(Badge(l[0]+" "+name, l[1]))
		}
	}
	return b.String()
}

func uniqueStrings(refs []any) []string {
	seen := map[string]bool{}
	var out []string
	for _, r := range refs {
		s, ok := r.(string)
		if ok && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

// EventLinks links valid event ids (E-001...) to the journey page.
func EventLinks(refs any, prefix string) string {
	var parts []string
	for _, ref := range uniqueStrings(util.List(refs)) {
		if eventID.MatchString(ref) {
			parts = append(parts, `<a class="mono" href="`+Esc(prefix)+`#`+ref+`">`+ref+`</a>`)
		}
	}
	return strings.Join(parts, " ")
}

// Page wraps a body in the report shell (offline CSS/JS from the skill assets).
func Page(title, body, subtitle, view string, example bool) string {
	css := res.MustText("assets/report.css")
	js := res.MustText("assets/report.js")
	type link struct{ href, label, key string }
	nav := []link{{"report.html", "Product asks", "report"}, {"pretty-journey.html", "Agent journey", "journey"},
		{"../../index.html", "Compare runs", "matrix"}, {"asks.md", "Markdown asks", "markdown"},
		{"run.json", "Run data", "data"}}
	brand := "../../index.html"
	if view == "matrix" {
		nav = []link{{"index.html", "Compare runs", "matrix"}, {"matrix.md", "Markdown", "markdown"},
			{"matrix.json", "Data", "data"}}
		brand = "index.html"
	}
	var navHTML strings.Builder
	for _, l := range nav {
		navHTML.WriteString(`<a href="` + l.href + `"`)
		if l.key == view {
			navHTML.WriteString(` aria-current="page"`)
		}
		navHTML.WriteString(`>` + l.label + `</a>`)
	}
	demo := ""
	generated := "Generated " + util.Now()
	if example {
		demo = `<div class="example"><strong>Fictional example.</strong> All events, versions, costs, and ` +
			`outcomes below are synthetic. This is a report demonstration, not a product or agent benchmark.</div>`
		generated = "Synthetic example"
	}
	return `<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<meta http-equiv="Content-Security-Policy" content="default-src 'none'; style-src 'unsafe-inline'; script-src 'unsafe-inline'; img-src data:; base-uri 'none'; form-action 'none'">
<title>` + Esc(title) + `</title><style>` + css + `</style></head><body>
<a class="skip" href="#content">Skip to report</a>
<aside class="rail"><a class="brand" href="` + brand + `">AJX<small>Agent Journey Experience</small></a>
<nav aria-label="Report views">` + navHTML.String() + `</nav><p class="rail-note">Follow an ask to its evidence.<br>Measured costs are facts. Estimated savings are guesses.</p></aside>
<main id="content"><header class="page-head"><h1>` + Esc(title) + `</h1><p class="subtitle">` + Esc(subtitle) + `</p></header>
` + demo + body + `
<footer class="page-footer">AJX ` + ajx.Version + `. ` + Esc(generated) + `. Recorded costs describe the observed run.
Provider prices are estimates. Estimated savings are guesses, not measurements. A missing measurement is not filled in.
This report opens offline and makes no network requests.</footer></main><script>` + js + `</script></body></html>`
}

// ---------------------------------------------------------------- values

func rec(v any) M {
	if m, ok := v.(M); ok && m != nil {
		return m
	}
	return M{}
}

// getd is dict.get(key, default): the default only when the key is absent.
func getd(m M, key string, def any) any {
	if v, ok := m[key]; ok {
		return v
	}
	return def
}

// Value is report_ui._value: "unknown" for None/"", sorted JSON for
// containers and booleans, str() otherwise.
func Value(v any) string {
	if v == nil {
		return "unknown"
	}
	if s, ok := v.(string); ok {
		if s == "" {
			return "unknown"
		}
		return s
	}
	switch v.(type) {
	case bool, M, []any, map[string]string, []string, []M:
		return pyfmt.Dumps(v, pyfmt.DumpOpts{})
	}
	return pyfmt.Str(v)
}

// Plain is report_ui.plain: a recorded value as reading text. Lists are
// joined with ", " ("none" when empty), booleans are yes/no, None and "" are
// "unknown" and mappings are sorted JSON.
func Plain(v any) string {
	switch t := v.(type) {
	case bool:
		if t {
			return "yes"
		}
		return "no"
	case []any:
		if len(t) == 0 {
			return "none"
		}
		items := make([]string, len(t))
		for i, item := range t {
			items[i] = Plain(item)
		}
		return strings.Join(items, ", ")
	case []string, []M:
		return Plain(util.List(v))
	}
	return Value(v)
}

func profileName(r M) any { return util.Or(r["profile_id"], r["id"], r["name"]) }

func profileLabel(r M) string {
	actual, declared := profileName(r), r["declared_profile_id"]
	if util.Truthy(actual) {
		if util.Truthy(declared) && !pyfmt.Equal(actual, declared) {
			return pyfmt.Str(actual) + " (declared: " + pyfmt.Str(declared) + ")"
		}
		return pyfmt.Str(actual)
	}
	declared = util.Or(declared, profileName(rec(r["plan"])))
	if util.Truthy(declared) {
		return pyfmt.Str(declared) + " (declared only)"
	}
	return "unknown"
}

func isContainer(v any) bool {
	switch v.(type) {
	case M, []any, []string, []M:
		return true
	}
	return false
}

// ExtensionEntries accepts named selections and resolved entries without inferring their states.
func ExtensionEntries(configuration M, kind string) []M {
	section := configuration[kind]
	var entries any = []any{}
	if s, ok := section.(M); ok {
		for _, key := range []string{"entries", "items", "selected", "enabled"} {
			if isContainer(s[key]) {
				entries = s[key]
				break
			}
		}
	} else if l := util.List(section); l != nil {
		entries = l
	}
	var out []M
	if d, ok := entries.(M); ok {
		for _, name := range pyfmt.Keys(d) {
			entry := util.Copy(rec(d[name]))
			entry["name"] = name
			out = append(out, entry)
		}
		return out
	}
	for _, e := range util.List(entries) {
		if m, ok := e.(M); ok {
			out = append(out, m)
		} else {
			out = append(out, M{"name": pyfmt.Str(e)})
		}
	}
	return out
}

// ExtensionSummary is "<mode>; <names>" for skills, plugins or hooks.
func ExtensionSummary(configuration M, kind string) string {
	section := rec(configuration[kind])
	mode := getd(section, "mode", configuration[kind+"_mode"])
	var entries []any
	selected := false
	for _, key := range []string{"selected", "enabled"} {
		if l, ok := section[key].([]any); ok {
			entries, selected = l, true
			break
		}
	}
	if !selected {
		for _, e := range ExtensionEntries(configuration, kind) {
			entries = append(entries, e)
		}
	}
	var names []string
	for _, e := range entries {
		if m, ok := e.(M); ok {
			names = append(names, Value(util.Or(m["name"], m["id"])))
		} else {
			names = append(names, pyfmt.Str(e))
		}
	}
	out := Value(mode)
	if len(names) > 0 {
		return out + "; " + strings.Join(names, ", ")
	}
	if pyfmt.Equal(mode, "selected") || pyfmt.Equal(mode, "snapshot") {
		return out + "; selection unknown"
	}
	return out
}

// CleanupStatus is the recorded environment cleanup status ("unknown" when absent).
func CleanupStatus(cleanup any) string {
	if m, ok := cleanup.(M); ok {
		return Value(m["status"])
	}
	return Value(cleanup)
}

// noEnvironment is true when the run worked in a plain local folder: no
// environment record, no cleanup record, the local runner.
func noEnvironment(run M) bool {
	environment, isRecord := run["execution_environment"].(M)
	return run["environment_cleanup"] == nil && (run["execution_environment"] == nil || isRecord && len(environment) == 0) &&
		pyfmt.Equal(rec(run["runner"])["type"], "local")
}

// RunCleanupStatus is the cleanup status of a run; a run in a plain local
// folder has nothing to release.
func RunCleanupStatus(run M) string {
	if noEnvironment(run) {
		return "not needed"
	}
	return CleanupStatus(run["environment_cleanup"])
}

// CleanupProblem reports whether environment cleanup is not confirmed.
func CleanupProblem(cleanup any) bool {
	r := rec(cleanup)
	switch strings.ToLower(CleanupStatus(cleanup)) {
	case "failed", "error", "auth_errors", "skipped", "not_run", "not run", "timeout", "timed_out", "partial":
		return true
	}
	if r["ok"] == false || r["confirmed"] == false || util.Truthy(r["errors"]) {
		return true
	}
	failed := r["failed"]
	if b, ok := failed.(bool); ok {
		return b
	}
	f, ok := util.Num(failed)
	return ok && f > 0
}

// ConfigurationValues are the (label, value) pairs describing a run's
// environment and agent configuration.
func ConfigurationValues(run M) [][2]string {
	environment := rec(run["execution_environment"])
	configuration := rec(run["agent_configuration"])
	backend := ""
	if b := environment["backend"]; b != nil {
		backend = Value(b) + " (reported)"
	} else if pb := rec(environment["plan"])["backend"]; pb != nil {
		backend = Value(pb) + " (declared only)"
	} else if t := rec(run["runner"])["type"]; util.Truthy(t) {
		backend = pyfmt.Str(t) + " (legacy runner; capabilities unknown)"
	}
	if backend == "" {
		backend = "unknown"
	}
	return [][2]string{
		{"Environment profile", profileLabel(environment)},
		{"Backend", backend},
		{"Agent profile", profileLabel(configuration)},
		{"Skills mode / selection (declared)", ExtensionSummary(configuration, "skills")},
		{"Plugins mode / selection (declared)", ExtensionSummary(configuration, "plugins")},
		{"Hooks mode / selection (declared)", ExtensionSummary(configuration, "hooks")},
		{"Environment cleanup", RunCleanupStatus(run)},
	}
}

// ConfigurationValue returns the value of ConfigurationValues(run)[i].
func ConfigurationValue(run M, i int) string { return ConfigurationValues(run)[i][1] }

// ProfileLimitations are the limitations recorded by the environment, its
// plan, the agent configuration, its extensions and the environment cleanup.
func ProfileLimitations(run M) []string {
	environment := rec(run["execution_environment"])
	configuration := rec(run["agent_configuration"])
	type source struct {
		label  string
		record M
	}
	sources := []source{{"execution environment", environment}, {"environment plan", rec(environment["plan"])},
		{"agent configuration", configuration}, {"environment cleanup", rec(run["environment_cleanup"])}}
	for _, kind := range []string{"skills", "plugins", "hooks"} {
		sources = append(sources, source{kind, rec(configuration[kind])})
	}
	var notes []string
	seen := map[string]bool{}
	add := func(n string) {
		if !seen[n] {
			seen[n] = true
			notes = append(notes, n)
		}
	}
	for _, s := range sources {
		lim := s.record["limitations"]
		var items []any
		if l, ok := lim.([]any); ok {
			items = l
		} else if util.Truthy(lim) {
			items = []any{lim}
		}
		for _, note := range items {
			add(s.label + ": " + Value(note))
		}
	}
	if len(environment) > 0 && !util.Truthy(environment["capabilities"]) {
		add("execution environment: capability coverage unknown")
	}
	return notes
}

var profileArtifactLinks = [][3]string{{"environment", "environment.json", "Environment evidence"},
	{"agent_configuration", "agent-configuration.json", "Agent configuration manifest"}}

// ProfileLinks links the run's known local profile artifacts (never manifest strings).
func ProfileLinks(run M, prefix string) string {
	artifacts := rec(run["artifacts"])
	var parts []string
	for _, a := range profileArtifactLinks {
		if pyfmt.Equal(artifacts[a[0]], a[1]) {
			parts = append(parts, `<a href="`+Esc(prefix+a[1])+`">`+a[2]+`</a>`)
		}
	}
	return strings.Join(parts, " ")
}

// NotRecorded is the one phrase for a value that has no record.
const NotRecorded = "Not recorded"

// splitUnknown gives the recorded (label, value) pairs, and the labels whose
// value is unknown: those are named once, together.
func splitUnknown(values [][2]string) (known [][2]string, unknown []string) {
	for _, v := range values {
		if v[1] == "unknown" {
			unknown = append(unknown, v[0])
		} else {
			known = append(known, v)
		}
	}
	return known, unknown
}

// usageNote is the usage status worth showing beside a missing token count:
// nothing when it only says "unavailable".
func usageNote(status any) any {
	if !util.Truthy(status) || strings.ToLower(pyfmt.Str(status)) == "unavailable" {
		return ""
	}
	return status
}

// durationOr and numberOr format a recorded value, and give missing for nil.
func durationOr(v any, missing string) string {
	if v == nil {
		return missing
	}
	return Duration(v)
}

func numberOr(v any, missing string) string {
	if v == nil {
		return missing
	}
	return Number(v)
}

// pairOr is "3 / 1"; a dash for the one part with no record; missing when
// neither was recorded.
func pairOr(first, second any, missing string) string {
	if first == nil && second == nil {
		return missing
	}
	return numberOr(first, "—") + " / " + numberOr(second, "—")
}

// ConfigurationOverview is the one-line configuration summary.
func ConfigurationOverview(run M) string {
	known, unknown := splitUnknown(ConfigurationValues(run)[:4])
	parts := make([]string, 0, 4)
	for _, v := range known {
		parts = append(parts, v[0]+": "+v[1])
	}
	if len(unknown) > 0 {
		parts = append(parts, NotRecorded+": "+strings.Join(unknown, ", "))
	}
	return `<p class="small">` + Esc(strings.Join(parts, " · ")) + `. <a href="#configuration">Configuration and coverage</a></p>`
}

// CapabilityRows are (name, declared, enforcement, observed, detail) rows.
func CapabilityRows(record M, scope string) [][5]string {
	type item struct {
		name  string
		value any
	}
	var items []item
	switch c := record["capabilities"].(type) {
	case M:
		for _, k := range pyfmt.Keys(c) {
			items = append(items, item{k, c[k]})
		}
	case []any:
		for _, e := range c {
			if m, ok := e.(M); ok {
				items = append(items, item{pyfmt.Str(util.Or(m["name"], m["id"], "unnamed")), m})
			} else {
				items = append(items, item{pyfmt.Str(e), nil})
			}
		}
	default:
		return nil
	}
	var rows [][5]string
	for _, it := range items {
		entry := rec(it.value)
		enforcement := getd(entry, "enforcement", getd(entry, "state", entry["status"]))
		if s, ok := it.value.(string); ok && len(entry) == 0 {
			enforcement = s
		}
		e, _ := enforcement.(string)
		switch e {
		case "enforced", "observed-only", "observed_only", "unsupported", "unknown", "declared":
		default:
			e = "unknown"
		}
		rows = append(rows, [5]string{scope + ": " + it.name, Value(entry["declared"]),
			strings.ReplaceAll(e, "_", "-"), Value(getd(entry, "observed", entry["observations"])), Value(it.value)})
	}
	return rows
}

// ExtensionStateRows are the per-entry extension states (missing states stay unknown).
func ExtensionStateRows(configuration M) [][]string {
	var rows [][]string
	for _, kind := range []string{"skills", "plugins", "hooks", "uncontrolled_sources"} {
		for _, entry := range ExtensionEntries(configuration, kind) {
			states := rec(entry["states"])
			stateValue := func(keys ...string) string {
				for _, key := range keys {
					if v, ok := states[key]; ok {
						return Value(v)
					}
					if v, ok := entry[key]; ok {
						return Value(v)
					}
				}
				return "unknown"
			}
			identity := Value(util.Or(entry["name"], entry["id"]))
			revision := util.Or(entry["content_hash"], entry["content_sha256"], entry["sha256"], entry["hash"])
			rows = append(rows, []string{strings.ReplaceAll(kind, "_", " ") + ": " + identity,
				Value(entry["version"]) + " / " + Value(revision),
				stateValue("installed"), stateValue("discoverable"), stateValue("enabled"),
				stateValue("loaded_into_context", "loaded"), stateValue("invoked", "executed")})
		}
	}
	return rows
}

// ProfileCoverage is the one-line capability coverage description.
func ProfileCoverage(run M) string {
	rows := CapabilityRows(rec(run["execution_environment"]), "Environment")
	rows = append(rows, CapabilityRows(rec(run["agent_configuration"]), "Agent adapter")...)
	var out []string
	for _, r := range rows {
		name, declared, enforcement, observed, detail := r[0], r[1], r[2], r[3], r[4]
		d := name + ": declared: " + declared + "; enforcement: " + enforcement + "; observed: " + observed
		if declared == "unknown" && enforcement == "unknown" && observed == "unknown" && detail != "unknown" {
			d = name + ": reported: " + detail + "; enforcement: unknown; observed: unknown"
		}
		out = append(out, d)
	}
	if len(out) == 0 {
		return "Capability coverage unknown"
	}
	return strings.Join(out, "; ")
}

func tableHTML(headings []string, rows [][]string) string {
	var b strings.Builder
	b.WriteString(`<div class="table-wrap"><table><thead><tr>`)
	for _, h := range headings {
		b.WriteString(`<th scope="col">` + h + `</th>`)
	}
	b.WriteString("</tr></thead><tbody>")
	for _, row := range rows {
		b.WriteString("<tr>")
		for _, v := range row {
			b.WriteString("<td>" + Esc(v) + "</td>")
		}
		b.WriteString("</tr>")
	}
	b.WriteString("</tbody></table></div>")
	return b.String()
}

// ConfigurationSection is the "Execution environment and agent configuration" section.
func ConfigurationSection(run M) string {
	environment := rec(run["execution_environment"])
	configuration := rec(run["agent_configuration"])
	var b strings.Builder
	b.WriteString(`<section class="section" id="configuration"><h2>Execution environment and agent configuration</h2>`)
	b.WriteString(`<div class="panel"><dl class="detail-grid">`)
	// Cleanup has a badge of its own further down, so an unknown cleanup is not named in the shared line too.
	values := ConfigurationValues(run)
	known, unknown := splitUnknown(values[:6])
	if values[6][1] != "unknown" {
		known = append(known, values[6])
	}
	for _, v := range known {
		b.WriteString(`<div><dt>` + Esc(v[0]) + `</dt><dd>` + Esc(v[1]) + `</dd></div>`)
	}
	b.WriteString("</dl>")
	if len(unknown) > 0 {
		b.WriteString(`<p class="small muted">` + NotRecorded + ` for this run: ` + Esc(strings.Join(unknown, ", ")) + `.</p>`)
	}
	b.WriteString(`<p class="small">Declared means the setting was asked for. Enforced means a control for it was reported. ` +
		`Observed means a recorded check or telemetry showed it. What has no evidence stays unknown. ` +
		`A private HOME or isolated harness configuration is not a filesystem sandbox.</p>`)
	b.WriteString(`<div class="links">` + ProfileLinks(run, "") + `<a href="run.json">Complete run evidence</a></div></div>`)
	capabilities := CapabilityRows(environment, "Environment")
	capabilities = append(capabilities, CapabilityRows(configuration, "Agent adapter")...)
	b.WriteString(`<h3>What could be enforced and observed</h3>`)
	if len(capabilities) > 0 {
		rows := make([][]string, len(capabilities))
		for i, r := range capabilities {
			rows[i] = r[:]
		}
		b.WriteString(tableHTML([]string{"Capability", "Declared", "Enforcement", "Observed", "Recorded detail / scope"}, rows))
	} else {
		b.WriteString(`<p class="muted">Unknown: no capability report was recorded.</p>`)
	}
	b.WriteString(`<h3>Skills, plugins, hooks and other sources</h3><p class="small">A selection or enabled state does not prove use. ` +
		`Installed, discoverable, and enabled are recorded configuration states. Loaded into context and ` +
		`invoked / executed require their own telemetry; missing states remain unknown, not false.</p>`)
	if states := ExtensionStateRows(configuration); len(states) > 0 {
		b.WriteString(tableHTML(ExtensionHeadings, states))
	} else {
		b.WriteString(`<p class="muted">No extension entries recorded. Loaded / invoked telemetry is unknown.</p>`)
	}
	if notes := ProfileLimitations(run); len(notes) > 0 {
		b.WriteString(`<h3>Profile limitations</h3><ul>`)
		for _, n := range notes {
			b.WriteString("<li>" + Esc(n) + "</li>")
		}
		b.WriteString("</ul>")
	}
	cleanup := run["environment_cleanup"]
	tone := ""
	if CleanupProblem(cleanup) {
		tone = "bad"
	}
	b.WriteString(`<h3>Environment cleanup</h3>` + Badge(RunCleanupStatus(run), tone))
	if cleanup != nil {
		b.WriteString(`<pre>` + Esc(pyfmt.Dumps(cleanup, pyfmt.DumpOpts{Indent: 2, Ordered: true})) + `</pre>`)
	} else if noEnvironment(run) {
		b.WriteString(`<p class="small">No environment was recorded for this run and its recorded runner is local, a plain local folder, so AJX had nothing to release.</p>`)
	}
	b.WriteString(`<p class="small">Environment release is separate from task teardown and task verification.</p></section>`)
	return b.String()
}

// EnvironmentCleanupNotice warns when environment cleanup is not confirmed.
func EnvironmentCleanupNotice(run M, prefix string) string {
	if !CleanupProblem(run["environment_cleanup"]) {
		return ""
	}
	return `<div class="notice bad"><strong>Environment cleanup not confirmed.</strong> ` +
		Esc(CleanupStatus(run["environment_cleanup"])) + `. Owned resources may still exist. ` +
		`<a href="` + Esc(prefix) + `run.json">Inspect environment cleanup</a>.</div>`
}

// SimulatedNotice is shown first on a run page: a harness that calls no model
// reports the model "simulated" and says so in a limitation that starts with
// "Simulated".
func SimulatedNotice(run M) string {
	if !pyfmt.Equal(rec(run["agent"])["model_id"], "simulated") {
		return ""
	}
	var notes []string
	for _, n := range util.List(run["limitations"]) {
		if s, ok := n.(string); ok && strings.HasPrefix(s, "Simulated") {
			notes = append(notes, s)
		}
	}
	if len(notes) == 0 {
		return ""
	}
	return `<div class="notice"><strong>Simulated run.</strong> ` + Esc(strings.Join(notes, " ")) + `</div>`
}

func handNotice(teardown any) string {
	note := envcheck.NotRun(rec(teardown))
	if note == "" {
		return ""
	}
	return `<div class="notice warn"><strong>Cleaned up by hand:</strong> ` + Esc(note) + `.</div>`
}

// ReviewNotice names a simulated run and warns about an incomplete review, failed extraction or unconfirmed cleanup.
func ReviewNotice(run, data M) string {
	var b strings.Builder
	b.WriteString(SimulatedNotice(run) + changedNotice(run["changed_since_this_run"]) + projectNotice(run["project_folder"]))
	stages := rec(run["stages"])
	told := run["journey_provenance"] != nil && !pyfmt.Equal(run["journey_provenance"], "unavailable")
	if (stages["narrate"] == "error" || stages["narrate"] == "interrupted") && told {
		b.WriteString(`<div class="notice bad"><strong>The last try to tell the journey did not end well.</strong> ` +
			`The journey shown is the one of before.</div>`)
	}
	if pyfmt.Equal(run["review_status"], "incomplete") && !(told && pyfmt.Equal(data["extraction_status"], "ok")) {
		b.WriteString(`<div class="notice bad"><strong>Review incomplete.</strong> The journey or extraction is missing. ` +
			`The number of asks cannot establish a clean result.</div>`)
	}
	if !pyfmt.Equal(data["extraction_status"], "ok") {
		b.WriteString(`<div class="notice bad"><strong>Extraction did not complete.</strong> ` +
			Esc(util.Or(data["extraction_status"], "No extraction recorded")) +
			`. Regenerate extraction before using this register to prioritize fixes.</div>`)
	} else if util.Truthy(data["later_extraction"]) {
		b.WriteString(`<div class="notice bad"><strong>The last extraction did not end well.</strong> ` +
			`The asks shown are those of an earlier extraction.</div>`)
	}
	switch util.S(rec(util.Or(run["teardown"], M{}))["status"]) {
	case "failed", "auth_errors", "skipped", "unfinished":
		b.WriteString(`<div class="notice bad"><strong>Cleanup not confirmed.</strong> Resources may still exist. ` +
			`Inspect this run’s <a href="teardown.json">teardown record</a>.</div>`)
	default:
		b.WriteString(handNotice(run["teardown"]))
	}
	return b.String() + EnvironmentCleanupNotice(run, "")
}

// ChangedSince and ChangedSinceHelp frame the files that changed after the
// attempts of a report were made.
const (
	ChangedSince     = "Changed since these runs:"
	ChangedSinceHelp = "A result from before that change is not about today's files, and the worker or a check may depend on it. To check today's files and settings, run in a new output directory."
)

// projectNotice says what changed in the person's own folder during the attempt, or that ajx could not look.
func projectNotice(record any) string {
	note, now := commandShown(spec.ProjectNote(record, false)), spec.KeptNow(record)
	if len(now.Lines) == 0 {
		if note == "" {
			return ""
		}
		return `<div class="notice">` + note + `</div>`
	}
	var steps strings.Builder
	for _, line := range now.Lines {
		shown := commandShown(line)
		if words, own := strings.CutSuffix(line, " `"+now.Command+"`."); own && now.Command != "" {
			shown = commandShown(words) + `<div class="command"><code>` + Esc(now.Command) + `</code><button type="button" class="copy">Copy</button></div>`
		}
		steps.WriteString("<li>" + shown + "</li>")
	}
	return `<div class="notice bad"><strong>Your own files changed during this attempt</strong><ol>` + steps.String() + `</ol><p class="small">` + note + `</p></div>`
}

var codeInText = regexp.MustCompile("`([^`]*)`([ .,:]|$)")

func commandShown(note string) string {
	if strings.Count(note, "`") != 2*len(codeInText.FindAllString(note, -1)) { // a path can hold one itself: then the words stay as they are
		return Esc(note)
	}
	return codeInText.ReplaceAllString(Esc(note), "<code>$1</code>$2")
}

func changedNotice(files any) string {
	if !util.Truthy(files) {
		return ""
	}
	if text := util.S(files); strings.HasPrefix(text, spec.NotKnown) {
		return `<div class="notice bad">` + Esc(text) + `</div>`
	}
	return `<div class="notice bad"><strong>` + ChangedSince + `</strong> ` + Esc(files) + `. ` + ChangedSinceHelp + `</div>`
}

// EmptyRegister explains an empty ask register.
func EmptyRegister(data M) string {
	text := "No asks returned, but no-obstacles-observed was not confirmed. Review the extraction."
	if !pyfmt.Equal(data["extraction_status"], "ok") {
		text = "No usable ask register. Extraction is incomplete; this is not a clean result."
	} else if util.Truthy(data["no_obstacles_observed"]) {
		text = "No obstacles observed in this task. The evidence supports an empty register for this run."
	}
	return `<div class="empty">` + Esc(text) + `</div>`
}

// SummaryStrip is the four headline facts.
func SummaryStrip(run, summary M) string {
	product := rec(run["product"])
	type item struct {
		k, v string
		note any
	}
	elapsed, tokens := durationOr(summary["elapsed_seconds"], NotRecorded), numberOr(summary["output_tokens"], NotRecorded)
	usage := usageNote(summary["usage_status"])
	if summary["output_tokens"] != nil {
		usage = util.Or(summary["usage_status"], "Coverage unavailable")
	}
	items := []item{
		{"Task outcome", Verdict(run["task_outcome_verified"], len(util.List(run["checks_with_auth_errors"])) > 0) + InDoubt(envcheck.InDoubt(run)), util.Or(run["verification_scope"], "No verification recorded")},
		{"Product version", Esc(util.Or(product["version"], NotRecorded)), product["name"]},
		{"Task time", Esc(elapsed), "From task start to task end"},
		{"Output tokens", Esc(tokens), usage},
	}
	var b strings.Builder
	b.WriteString(`<dl class="summary-strip">`)
	for _, it := range items {
		b.WriteString(`<div><dt>` + Esc(it.k) + `</dt><dd>` + it.v + `<small>` + Esc(it.note) + `</small></dd></div>`)
	}
	b.WriteString("</dl>")
	return b.String()
}

// ---------------------------------------------------------------- asks

func strsOf(v any) []string {
	var out []string
	for _, x := range util.List(v) {
		out = append(out, pyfmt.Str(x))
	}
	return out
}

// AskCard renders one ask (compact for the matrix columns).
func AskCard(ask M, index int, prefix string, compact bool) string {
	measured := rec(ask["measured"])
	aid := pyfmt.Str(util.Or(ask["id"], fmt.Sprintf("ASK-%03d", index+1)))
	fragment := pyfmt.Quote(aid, "")
	target := "#" + fragment
	if prefix != "" {
		target = prefix + "report.html#" + fragment
	}
	refs := EventLinks(ask["event_refs"], prefix+"pretty-journey.html")
	labels := util.List(ask["labels"])
	tags := `<div class="badges">` + Status(ask["evidence_status"]) + LabelBadges(labels) + `</div>`
	kinds := append([]string{pyfmt.Str(util.Or(ask["evidence_status"], ""))}, strsOf(labels)...)
	attrs := fmt.Sprintf(`data-item data-order="%d" data-kinds="%s" data-span="%s" data-tokens="%s" data-calls="%s" data-failed="%s"`,
		index, Esc(strings.Join(kinds, "|")), Esc(measured["span_seconds"]), Esc(measured["output_tokens"]),
		Esc(measured["tool_calls"]), Esc(measured["failed_tool_calls"]))
	title := `<a href="` + Esc(target) + `">` + Esc(util.Or(ask["title"], "Untitled ask")) + `</a>`
	if compact {
		// A missing token count is said once for the run, not on every ask.
		var parts []string
		if measured["span_seconds"] != nil {
			parts = append(parts, Esc(Duration(measured["span_seconds"]))+" span")
		}
		if measured["tool_calls"] != nil {
			parts = append(parts, Esc(Number(measured["tool_calls"]))+" calls")
		}
		if measured["output_tokens"] != nil {
			parts = append(parts, Esc(Number(measured["output_tokens"]))+" output tokens")
		}
		costs := strings.Join(parts, " · ")
		if costs == "" {
			costs = "No measurements recorded"
		}
		return `<article class="ask" ` + attrs + `>
<h4 class="ask-title"><span class="mono">` + Esc(aid) + `</span>` + title + `</h4>` + tags + `
<p class="requested">` + Esc(ask["requested_behavior"]) + `</p>
<p class="compact-cost">` + costs + `</p>
<div class="links">` + refs + `</div></article>`
	}
	facts := [][2]string{{"Time across the linked events", durationOr(measured["span_seconds"], NotRecorded)},
		{"Tool calls / failed", pairOr(measured["tool_calls"], measured["failed_tool_calls"], NotRecorded)}}
	if measured["output_tokens"] != nil {
		facts = append(facts, [2]string{"Output tokens", Number(measured["output_tokens"])})
	}
	var costs strings.Builder
	costs.WriteString(`<dl class="ask-cost">`)
	for _, f := range facts {
		costs.WriteString(`<div><dt>` + Esc(f[0]) + `</dt><dd>` + Esc(f[1]) + `</dd></div>`)
	}
	costs.WriteString("</dl>")
	model := "Not estimated."
	if saving := ask["modeled_saving"]; util.Truthy(saving) {
		s := rec(saving)
		model = pyfmt.Str(s["claim"]) + "\nComparator: " + pyfmt.Str(s["comparator"]) + "\nAssumption: " +
			pyfmt.Str(s["assumption"]) + "\nUncertainty: " + pyfmt.Str(s["uncertainty"])
	}
	detail := []struct {
		k string
		v any
	}{{"Observation", ask["how_observed"]}, {"Consequence", ask["consequence"]},
		{"Verify the change", ask["verification"]}, {"Workaround", util.Or(ask["workaround"], "None recorded.")},
		{"Measurement basis", util.Or(measured["basis"], "No measurement basis recorded.")},
		{"Estimated saving", model}}
	var details strings.Builder
	details.WriteString(`<dl class="detail-grid">`)
	for _, d := range detail {
		details.WriteString(`<div><dt>` + Esc(d.k) + `</dt><dd>` + Esc(d.v) + `</dd></div>`)
	}
	details.WriteString("</dl>")
	if shared := EventLinks(measured["shared_events"], "pretty-journey.html"); shared != "" {
		details.WriteString(`<p class="notice warn">Costs overlap with another ask at ` + shared +
			`. Do not add them as independent savings.</p>`)
	}
	if util.Truthy(ask["invalid_refs"]) {
		details.WriteString(`<p class="notice warn">Unsupported references removed: ` +
			Esc(strings.Join(strsOf(ask["invalid_refs"]), ", ")) + `.</p>`)
	}
	refsHTML := refs
	if refsHTML == "" {
		refsHTML = "No valid event reference"
	}
	return `<article class="ask" id="` + Esc(aid) + `" ` + attrs + `><div class="ask-main">
<div class="ask-rank">` + fmt.Sprintf("%02d", index+1) + `<small>` + Esc(aid) + `</small></div><div><h3 class="ask-title">` + title + `</h3>` + tags + `
<p class="requested">` + Esc(ask["requested_behavior"]) + `</p>
<p class="rationale">` + Esc(ask["priority_rationale"]) + `</p><div class="links">` + refsHTML + `<a href="#` + fragment + `-detail">Inspect evidence and verification</a></div></div>` + costs.String() + `</div>
<details class="ask-details" id="` + fragment + `-detail"><summary>Observation, verification, and measurement basis</summary>` + details.String() + `</details></article>`
}

// Toolbar is the filter/sort toolbar; kinds and sorts are (value, label) pairs.
func Toolbar(noun string, kinds, sorts [][2]string, compare bool) string {
	var b strings.Builder
	b.WriteString(`<div class="toolbar js-only"><label>Find ` + Esc(noun) + `<input type="search" data-query placeholder="Search this report"></label>`)
	if len(kinds) > 0 {
		b.WriteString(`<label>Show<select data-kind><option value="">All</option>`)
		for _, k := range kinds {
			b.WriteString(`<option value="` + Esc(k[0]) + `">` + Esc(k[1]) + `</option>`)
		}
		b.WriteString("</select></label>")
	}
	if len(sorts) > 0 {
		b.WriteString(`<label>Order<select data-sort><option value="order">Original order</option>`)
		for _, s := range sorts {
			b.WriteString(`<option value="` + Esc(s[0]) + `">` + Esc(s[1]) + `</option>`)
		}
		b.WriteString("</select></label>")
	}
	if compare {
		b.WriteString(`<button class="primary" type="button" data-compare>Compare selected</button>`)
	}
	b.WriteString(`<button type="button" data-reset>Reset</button><span class="filter-count" data-count aria-live="polite"></span></div>`)
	return b.String()
}

// AsksSection is the product asks register.
func AsksSection(run, data M) string {
	asks := util.Maps(data["asks"])
	var kinds [][2]string
	for _, k := range StatusNames {
		switch k {
		case "verified_defect", "observed_friction", "untested_risk", "feature_request":
			kinds = append(kinds, [2]string{k, Statuses[k][0]})
		}
	}
	controls := Toolbar("asks", kinds, [][2]string{{"span", "Longest linked span"}, {"tokens", "Most output tokens"},
		{"calls", "Most tool calls"}, {"failed", "Most failed calls"}}, false)
	plural := "s"
	if len(asks) == 1 {
		plural = ""
	}
	var b strings.Builder
	b.WriteString(`<section class="section" id="asks" data-filter-scope="asks"><div class="section-heading">`)
	count := fmt.Sprintf("%d requested change%s", len(asks), plural)
	if len(asks) == 0 && !pyfmt.Equal(data["extraction_status"], "ok") {
		count = "Not known"
	}
	b.WriteString(`<h2>Product asks</h2><p>` + count + `</p></div>`)
	b.WriteString(`<p class="section-intro">Ordered by the reporter’s priority rationale. Costs belong to the linked events; ` +
		`overlapping costs are not additive.</p>`)
	if len(asks) > 0 {
		b.WriteString(controls)
	}
	b.WriteString(`<div class="asks" data-items>`)
	for i, a := range asks {
		b.WriteString(AskCard(a, i, "", false))
	}
	b.WriteString("</div>")
	if len(asks) > 0 {
		b.WriteString(`<p class="empty" data-empty hidden>No asks match. Reset the filters to see the complete register.</p>`)
	} else {
		b.WriteString(EmptyRegister(data))
	}
	b.WriteString("</section>")
	return b.String()
}

// ---------------------------------------------------------------- journey

// Mark is one event's annotations.
type Mark struct {
	Labels  []string
	Sources []string
	Asks    []any
}

func appendUnique(list []string, items ...string) []string {
	for _, it := range items {
		if !util.Contains(list, it) {
			list = append(list, it)
		}
	}
	return list
}

// Annotations attaches only cited labels. Narrative steps take precedence over broader ask labels.
func Annotations(markdown string, data M, events []M) map[string]*Mark {
	result := map[string]*Mark{}
	for _, e := range events {
		if id, ok := e["eid"].(string); ok {
			result[id] = &Mark{Labels: []string{}, Sources: []string{}, Asks: []any{}}
		}
	}
	add := func(refs []string, names []string, source string) {
		for _, eid := range refs {
			if m, ok := result[eid]; ok {
				m.Labels = appendUnique(m.Labels, names...)
				if !util.Contains(m.Sources, source) {
					m.Sources = append(m.Sources, source)
				}
			}
		}
	}
	for _, block := range ChronologicalSteps(markdown) {
		blk := strings.Join(block, "\n")
		first := StepContent(blk)
		var names []string
		for _, name := range LabelNames {
			if StartsWithLabel(first, Labels[name][0], name) {
				names = append(names, name)
			}
		}
		add(EventReferences(blk), names, "Chronological account")
	}
	narrated := map[string]bool{}
	for id, m := range result {
		if len(m.Labels) > 0 {
			narrated[id] = true
		}
	}
	for _, ask := range util.Maps(data["asks"]) {
		var refs []string
		for _, r := range util.List(ask["event_refs"]) {
			if s, ok := r.(string); ok && result[s] != nil {
				refs = append(refs, s)
			}
		}
		for _, eid := range refs {
			result[eid].Asks = append(result[eid].Asks, getd(ask, "id", "Ask"))
		}
		var fresh []string
		for _, eid := range refs {
			if !narrated[eid] {
				fresh = append(fresh, eid)
			}
		}
		var names []string
		for _, n := range util.List(ask["labels"]) {
			if s, ok := n.(string); ok {
				if _, known := Labels[s]; known {
					names = append(names, s)
				}
			}
		}
		add(fresh, names, "Ask "+pyfmt.Str(getd(ask, "id", "")))
	}
	stringRefs := func(v any) []string {
		var out []string
		for _, r := range util.List(v) {
			if s, ok := r.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	for _, s := range util.Maps(data["strengths"]) {
		add(stringRefs(s["event_refs"]), []string{"Delight"}, "What helped")
	}
	for _, g := range util.Maps(data["gates"]) {
		add(stringRefs(g["event_refs"]), []string{"Gate"}, "Times a person was needed")
	}
	return result
}

// Elapsed is "+<duration>" since the task start, or "Time unavailable".
func Elapsed(run, event M) string {
	a, aok := run["task_started_at"].(string)
	b, bok := event["at"].(string)
	if !aok || !bok || a == "" || b == "" {
		return "Time unavailable"
	}
	ta, awareA, err1 := measure.ParseISO(a)
	tb, awareB, err2 := measure.ParseISO(b)
	if err1 != nil || err2 != nil || awareA != awareB {
		return "Time unavailable"
	}
	return "+" + Duration(pyfmt.Round(tb.Sub(ta).Seconds(), 3))
}

func firstTruthy(vals ...any) any { return util.Or(vals...) }

// JourneyMap is the SVG map of annotated events.
func JourneyMap(run M, events []M, marks map[string]*Mark) string {
	type group struct {
		event M
		label string
		refs  []string
		end   int
	}
	var groups []*group
	for i, event := range events {
		eid := util.S(event["eid"])
		kinds := marks[eid].Labels
		if i != 0 && i != len(events)-1 && len(kinds) == 0 && !util.Truthy(event["is_error"]) {
			continue
		}
		primary := ""
		if len(kinds) > 0 {
			primary = kinds[0]
		}
		if len(groups) > 0 && primary != "" && primary == groups[len(groups)-1].label && i == groups[len(groups)-1].end+1 {
			g := groups[len(groups)-1]
			g.refs = append(g.refs, eid)
			g.end = i
		} else {
			groups = append(groups, &group{event: event, label: primary, refs: []string{eid}, end: i})
		}
	}
	shown := groups
	if len(shown) > 24 {
		shown = shown[:24]
	}
	if len(shown) == 0 {
		return `<div class="empty">No event map is available. Read the narrative and its evidence limits below.</div>`
	}
	// Each step is a box that wraps: the whole text shows, at any width, with no sideways scroll.
	var b strings.Builder
	b.WriteString(`<div class="journey-map"><ol class="journey-steps">`)
	for _, g := range shown {
		event := g.event
		eid := util.S(event["eid"])
		kinds := marks[eid].Labels
		label := "Event"
		if len(kinds) > 0 {
			label = kinds[0]
		} else if util.Truthy(event["is_error"]) {
			label = "Failed call"
		}
		icon, tone := "●", ""
		if util.Truthy(event["is_error"]) {
			tone = "bad"
		}
		if l, ok := Labels[label]; ok {
			icon, tone = l[0], l[1]
		}
		action := pyfmt.CollapseSpace(pyfmt.Str(firstTruthy(event["input"], event["text"], event["name"], "Recorded event")))
		references := eid
		if len(g.refs) > 1 {
			references = eid + "–" + g.refs[len(g.refs)-1]
		}
		b.WriteString(`<li class="step ` + tone + `"><a href="#` + eid + `" aria-label="` + Esc(references) + `: ` + Esc(label) + `">` +
			`<span class="step-label">` + icon + ` ` + Esc(label) + `</span>` +
			`<span class="step-meta">` + Esc(references) + ` · ` + Esc(Elapsed(run, event)) + `</span>` +
			`<span class="step-title">` + Esc(action) + `</span></a></li>`)
	}
	b.WriteString("</ol></div>")
	count := 0
	for _, g := range shown {
		count += len(g.refs)
	}
	limited := ""
	if len(groups) > 24 {
		limited = "; map limited to the first 24 steps"
	}
	fmt.Fprintf(&b, `<p class="small muted">%d steps summarize %d of %d recorded events%s. Consecutive events with the same annotation share a step. Steps are in recorded order; `+
		`the order does not prove a cause. Each step links to the event table.</p>`,
		len(shown), count, len(events), limited)
	return b.String()
}

// Happenings is the table of every recorded event.
func Happenings(run M, events []M, marks map[string]*Mark) string {
	var rows strings.Builder
	for i, event := range events {
		eid := util.S(event["eid"])
		info := marks[eid]
		kinds := info.Labels
		obstacle := util.Truthy(event["is_error"])
		for _, k := range kinds {
			if k != "Delight" {
				obstacle = true
			}
		}
		group := append([]string{}, kinds...)
		if obstacle {
			group = append(group, "Obstacles")
		}
		kindsAny := make([]any, len(kinds))
		for j, k := range kinds {
			kindsAny[j] = k
		}
		tags := LabelBadges(kindsAny)
		if tags == "" {
			if pyfmt.Equal(event["kind"], "text") {
				tags = Badge("Agent note", "")
			} else {
				tags = Badge("Tool call", "")
			}
		}
		action := firstTruthy(event["input"], event["text"], event["name"], "No event detail")
		output := event["output"]
		outcome := "Outcome not recorded"
		if event["is_error"] != nil {
			outcome = "Completed"
			if util.Truthy(event["is_error"]) {
				outcome = "Failed"
			}
		}
		var details string
		if util.Truthy(output) {
			details = `<details><summary>` + Esc(outcome) + ` · inspect response</summary><pre>` + Esc(output) + `</pre></details>`
		} else {
			small := "Recorded agent text"
			if pyfmt.Equal(event["kind"], "tool") {
				small = outcome
			}
			details = `<small>` + Esc(small) + `</small>`
		}
		var links strings.Builder
		seen := map[string]bool{}
		for _, aid := range info.Asks {
			key := pyfmt.Repr(aid)
			if seen[key] {
				continue
			}
			seen[key] = true
			links.WriteString(`<a class="mono" href="report.html#` + pyfmt.Quote(pyfmt.Str(aid), "") + `">` + Esc(aid) + `</a>`)
		}
		linksHTML := links.String()
		if linksHTML == "" {
			linksHTML = `<span class="muted">—</span>`
		}
		fmt.Fprintf(&rows, `<tr id="%s" data-item data-order="%d" data-kinds="%s">`, eid, i, Esc(strings.Join(group, "|")))
		rows.WriteString(`<td class="event-identity"><a class="mono" href="#` + eid + `">` + eid + `</a><small>` + Esc(Elapsed(run, event)) + `</small>`)
		rows.WriteString(`<small>` + Esc(firstTruthy(event["name"], event["kind"])) + `</small></td>`)
		rows.WriteString(`<td class="event-kind">` + tags + `<small>` + Esc(strings.Join(info.Sources, "; ")) + `</small></td>`)
		rows.WriteString(`<td class="event-action"><code>` + Esc(action) + `</code>` + details + `</td><td class="event-asks">` + linksHTML + `</td></tr>`)
	}
	kinds := [][2]string{{"Obstacles", "Obstacles"}}
	for _, name := range LabelNames {
		kinds = append(kinds, [2]string{name, name})
	}
	controls := Toolbar("events", kinds, nil, false)
	return `<section class="section" id="happenings" data-filter-scope="events"><div class="section-heading">` +
		`<h2>Every event, in order</h2><p>Every recorded event, with evidence links</p></div>` + controls +
		`<div class="table-wrap"><table class="happenings"><thead><tr><th scope="col">Event / elapsed</th>` +
		`<th scope="col">Annotation</th><th scope="col">Action and response</th><th scope="col">Linked asks</th>` +
		`</tr></thead><tbody data-items>` + rows.String() + "</tbody></table></div>" +
		`<p class="empty" data-empty hidden>No matching events. Reset the filters to restore the full timeline.</p></section>`
}

// citeEvents is re.sub(r"\[(E-\d{3,})\](?!\()", ...): citations of known
// events become links to them.
func citeEvents(markdown string, marks map[string]*Mark) string {
	var b strings.Builder
	last := 0
	for i := 0; i < len(markdown); i++ {
		if markdown[i] != '[' || !strings.HasPrefix(markdown[i+1:], "E-") {
			continue
		}
		j, count := i+3, 0
		for j < len(markdown) {
			r, size := pyfmt.RuneAt(markdown, j)
			if !pyfmt.IsDigit(r) {
				break
			}
			j += size
			count++
		}
		if count < 3 || j >= len(markdown) || markdown[j] != ']' || (j+1 < len(markdown) && markdown[j+1] == '(') {
			continue
		}
		id := markdown[i+1 : j]
		if marks[id] != nil {
			b.WriteString(markdown[last:i])
			b.WriteString("[" + id + "](#" + id + ")")
			last = j + 1
		}
		i = j
	}
	if last == 0 {
		return markdown
	}
	b.WriteString(markdown[last:])
	return b.String()
}

// journeyPageMax bounds the account on the journey page, in characters.
const journeyPageMax = 200000

// JourneyBody is the pretty-journey.html body.
func JourneyBody(run, data, tel, summary M, markdown string) string {
	var events []M
	for _, e := range util.Maps(tel["events"]) {
		if IsEventID(e["eid"]) {
			events = append(events, e)
		}
	}
	marks := Annotations(markdown, data, events)
	var legend strings.Builder
	for _, name := range LabelNames {
		legend.WriteString(`<span>` + Labels[name][0] + ` ` + Esc(name) + `</span>`)
	}
	shown, cut := evidence.BothEnds(markdown, journeyPageMax, 4000, ""), ""
	if shown != markdown {
		cut = `<p class="notice">This account is very long. Its beginning and its end are below. The whole account is in ` +
			`<a href="journey.md">journey.md</a>.</p>`
	}
	cited := citeEvents(shown, marks)
	if cited == "" {
		cited = "No journey was recorded."
	}
	happenings := `<div class="notice warn">No normalized event evidence is available. ` +
		`A narrative alone cannot supply measured event timing or costs.</div>`
	if len(events) > 0 {
		happenings = Happenings(run, events, marks)
	}
	return ReviewNotice(run, data) + SummaryStrip(run, summary) + ConfigurationOverview(run) +
		`<section class="section"><div class="section-heading"><h2>Journey map</h2>` +
		`<a href="#account">Read the first-person account</a></div>` + JourneyMap(run, events, marks) +
		`<details><summary>AJX annotation legend</summary><div class="legend">` + legend.String() + `</div>` +
		`<p class="small muted">A label describes an observation. It does not assign a severity or prove a cause.</p></details></section>` +
		`<section class="section" id="account"><h2>First-person account</h2>` +
		`<p class="section-intro">` + Esc(util.Or(run["journey_provenance"], "Provenance unavailable")) + `</p>` + cut +
		`<article class="panel narrative">` + mdlite.Render(cited) + "</article></section>" +
		happenings +
		ConfigurationSection(run)
}

// declaredOutcome is what the agent said last, line by line, and what of it is
// not on this page.
func declaredOutcome(run M) string {
	text, cut := run["task_outcome_declared"], rec(run["final_message"])
	if !util.Truthy(text) {
		return "<p>Not recorded</p>"
	}
	var notes []string
	if util.Truthy(cut["file"]) {
		notes = append(notes, `This text has `+Esc(Number(cut["characters"]))+` characters. Its beginning and its end are below. The whole text is in `+
			`<a href="`+Esc(cut["file"])+`">`+Esc(cut["file"])+`</a>.`)
	}
	if util.Truthy(cut["earlier_lines"]) {
		notes = append(notes, `The agent printed `+Esc(Number(cut["earlier_lines"]))+` lines before this text. They are in `+
			`<a href="execute.raw.jsonl">execute.raw.jsonl</a>.`)
	}
	notice := ""
	if len(notes) > 0 {
		notice = `<p class="notice">` + strings.Join(notes, " ") + `</p>`
	}
	return notice + `<div class="declared">` + Esc(text) + `</div>`
}

// RunBody is the report.html body.
func RunBody(run, data, summary M, digest string, journeyExists bool) string {
	evidence := rec(run["evidence"])
	coverage := [][2]any{{"Usage", evidence["usage_coverage"]}, {"Tool calls", evidence["tool_call_coverage"]},
		{"Timestamps", evidence["timestamp_coverage"]}, {"Narrative", run["journey_provenance"]},
		{"Prompt SHA-256", rec(run["task_prompt"])["sha256"]},
		{"Trial SHA-256", run["evaluation_wrapper_sha256"]}, {"Skill revision", run["ajx_skill_revision"]}}
	var cov strings.Builder
	cov.WriteString(`<dl class="coverage">`)
	for _, c := range coverage {
		cov.WriteString(`<dt>` + Esc(c[0]) + `</dt><dd>` + Esc(util.Or(c[1], "Unavailable")) + `</dd>`)
	}
	cov.WriteString("</dl>")
	agent := rec(run["agent"])
	var doubts strings.Builder
	for _, note := range envcheck.DoubtNotes(run) {
		doubts.WriteString(`<div class="notice warn">In doubt: check ` + Esc(note) + `</div>`)
	}
	checks := `<h3>Task outcome</h3>` + Verdict(run["task_outcome_verified"], len(util.List(run["checks_with_auth_errors"])) > 0) + InDoubt(envcheck.InDoubt(run)) +
		doubts.String() + `<p>` + Esc(run["verification_scope"]) + `</p>` +
		`<p class="small muted">Stop reason: ` + Esc(util.Or(run["task_stop_reason"], "Unknown")) + `</p>` +
		`<a href="verify.json">Inspect verification checks</a>`
	var strengths, gates strings.Builder
	for _, s := range util.Maps(data["strengths"]) {
		strengths.WriteString(`<li><strong>` + Esc(s["title"]) + `</strong><p>` + Esc(s["how_observed"]) + ` ` +
			EventLinks(s["event_refs"], "pretty-journey.html") + `</p></li>`)
	}
	for _, g := range util.Maps(data["gates"]) {
		badge := Badge("Unresolved", "warn")
		if util.Truthy(g["resolved"]) {
			badge = Badge("Resolved", "good")
		}
		gates.WriteString(`<li><strong>` + Esc(g["trigger"]) + `</strong> ` + badge +
			`<p>` + Esc(g["agent_action"]) + ` ` + EventLinks(g["event_refs"], "pretty-journey.html") + `</p></li>`)
	}
	journeyLink := `<span class="muted">Journey unavailable; inspect the evidence digest below.</span>`
	if journeyExists {
		journeyLink = `<a href="pretty-journey.html">Open journey map and event table</a>`
	}
	strengthsHTML := `<p class="muted">No specific strength recorded.</p>`
	if strengths.Len() > 0 {
		strengthsHTML = "<ul>" + strengths.String() + "</ul>"
	}
	gatesHTML := `<p class="muted">No point where a person was needed was recorded.</p>`
	if gates.Len() > 0 {
		gatesHTML = "<ul>" + gates.String() + "</ul>"
	}
	var limits strings.Builder
	notes := util.List(run["limitations"])
	if len(notes) == 0 {
		notes = []any{"No additional limitation recorded."}
	}
	for _, n := range notes {
		limits.WriteString("<li>" + Esc(n) + "</li>")
	}
	if digest == "" {
		digest = "No digest available."
	}
	return ReviewNotice(run, data) + SummaryStrip(run, summary) + ConfigurationOverview(run) + AsksSection(run, data) +
		ConfigurationSection(run) +
		`<section class="section"><div class="section-heading"><h2>Trace the experience</h2>` + journeyLink + "</div>" +
		`<div class="two-columns"><div class="panel"><h3>What helped</h3>` + strengthsHTML +
		`</div><div class="panel"><h3>Times a person was needed</h3>` + gatesHTML + "</div></div></section>" +
		`<section class="section" id="verification"><h2>Verification and coverage</h2><div class="two-columns">` +
		`<div class="panel">` + checks + `</div>` +
		`<div class="panel wide"><h3>Agent’s declaration at stop</h3>` + declaredOutcome(run) + `</div>` +
		`<div class="panel"><h3>Evidence coverage</h3>` + cov.String() + `</div></div></section>` +
		`<section class="section" id="method"><h2>Method and limits</h2><div class="panel">` +
		`<p class="small">` + Esc(agent["harness_name"]) + ` ` + Esc(agent["harness_version"]) + `; ` +
		`model ` + Esc(util.Or(agent["model_id"], agent["model_requested"], "default")) + `; ` +
		`configuration ` + Esc(util.Or(rec(agent["settings"])["config"], "unknown")) + `.</p>` +
		`<ul>` + limits.String() + "</ul>" +
		`<p class="small">Shared events can contribute to several asks. Their costs cannot be added as independent savings. ` +
		`An estimated saving needs something measured to compare with, and a measurement after the change.</p></div>` +
		`<details class="panel"><summary>Full evidence digest</summary>` + mdlite.Render(digest) + "</details></section>"
}

// ---------------------------------------------------------------- matrix

func consistencyOrder(consistency M) []string {
	var keys []string
	for _, k := range ConsistencyKeys {
		if _, ok := consistency[k]; ok {
			keys = append(keys, k)
		}
	}
	for _, k := range util.SortedKeys(consistency) {
		if !util.Contains(ConsistencyKeys, k) {
			keys = append(keys, k)
		}
	}
	return keys
}

// ConsistencyOrder lists consistency keys in the order Python builds them.
func ConsistencyOrder(consistency M) []string { return consistencyOrder(consistency) }

// OverviewTitle is the index.html title: a compare page needs more than one run.
func OverviewTitle(product any, runs int) string {
	if runs == 1 {
		return pyfmt.Str(product) + ": run overview"
	}
	return pyfmt.Str(product) + ": compare runs"
}

// OverviewSubtitle is the line under the index.html title.
func OverviewSubtitle(trialID any, runs, configurations int) string {
	if runs == 1 {
		return pyfmt.Str(trialID) + " / 1 run"
	}
	return fmt.Sprintf("%s / %d runs / %d configurations", pyfmt.Str(trialID), runs, configurations)
}

// consistencyLabel is the name the page shows for a consistency key of matrix.json.
func consistencyLabel(key string) string {
	if key == "wall_clock_comparable" {
		return "run times can be compared"
	}
	return strings.ReplaceAll(key, "_", " ")
}

// Timed counts the runs with a time: one alone has nothing to be compared with.
func Timed(rows []M) int {
	n := 0
	for _, r := range rows {
		if r["elapsed_seconds"] != nil {
			n++
		}
	}
	return n
}

// AtOnce says how many attempts ran at the same time while each timed run did
// its task, and whether the run times can be compared: true when each ran
// alone, false when some ran beside others, nil when that is not known.
func AtOnce(rows []M) (text string, comparable any) {
	runs, together, unknown := map[int][]string{}, false, false
	var counts []int
	for _, r := range rows {
		n := util.Int(r["attempts_at_once"], 0)
		if n < 1 && r["elapsed_seconds"] == nil {
			continue // its task did not run, or left no time to compare
		}
		if n < 1 {
			n, unknown = 0, true
		}
		together = together || n > 1
		if runs[n] == nil {
			counts = append(counts, n)
		}
		runs[n] = append(runs[n], pyfmt.Str(r["run_id"]))
	}
	if len(counts) == 0 {
		return "no run has a time", nil
	}
	sort.Sort(sort.Reverse(sort.IntSlice(counts)))
	var parts []string
	for _, n := range counts {
		part := "not recorded"
		if n > 0 {
			part = strconv.Itoa(n)
		}
		if ids := runs[n]; len(counts) > 1 {
			if len(ids) > 6 {
				ids = append(ids[:5:5], fmt.Sprintf("and %d more", len(ids)-5))
			}
			part += " (" + strings.Join(ids, ", ") + ")"
		}
		parts = append(parts, part)
	}
	if together {
		return strings.Join(parts, "; "), false
	}
	if unknown {
		return strings.Join(parts, "; "), nil
	}
	return strings.Join(parts, "; "), true
}

// MatrixBody is the index.html body comparing runs.
func MatrixBody(spec M, rows, cells []M, consistency M, registers map[string]M, markdown string, clusters []M) string {
	product := util.Get(spec, "trial", "product")
	var out []string
	// One run has nothing to compare it with: the page then speaks of that run.
	single := len(rows) == 1
	if single {
		out = append(out, `<section class="section" data-filter-scope="runs"><div class="section-heading">`+
			`<h2>What this run asked for</h2><p>1 run</p></div>`+
			`<p class="section-intro">The changes this run asked the product for, with its evidence status and measured costs. `+
			`Record another run of this trial to compare runs side by side.</p>`)
	} else {
		out = append(out, `<section class="section" data-filter-scope="runs"><div class="section-heading">`+
			`<h2>What each run asked for</h2>`+
			fmt.Sprintf(`<p>%d runs across %d configurations</p></div>`, len(rows), len(cells))+
			`<p class="section-intro">Read the requested changes side by side. Each column retains its product version, `+
			`agent, evidence status, and measured costs.</p>`)
	}
	if notice := changedNotice(consistency["changed_since_these_runs"]); notice != "" {
		out = append(out, notice)
	}
	if consistency["wall_clock_comparable"] == false {
		out = append(out, `<div class="notice warn"><strong>Concurrent runs.</strong> Run times are shown for context and cannot be compared. `+
			`How many ran at the same time: `+Esc(consistency["attempts_at_once"])+`.</div>`)
	} else if consistency["wall_clock_comparable"] == nil && Timed(rows) > 1 {
		out = append(out, `<div class="notice warn"><strong>Run times may not be comparable.</strong> `+
			`How many ran at the same time: `+Esc(consistency["attempts_at_once"])+`.</div>`)
	}
	if note := util.S(consistency["shared_home"]); note != "" {
		out = append(out, `<div class="notice"><strong>Same home folder.</strong> `+Esc(note)+`</div>`)
	}
	if len(util.List(consistency["product_versions"])) > 1 {
		out = append(out, `<div class="notice">Multiple product versions are present. Compare equivalent tasks and starting conditions; `+
			`a version change and an agent change are separate factors.</div>`)
	}
	var harnesses []string
	for _, r := range rows {
		harnesses = append(harnesses, pyfmt.Str(r["harness"]))
	}
	var hk [][2]string
	for _, h := range util.Uniq(harnesses) {
		hk = append(hk, [2]string{h, h})
	}
	if !single {
		out = append(out, Toolbar("runs", hk, [][2]string{{"asks", "Most asks"}, {"elapsed", "Longest task time"}, {"failed", "Most failed calls"}}, true))
	}
	out = append(out, `<div class="compare-grid" data-items>`)
	for i, row := range rows {
		data := registers[util.S(row["dir"])]
		if data == nil {
			data = M{}
		}
		prefix := "runs/" + pyfmt.Quote(util.S(row["dir"]), "") + "/"
		model := util.Or(row["model_id"], row["model_requested"], "Default model")
		asks := util.Maps(data["asks"])
		profiles := ConfigurationValues(row)
		// Known profile facts keep a line each; unknown ones share one quiet line.
		var header, unknown []string
		version := ""
		if util.Truthy(row["product_version"]) {
			version = " " + Esc(row["product_version"])
		} else {
			unknown = append(unknown, "Product version")
		}
		known, unknownProfiles := splitUnknown(profiles[:4])
		for _, p := range known {
			header = append(header, Esc(p[0])+": "+Esc(p[1]))
		}
		for _, label := range unknownProfiles {
			unknown = append(unknown, Esc(label))
		}
		if len(unknown) > 0 {
			header = append(header, `<span class="run-unknown">`+NotRecorded+`: `+strings.Join(unknown, ", ")+`</span>`)
		}
		tokens := `<dd>` + NotRecorded + `</dd></div>`
		if note := usageNote(row["usage_status"]); note != "" {
			tokens = `<dd>` + NotRecorded + ` <span class="small muted">(` + Esc(note) + `)</span></dd></div>`
		}
		if row["output_tokens"] != nil {
			tokens = `<dd>` + Esc(Number(row["output_tokens"])) + ` <span class="small muted">(` + Esc(util.Or(row["usage_status"], "unavailable")) + `)</span></dd></div>`
		}
		var gates any
		if row["gates"] != nil {
			gates = pyfmt.Str(row["gates"])
		}
		pick := `<label class="select-run js-only"><input type="checkbox" data-select-run checked>` + Esc(row["run_id"]) + `</label>`
		if single {
			pick = `<p class="run-id">` + Esc(row["run_id"]) + `</p>`
		}
		out = append(out, fmt.Sprintf(`<article class="run-card" data-item data-order="%d" data-kinds="%s" `, i, Esc(row["harness"]))+
			fmt.Sprintf(`data-asks="%d" data-elapsed="%s" data-failed="%s">`, len(asks), Esc(row["elapsed_seconds"]), Esc(row["failed_tool_calls"]))+
			`<header><p class="run-verdict">`+Verdict(row["verified"], util.Truthy(row["verify_auth_errors"]))+InDoubt(len(util.List(row["check_notes"])))+`</p>`+pick+`<h3>`+Esc(product)+version+`</h3>`+
			`<div class="run-config"><strong>`+Esc(row["harness"])+`</strong><br>`+Esc(model)+`<br>`+
			Esc(row["config"])+` configuration · `+Esc(row["run_id"])+`<br>`+strings.Join(header, "<br>")+`</div>`+
			`<dl class="run-facts"><div><dt>Task time</dt>`+
			`<dd>`+Esc(durationOr(row["elapsed_seconds"], NotRecorded))+`</dd></div><div><dt>Output tokens</dt>`+
			tokens+
			`<div><dt>Tool calls / failed</dt><dd>`+Esc(pairOr(row["tool_calls"], row["failed_tool_calls"], NotRecorded))+`</dd></div>`+
			`<div><dt>Times a person was needed</dt><dd>`+Esc(util.Or(gates, NotRecorded))+`</dd></div></dl></header><div class="run-asks">`)
		if pyfmt.Equal(row["review_status"], "incomplete") {
			out = append(out, `<div class="notice bad">Review incomplete. Do not interpret an empty register as a clean run.</div>`)
		}
		switch util.S(row["teardown"]) {
		case "failed", "auth_errors", "skipped", "unfinished":
			out = append(out, `<div class="notice bad">Cleanup not confirmed. <a href="`+prefix+`teardown.json">Inspect cleanup</a>.</div>`)
		default:
			out = append(out, handNotice(M{"not_run": row["teardown_not_run"]}))
			if row["cleanup_not_confirmed"] != nil { // it never ended, so it has no record
				out = append(out, `<div class="notice bad">Cleanup not confirmed: `+Esc(row["cleanup_not_confirmed"])+`. Resources may still exist; <code>ajx status</code> says what is left now.</div>`)
			}
		}
		out = append(out, EnvironmentCleanupNotice(row, prefix))
		if side := util.S(row["check_side"]); side != "" {
			out = append(out, `<p class="small muted">Verdict: `+Esc(side)+`.</p>`)
		}
		if util.Truthy(row["worker_problem"]) && row["verified"] != "worker_failed" {
			out = append(out, `<div class="notice warn">Before the checks failed, `+Esc(row["worker_problem"])+`: they judged only what it left behind.</div>`)
		} else if util.Truthy(row["worker_problem"]) {
			out = append(out, `<div class="notice warn">Not verified: `+Esc(row["worker_problem"])+`; the checks passed, but they do not show that the worker did the task.</div>`)
		}
		if util.Truthy(row["verify_auth_errors"]) {
			out = append(out, `<div class="notice warn">Verification encountered credential errors. Inspect the checks before comparing outcomes.</div>`)
		}
		for _, note := range util.List(row["check_notes"]) {
			out = append(out, `<div class="notice warn">In doubt: check `+Esc(note)+`</div>`)
		}
		if util.Truthy(row["verify_without_program"]) {
			out = append(out, `<div class="notice warn">`+Esc(row["verify_without_program"])+` check(s) did not find a program they need, so the verdict may say nothing about the work. Inspect the checks before comparing outcomes.</div>`)
		}
		if len(asks) > 0 {
			var cards strings.Builder
			for n, ask := range asks {
				cards.WriteString(AskCard(ask, n, prefix, true))
			}
			out = append(out, cards.String())
		} else {
			out = append(out, EmptyRegister(data))
		}
		var rest []string
		for _, p := range profiles[4:] {
			rest = append(rest, p[0]+": "+p[1])
		}
		var lims strings.Builder
		for _, n := range ProfileLimitations(row) {
			lims.WriteString(`<li>` + Esc(n) + `</li>`)
		}
		out = append(out, `<details><summary>Configuration coverage and limits</summary><p class="small">`+
			Esc(strings.Join(rest, "; "))+
			`</p><p class="small">`+Esc(ProfileCoverage(row))+`</p>`+
			`<p class="small">Enabled extensions do not prove use. Missing loaded/invoked telemetry remains unknown. `+
			`A private HOME is not a filesystem sandbox.</p>`+
			`<ul>`+lims.String()+"</ul>"+
			`<div class="links">`+ProfileLinks(row, prefix)+`<a href="`+prefix+`run.json">Complete run evidence</a></div></details>`)
		out = append(out, `</div><footer class="links"><a href="`+prefix+`report.html">Full ask register</a>`+
			`<a href="`+prefix+`pretty-journey.html">Journey</a></footer></article>`)
	}
	out = append(out, `</div><p class="empty" data-empty hidden>No runs match the current selection. Reset to see the complete matrix.</p></section>`)
	measurements := "Technical comparison"
	if single {
		measurements = "Run measurements"
	}
	out = append(out, `<section class="section" id="measurements"><h2>`+measurements+`</h2>`+
		`<p class="section-intro">Complete run measurements. A dash (—) means the value was not recorded. `+
		`Output tokens use each model’s tokenizer; provider dollars and credits keep separate units.</p>`+
		`<p class="scroll-hint" data-scroll-hint>Scroll the table sideways to see all 12 columns.</p>`+
		`<div class="table-wrap" tabindex="0" role="region" aria-label="`+measurements+` table"><table><thead><tr>`)
	headings := []string{"Run / product version", "Harness / model", "Environment / backend", "Agent profile / extensions",
		"Environment cleanup", "Verified", "Task time", "Calls / failed", "Output tokens", "Asks", "Provider USD", "Credits"}
	var th strings.Builder
	for _, h := range headings {
		th.WriteString(`<th scope="col">` + h + `</th>`)
	}
	out = append(out, th.String()+"</tr></thead><tbody>")
	for _, row := range rows {
		prefix := "runs/" + pyfmt.Quote(util.S(row["dir"]), "") + "/"
		var profiles []string
		for _, p := range ConfigurationValues(row) {
			profiles = append(profiles, p[1])
		}
		cleanupTone := ""
		if CleanupProblem(row["environment_cleanup"]) {
			cleanupTone = "bad"
		}
		dash := func(value string) string {
			if value == "unknown" {
				return "—"
			}
			return Esc(value)
		}
		measure := func(key string) string {
			if row[key] == nil {
				return "—"
			}
			return Esc(Number(row[key]))
		}
		backend, extensions := "", ""
		if profiles[1] != "unknown" {
			backend = `<small>` + Esc(profiles[1]) + `</small>`
		}
		for i, kind := range []string{"Skills", "Plugins", "Hooks"} {
			if profiles[3+i] != "unknown" {
				extensions += `<small>` + kind + ` (declared): ` + Esc(profiles[3+i]) + `</small>`
			}
		}
		count := `—<small>no register</small>`
		if row["asks"] != nil {
			count = pyfmt.Str(row["asks"])
		}
		usage := row["usage_status"]
		if row["output_tokens"] == nil {
			usage = usageNote(usage)
		}
		lacking := ""
		if util.Truthy(row["verify_without_program"]) {
			lacking = `<small>a check did not find its program</small>`
		}
		values := []string{
			`<a class="mono" href="` + prefix + `report.html">` + Esc(row["run_id"]) + `</a><small>` + Esc(util.Or(row["product_version"], "—")) + `</small>`,
			Esc(row["harness"]) + `<small>` + Esc(util.Or(row["model_id"], row["model_requested"], "default")) + `</small>`,
			dash(profiles[0]) + backend +
				`<small><a href="` + prefix + `report.html#configuration">Capabilities and limits</a></small>`,
			dash(profiles[2]) + extensions,
			Badge(profiles[6], cleanupTone),
			Verdict(row["verified"], util.Truthy(row["verify_auth_errors"])) + InDoubt(len(util.List(row["check_notes"]))) + lacking, Esc(durationOr(row["elapsed_seconds"], "—")),
			Esc(pairOr(row["tool_calls"], row["failed_tool_calls"], "—")) + `<small>` + Esc(row["tool_status"]) + `</small>`,
			measure("output_tokens") + `<small>` + Esc(usage) + `</small>`,
			count, measure("cost_estimate_usd"), measure("credits")}
		var tr strings.Builder
		tr.WriteString("<tr>")
		for _, v := range values {
			tr.WriteString("<td>" + v + "</td>")
		}
		tr.WriteString("</tr>")
		out = append(out, tr.String())
	}
	out = append(out, "</tbody></table></div></section>")
	if len(clusters) > 0 {
		out = append(out, `<section class="section"><h2>Related asks across runs</h2>`+
			`<p class="section-intro">Reporter-inferred groups. Inspect each member before treating them as the same defect.</p>`)
		var unread []string
		for _, row := range rows {
			if row["asks"] == nil {
				unread = append(unread, pyfmt.Str(row["run_id"]))
			}
		}
		if len(unread) > 0 {
			out = append(out, `<div class="notice warn">Not in these groups, because there is no register of what they asked for: `+
				Esc(strings.Join(unread, ", "))+`.</div>`)
		}
		for _, c := range clusters {
			var links []string
			for _, m := range util.Maps(c["members"]) {
				links = append(links, `<a href="runs/`+pyfmt.Quote(pyfmt.Str(m["run_id"]), "")+`/report.html#`+pyfmt.Quote(pyfmt.Str(m["ask_id"]), "")+`">`+
					Esc(m["run_id"])+`/`+Esc(m["ask_id"])+`</a>`)
			}
			out = append(out, `<div class="panel"><h3>`+Esc(c["title"])+`</h3><div class="links">`+strings.Join(links, " ")+`</div></div>`)
		}
		out = append(out, "</section>")
	}
	shared := "Can these runs be compared?"
	if single {
		shared = "What this run was made with"
	}
	out = append(out, `<section class="section"><h2>`+shared+`</h2><div class="panel"><dl class="coverage">`)
	for _, key := range consistencyOrder(consistency) {
		out = append(out, `<dt>`+Esc(consistencyLabel(key))+`</dt><dd>`+Esc(Plain(consistency[key]))+`</dd>`)
	}
	out = append(out, `</dl></div><details class="panel"><summary>Complete matrix, variance, and source records</summary>`+
		mdlite.Render(markdown)+"</details></section>")
	if len(rows) == 0 {
		out = append([]string{`<div class="empty">No runs have been recorded yet. Run the trial to populate this comparison.</div>`}, out...)
	}
	return strings.Join(out, "")
}
