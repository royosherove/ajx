package reportui

import (
	"encoding/json"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/royosherove/ajx/internal/render/paritytest"
	"github.com/royosherove/ajx/internal/render/pyfmt"
	"github.com/royosherove/ajx/internal/res"
	"github.com/royosherove/ajx/internal/util"
)

func TestAnnotationsAreCitedAndNarrativeTakesPrecedence(t *testing.T) {
	events := []M{{"eid": "E-001"}, {"eid": "E-002"}, {"eid": "E-003"}}
	markdown := "# J\n\n## Chronological account\n\n1. 🔀 Fork. I chose a path [E-001].\n\n2. I continued [E-002].\n"
	data := M{"asks": []any{M{"id": "ASK-001", "event_refs": []any{"E-001", "E-002", "E-999"}, "labels": []any{"Wait"}}},
		"strengths": []any{M{"event_refs": []any{"E-003"}}}}
	marks := Annotations(markdown, data, events)
	check := func(id string, want ...string) {
		if got := marks[id].Labels; strings.Join(got, ",") != strings.Join(want, ",") {
			t.Errorf("%s: %v, want %v", id, got, want)
		}
	}
	check("E-001", "Fork")
	check("E-002", "Wait")
	check("E-003", "Delight")
	if marks["E-999"] != nil {
		t.Error("E-999 annotated")
	}
}

func TestUntrustedContentAndMissingEvidenceStaySafeAndExplicit(t *testing.T) {
	attack := `<script>alert("fake")</script>`
	ask := M{"id": "ASK-001", "title": attack, "event_refs": []any{`E-001" onclick="x`}, "measured": M{"span_seconds": nil}}
	rendered := AskCard(ask, 0, "", false)
	if strings.Contains(rendered, "<script>") || strings.Contains(rendered, `onclick="x"`) {
		t.Fatal(rendered)
	}
	if !strings.Contains(rendered, "&lt;script&gt;") || !strings.Contains(rendered, "Not recorded") {
		t.Fatal(rendered)
	}
	if Number(0.003) != "0.003" {
		t.Fatal(Number(0.003))
	}
	if !strings.Contains(EmptyRegister(M{"extraction_status": "failed"}), "incomplete") {
		t.Fatal("empty register")
	}
}

func TestPageIsOfflineAndMarksExamples(t *testing.T) {
	page := Page("T <x>", "<p>body</p>", "sub", "report", true)
	if !strings.Contains(page, "Fictional example.") || !strings.Contains(page, "Synthetic example") || !strings.Contains(page, "T &lt;x&gt;") {
		t.Fatal("example page")
	}
	if regexp.MustCompile(`<(?:script|link)[^>]+(?:src|href)="https?://`).MatchString(page) {
		t.Fatal("network reference")
	}
	matrix := Page("T", "", "", "matrix", false)
	if !strings.Contains(matrix, `<a class="brand" href="index.html">`) || !strings.Contains(matrix, "Generated ") {
		t.Fatal("matrix page")
	}
}

// The journey map shows the whole text of each step in a box that wraps (no
// clipped text, no sideways scroll), and the readable account comes before the
// event table.
func TestJourneyMapShowsWholeStepsAndTheAccountComesFirst(t *testing.T) {
	long := "I'll start with the tool's built-in help, <then> read the input file to find the column names."
	events := []M{{"eid": "E-001", "text": long}, {"eid": "E-002", "name": "Bash", "input": "orders-cli   --help"},
		{"eid": "E-003", "name": "Bash", "is_error": true}, {"eid": "E-004", "text": "done"}}
	markdown := "## Chronological account\n\n1. 🔀 Fork. I chose [E-002].\n"
	marks := Annotations(markdown, M{}, events)
	steps := JourneyMap(M{}, events, marks)
	for _, want := range []string{`<div class="journey-map"><ol class="journey-steps"><li class="step "><a href="#E-001" aria-label="E-001: Event">`,
		`<span class="step-title">I&#x27;ll start with the tool&#x27;s built-in help, &lt;then&gt; read the input file to find the column names.</span>`,
		`<li class="step warn"><a href="#E-002" aria-label="E-002: Fork"><span class="step-label">🔀 Fork</span>`,
		`<span class="step-title">orders-cli --help</span>`, `<li class="step bad"><a href="#E-003" aria-label="E-003: Failed call">`,
		`4 steps summarize 4 of 4 recorded events`} {
		if !strings.Contains(steps, want) {
			t.Errorf("journey map lacks %q:\n%s", want, steps)
		}
	}
	if strings.Contains(steps, "<svg") || strings.Contains(steps, "…") || strings.Count(steps, "<li ") != 4 {
		t.Errorf("journey map still clips or draws:\n%s", steps)
	}
	body := JourneyBody(M{}, M{"extraction_status": "ok"}, M{"events": []any{events[0], events[1], events[2], events[3]}}, M{}, markdown)
	account, table := strings.Index(body, `id="account"`), strings.Index(body, "Every event, in order")
	if account < 0 || table < 0 || account > table {
		t.Errorf("the first-person account (%d) must come before the event table (%d)", account, table)
	}
	css := res.MustText("assets/report.css")
	if !strings.Contains(css, ".journey-steps { list-style: none;") || strings.Contains(css, ".journey-map svg") {
		t.Error("the style sheet must style the step boxes and no longer the drawing")
	}
	// A wrapped row has no box to its left, so order is shown by a number in each box, not by an arrow between boxes.
	if !strings.Contains(css, `.journey-steps .step-label::before { content: counter(step) ". "`) || strings.Contains(css, "→") {
		t.Error("each step box must carry its number, and no arrow may hang outside a box")
	}
}

// A run with no managed environment has nothing to release: the page says so
// in place of "unknown". With an environment and no cleanup record it stays unknown.
func TestCleanupOfARunWithoutAnEnvironmentIsNotNeeded(t *testing.T) {
	const why = "No environment was recorded for this run and its recorded runner is local, a plain local folder, so AJX had nothing to release."
	local := M{"type": "local"}
	for _, run := range []M{{"runner": local}, {"execution_environment": nil, "environment_cleanup": nil, "runner": local}, {"execution_environment": M{}, "runner": local}} {
		if got := ConfigurationValue(run, 6); got != "not needed" {
			t.Errorf("%v: cleanup value %q", run, got)
		}
		section := ConfigurationSection(run)
		if !strings.Contains(section, `<h3>Environment cleanup</h3><span class="badge ">not needed</span>`) || !strings.Contains(section, why) {
			t.Errorf("%v: section does not say cleanup was not needed", run)
		}
	}
	environment := M{"backend": "container"}
	for want, run := range map[string]M{
		"unknown":  {"execution_environment": environment, "runner": local},
		"released": {"execution_environment": environment, "environment_cleanup": M{"status": "released", "confirmed": true}},
		"failed":   {"environment_cleanup": M{"status": "failed"}},
		"false":    {"environment_cleanup": false},
	} {
		if got := ConfigurationValue(run, 6); got != want {
			t.Errorf("%v: cleanup value %q, want %q", run, got, want)
		}
		if strings.Contains(ConfigurationSection(run), why) {
			t.Errorf("%v: section says cleanup was not needed", run)
		}
	}
	// Only the built-in local runner is known to make nothing; another runner, or none recorded, stays unknown.
	for _, run := range []M{{}, {"runner": M{"type": "docker", "image": "alpine:3"}}, {"runner": M{"type": "offline example"}}, {"runner": "local"}, {"runner": M{}},
		{"runner": local, "execution_environment": "container"}, {"runner": local, "execution_environment": []any{}}} {
		const want = "unknown"
		if got := ConfigurationValue(run, 6); got != want {
			t.Errorf("%v: cleanup value %q, want %q", run, got, want)
		}
		if strings.Contains(ConfigurationSection(run), why) {
			t.Errorf("%v: section says cleanup was not needed", run)
		}
	}
}

// A run whose harness says it was simulated tells the reader so before anything else,
// in the harness's own words, and keeps the line under "Method and limits".
func TestSimulatedRunIsNamedAtTheTop(t *testing.T) {
	note := "Simulated worker (demo <x>): scripted events; no agent or model was called."
	simulated := M{"model_id": "simulated"}
	run := M{"agent": simulated, "limitations": []any{"codex usage is partial", note, int64(3)}}
	data := M{"extraction_status": "ok"}
	want := `<div class="notice"><strong>Simulated run.</strong> Simulated worker (demo &lt;x&gt;): scripted events; no agent or model was called.</div>`
	for name, body := range map[string]string{"report": RunBody(run, data, M{}, "", true), "journey": JourneyBody(run, data, M{}, M{}, "")} {
		if !strings.HasPrefix(body, want) {
			t.Errorf("%s does not start with the simulated note: %.200s", name, body)
		}
		if strings.Contains(body[:strings.Index(body, "summary-strip")], "codex usage is partial") {
			t.Errorf("%s lifts an ordinary limitation to the top", name)
		}
	}
	if report := RunBody(run, data, M{}, "", true); strings.Count(report, "no agent or model was called") != 2 {
		t.Error("the note must stay under Method and limits too")
	}
	for _, limits := range []any{nil, []any{}, []any{"Not Simulated", "simulated in lower case", M{"x": "Simulated"}}, "Simulated text, not a list"} {
		if body := RunBody(M{"agent": simulated, "limitations": limits}, data, M{}, "", true); strings.Contains(body, "Simulated run.") {
			t.Errorf("%v must not give a simulated note", limits)
		}
	}
	// A real model's run is never called simulated, whatever its limitations begin with.
	for _, agent := range []any{nil, M{"model_id": "gpt-x"}, M{"model_requested": "simulated"}, "simulated"} {
		real := M{"agent": agent, "limitations": []any{"Simulated annealing in the product makes results vary."}}
		if body := RunBody(real, data, M{}, "", true); strings.Contains(body, "Simulated run.") {
			t.Errorf("agent %v must not give a simulated note", agent)
		}
	}
	if css := res.MustText("assets/report.css"); !strings.Contains(css, ".notice { overflow-wrap: anywhere }") {
		t.Error("a long word in a notice must wrap, not widen the page")
	}
}

func TestCleanupProblem(t *testing.T) {
	for _, c := range []any{M{"status": "failed"}, M{"status": "ok", "confirmed": false}, M{"failed": int64(2)},
		M{"failed": true}, M{"errors": []any{"x"}}, "timed_out"} {
		if !CleanupProblem(c) {
			t.Errorf("%v should be a problem", c)
		}
	}
	for _, c := range []any{nil, M{"status": "released", "confirmed": true}, M{"failed": int64(0)}, "already_absent"} {
		if CleanupProblem(c) {
			t.Errorf("%v should not be a problem", c)
		}
	}
}

// TestFormattingParityWithPython compares number/duration/esc/value helpers
// with report_ui on the same values.
func TestFormattingParityWithPython(t *testing.T) {
	paritytest.Python(t)
	values := `[null, 0, 1, 59, 60, 61, 3599, 3600, 1234567, -5, 0.003, 0.0001234, 1e-05, 2.0, 59.9996, 60.0, 125.5, 1234.5678,
		1234567.0, 123456789.123, 1e16, 1.5e300, true, false, "x", "", "<a & 'b' \"c\">", [1, "a", null], {"k": [true, 2.5]}]`
	out := paritytest.Run(t, ".", "-c", `import json, sys; sys.path.insert(0, sys.argv[1])
from ajx import report_ui as r
vals = json.loads(sys.argv[2])
def safe(f, v):
    try:
        return f(v)
    except Exception as exc:
        return "ERR " + type(exc).__name__
print(json.dumps([[safe(r.number, v), safe(r.duration, v), r.esc(v), r._value(v), r.status(v) if not isinstance(v, (list, dict)) else ""] for v in vals]))`,
		filepath.Join(paritytest.Root(), "skills", "ajx", "lib"), values)
	var want [][]string
	if err := json.Unmarshal([]byte(out), &want); err != nil {
		t.Fatal(err)
	}
	vals, err := pyfmt.Decode([]byte(values))
	if err != nil {
		t.Fatal(err)
	}
	for i, v := range util.List(vals) {
		got := []string{Number(v), Duration(v), Esc(v), Value(v), ""}
		switch v.(type) {
		case []any, M:
		default:
			got[4] = Status(v)
		}
		for j := range got {
			if strings.HasPrefix(want[i][j], "ERR ") {
				continue // Python raises for this input; Go degrades
			}
			if got[j] != want[i][j] {
				t.Errorf("value %v helper %d: go %q python %q", v, j, got[j], want[i][j])
			}
		}
	}
}

// TestMatrixComparabilityShowsPlainValues: the compare page prints recorded
// lists and yes/no values as reading text, never as Python or JSON literals.
func TestMatrixComparabilityShowsPlainValues(t *testing.T) {
	for _, c := range []struct {
		value any
		want  string
	}{
		{[]any{"1.2.0", "1.3.0"}, "1.2.0, 1.3.0"},
		{[]any{"1.2.0"}, "1.2.0"},
		{[]any{}, "none"},
		{[]string{"a", "b"}, "a, b"},
		{true, "yes"},
		{false, "no"},
		{nil, "unknown"},
		{"", "unknown"},
		{int64(3), "3"},
		{2.5, "2.5"},
		{[]any{int64(1), 2.5, true, nil, ""}, "1, 2.5, yes, unknown, unknown"},
		{[]any{[]any{"a", "b"}, []any{}, M{"k": []any{true}}}, `a, b, none, {"k": [true]}`},
		{M{"b": int64(1), "a": false}, `{"a": false, "b": 1}`},
		{[]any{`<b>&"x'`}, `<b>&"x'`},
	} {
		if got := Plain(c.value); got != c.want {
			t.Errorf("Plain(%v) = %q, want %q", c.value, got, c.want)
		}
	}
	consistency := M{"prompt_sha256": nil, "product_versions": []any{"1.2.0", "1.3.0"}, "harness_versions": []any{},
		"environment_profiles": []any{"<script>x</script>"}, "wall_clock_comparable": true, "extra_flag": false}
	body := MatrixBody(M{"trial": M{"product": "P"}}, nil, nil, consistency, nil, "", nil)
	for _, want := range []string{"<dt>prompt sha256</dt><dd>unknown</dd>", "<dt>product versions</dt><dd>1.2.0, 1.3.0</dd>",
		"<dt>harness versions</dt><dd>none</dd>", "<dt>environment profiles</dt><dd>&lt;script&gt;x&lt;/script&gt;</dd>",
		"<dt>run times can be compared</dt><dd>yes</dd>", "<dt>extra flag</dt><dd>no</dd>"} {
		if !strings.Contains(body, want) {
			t.Errorf("matrix body lacks %s", want)
		}
	}
	for _, bad := range []string{"[&#x27;", "True", "False", "None", "<script>"} {
		if strings.Contains(body, bad) {
			t.Errorf("matrix body contains %q", bad)
		}
	}
}

// TestPlainParityWithPython compares Plain with report_ui.plain.
func TestPlainParityWithPython(t *testing.T) {
	paritytest.Python(t)
	values := `[null, "", "x", 0, 1, -5, 2.5, 1e16, true, false, [], ["1.2.0"], ["1.2.0", "1.3.0"], [1, 2.5, true, null, ""],
		[["a", "b"], [], {"k": [true, null]}], {"b": 1, "a": false}, {}, ["<b>&\"x'"], [" a ", "é"]]`
	out := paritytest.Run(t, ".", "-c", `import json, sys; sys.path.insert(0, sys.argv[1])
from ajx import report_ui as r
print(json.dumps([r.plain(v) for v in json.loads(sys.argv[2])]))`,
		filepath.Join(paritytest.Root(), "skills", "ajx", "lib"), values)
	var want []string
	if err := json.Unmarshal([]byte(out), &want); err != nil {
		t.Fatal(err)
	}
	vals, err := pyfmt.Decode([]byte(values))
	if err != nil {
		t.Fatal(err)
	}
	for i, v := range util.List(vals) {
		if got := Plain(v); got != want[i] {
			t.Errorf("value %v: go %q python %q", v, got, want[i])
		}
	}
}

// TestRunCardLeadsWithTheVerdictAndFoldsUnknownProfiles: on the compare page
// the verdict is the first thing in each run card, and profile facts that
// are unknown share one quiet line instead of a line each.
func TestRunCardLeadsWithTheVerdictAndFoldsUnknownProfiles(t *testing.T) {
	card := func(row M) string {
		for k, v := range (M{"dir": "r1", "run_id": "r1", "harness": "codex", "gates": int64(0), "asks": int64(0)}) {
			row[k] = v
		}
		body := MatrixBody(M{"trial": M{"product": "P"}}, []M{row}, nil, M{}, map[string]M{"r1": {}}, "", nil)
		start, end := strings.Index(body, `<article class="run-card"`), strings.Index(body, `</header>`)
		if start < 0 || end < start {
			t.Fatalf("no run card header:\n%s", body)
		}
		return body[start:end]
	}
	plain := card(M{"verified": "succeeded", "runner": M{"type": "local"}})
	verdict := `<header><p class="run-verdict"><span class="badge good">Verified success</span></p>`
	if !strings.Contains(plain, verdict) || strings.Count(plain, "Verified success") != 1 {
		t.Errorf("the verdict is not the first thing in the card:\n%s", plain)
	}
	want := `Backend: local (legacy runner; capabilities unknown)<br>` +
		`<span class="run-unknown">Not recorded: Product version, Environment profile, Agent profile, Skills mode / selection (declared)</span></div>`
	if !strings.Contains(plain, want) {
		t.Errorf("unknown profile facts are not folded into one line:\n%s", plain)
	}
	if strings.Contains(plain, ": unknown") {
		t.Errorf("an unknown fact still has a line of its own:\n%s", plain)
	}
	if missing := card(M{"verified": nil}); !strings.Contains(missing, `<header><p class="run-verdict"><span class="badge ">Unknown</span></p>`) ||
		!strings.Contains(missing, `Not recorded: Product version, Environment profile, Backend, Agent profile, Skills mode / selection (declared)</span>`) {
		t.Errorf("a run without a verdict or any profile:\n%s", missing)
	}
	known := card(M{"verified": "failed", "product_version": "1.0", "execution_environment": M{"profile_id": "<env>", "backend": "container"},
		"agent_configuration": M{"profile_id": "lean", "skills": M{"mode": "selected", "selected": []any{"a"}}}})
	for _, want := range []string{`<header><p class="run-verdict"><span class="badge bad">Verification failed</span></p>`,
		`Environment profile: &lt;env&gt;<br>Backend: container (reported)<br>Agent profile: lean<br>Skills mode / selection (declared): selected; a</div>`} {
		if !strings.Contains(known, want) {
			t.Errorf("known card lacks %s:\n%s", want, known)
		}
	}
	if strings.Contains(known, "run-unknown") {
		t.Errorf("nothing is unknown, yet the card says so:\n%s", known)
	}
	if !strings.Contains(known, `<h3>P 1.0</h3>`) || !strings.Contains(plain, `<h3>P</h3>`) {
		t.Errorf("the card title is the product and its recorded version:\n%s\n%s", known, plain)
	}
	one := card(M{"verified": "succeeded", "product_version": "1.0", "execution_environment": M{"profile_id": "e", "backend": "container"},
		"agent_configuration": M{"profile_id": "lean"}})
	if !strings.Contains(one, `Agent profile: lean<br><span class="run-unknown">Not recorded: Skills mode / selection (declared)</span></div>`) {
		t.Errorf("a single unknown fact left the card:\n%s", one)
	}
}

// What a run did not record is said once and in plain words, not as a
// headline value on every line: "unknown" and "Unavailable" do not repeat.
func TestWhatWasNotRecordedIsSaidOnce(t *testing.T) {
	run := M{"runner": M{"type": "local"}}
	overview := ConfigurationOverview(run)
	if want := `<p class="small">Backend: local (legacy runner; capabilities unknown) · ` +
		`Not recorded: Environment profile, Agent profile, Skills mode / selection (declared). <a`; !strings.HasPrefix(overview, want) {
		t.Errorf("overview: %s", overview)
	}
	if all := ConfigurationOverview(M{"execution_environment": M{"profile_id": "e", "backend": "container"},
		"agent_configuration": M{"profile_id": "lean", "skills": M{"mode": "none"}}}); strings.Contains(all, "Not recorded") {
		t.Errorf("nothing is missing, yet the overview says so: %s", all)
	}
	section := ConfigurationSection(run)
	if strings.Contains(section, "<dd>unknown</dd>") || strings.Count(section, "Not recorded for this run: Environment profile, Agent profile, ") != 1 ||
		!strings.Contains(section, "<dt>Backend</dt><dd>local (legacy runner; capabilities unknown)</dd>") {
		t.Errorf("section: %s", section)
	}
	// An unknown cleanup is said by its own badge in the section, not a second time in the shared line.
	managed := ConfigurationSection(M{"execution_environment": M{"backend": "container"}})
	if strings.Contains(managed, "Environment cleanup.</p>") || strings.Count(managed, `<span class="badge ">unknown</span>`) != 1 ||
		!strings.Contains(managed, "Not recorded for this run: Environment profile, Agent profile, ") {
		t.Errorf("an unknown cleanup must be said once, by its badge: %s", managed)
	}
	strip := SummaryStrip(M{}, M{"usage_status": "unavailable"})
	if strings.Count(strip, "<dd>Not recorded<small>") != 3 || strings.Contains(strip, "navailable") || strings.Contains(strip, "<dd>Unknown<") {
		t.Errorf("strip: %s", strip)
	}
	if strip := SummaryStrip(M{}, M{"usage_status": "partial"}); !strings.Contains(strip, "<dd>Not recorded<small>partial</small>") {
		t.Errorf("a partial usage status must stay: %s", strip)
	}
	if strip := SummaryStrip(M{"product": M{"version": "2"}}, M{"elapsed_seconds": int64(5), "output_tokens": int64(1200), "usage_status": "complete"}); !strings.Contains(strip, "<dd>2<small>") ||
		!strings.Contains(strip, "<dd>5s<small>") || !strings.Contains(strip, "<dd>1,200<small>complete</small>") {
		t.Errorf("recorded values: %s", strip)
	}
	for _, compact := range []bool{false, true} {
		if card := AskCard(M{"measured": M{"tool_calls": int64(2)}}, 0, "", compact); strings.Contains(strings.ToLower(card), "output tokens") {
			t.Errorf("an ask without a token count names output tokens: %s", card)
		}
		if card := AskCard(M{"measured": M{"output_tokens": int64(7)}}, 0, "", compact); !strings.Contains(strings.ToLower(card), "output tokens") {
			t.Errorf("an ask with a token count lost it: %s", card)
		}
	}
	row := M{"dir": "r1", "run_id": "r1", "harness": "codex", "gates": int64(0), "asks": int64(0), "runner": M{"type": "local"}, "usage_status": "unavailable",
		"elapsed_seconds": int64(3), "tool_calls": int64(4), "failed_tool_calls": int64(0)}
	body := MatrixBody(M{"trial": M{"product": "P"}}, []M{row}, nil, M{}, map[string]M{"r1": {}}, "", nil)
	table := body[strings.Index(body, `id="measurements"`):]
	for _, want := range []string{"A dash (—) means the value was not recorded.", "<td>—<small>local (legacy runner; capabilities unknown)</small>",
		"<td>—</td>", "<td>—<small></small></td><td>0</td><td>—</td><td>—</td></tr>", "<dt>Output tokens</dt><dd>Not recorded</dd>"} {
		if !strings.Contains(body, want) {
			t.Errorf("overview page lacks %q", want)
		}
	}
	if strings.Contains(table[:strings.Index(table, "</table>")], "unknown</small>") || strings.Contains(body, "Unavailable") {
		t.Errorf("the table still repeats unknown or Unavailable:\n%s", table)
	}
	row["output_tokens"], row["credits"], row["agent_configuration"] = int64(9), 1.5, M{"profile_id": "lean", "skills": M{"mode": "none"}}
	body = MatrixBody(M{"trial": M{"product": "P"}}, []M{row}, nil, M{}, map[string]M{"r1": {}}, "", nil)
	for _, want := range []string{"<td>lean<small>Skills (declared): none</small></td>", "<td>9<small>unavailable</small></td><td>0</td><td>—</td><td>1.5</td></tr>",
		`<dd>9 <span class="small muted">(unavailable)</span></dd>`} {
		if !strings.Contains(body, want) {
			t.Errorf("overview page with recorded values lacks %q", want)
		}
	}
}

// A run cut off before anything was measured reads "Not recorded" on its card
// and a dash in the table: never "Unavailable", which the page no longer explains.
func TestARunWithoutMeasurementsNeverSaysUnavailable(t *testing.T) {
	row := M{"dir": "r1", "run_id": "r1", "harness": "codex", "gates": int64(0), "asks": int64(1), "usage_status": "partial"}
	data := M{"extraction_status": "ok", "asks": []any{M{"id": "ASK-001"}}}
	body := MatrixBody(M{"trial": M{"product": "P"}}, []M{row}, nil, M{}, map[string]M{"r1": data}, "", nil)
	for _, want := range []string{"<dt>Task time</dt><dd>Not recorded</dd>", "<dt>Tool calls / failed</dt><dd>Not recorded</dd>",
		`<dt>Output tokens</dt><dd>Not recorded <span class="small muted">(partial)</span></dd>`,
		`<p class="compact-cost">No measurements recorded</p>`,
		`report.html">r1</a><small>—</small></td>`, "<td>—</td><td>—<small></small></td><td>—<small>partial</small></td><td>1</td><td>—</td><td>—</td></tr>"} {
		if !strings.Contains(body, want) {
			t.Errorf("overview page lacks %q", want)
		}
	}
	full := AskCard(M{"id": "ASK-001"}, 0, "", false)
	if strings.Contains(body+full, "Unavailable") || strings.Count(full, "<dd>Not recorded</dd>") != 2 {
		t.Errorf("an unmeasured run or ask still says Unavailable:\n%s", full)
	}
	// One of a pair recorded: the other is a dash, and a recorded zero stays a zero.
	row["tool_calls"], row["elapsed_seconds"] = int64(0), int64(0)
	data = M{"extraction_status": "ok", "asks": []any{M{"id": "ASK-001", "measured": M{"span_seconds": int64(0), "tool_calls": int64(3)}}}}
	body = MatrixBody(M{"trial": M{"product": "P"}}, []M{row}, nil, M{}, map[string]M{"r1": data}, "", nil)
	for _, want := range []string{"<dt>Task time</dt><dd>0s</dd>", "<dt>Tool calls / failed</dt><dd>0 / —</dd>",
		`<p class="compact-cost">0s span · 3 calls</p>`, "<td>0s</td><td>0 / —<small></small></td>"} {
		if !strings.Contains(body, want) {
			t.Errorf("overview page with part of the measurements lacks %q", want)
		}
	}
}

// TestTechnicalComparisonTableCanBeReachedAtAnyWidth: the wide table sits in
// its own keyboard-focusable scroll region with a visible hint that the
// script hides when every column fits.
func TestTechnicalComparisonTableCanBeReachedAtAnyWidth(t *testing.T) {
	body := MatrixBody(M{"trial": M{"product": "P"}}, nil, nil, M{}, nil, "", nil)
	want := `<p class="scroll-hint" data-scroll-hint>Scroll the table sideways to see all 12 columns.</p>` +
		`<div class="table-wrap" tabindex="0" role="region" aria-label="Technical comparison table"><table>`
	if !strings.Contains(body, want) {
		t.Fatalf("matrix body lacks the scroll hint and region:\n%s", body)
	}
	if got := strings.Count(body, `<th scope="col">`); got != 12 {
		t.Fatalf("the hint names 12 columns, the table has %d", got)
	}
	page := Page("T", body, "", "matrix", false)
	// In print the box cannot scroll, so the table is tightened to fit the paper.
	for _, rule := range []string{"#measurements th { white-space: normal }", ".scroll-hint {", "[data-scroll-hint]",
		"  #measurements table { min-width: 0; font-size: 10px }"} {
		if !strings.Contains(page, rule) {
			t.Errorf("page lacks %q", rule)
		}
	}
}

// With one run there is nothing to compare: the overview says so in its title,
// headings and intro, and leaves out the controls that pick runs to compare.
func TestOverviewOfOneRunIsNotAComparePage(t *testing.T) {
	row := func(id string) M {
		return M{"dir": id, "run_id": id, "harness": "codex", "gates": int64(0), "asks": int64(0), "verified": "succeeded"}
	}
	body := func(rows ...M) string {
		registers := map[string]M{}
		for _, r := range rows {
			registers[r["dir"].(string)] = M{}
		}
		return MatrixBody(M{"trial": M{"product": "P"}}, rows, make([]M, len(rows)), M{"wall_clock_comparable": true}, registers, "", nil)
	}
	one := body(row("r1"))
	for _, want := range []string{
		`<h2>What this run asked for</h2><p>1 run</p></div>` +
			`<p class="section-intro">The changes this run asked the product for, with its evidence status and measured costs. ` +
			`Record another run of this trial to compare runs side by side.</p>`,
		`<header><p class="run-verdict"><span class="badge good">Verified success</span></p><p class="run-id">r1</p><h3>`,
		`<section class="section" id="measurements"><h2>Run measurements</h2>`,
		`role="region" aria-label="Run measurements table"><table>`,
		`<h2>What this run was made with</h2>`,
	} {
		if !strings.Contains(one, want) {
			t.Errorf("one run: missing %q in\n%s", want, one)
		}
	}
	for _, not := range []string{"What each run asked for", "Compare selected", "data-select-run", `class="toolbar`, "Technical comparison", "1 runs", "Can these runs be compared?"} {
		if strings.Contains(one, not) {
			t.Errorf("one run: still has %q", not)
		}
	}
	two := body(row("r1"), row("r2"))
	for _, want := range []string{`<h2>What each run asked for</h2><p>2 runs across 2 configurations</p>`, "Compare selected",
		`<input type="checkbox" data-select-run checked>r2</label>`, `<h2>Technical comparison</h2>`, `aria-label="Technical comparison table"`,
		`<h2>Can these runs be compared?</h2>`} {
		if !strings.Contains(two, want) {
			t.Errorf("two runs: missing %q", want)
		}
	}
	if none := body(); !strings.Contains(none, `<h2>What each run asked for</h2><p>0 runs across 0 configurations</p>`) {
		t.Errorf("no runs: the page changed:\n%s", none)
	}
	for _, c := range []struct {
		runs, cells     int
		title, subtitle string
	}{
		{1, 1, "P <x>: run overview", "t <y> / 1 run"},
		{2, 1, "P <x>: compare runs", "t <y> / 2 runs / 1 configurations"},
		{0, 0, "P <x>: compare runs", "t <y> / 0 runs / 0 configurations"},
	} {
		if got := OverviewTitle("P <x>", c.runs); got != c.title {
			t.Errorf("title for %d runs: %q", c.runs, got)
		}
		if got := OverviewSubtitle("t <y>", c.runs, c.cells); got != c.subtitle {
			t.Errorf("subtitle for %d runs: %q", c.runs, got)
		}
	}
}
