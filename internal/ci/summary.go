package ci

import (
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/royosherove/ajx/internal/util"
)

// SummaryFile is the Markdown summary's name in the output folder.
const SummaryFile = "ci-summary.md"

// Limits that keep the summary readable, and under GitHub's 65536-character
// limit for a comment, however much was reported.
const (
	summaryRuns    = 25
	summaryAsks    = 5
	summaryReasons = 12
	summaryFailed  = 12
	summaryText    = 140
	summaryNote    = 600
	summaryBytes   = 60000
)

var (
	decisionMark = map[string]string{Passed: "✅", Failed: "❌", Inconclusive: "⚠️"}
	mdSpace      = regexp.MustCompile(`\s+`)
	// GitHub turns many plain forms into links after Markdown: mentions, issue
	// and commit references, addresses, advisories, emoji and math. A zero-width
	// space (or an entity) inside each form keeps the text as text.
	mdEscape = strings.NewReplacer(`\`, `\\`, "`", "\\`", `*`, `\*`, `_`, `\_`, `[`, `\[`, `]`, `\]`, `|`, `\|`,
		`~`, `\~`, `&`, `&amp;`, `<`, `&lt;`, `>`, `&gt;`, `@`, `@&#8203;`, `#`, `#&#8203;`, `://`, `:&#47;&#47;`,
		`/`, `/&#8203;`, `$`, `<span>$</span>`)
	mdColon  = regexp.MustCompile(`:([A-Za-z0-9_+-])`) // :emoji:, mailto:x
	mdWWW    = regexp.MustCompile(`(?i)www\.`)
	mdHyphen = regexp.MustCompile(`(?i)([A-Za-z0-9])-([0-9])|(ghsa)-`) // GH-1, CVE-2024-1, GHSA-xxxx
	mdHex    = regexp.MustCompile(`\b[0-9a-fA-F]{7,}\b`)
)

// mdText makes reported text (check names, ask titles, messages: written by
// users, products or models) safe in a Markdown table cell or list item: one
// line, cut to a limit, with no markup, link, HTML or @mention left active.
func mdText(v any, limit int) string {
	s := strings.TrimSpace(mdSpace.ReplaceAllString(util.Str(v), " "))
	if util.Clip(s, limit) != s {
		s = strings.TrimRight(util.Clip(s, limit-3), " ") + "..."
	}
	s = mdEscape.Replace(s)
	s = mdWWW.ReplaceAllStringFunc(s, func(m string) string { return m[:3] + "&#46;" })
	s = mdHyphen.ReplaceAllString(s, "$1$3-&#8203;$2")
	s = mdColon.ReplaceAllString(s, ":&#8203;$1")
	return mdHex.ReplaceAllStringFunc(s, func(m string) string { // a commit id: break it into short pieces
		var b strings.Builder
		for i := 0; i < len(m); i += 6 {
			if i > 0 {
				b.WriteString("&#8203;")
			}
			b.WriteString(m[i:min(i+6, len(m))])
		}
		return b.String()
	})
}

// mdCode shows an identifier or path as code; a backtick cannot end it early.
func mdCode(v any) string {
	if util.Str(v) == "" {
		return "n/a"
	}
	return "`" + strings.NewReplacer("`", "'", "|", "¦").Replace(mdSpace.ReplaceAllString(util.Str(v), " ")) + "`"
}

// ourCommand is a command of ajx's own in a message. As text it could not be
// copied: mdText puts spaces of no width into it.
var ourCommand = regexp.MustCompile("`ajx (?:run|ci|status) [^`\n]*`")

// mdMessage is mdText that keeps ajx's own commands whole, as code.
func mdMessage(s string) string {
	var b strings.Builder
	left := 2 * summaryText
	if strings.Contains(s, "--cleaned-by-hand`") { // the words between the commands are their order
		left = len(s)
	}
	for s != "" {
		at := ourCommand.FindStringIndex(s)
		if at == nil {
			at = []int{len(s), len(s)}
		}
		if text := s[:at[0]]; strings.TrimSpace(text) != "" && left > 0 {
			b.WriteString(mdText(text, left) + " ")
			left -= len(text)
		}
		if command := s[at[0]:at[1]]; command != "" && !strings.Contains(command, "|") {
			b.WriteString(command + " ")
		} else if command != "" {
			b.WriteString(mdText(command, summaryText) + " ")
		}
		s = s[at[1]:]
	}
	return strings.TrimSpace(b.String())
}

func orNA(v any) string {
	if v == nil || util.Str(v) == "" {
		return "n/a"
	}
	return mdText(v, summaryText)
}

func seconds(v any) string {
	if f, ok := util.Num(v); ok {
		return fmt.Sprintf("%.1f s", f)
	}
	return "n/a"
}

// CleanupText says for how many attempts the cleanup is confirmed, or "" when no attempt was made. A
// planned run that never started is not counted; one that left a folder without a record is.
func CleanupText(result util.M) string {
	attempts := 0
	for _, r := range util.Maps(result["runs"]) {
		if r["outcome"] != "missing" || util.Get(r, "cleanup", "confirmed") != true {
			attempts++
		}
	}
	if attempts == 0 {
		return ""
	}
	return fmt.Sprintf("cleanup confirmed for %d of %d", util.Int(util.Get(result, "coverage", "cleanup_confirmed"), 0), attempts)
}

// SummaryMarkdown renders a result document as Markdown: the verdict first,
// then the checks, time and cost, the top asks and where the files are. It
// reads the result and the runs' saved asks and measurements; it calls no
// model and posts nothing. The same text suits a GitHub step summary and a
// pull request comment.
func SummaryMarkdown(result util.M) string {
	var b strings.Builder
	line := func(format string, a ...any) { fmt.Fprintf(&b, format+"\n", a...) }
	decision := util.Str(result["decision"])
	// An evaluation that ended before any run has no artifacts.output_dir yet.
	out := util.OrStr(util.S(util.Get(result, "artifacts", "output_dir")), util.S(result["output_dir"]))
	rel := func(p any) string {
		path := util.S(p)
		if r, err := filepath.Rel(out, path); out != "" && err == nil && !strings.HasPrefix(r, "..") {
			path = filepath.ToSlash(r)
		}
		return mdCode(path)
	}

	resultFile := "the result file"
	if p := util.Get(result, "artifacts", "result"); p != nil {
		resultFile = rel(p)
	}
	line("## AJX: %s %s", decisionMark[decision], decision)
	head := []string{}
	if product := util.S(util.Get(result, "trial", "product")); product != "" {
		head = append(head, "**"+mdText(product, summaryText)+"**")
	}
	if id := util.S(util.Get(result, "trial", "id")); id != "" {
		head = append(head, "trial "+mdCode(id))
	}
	if cov := util.MapOr(result["coverage"]); len(cov) > 0 {
		planned := util.Int(cov["planned"], 0)
		head = append(head, fmt.Sprintf("%d of %d runs passed", util.Int(cov["passed"], 0), planned))
		if cleanups := CleanupText(result); cleanups != "" {
			head = append(head, cleanups)
		}
		head = append(head, fmt.Sprintf("reports complete for %d of %d", util.Int(cov["reports_complete"], 0), planned))
	}
	noted := 0
	for _, r := range util.Maps(result["runs"]) {
		noted += len(util.List(util.Get(r, "verification", "check_notes")))
	}
	if noted > 0 {
		head = append(head, fmt.Sprintf("**%d check(s) in doubt, see below**", noted))
	}
	for _, c := range util.Maps(result["cells"]) {
		if target, ok := util.Num(c["target"]); ok && target < 1 {
			head = append(head, fmt.Sprintf("target for %s: %s of its runs", mdCode(c["cell"]), rateText(target)))
		}
	}
	if only := util.Strings(util.Get(result, "plan", "only_cells")); len(only) > 0 {
		head = append(head, "only cells "+mdText(strings.Join(only, ", "), summaryText))
	}
	if len(head) > 0 {
		line("")
		line("%s", strings.Join(head, " · "))
	}
	// The notes on checks have a list of their own, whole, below: here they would push other reasons out.
	if reasons := slices.DeleteFunc(util.Maps(result["reasons"]), func(r util.M) bool { return r["code"] == "check_note" }); len(reasons) > 0 {
		line("")
		rank := map[string]int{SevFailure: 0, SevInconclusive: 1, SevWarning: 2}
		sort.SliceStable(reasons, func(i, j int) bool {
			return rank[util.S(reasons[i]["severity"])] < rank[util.S(reasons[j]["severity"])]
		})
		for i, r := range reasons {
			if i == summaryReasons {
				line("- %d more reasons are in %s.", len(reasons)-i, resultFile)
				break
			}
			where := util.OrStr(util.S(r["run_id"]), util.S(r["cell"]))
			if where != "" {
				where = " (" + mdCode(where) + ")"
			}
			message := mdMessage(util.Str(r["message"]))
			if r["code"] == "env_taken_as_text" { // its end is the way out
				message = mdText(r["message"], summaryNote)
			}
			line("- **%s** %s%s: %s", mdText(r["severity"], summaryText), mdCode(r["code"]), where, message)
		}
	}

	runs := util.Maps(result["runs"])
	shown := runs
	if len(shown) > summaryRuns {
		shown = shown[:summaryRuns]
	}
	more := func() {
		if len(runs) > len(shown) {
			line("")
			line("%d more runs are in %s.", len(runs)-len(shown), resultFile)
		}
	}
	if len(runs) > 0 {
		line("")
		line("### Checks")
		line("")
		line("| Run | Outcome | Checks passed | Cleanup | Report |")
		line("|---|---|---|---|---|")
		var failed, notes []string
		for _, r := range shown {
			v := util.MapOr(r["verification"])
			checks := "n/a"
			if v["total"] != nil {
				checks = fmt.Sprintf("%d of %d", util.Int(v["passed"], 0), util.Int(v["total"], 0))
			}
			cleanup := orNA(util.Get(r, "cleanup", "status"))
			if util.Get(r, "cleanup", "confirmed") != true {
				cleanup += ", not confirmed"
			}
			report := "complete"
			if r["report_complete"] != true {
				report = "incomplete"
			}
			outcome := util.Str(r["outcome"])
			if problem := util.S(r["worker_problem"]); problem != "" {
				outcome += ": " + problem
			}
			outcome = mdText(outcome, summaryText)
			if n := len(util.List(v["check_notes"])); n > 0 { // their words are below the table
				outcome += fmt.Sprintf(" (%d check(s) in doubt)", n)
			}
			line("| %s | %s | %s | %s | %s |", mdCode(r["run_id"]), outcome, checks, cleanup, report)
			for _, note := range util.Strings(v["check_notes"]) {
				notes = append(notes, "- "+mdCode(r["run_id"])+": "+mdText(note, summaryNote))
			}
			for _, c := range util.Maps(v["checks"]) {
				if c["passed"] != true {
					item := "- " + mdCode(r["run_id"]) + ": " + mdText(c["name"], summaryText)
					if detail := util.S(c["detail"]); detail != "" {
						item += " (" + mdText(detail, summaryText) + ")"
					}
					failed = append(failed, item)
				}
			}
		}
		more()
		if len(failed) > 0 {
			line("")
			line("Checks that did not pass:")
			line("")
			if len(failed) > summaryFailed {
				failed = append(failed[:summaryFailed:summaryFailed], fmt.Sprintf("- %d more failed checks are in %s.",
					len(failed)-summaryFailed, resultFile))
			}
			line("%s", strings.Join(failed, "\n"))
		}

		if len(notes) > 0 {
			line("")
			line("Checks in doubt (the verdict stands, and can say something else than it seems to):")
			line("")
			if len(notes) > summaryFailed {
				notes = notes[:summaryFailed:summaryFailed]
			}
			if noted > len(notes) {
				notes = append(notes, fmt.Sprintf("- %d more notes are in %s.", noted-len(notes), resultFile))
			}
			line("%s", strings.Join(notes, "\n"))
		}

		line("")
		line("### Time and cost")
		line("")
		line("| Run | Model | Task time | Tool calls (failed) | Output tokens |")
		line("|---|---|---|---|---|")
		for _, r := range shown {
			task := util.MapOr(util.ReadMap(util.S(util.Get(r, "artifacts", "measurements")))["task_summary"])
			model := util.OrStr(strings.Join(util.Strings(task["model_ids"]), ", "), util.S(r["model"]))
			calls := "n/a"
			if task["tool_calls"] != nil {
				calls = fmt.Sprintf("%d (%d)", util.Int(task["tool_calls"], 0), util.Int(task["failed_tool_calls"], 0))
			}
			tokens := "n/a"
			if task["output_tokens"] != nil {
				tokens = fmt.Sprint(util.Int(task["output_tokens"], 0))
			}
			line("| %s | %s | %s | %s | %s |", mdCode(r["run_id"]), mdCode(util.Clip(model, 60)), seconds(r["execute_seconds"]), calls, tokens)
		}
		more()
		line("")
		note := "Task time is the worker's wall clock. Tool calls and output tokens are what the harness reported for the task; `n/a` means not reported. Reporting calls are not counted."
		if a, err := util.ParseTS(util.S(result["started_at"])); err == nil {
			if z, err := util.ParseTS(util.S(result["finished_at"])); err == nil {
				note = fmt.Sprintf("The whole evaluation took %.1f s. ", z.Sub(a).Seconds()) + note
			}
		}
		line("%s", note)

		line("")
		line("### Top asks")
		line("")
		type ask struct {
			title, status, evidence string
			seen                    []string
		}
		var asks []*ask
		byTitle := map[string]*ask{}
		total, withAsks := 0, 0
		var unread []string // no register of asks: what the run asked for is not known
		// Each run lists its asks in priority order: take every run's first ask, then every second one.
		lists := make([][]util.M, len(shown))
		deepest := 0
		for i, r := range shown {
			if p := util.S(util.Get(r, "artifacts", "run_json")); p != "" {
				register := util.ReadMap(filepath.Join(filepath.Dir(p), "asks.json"))
				if lists[i] = util.Maps(register["asks"]); len(lists[i]) == 0 && register["extraction_status"] != "ok" {
					unread = append(unread, mdCode(r["run_id"]))
				}
			} else {
				unread = append(unread, mdCode(r["run_id"]))
			}
			total += len(lists[i])
			if len(lists[i]) > 0 {
				withAsks++
			}
			if len(lists[i]) > deepest {
				deepest = len(lists[i])
			}
		}
		for rank := 0; rank < deepest && len(asks) < summaryAsks; rank++ {
			for i, r := range shown {
				if rank >= len(lists[i]) {
					continue
				}
				a := lists[i][rank]
				title := util.S(a["title"])
				if title == "" {
					continue
				}
				if byTitle[title] == nil {
					if len(asks) == summaryAsks {
						continue
					}
					byTitle[title] = &ask{title: title, status: util.S(a["evidence_status"]),
						evidence: strings.Join(util.Strings(a["event_refs"]), ", ")}
					asks = append(asks, byTitle[title])
				}
				byTitle[title].seen = append(byTitle[title].seen, mdCode(r["run_id"])+" "+mdCode(util.Clip(util.Str(a["id"]), 20)))
			}
		}
		if len(asks) == 0 {
			line("No asks are recorded. A run whose report is incomplete has none yet.")
		} else {
			line("| Ask | Seen in | Status | Evidence |")
			line("|---|---|---|---|")
			for _, a := range asks {
				seen := a.seen
				if len(seen) > 3 {
					seen = append(seen[:3:3], fmt.Sprintf("and %d more", len(a.seen)-3))
				}
				line("| %s | %s | %s | %s |", mdText(a.title, summaryText), strings.Join(seen, ", "),
					mdCode(util.Clip(a.status, 40)), mdCode(util.Clip(a.evidence, summaryText)))
			}
			line("")
			line("Asks recorded: %d, in %d of %d runs. Each run's `asks.md` has the full text and the evidence.", total, withAsks, len(shown)-len(unread))
		}
		if len(unread) > 0 {
			line("")
			line("Not counted: %s. No register of asks, so what it asked for is not known.", strings.Join(unread, ", "))
		}
	}

	art := util.MapOr(result["artifacts"])
	var files []string
	for _, key := range []string{"result", "junit", "doctor", "matrix_report", "matrix_markdown"} {
		if art[key] != nil {
			files = append(files, rel(art[key]))
		}
	}
	if out != "" || len(files) > 0 {
		line("")
		line("### Artifacts")
		line("")
		if out != "" {
			line("Output folder: %s", mdCode(out))
			line("")
		}
		if len(files) > 0 {
			line("- %s", strings.Join(files, ", "))
		}
		for _, r := range shown {
			var reports []string
			for _, key := range []string{"report", "journey", "asks"} {
				if p := util.Get(r, "artifacts", key); p != nil {
					reports = append(reports, rel(p))
				}
			}
			if len(reports) > 0 {
				line("- %s: %s", mdCode(r["run_id"]), strings.Join(reports, ", "))
			}
		}
	}
	md := b.String()
	if len(md) > summaryBytes {
		md = md[:summaryBytes-1000] // room for the note below
		if len(resultFile) > 800 {
			resultFile = "the result file"
		}
		md = md[:strings.LastIndex(md, "\n")+1] + "\nThe summary was cut here to fit a comment; " +
			resultFile + " has the rest.\n"
	}
	return md
}

// Summary is the Markdown this evaluation last published, or the current
// result rendered when nothing was published (a refused invocation).
func (s *Session) Summary() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.summary != "" {
		return s.summary
	}
	return SummaryMarkdown(s.result)
}

// SummaryPath is where this evaluation's Markdown summary was written ("" = not written).
func (s *Session) SummaryPath() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.written.summary
}
