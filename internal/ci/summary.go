package ci

import (
	"fmt"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/royosherove/ajx/internal/util"
)

// SummaryFile is the Markdown summary's name in the output folder.
const SummaryFile = "ci-summary.md"

// Limits that keep the summary readable as a pull request comment.
const (
	summaryRuns = 25
	summaryAsks = 5
	summaryText = 140
)

var (
	decisionMark = map[string]string{Passed: "✅", Failed: "❌", Inconclusive: "⚠️"}
	mdSpace      = regexp.MustCompile(`\s+`)
	mdEscape     = strings.NewReplacer(`\`, `\\`, "`", "\\`", `*`, `\*`, `_`, `\_`, `[`, `\[`, `]`, `\]`, `|`, `\|`,
		`~`, `\~`, `#`, `\#`, `&`, `&amp;`, `<`, `&lt;`, `>`, `&gt;`, `@`, `&#64;`)
)

// mdText makes reported text (check names, ask titles, messages: written by
// users, products or models) safe in a Markdown table cell or list item: one
// line, cut to a limit, with no markup, link, HTML or @mention left active.
func mdText(v any, limit int) string {
	s := strings.TrimSpace(mdSpace.ReplaceAllString(util.Str(v), " "))
	if util.Clip(s, limit) != s {
		s = strings.TrimRight(util.Clip(s, limit-3), " ") + "..."
	}
	return mdEscape.Replace(s)
}

// mdCode shows an identifier or path as code; a backtick cannot end it early.
func mdCode(v any) string {
	return "`" + strings.ReplaceAll(mdSpace.ReplaceAllString(util.Str(v), " "), "`", "'") + "`"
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

// SummaryMarkdown renders a result document as Markdown: the verdict first,
// then the checks, time and cost, the top asks and where the files are. It
// reads the result and the runs' saved asks and measurements; it calls no
// model and posts nothing. The same text suits a GitHub step summary and a
// pull request comment.
func SummaryMarkdown(result util.M) string {
	var b strings.Builder
	line := func(format string, a ...any) { fmt.Fprintf(&b, format+"\n", a...) }
	decision := util.Str(result["decision"])
	out := util.S(util.Get(result, "artifacts", "output_dir"))
	rel := func(p any) string {
		path := util.S(p)
		if r, err := filepath.Rel(out, path); out != "" && err == nil && !strings.HasPrefix(r, "..") {
			path = filepath.ToSlash(r)
		}
		return mdCode(path)
	}

	line("## AJX: %s %s", decisionMark[decision], decision)
	line("")
	head := []string{}
	if product := util.S(util.Get(result, "trial", "product")); product != "" {
		head = append(head, "**"+mdText(product, summaryText)+"**")
	}
	if id := util.S(util.Get(result, "trial", "id")); id != "" {
		head = append(head, "trial "+mdCode(id))
	}
	if cov := util.MapOr(result["coverage"]); len(cov) > 0 {
		planned := util.Int(cov["planned"], 0)
		head = append(head, fmt.Sprintf("%d of %d runs passed", util.Int(cov["passed"], 0), planned),
			fmt.Sprintf("cleanup confirmed for %d of %d", util.Int(cov["cleanup_confirmed"], 0), planned),
			fmt.Sprintf("reports complete for %d of %d", util.Int(cov["reports_complete"], 0), planned))
	}
	if len(head) > 0 {
		line("%s", strings.Join(head, " · "))
	}
	if reasons := util.Maps(result["reasons"]); len(reasons) > 0 {
		line("")
		rank := map[string]int{SevFailure: 0, SevInconclusive: 1, SevWarning: 2}
		sort.SliceStable(reasons, func(i, j int) bool {
			return rank[util.S(reasons[i]["severity"])] < rank[util.S(reasons[j]["severity"])]
		})
		for _, r := range reasons {
			where := util.OrStr(util.S(r["run_id"]), util.S(r["cell"]))
			if where != "" {
				where = " (" + mdCode(where) + ")"
			}
			line("- **%s** %s%s: %s", mdText(r["severity"], summaryText), mdCode(r["code"]), where, mdText(r["message"], 2*summaryText))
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
			line("%d more runs are in %s.", len(runs)-len(shown), rel(util.Get(result, "artifacts", "result")))
		}
	}
	if len(runs) > 0 {
		line("")
		line("### Checks")
		line("")
		line("| Run | Outcome | Checks passed | Cleanup | Report |")
		line("|---|---|---|---|---|")
		var failed []string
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
			line("| %s | %s | %s | %s | %s |", mdCode(r["run_id"]), mdText(r["outcome"], summaryText), checks, cleanup, report)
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
			line("%s", strings.Join(failed, "\n"))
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
			line("| %s | %s | %s | %s | %s |", mdCode(r["run_id"]), orNA(model), seconds(r["execute_seconds"]), calls, tokens)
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
		total := 0
		// Each run lists its asks in priority order: take every run's first ask, then every second one.
		for rank, any := 0, true; any; rank++ {
			any = false
			for _, r := range runs {
				list := util.Maps(util.ReadMap(filepath.Join(filepath.Dir(util.S(util.Get(r, "artifacts", "run_json"))), "asks.json"))["asks"])
				if util.Get(r, "artifacts", "run_json") == nil || rank >= len(list) {
					continue
				}
				any = true
				total++
				a := list[rank]
				title := util.S(a["title"])
				if byTitle[title] == nil {
					byTitle[title] = &ask{title: title, status: util.S(a["evidence_status"]),
						evidence: strings.Join(util.Strings(a["event_refs"]), ", ")}
					asks = append(asks, byTitle[title])
				}
				byTitle[title].seen = append(byTitle[title].seen, mdCode(r["run_id"])+" "+mdText(a["id"], 20))
			}
		}
		if len(asks) == 0 {
			line("No asks were recorded.")
		} else {
			line("| Ask | Seen in | Status | Evidence |")
			line("|---|---|---|---|")
			for i, a := range asks {
				if i == summaryAsks {
					break
				}
				seen := a.seen
				if len(seen) > 3 {
					seen = append(seen[:3:3], fmt.Sprintf("and %d more", len(a.seen)-3))
				}
				line("| %s | %s | %s | %s |", mdText(a.title, summaryText), strings.Join(seen, ", "), orNA(a.status), orNA(a.evidence))
			}
			line("")
			line("%d asks in %d runs; each run's `asks.md` has the full text and the evidence.", total, len(runs))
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
	return b.String()
}

// SummaryPath is where this evaluation's Markdown summary was written ("" = not written).
func (s *Session) SummaryPath() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.written.summary
}
