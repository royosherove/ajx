package export

// Tests for the one-ask issue text. Synthetic run directories only; every
// planted secret, name and address below is invented and built from pieces.

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/royosherove/ajx/internal/render/paritytest"
	"github.com/royosherove/ajx/internal/render/pyfmt"
	"github.com/royosherove/ajx/internal/util"
)

// Invented values that look like the real thing; split so no scanner reads them as real.
var (
	fakeCloudKey = "AK" + "IA" + "FAKEFAKEFAKE0000"
	fakeHubToken = "gh" + "p_" + strings.Repeat("Fake0", 8)
	fakeModelKey = "sk" + "-" + "fake-" + strings.Repeat("0a", 12)
	fakeWebToken = "ey" + "J" + strings.Repeat("a", 12) + "." + "ey" + "J" + strings.Repeat("b", 12) + "." + strings.Repeat("c", 12)
	fakePassword = "Fake-Pass-Word-1"
	otherHome    = "/ho" + "me/" + "fakeperson"
	macHome      = "/Us" + "ers/" + "fakeperson"
	winHome      = `C:\Us` + `ers\` + "fakeperson"
	fakeMail     = "fake.person" + "@" + "example.com"
	fakeKeyBlock = "-----BEGIN " + "RSA PRIVATE KEY-----\nFAKEFAKEFAKE\nFAKEFAKE\n-----END " + "RSA PRIVATE KEY-----"
	fakeAccount  = "123456789012"
)

func event(eid, kind string, extra util.M) util.M {
	ev := util.M{"eid": eid, "kind": kind}
	for k, v := range extra {
		ev[k] = v
	}
	return ev
}

func tool(eid, command, output string, failed bool) util.M {
	return event(eid, "tool", util.M{"name": "shell", "input": "command: " + command,
		"input_raw": util.M{"command": command}, "output": output, "is_error": failed})
}

func askOf(id, title string, refs ...string) util.M {
	list := make([]any, len(refs))
	for i, r := range refs {
		list[i] = r
	}
	return util.M{"id": id, "title": title, "requested_behavior": "Do the thing for " + id + ".",
		"how_observed": "It did not work.", "consequence": "Time was lost.", "workaround": nil,
		"verification": "Run it again; it must work.", "event_refs": list}
}

// issueRun writes a run directory with the given asks and events and returns it with its layout.
func issueRun(t *testing.T, asks []any, events []util.M, mutate func(run, state util.M)) (string, layoutT) {
	t.Helper()
	tmp := t.TempDir()
	if r, err := filepath.EvalSymlinks(tmp); err == nil {
		tmp = r // macOS: the temporary folder sits behind a link
	}
	l := layout(tmp)
	d := filepath.Join(tmp, "out", "runs", "f-r1")
	paths := util.M{}
	for k, v := range l.paths {
		paths[k] = v
	}
	state := util.M{"paths": paths, "execute": util.M{"stop_reason": "exit"}}
	run := util.M{"run_id": "f-r1", "product": util.M{"name": "prod", "version": "1.0"},
		"task_stop_reason": "exit", "task_outcome_verified": "succeeded"}
	if mutate != nil {
		mutate(run, state)
	}
	for name, v := range map[string]any{"state.json": state, "run.json": run, "asks.json": util.M{"asks": asks}} {
		if err := pyfmt.WriteJSON(filepath.Join(d, name), v); err != nil {
			t.Fatal(err)
		}
	}
	var lines []string
	for _, ev := range events {
		lines = append(lines, compactJSON(ev))
	}
	writeFile(t, filepath.Join(d, "events.jsonl"), strings.Join(lines, "\n")+"\n")
	return d, l
}

func issueText(t *testing.T, runDir string, l layoutT, id string) (string, util.M) {
	t.Helper()
	text, summary, err := AskIssue(runDir, id, ExportOpts{Home: l.home})
	if err != nil {
		t.Fatal(err)
	}
	return text, summary
}

var fenceLine = regexp.MustCompile("^(`{3,})(.*)$")

// outsideFences returns the lines of a text that are not inside a code block,
// and fails when a block is left open or text follows a closing fence.
func outsideFences(t *testing.T, text string) []string {
	t.Helper()
	var out []string
	open := ""
	for _, line := range strings.Split(text, "\n") {
		m := fenceLine.FindStringSubmatch(line)
		switch {
		case open == "" && m != nil:
			if m[2] != "text" {
				t.Errorf("unexpected fence opening: %q", line)
			}
			open = m[1]
		case open != "" && m != nil && len(m[1]) >= len(open) && strings.Trim(m[2], " ") == "":
			if m[1] != open {
				t.Errorf("block opened with %q closed by %q", open, line)
			}
			open = ""
		case open == "":
			out = append(out, line)
		}
	}
	if open != "" {
		t.Errorf("a code block is left open")
	}
	return out
}

// proseIsOurs fails when a line outside the code blocks carries, outside its
// code spans, anything a tracker would act on.
func proseIsOurs(t *testing.T, text string) {
	t.Helper()
	for _, line := range outsideFences(t, text) {
		bare := line
		for {
			loc := backticksRe.FindStringIndex(bare)
			if loc == nil {
				break
			}
			ticks := bare[loc[0]:loc[1]]
			end := -1
			for _, c := range backticksRe.FindAllStringIndex(bare[loc[1]:], -1) {
				if c[1]-c[0] == len(ticks) {
					end = loc[1] + c[1]
					break
				}
			}
			if end < 0 {
				t.Errorf("unclosed code span in %q", line)
				break
			}
			bare = bare[:loc[0]] + bare[end:]
		}
		for _, bad := range []string{"@", "http", "www.", "](", "<a", "#1", "!["} {
			if strings.Contains(bare, bad) {
				t.Errorf("%q outside code in line %q", bad, line)
			}
		}
	}
}

func TestIssueTextForTheBundledExampleStaysReadable(t *testing.T) {
	runDir := filepath.Join(paritytest.Root(), "docs", "example-report", "runs", "baseline-codex-r1")
	text, summary, err := AskIssue(runDir, "ASK-001", ExportOpts{Home: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"# `Make the quick-start export command executable`\n",
		"Ask `ASK-001` from an AJX trial of `Demo Export CLI` version `1.2.0`, run `baseline-codex-r1`.",
		"## Requested behavior\n\n```text\nUse the supported --output flag in the quick start, with a copyable CSV example.\n```\n",
		"## Failing command\n\nEvent `E-003`, tool `shell`, failed:\n\n```text\ndemo-export export --format csv --out report.csv\n```\n\nOutput:\n\n```text\nUnknown option: --out\n```\n",
		"## Other evidence from the run\n\nEvent `E-004`, tool `shell`:\n",
		"## Re-check\n\n```text\nRun the documented command in a fresh workspace; it must produce a 100-row CSV.\n```\n",
		"## Follow-up trial\n",
		"The command starts a new run of the agent, which can cost money:\n\n```text\najx ci trial.toml --output <new-folder>\n```\n",
	} {
		mustContain(t, text, want, "issue text")
	}
	mustNotContain(t, strings.Replace(text, "a marker such as `<secret removed>`", "", 1), "removed>", "issue text")
	if len(util.MapOr(summary["masked"])) != 0 {
		t.Errorf("the example needs no masking: %v", summary["masked"])
	}
	proseIsOurs(t, text)
}

func TestIssueTextMasksPlantedSecretsHomesAndAccountNames(t *testing.T) {
	leak := strings.Join([]string{
		"export AWS_ACCESS_KEY_ID=" + fakeCloudKey,
		"token " + fakeHubToken + " and key " + fakeModelKey,
		"curl -H 'Authorization: Bearer " + fakeWebToken + "' https://fakeperson:" + fakePassword + "@host.example.com/x",
		"db_password = \"" + fakePassword + "\"",
		"tool login --password " + fakePassword + " --user fakeperson",
		"Account: " + fakeAccount + " arn:aws:iam::" + fakeAccount + ":role/fake",
		"cat " + otherHome + "/.config/x " + macHome + "/y " + winHome + `\z`,
		"mail " + fakeMail,
		fakeKeyBlock,
	}, "\n")
	asks := []any{askOf("ASK-001", "Leak "+fakeHubToken, "E-001", "E-002")}
	asks[0].(util.M)["requested_behavior"] = "Stop printing " + fakeModelKey + " for " + fakeMail
	var l layoutT
	runDir, l := issueRun(t, asks, nil, nil)
	events := []util.M{tool("E-001", leak, leak+"\nran in "+l.paths["workspace"]+"/src under "+l.home+"/notes", true),
		event("E-002", "text", util.M{"text": "I saw " + fakeCloudKey + " in " + otherHome})}
	var lines []string
	for _, ev := range events {
		lines = append(lines, compactJSON(ev))
	}
	writeFile(t, filepath.Join(runDir, "events.jsonl"), strings.Join(lines, "\n")+"\n")
	text, summary := issueText(t, runDir, l, "ASK-001")
	for _, bad := range []string{fakeCloudKey, fakeHubToken, fakeModelKey, fakeWebToken, fakePassword, "fakeperson",
		fakeAccount, fakeMail, "FAKEFAKE", l.home, l.paths["workspace"]} {
		mustNotContain(t, text, bad, "issue text")
	}
	for _, want := range []string{"<secret removed>", "<private key removed>", "<account removed>", "<user removed>",
		"<email removed>", "/workspace/src", "~/notes"} {
		mustContain(t, text, want, "issue text")
	}
	masked := util.MapOr(summary["masked"])
	for _, kind := range MaskKinds {
		if util.Int(masked[kind], 0) < 1 {
			t.Errorf("masked count for %s: %v", kind, masked[kind])
		}
	}
	if got := strings.Join(util.Strings(summary["masked_order"]), "|"); got != strings.Join(MaskKinds, "|") {
		t.Errorf("masked order: %s", got)
	}
	proseIsOurs(t, text)
}

func TestIssueTextKeepsRunTextInsideItsCodeBlocks(t *testing.T) {
	hostile := "ok\n```\n# Injected heading\n@fakeperson please see https://host.example.com [x](https://host.example.com) fixes #1\n" +
		"````\n~~~\n<a href=\"https://host.example.com\">x</a>\n`````` six"
	ask := askOf("ASK-001", "Title with `ticks` @fakeperson [x](https://host.example.com)\n\n# heading #1", "E-001", "E-002")
	ask["requested_behavior"] = hostile
	ask["verification"] = "```\n@fakeperson"
	runDir, l := issueRun(t, []any{ask}, []util.M{
		tool("E-001", hostile, hostile, true),
		event("E-002 `x` @fakeperson\n# h", "text", util.M{"text": hostile}),
	}, func(run, state util.M) {
		run["product"] = util.M{"name": "prod @fakeperson\n\n# h", "version": "`1` https://host.example.com"}
		run["task_stop_reason"] = "timeout @fakeperson"
		run["task_outcome_verified"] = "failed [x](https://host.example.com)"
	})
	text, _ := issueText(t, runDir, l, "ASK-001")
	proseIsOurs(t, text)
	for _, line := range outsideFences(t, text) {
		if strings.HasPrefix(line, "#") && !regexp.MustCompile("^(# `|## (Requested behavior|What the agent saw|Consequence|"+
			"Failing command|Other evidence from the run|Re-check|Follow-up trial)$)").MatchString(line) {
			t.Errorf("heading from run text: %q", line)
		}
	}
	mustContain(t, text, "\n```````text\nok\n```\n# Injected heading\n", "issue text")
	mustContain(t, text, "Note: the agent's run did not complete (stop reason `timeout @fakeperson`)", "issue text")
	mustContain(t, text, "Note: the task's verified outcome was `failed [x](https://host.example.com)`.", "issue text")
}

func TestIssueTextCutsLongAndBinaryOutputWithAMarker(t *testing.T) {
	var many []string
	for i := 0; i < 500; i++ {
		many = append(many, "line "+util.Str(i))
	}
	long := strings.Repeat("x", 5000)
	binary := "a\x00\x01\x02\x1b[31mred\x7f\u202e\u2066b\r\nc\rd"
	refs := []string{}
	var events []util.M
	for i := 1; i <= 30; i++ {
		eid := "E-" + strings.Repeat("0", 3-len(util.Str(i))) + util.Str(i)
		refs = append(refs, eid)
		events = append(events, tool(eid, long, strings.Join(many, "\n"), i%2 == 0))
	}
	events[0]["output"] = binary
	ask := askOf("ASK-001", strings.Repeat("t", 900), refs...)
	for _, k := range []string{"requested_behavior", "how_observed", "consequence", "workaround", "verification"} {
		ask[k] = strings.Repeat(strings.Repeat("w", 99)+" ", 400)
	}
	runDir, l := issueRun(t, []any{ask}, events, nil)
	text, _ := issueText(t, runDir, l, "ASK-001")
	if n := utf8.RuneCountInString(text); n > 60000 {
		t.Errorf("text has %d characters; a tracker takes about 65,000", n)
	}
	for _, want := range []string{"[... 481 lines cut by ajx ...]", " [... 4800 more characters cut by ajx]",
		"line 11\n[... 481 lines cut by ajx ...]\nline 493\n", "Not shown here: `E-", " and 5 more. They are in the run's events.jsonl.",
		"# `" + strings.Repeat("t", 200) + "...`\n"} {
		mustContain(t, text, want, "issue text")
	}
	// Failing commands come first: E-002, E-004 ... fill the five shown events.
	mustContain(t, text, "## Failing command\n\nEvent `E-002`, tool `shell`, failed:", "issue text")
	mustNotContain(t, text, "## Other evidence", "issue text")
	ask["event_refs"] = []any{"E-001"}
	if err := pyfmt.WriteJSON(filepath.Join(runDir, "asks.json"), util.M{"asks": []any{ask}}); err != nil {
		t.Fatal(err)
	}
	text, _ = issueText(t, runDir, l, "ASK-001")
	mustContain(t, text, "```text\na\ufffdred\ufffdb\nc\nd\n```\n", "issue text")
	for _, r := range text {
		if r != '\n' && (r < 0x20 || r == 0x7f || r == 0x202e || r == 0x2066) {
			t.Fatalf("control character %U in the text", r)
		}
	}
}

func TestIssueTextNearbyInputs(t *testing.T) {
	asks := []any{
		askOf("ASK-001", "No failing command", "E-002", "E-003"),
		askOf("ASK-002", "Several events", "E-001", "E-001", "E-002", "E-009", "E-004"),
		askOf("ASK-003", "No events"),
		util.M{"id": "ASK-004"},
		util.M{"id": "../../etc"}, "junk", util.M{"id": 5},
	}
	events := []util.M{tool("E-001", "tool --bad", "no such flag", true), tool("E-002", "tool --help", "", false),
		event("E-003", "text", util.M{"text": "a note"}), event("E-004", "usage", nil)}
	runDir, l := issueRun(t, asks, events, nil)

	text, _ := issueText(t, runDir, l, "ask-001") // lower case is accepted
	mustContain(t, text, "## Failing command\n\nNo failing command was recorded for this ask.\n\n## Other evidence from the run\n\n"+
		"Event `E-002`, tool `shell`:\n\n```text\ntool --help\n```\n\nOutput: none recorded.\n\nEvent `E-003`, the agent's note:\n\n```text\na note\n```\n", "ASK-001")

	text, _ = issueText(t, runDir, l, "ASK-002")
	mustContain(t, text, "Event `E-001`, tool `shell`, failed:", "ASK-002")
	mustContain(t, text, "Event `E-009`: not found in the run's events.\n", "ASK-002")
	mustContain(t, text, "Event `E-004`: no command or text recorded.\n", "ASK-002")
	if strings.Count(text, "Event `E-001`") != 1 {
		t.Errorf("a repeated reference is shown once:\n%s", text)
	}

	text, _ = issueText(t, runDir, l, "ASK-003")
	mustContain(t, text, "## Failing command\n\nNo failing command was recorded for this ask.\n\n## Re-check\n", "ASK-003")
	text, _ = issueText(t, runDir, l, "ASK-004") // an ask with nothing but an id
	mustContain(t, text, "# (not recorded)\n", "ASK-004")

	wantErr := func(id, want string) {
		t.Helper()
		_, _, err := AskIssue(runDir, id, ExportOpts{Home: l.home})
		var ee *Error
		if !errors.As(err, &ee) || !strings.Contains(err.Error(), want) {
			t.Errorf("AskIssue(%q): %v, want %q", id, err, want)
		}
	}
	wantErr("ASK-009", "ask ASK-009 not found in f-r1; asks: ASK-001, ASK-002, ASK-003, ASK-004")
	wantErr("../../etc", "an ask id looks like ASK-001")
	wantErr("", "an ask id looks like ASK-001")

	if err := pyfmt.WriteJSON(filepath.Join(runDir, "asks.json"), util.M{"asks": []any{}}); err != nil {
		t.Fatal(err)
	}
	wantErr("ASK-001", "f-r1: no asks recorded in asks.json; there is nothing to export")
	writeFile(t, filepath.Join(runDir, "asks.json"), "{not json")
	wantErr("ASK-001", "f-r1: asks.json is unreadable in ")
	os.Remove(filepath.Join(runDir, "asks.json"))
	wantErr("ASK-001", "f-r1: cannot export an ask without asks.json in ")
	wantErr2 := filepath.Join(runDir, "nope")
	if _, _, err := AskIssue(wantErr2, "ASK-001", ExportOpts{}); err == nil || !strings.Contains(err.Error(), "run directory not found") {
		t.Errorf("missing run: %v", err)
	}
}

func TestIssueTextForARunThatFailedOrWasCutOff(t *testing.T) {
	runDir, l := issueRun(t, []any{askOf("ASK-001", "Cut off", "E-001")}, []util.M{tool("E-001", "tool", "partial", true)},
		func(run, state util.M) {
			delete(run, "task_stop_reason")
			run["task_outcome_verified"] = "failed"
			state["execute"] = util.M{"stop_reason": "interrupted", "interrupted": true}
		})
	// A cut-off run may also have half-written evidence and no rendered pages.
	f, err := os.OpenFile(filepath.Join(runDir, "events.jsonl"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString("{\"eid\": \"E-002\", \"kind\": \"tool\", \"outp\n\n[1, 2]\n\"text\"\n{\"eid\": 7}\n\xff\xfe{}")
	f.Close()
	text, _ := issueText(t, runDir, l, "ASK-001")
	mustContain(t, text, "Note: the agent's run did not complete (stop reason `interrupted`), so the evidence may be partial.\n", "issue text")
	mustContain(t, text, "Note: the task's verified outcome was `failed`.\n", "issue text")
	mustContain(t, text, "```text\npartial\n```\n", "issue text")
	os.Remove(filepath.Join(runDir, "run.json"))
	os.Remove(filepath.Join(runDir, "state.json"))
	os.Remove(filepath.Join(runDir, "events.jsonl"))
	text, summary := issueText(t, runDir, l, "ASK-001")
	mustContain(t, text, "Ask `ASK-001` from an AJX trial, run `f-r1`.", "issue text")
	mustContain(t, text, "Event `E-001`: not found in the run's events.\n", "issue text")
	if len(util.Strings(summary["warnings"])) != 1 {
		t.Errorf("warnings: %v", summary["warnings"])
	}
}

func TestExportAskIssueWritesOneFileAndKeepsAnExistingOne(t *testing.T) {
	runDir, l := issueRun(t, []any{askOf("ASK-001", "One", "E-001")}, []util.M{tool("E-001", "tool", "out", true)}, nil)
	dest := filepath.Join(filepath.Dir(filepath.Dir(runDir)), "share", "f-r1")
	summary, err := ExportAskIssue(runDir, dest, "ask-001", false, ExportOpts{Home: l.home})
	if err != nil {
		t.Fatal(err)
	}
	entries, _ := os.ReadDir(dest)
	if len(entries) != 1 || entries[0].Name() != "ASK-001-issue.md" || strings.Join(util.Strings(summary["files"]), "|") != "ASK-001-issue.md" {
		t.Fatalf("files: %v %v", entries, summary["files"])
	}
	want, _, _ := AskIssue(runDir, "ASK-001", ExportOpts{Home: l.home})
	got, _ := os.ReadFile(filepath.Join(dest, "ASK-001-issue.md"))
	if string(got) != want || !strings.HasSuffix(want, "\n") {
		t.Errorf("file differs from the text")
	}
	if _, err := ExportAskIssue(runDir, dest, "ASK-001", false, ExportOpts{Home: l.home}); err == nil ||
		!strings.HasSuffix(err.Error(), "/ASK-001-issue.md exists; pass --force to overwrite it") {
		t.Errorf("second export: %v", err)
	}
	// With force, a link left at the target is replaced, never written through.
	victim := filepath.Join(filepath.Dir(dest), "victim.txt")
	writeFile(t, victim, "keep me")
	os.Remove(filepath.Join(dest, "ASK-001-issue.md"))
	if err := os.Symlink(victim, filepath.Join(dest, "ASK-001-issue.md")); err != nil {
		t.Fatal(err)
	}
	if _, err := ExportAskIssue(runDir, dest, "ASK-001", true, ExportOpts{Home: l.home}); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(victim); string(data) != "keep me" {
		t.Errorf("wrote through the link: %q", data)
	}
}

// TestIssueParityWithPython builds the hostile runs above once more and
// compares the text and the summary of both implementations byte for byte.
func TestIssueParityWithPython(t *testing.T) {
	paritytest.Python(t)
	leak := "export AWS_ACCESS_KEY_ID=" + fakeCloudKey + " " + fakeHubToken + "\ncurl -H 'Authorization: Bearer " + fakeWebToken +
		"' https://fakeperson:" + fakePassword + "@host.example.com/x --password " + fakePassword + "\nAccount: " + fakeAccount +
		" arn:aws:iam::" + fakeAccount + ":role/fake " + otherHome + "/x " + winHome + `\z ` + fakeMail + " pkg@1.2.3 é\u00a0ü\n" +
		"API_KEY=abc;Tail&More next\n{\\\"password\\\":\\\"FakeNested123\\\"}\ntokens: [\"FakeTokA\", \"FakeTokB\"]\ntoken: |\n  FakeYamlToken\nnext: 1\n" +
		"cu" + "rl -u fakeperson:FakeCurlPass --password \"Fake Pass\" https://fakeperson:Fa/ke" + "@" + "db.example.com\n" +
		macHome + " Fakesurname/Documents " + `C:\\Us` + `ers\\fakeperson\\x ` + fakeAccount + ".dkr.ecr.x\n" +
		strings.Repeat("x", 30000) + " " + strings.Repeat("-", 5000) + " " + strings.Repeat("token", 3000) + "\n" + fakeKeyBlock
	hostile := "ok\n```\n# h\n@fakeperson https://host.example.com\n``````\n\tindented   words  \u2003 em\u2028sep\x0b\x0c\x1c\x85 x"
	var many []string
	for i := 0; i < 80; i++ {
		many = append(many, strings.Repeat("é", i*7)+" tail")
	}
	asks := []any{
		askOf("ASK-001", "Leak "+fakeHubToken+" `x`", "E-001", "E-002", "E-003", "E-404", "E-004", "E-005", "E-006", "E-007"),
		askOf("ASK-002", hostile, "E-003"),
		askOf("ASK-003", "", "E-006"),
		util.M{"id": "ASK-004", "event_refs": "E-001", "title": 5},
		util.M{"id": "ASK-001", "title": "a duplicate id"},
	}
	asks[0].(util.M)["workaround"] = strings.Repeat("long words here ", 300) + "\n\nsecond paragraph " + strings.Repeat("W", 450)
	asks[1].(util.M)["requested_behavior"] = hostile
	runDir, l := issueRun(t, asks, nil, func(run, state util.M) {
		run["product"] = util.M{"name": " prod `x` ", "version": 2}
		run["task_stop_reason"] = "timeout"
	})
	events := []util.M{
		tool("E-001", leak, leak+"\n"+l.paths["workspace"]+"/src "+l.home+"/notes "+l.root+"/"+hexSibling, true),
		event("E-002", "text", util.M{"text": hostile}),
		tool("E-003", hostile, hostile, true),
		tool("E-004", "x", strings.Join(many, "\n"), false),
		event("E-005", "usage", util.M{"text": ""}),
		event("E-006", "tool", util.M{"input": "command: only the summary", "is_error": "yes", "output": "a\x00\x01b\x1b[0m\r\nc\rd\ud7ff"}),
		tool("E-007", "y", "z", false),
	}
	var lines []string
	for _, ev := range events {
		lines = append(lines, compactJSON(ev))
	}
	raw := strings.Join(lines, "\n") + "\n{\"eid\": \"E-008\", \"kind\": \"text\", \"text\": \"lone \\ud800 pair \\ud83d\\ude00 raw \xff\xfe\xe2\x82 end\"}\n" +
		"{\"eid\": \"E-009\", \"kind\": \"text\", \"text\": NaN}\nnot json\n{\"eid\": \"E-001\", \"kind\": \"text\", \"text\": \"a later duplicate\"}\n"
	writeFile(t, filepath.Join(runDir, "events.jsonl"), raw)
	asks = append(asks, askOf("ASK-005", "Odd bytes", "E-008", "E-009"))
	if err := pyfmt.WriteJSON(filepath.Join(runDir, "asks.json"), util.M{"asks": asks}); err != nil {
		t.Fatal(err)
	}
	script := `import json, sys; sys.path.insert(0, sys.argv[1])
from ajx import export, export_issue
try:
    text, s = export_issue.ask_issue(sys.argv[2], sys.argv[3], home=sys.argv[4])
    sys.stdout.buffer.write(json.dumps({"text": text, "masked": s["masked"], "masked_order": list(s["masked"]),
        "order": list(s["replacements"]), "counts": s["replacements"], "warnings": s["warnings"], "ask_id": s["ask_id"]}).encode())
except export.ExportError as exc:
    sys.stdout.buffer.write(json.dumps({"error": str(exc)}).encode())`
	asks = append(asks, askOf("ASK-006", "Odd ids", "\ud7ff", "E\ufffd", "E-010"), util.M{"id": "ASK-007", "n": json.Number(strings.Repeat("9", 5000))})
	if err := pyfmt.WriteJSON(filepath.Join(runDir, "asks.json"), util.M{"asks": asks}); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(filepath.Join(runDir, "events.jsonl"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString("{\"eid\": \"E\xe2\x82\", \"kind\": \"text\", \"text\": \"raw id\"}\n{\"eid\": \"E-010\", \"kind\": \"text\", \"text\": \"big\", \"n\": " +
		strings.Repeat("9", 5000) + "}\n")
	f.Close()
	for _, id := range []string{"ASK-001", "ask-002", "ASK-003", "ASK-004", "ASK-005", "ASK-006", "ASK-007", "ASK-008", "bad id", "ASK-00١"} {
		out := paritytest.Run(t, filepath.Dir(runDir), "-c", script, filepath.Join(paritytest.Root(), "skills", "ajx", "lib"), runDir, id, l.home)
		py := util.MapOr(mustDecode(t, out))
		text, summary, err := AskIssue(runDir, id, ExportOpts{Home: l.home})
		if err != nil {
			if util.Str(py["error"]) != err.Error() {
				t.Errorf("%s: go error %q, python %v", id, err, py)
			}
			continue
		}
		if util.Str(py["text"]) != text {
			t.Errorf("%s text differs:\n%s", id, paritytest.FirstDiff(util.Str(py["text"]), text))
		}
		for _, k := range []string{"masked", "replacements"} {
			pk := k
			if k == "replacements" {
				pk = "counts"
			}
			if a, b := compactJSON(py[pk]), compactJSON(summary[k]); a != b {
				t.Errorf("%s %s: python %s go %s", id, k, a, b)
			}
		}
		for pk, k := range map[string]string{"masked_order": "masked_order", "order": "replacement_order", "warnings": "warnings"} {
			if a, b := strings.Join(util.Strings(py[pk]), "|"), strings.Join(util.Strings(summary[k]), "|"); a != b {
				t.Errorf("%s %s: python %s go %s", id, k, a, b)
			}
		}
		if util.Str(py["ask_id"]) != util.Str(summary["ask_id"]) {
			t.Errorf("%s ask_id: python %v go %v", id, py["ask_id"], summary["ask_id"])
		}
	}
}

func compactJSON(v any) string {
	data, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(data)
}

func mustDecode(t *testing.T, s string) any {
	t.Helper()
	v, err := util.DecodeJSON([]byte(s))
	if err != nil {
		t.Fatalf("not JSON: %v\n%s", err, s)
	}
	return v
}

// TestMaskRulesOneByOne pins what each pattern takes and what it leaves.
func TestMaskRulesOneByOne(t *testing.T) {
	cases := [][2]string{
		{"left-pad@1.3.0 and pkg@latest stay", "left-pad@1.3.0 and pkg@latest stay"},
		{"Unknown option: --out", "Unknown option: --out"},
		{"bearer of bad news", "bearer of bad news"},
		{"https://host.example.com/a?b=c", "https://host.example.com/a?b=c"},
		{"git clone https://x-access-token:abc" + "@" + "host.example.com/r.git", "git clone https://<secret removed>@host.example.com/r.git"},
		{"https://fakeperson:Fa/kePass" + "@" + "db.example.com/x", "https://<secret removed>@db.example.com/x"},
		{"API_KEY=abc;TailLeak&More next", "API_KEY=<secret removed>"},
		{`{"apiKey": "abc def", "n": 1}`, `{"apiKey": <secret removed>, "n": 1}`},
		{`{"password": "Fake\"Tail"}`, `{"password": <secret removed>}`},
		{`{\"password\":\"FakeNested123\"}`, `{\"password\":<secret removed>`},
		{`password="Fake unterminated`, "password=<secret removed>"},
		{`tokens: ["FakeTokA", "FakeTokB"]`, "tokens: <secret removed>"},
		{"token: |\n  FakeYamlToken\n  more\nnext: 1", "token: <secret removed>next: 1"},
		{"Cookie: sid=FakeSid1; auth=FakeAuth2", "Cookie: <secret removed>"},
		{"--api-key abc --verbose", "--api-key <secret removed> --verbose"},
		{`tool --password "FakePass Phrase-One" x`, "tool --password <secret removed> x"},
		{"--token -FakeDashToken123 x", "--token <secret removed> x"},
		{"cu" + "rl -u fakeperson:FakeCurlPass https://host.example.com", "curl -u <secret removed> https://host.example.com"},
		{"USER=fakeperson LOGNAME=x", "USER=<account removed>"},
		{"user.name=Alice Fakesurname", "user.name=<account removed>"},
		{"Login: fakeperson", "Login: <account removed>"},
		{"token=" + fakeHubToken, "token=<secret removed>"},
		{"Bearer " + fakeWebToken, "Bearer <secret removed>"},
		{"Bearer FakeShort123", "Bearer <secret removed>"},
		{"-----BEGIN " + "OPENSSH PRIVATE KEY-----\nabc", "<private key removed>"},
		{"-----BEGIN " + "PGP PRIVATE KEY BLOCK-----\nlQOYFAKE\n-----END " + "PGP PRIVATE KEY BLOCK-----\nafter", "<private key removed>\nafter"},
		{macHome + "/a b", "/Users/<user removed>/a b"},
		{"/Us" + "ers/" + "Alice Fakesurname/Documents", "/Users/<user removed>/Documents"},
		{"ls " + otherHome + " && cat /x", "ls /home/<user removed> && cat /x"},
		{`C:\\Us` + `ers\\fakeperson\\proj`, `C:\\Users\\<user removed>\\proj`},
		{`\\srv\Us` + `ers\fakeperson`, `\\srv\Users\<user removed>`},
		{fakeAccount + ".dkr.ecr.us-east-1.amazonaws.com/repo", "<account removed>.dkr.ecr.us-east-1.amazonaws.com/repo"},
		{"xo" + "xb-" + "1234567890-fake", "<secret removed>"},
		{"Account ID " + fakeAccount + " s3://bucket-" + fakeAccount + "/key 1234567890123 12345678901", "Account ID <account removed> s3://bucket-<account removed>/key 1234567890123 12345678901"},
		{"arn:aws:iam::" + fakeAccount + ":user/fakeperson next", "arn:aws:iam::<account removed> next"},
		{"\"token\":\n  \"FakeTokOnNextLine\"\nafter", "\"token\":<secret removed>\nafter"},
		{"author: Jane and authentication failed: bad header", "author: Jane and authentication failed: bad header"},
		{"auth=FakeAuth1 x", "auth=<secret removed>"},
		{"user-agent: tool/8.0", "user-agent: tool/8.0"},
		{"error: unknown flag --user-data given; see --help", "error: unknown flag --user-data given; see --help"},
		{"db_username = fakeperson", "db_username = <account removed>"},
		{"AWS_ACCOUNT_ID=" + fakeAccount, "AWS_ACCOUNT_ID=<account removed>"},
		{"https://host.example.com:8443/a/b?c=d@e", "https://host.example.com:8443/a/b?c=d@e"},
		{"os.environ[\"API_KEY\"] = \"FAKEvalue123\"", "os.environ[\"API_KEY\"] = <secret removed>"},
		{"config['password'] = 'FAKEvalue123'", "config['password'] = <secret removed>"},
		{"https://bob:FAKE@value123" + "@" + "host.example.com/x", "https://<secret removed>@host.example.com/x"},
		{"https://bob:" + strings.Repeat("F", 250) + "@" + "host.example.com/x", "https://<secret removed>@host.example.com/x"},
		{"GET http://localhost:4873/@babel/core - not found", "GET http://localhost:4873/@babel/core - not found"},
		{"Password:\nFAKEvalue123\nafter", "Password:<secret removed>\nafter"},
		{"token='FAKE'value123 x", "token=<secret removed> x"},
		{"DB_PASS=FAKEvalue123", "DB_PASS=<secret removed>"},
		{"Server=db;Uid=sa;Pwd=FAKEvalue123;", "Server=db;Uid=sa;Pwd=<secret removed>"},
		{"SIGNING_KEY=FAKEvalue123", "SIGNING_KEY=<secret removed>"},
		{"x?sv=1&sig=FAKEvalue123", "x?sv=1&sig=<secret removed>"},
		{"X-Amz-Signature=FAKEvalue123", "X-Amz-Signature=<secret removed>"},
		{"passed: 10, failed: 2", "passed: 10, failed: 2"},
		{"tool -uadmin:FAKEvalue123 http://x", "tool -u<secret removed> http://x"},
		{"---- BEGIN SSH2 ENCRYPTED " + "PRIVATE KEY ----\nFAKEvalue123\n---- END SSH2 ENCRYPTED " + "PRIVATE KEY ----\nafter", "<private key removed>\nafter"},
		{"-----begin " + "private key-----\nFAKEvalue123", "<private key removed>"},
		{"PuTTY-User-Key-File-2: ssh-rsa\nPrivate-Lines: 1\nFAKEvalue123", "PuTTY-User-Key-File-2: ssh-rsa\n<private key removed>"},
		{`C:\US` + `ERS\fakeperson\x`, `C:\USERS\<user removed>\x`},
		{"/HO" + "ME/" + "fakeperson", "/HOME/<user removed>"},
		{"botocore.exceptions.NoCredentialsError: Unable to locate credentials", "botocore.exceptions.NoCredentialsError: Unable to locate credentials"},
		{"bar.py:12: UserWarning: pkg_resources is deprecated", "bar.py:12: UserWarning: pkg_resources is deprecated"},
		{"usage: tool deploy [--token TOKEN] [--user USER] [--region REGION]", "usage: tool deploy [--token <secret removed>] [--user <account removed>] [--region REGION]"},
		{"\x1b[1mpassword\x1b[0m: FAKEvalue123", "password: <secret removed>"},
		{"tool --password \\\n  FAKEpw https://x", "tool --password <secret removed> https://x"},
		{"tool --pass FAKEpw --pwd FAKEpw2 --auth FAKEpw3 --bypass", "tool --pass <secret removed> --pwd <secret removed> --auth <secret removed> --bypass"},
		{"tool -u bob:'FAKE one FAKEtwo' https://x", "tool -u <secret removed> https://x"},
		{"jos\u00e9" + "@" + "example.com x", "<email removed> x"},
	}
	for _, c := range cases {
		if got := Mask(clean(c[0]), nil); got != c[1] {
			t.Errorf("Mask(%q) = %q, want %q", c[0], got, c[1])
		}
	}
}

var (
	fake40  = strings.Repeat("Fake0", 8)
	fakeHex = strings.Repeat("0a", 20)
	// Well-known token prefixes, each split so that no scanner reads the made-up value as real.
	fakeKnownTokens = []string{
		"sk" + "_live_" + fake40, "sk" + "_test_" + fake40, "rk" + "_live_" + fake40, "whsec" + "_" + fake40,
		"hf" + "_" + fake40, "SG" + "." + fake40[:22] + "." + fake40, "shp" + "at_" + fakeHex, "shp" + "ss_" + fakeHex,
		"dop" + "_v1_" + fakeHex, "doo" + "_v1_" + fakeHex, "pypi" + "-" + "AgEIcHlwaS5vcmc" + fake40,
		"npm" + "_" + fake40, "dckr" + "_pat_" + fake40, "glptt" + "-" + fake40, "gldt" + "-" + fake40,
		"glrt" + "-" + fake40, "xapp" + "-" + "1-A00FAKE00-" + fake40, "ya29" + "." + fake40, "GOCSPX" + "-" + fake40,
		"dapi" + fakeHex[:32], "hvs" + "." + fake40, "AGE-SECRET" + "-KEY-1" + strings.ToUpper(fake40), "sntrys" + "_" + fake40,
		"glsa" + "_" + fake40[:32] + "_0a0a0a0a", "NRAK" + "-" + strings.ToUpper(fake40), "PMAK" + "-" + fakeHex[:24] + "-" + fakeHex[:34], "lin" + "_api_" + fake40,
		"ATATT" + "3" + fake40, "pul" + "-" + fakeHex, "dp" + ".pt." + fake40, "pscale" + "_tkn_" + fake40,
		"sbp" + "_" + fakeHex, "ntn" + "_" + fake40, "gsk" + "_" + fake40, "xai" + "-" + fake40, "r8" + "_" + fake40,
		"pplx" + "-" + fake40, "12345678" + "9:AA" + fake40[:33],
	}
)

// TestKnownTokenShapesAreMasked: a well-known token prefix is masked with no name near it.
func TestKnownTokenShapesAreMasked(t *testing.T) {
	for _, token := range fakeKnownTokens {
		if got := Mask("see "+token+" here", nil); got != "see <secret removed> here" {
			t.Errorf("Mask(%q...) = %q", token[:8], got)
		}
	}
	hook := "POST https://hooks.sl" + "ack.com/services/T00FAKE00/B00FAKE00/" + fake40[:24]
	if got := Mask(hook, nil); got != "POST https://hooks.slack.com/services/<secret removed>" {
		t.Errorf("Mask(webhook) = %q", got)
	}
	if got := Mask("curl https://api.telegram.org/bot"+"12345678"+"9:AA"+fake40[:33]+"/getMe", nil); got != "curl https://api.telegram.org/bot<secret removed>/getMe" {
		t.Errorf("Mask(bot) = %q", got)
	}
	for _, value := range []string{"aB3/dE5gH7+K9mN1pQ3sT5uV7wX/9yZ1", "aB3/dE5gH7+K9mN1pQ3sT5uV7wX9yZ1bC3dE5g/7jI="} { // openssl rand -base64
		if got := Mask(value+"\n", nil); strings.TrimRight(got, "=\n") != "<secret removed>" {
			t.Errorf("Mask(base64) = %q", got)
		}
	}
	for _, text := range []string{"shelf_life half_time MSG.txt SG.short.one", "pip install pypi-server-configuration-file-2024.toml npm_config_registry",
		"sk_live_mode hf_hub_download task_do_v1_x network_test_connection1 glsa_grafana_service_account_name", "xapp-1 ya29.x dapi0a0a pul-request"} {
		if got := Mask(text, nil); got != text {
			t.Errorf("Mask(%q) = %q, want it kept", text, got)
		}
	}
}

// TestPasswordAfterPIsMasked: only for the tools that take a password after -p.
func TestPasswordAfterPIsMasked(t *testing.T) {
	for _, c := range [][2]string{
		{"sshpass -p FAKEpw ssh -p 2222 host", "sshpass -p <secret removed> ssh -p 2222 host"},
		{"sshpass -pFAKEpw scp a host:b", "sshpass -p<secret removed> scp a host:b"},
		{"sshpass -v -p 'FAKE pw' ssh host", "sshpass -v -p <secret removed> ssh host"},
		{"docker login -u fakeperson -p FAKEpw registry.example.com", "docker login -u fakeperson -p <secret removed> registry.example.com"},
		{"docker login registry.example.com --username fakeperson -p FAKEpw", "docker login registry.example.com --username <account removed> -p <secret removed>"},
		{"docker login \\\n  -u fakeperson \\\n  -p FAKEpw", "docker login \\\n  -u fakeperson \\\n  -p <secret removed>"},
		{"podman login -p FAKEpw quay.example.com", "podman login -p <secret removed> quay.example.com"},
		{"docker login -u bob -p " + fakeHubToken, "docker login -u bob -p <secret removed>"},
		{"mysql -h db -u root -pFAKEpw shop", "mysql -h db -u root -p<secret removed> shop"},
		{"mysqldump -uroot -p'FAKE pw' shop > x.sql", "mysqldump -uroot -p<secret removed> shop > x.sql"},
		{"mariadb -pFAKEpw", "mariadb -p<secret removed>"},
		{"mysqladmin -u root -pFAKEpw status", "mysqladmin -u root -p<secret removed> status"},
		{"az acr login -n reg -u bob -p FAKEpw", "az acr login -n reg -u bob -p <secret removed>"},
		{"docker --config /x/.docker login -u bob -p FAKEpw", "docker --config /x/.docker login -u bob -p <secret removed>"},
		{"docker.exe login -u bob -p FAKEpw", "docker.exe login -u bob -p <secret removed>"},
		{"docker login\\\n  -u bob \\\n-p FAKEpw reg", "docker login\\\n  -u bob \\\n-p <secret removed> reg"},
		{"go test ./mysql/... -parallel 4; ssh mysql-host -p2222; pytest tests/test_mysql.py -pno:cacheprovider", "go test ./mysql/... -parallel 4; ssh mysql-host -p2222; pytest tests/test_mysql.py -pno:cacheprovider"},
		{"doc login -p 5; docker run -d --name mysqldb -p3306:3306 img", "doc login -p 5; docker run -d --name mysqldb -p3306:3306 img"},
		{"/usr/bin/mysqldump.exe -uroot -pFAKEpw shop", "/usr/bin/mysqldump.exe -uroot -p<secret removed> shop"},
		{"{\"a\":\"l1\\n" + fakeKnownTokens[0] + "\"}", "{\"a\":\"l1\\n<secret removed>\"}"},
		{"mysqlpump -pFAKEa; mysqlbinlog -pFAKEb; mysqlslap -pFAKEc", "mysqlpump -p<secret removed>; mysqlbinlog -p<secret removed>; mysqlslap -p<secret removed>"},
		{"mysql -u root -p shop", "mysql -u root -p shop"},
		{"mysql -P 3306 -h db shop", "mysql -P 3306 -h db shop"},
		{"ssh -p 2222 host; psql -p 5432 -h db; nc -p 9 x", "ssh -p 2222 host; psql -p 5432 -h db; nc -p 9 x"},
		{"podman login -p FAKEpw quay.example.com && podman run -p 8080:80 img", "podman login -p <secret removed> quay.example.com && podman run -p 8080:80 img"},
		{"sshpass -p FAKEa x; docker login -p FAKEb; mysql -pFAKEc", "sshpass -p <secret removed> x; docker login -p <secret removed>; mysql -p<secret removed>"},
		{"docker login -p FAKEa && docker login -p FAKEb", "docker login -p <secret removed> && docker login -p <secret removed>"},
		{"mysql -uroot -pFAKEa;mysql -uroot -pFAKEb", "mysql -uroot -p<secret removed>;mysql -uroot -p<secret removed>"},
		{"docker login -u bob -p $'FAKE pw' reg", "docker login -u bob -p <secret removed> reg"},
		{"gh auth login -p ssh; after login run: ssh -p 2222 host", "gh auth login -p ssh; after login run: ssh -p 2222 host"},
		{"az login -u bob -p FAKEpw; helm registry login -p FAKEpw reg", "az login -u bob -p <secret removed>; helm registry login -p <secret removed> reg"},
		{"pypi-test-repository-api-token: FAKEvalue123", "pypi-test-repository-api-token: <secret removed>"},
		{"glsa_service_account_token=FAKEvalue123 x", "glsa_service_account_token=<secret removed>"},
		{"docker login registry.example.com && mkdir -p build/out", "docker login registry.example.com && mkdir -p build/out"},
		{"mysql -h db | ssh host -p2222", "mysql -h db | ssh host -p2222"},
		{"mysql -uroot -pFAKE]pw9 shop", "mysql -uroot -p<secret removed> shop"},
		{"sshpass -P assphrase -p FAKEpw ssh host", "sshpass -P assphrase -p <secret removed> ssh host"},
		{"sshpass -v -v -p FAKEpw ssh host", "sshpass -v -v -p <secret removed> ssh host"},
		{"sshpass -e ssh -p 2222 host", "sshpass -e ssh -p 2222 host"},
		{"sshpass -p FAKE\\ pw ssh host", "sshpass -p <secret removed> ssh host"},
		{"docker login -u bob -p \"" + fakeHubToken + "\" reg", "docker login -u bob -p \"<secret removed>\" reg"},
		{"docker login -u bob -p \\\n  " + fakeHubToken, "docker login -u bob -p \\\n  <secret removed>"},
		{"disk_test_passphrase=FAKEpw", "disk_test_passphrase=<secret removed>"},
		{"disk_test_performance1 work_live_integration2 PASSED", "disk_test_performance1 work_live_integration2 PASSED"},
		{"x 123e4567-e89b-12d3-a456-426614174000_token FAKEpw", "x 123e4567-e89b-12d3-a456-426614174000_token <secret removed>"},
		{"GET http://localhost:8080/" + fakeKnownTokens[0], "GET http://localhost:8080/<secret removed>"},
		{"keys=" + fakeKnownTokens[0] + "," + fakeKnownTokens[0], "keys=<secret removed>,<secret removed>"},
		{"[" + fakeKnownTokens[0] + "," + fakeKnownTokens[0] + "]", "[<secret removed>,<secret removed>]"},
		{"docker login registry.example.com\nssh -p 2222 host", "docker login registry.example.com\nssh -p 2222 host"},
	} {
		counts := map[string]int{}
		if got := Mask(c[0], counts); got != c[1] {
			t.Errorf("Mask(%q) = %q, want %q", c[0], got, c[1])
		}
		if counts["secret"] != strings.Count(c[1], "<secret removed>") {
			t.Errorf("Mask(%q) counted %d secrets", c[0], counts["secret"])
		}
	}
}

// madeUpValues stand in for {V} in the list of shapes that both CLIs read.
var madeUpValues = []string{"FAKEpw9zQ", "Zq7FakeTok" + strings.Repeat("0", 7) + "1"}

func maskShapes(t *testing.T) (masked [][2]string, kept []string) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(paritytest.Root(), "skills", "ajx", "tests", "fixtures", "issue-mask-shapes.json"))
	if err != nil {
		t.Fatal(err)
	}
	// {K} stands for the two words that open a key block: the file itself must pass the secret scan.
	data = bytes.ReplaceAll(data, []byte("{K}"), []byte("PRIVATE"+" KEY"))
	var shapes struct {
		Masked [][2]string `json:"masked"`
		Kept   []string    `json:"kept"`
	}
	if err := json.Unmarshal(data, &shapes); err != nil {
		t.Fatal(err)
	}
	if len(shapes.Masked) <= 80 || len(shapes.Kept) == 0 {
		t.Fatalf("the list of shapes is short: %d masked, %d kept", len(shapes.Masked), len(shapes.Kept))
	}
	return shapes.Masked, shapes.Kept
}

// TestNoRecordedFormLeaks: the value after a password or token option and the
// value of a credential header are masked in every form a command is recorded
// in. The list is shared with the Python CLI's test of the same name.
func TestNoRecordedFormLeaks(t *testing.T) {
	masked, kept := maskShapes(t)
	for _, value := range madeUpValues {
		for _, c := range masked {
			counts := map[string]int{}
			got := Mask(strings.ReplaceAll(c[0], "{V}", value), counts)
			if strings.Contains(got, value) || got != c[1] {
				t.Errorf("Mask(%q) = %q, want %q", c[0], got, c[1])
			}
			if counts["secret"] != strings.Count(c[1], "<secret removed>") {
				t.Errorf("Mask(%q) counted %d secrets", c[0], counts["secret"])
			}
			if counts["private key"] != strings.Count(c[1], "<private key removed>") {
				t.Errorf("Mask(%q) counted %d private keys", c[0], counts["private key"])
			}
		}
		for _, text := range kept {
			text = strings.ReplaceAll(text, "{V}", value)
			if got := Mask(text, nil); got != text {
				t.Errorf("Mask(%q) = %q, want it kept", text, got)
			}
		}
	}
}

// TestMaskShapesParityWithPython: both CLIs give the same bytes and counts
// for every shape of the list, alone, inside a longer text, and as a JSON
// text (where a quote and a line end are written out).
func TestMaskShapesParityWithPython(t *testing.T) {
	paritytest.Python(t)
	masked, kept := maskShapes(t)
	var texts []string
	for _, value := range madeUpValues {
		for _, c := range masked {
			text := strings.ReplaceAll(c[0], "{V}", value)
			texts = append(texts, text, "$ "+text+" # then\nnext "+text+"\n", `{"command":`+compactJSON(text)+"}")
		}
		for _, text := range kept {
			texts = append(texts, strings.ReplaceAll(text, "{V}", value))
		}
		// Other characters than ASCII around a name, and a text longer than is read.
		texts = append(texts, "é password für bob: "+value+" ü", "│ Token │ "+value+" │", "   12→password: |\n   13→  "+value,
			strings.Repeat("é token "+value+"\n", 3000), strings.Repeat("ü", 90000)+" "+value)
	}
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "texts.json"), compactJSON(texts))
	out := paritytest.Run(t, dir, "-c", `import json, sys; sys.path.insert(0, sys.argv[1])
from ajx import export_issue
rows = []
for text in json.load(open("texts.json", encoding="utf-8")):
    counts = {}
    rows.append([export_issue.mask(text, counts), counts])
print(json.dumps(rows))`, filepath.Join(paritytest.Root(), "skills", "ajx", "lib"))
	var rows [][2]json.RawMessage
	if err := json.Unmarshal([]byte(out), &rows); err != nil || len(rows) != len(texts) {
		t.Fatal(err, len(rows), len(texts))
	}
	for i, text := range texts {
		counts := map[string]int{}
		got := Mask(text, counts)
		var want string
		wantCounts := map[string]int{}
		if err := json.Unmarshal(rows[i][0], &want); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(rows[i][1], &wantCounts); err != nil {
			t.Fatal(err)
		}
		if got != want || compactJSON(counts) != compactJSON(wantCounts) {
			t.Errorf("Mask(%q): go %q %v, python %q %v", text, got, counts, want, wantCounts)
		}
	}
}

// TestIssueTextMasksAListOfArgumentsAPipedValueAndAVendorHeader: the three
// forms, through the whole export.
func TestIssueTextMasksAListOfArgumentsAPipedValueAndAVendorHeader(t *testing.T) {
	value := madeUpValues[0]
	runDir, l := issueRun(t, []any{askOf("ASK-001", "Login fails", "E-001")}, []util.M{
		tool("E-001", `["docker", "login", "-u", "bob", "-p", "`+value+`"]`,
			"echo "+value+" | docker login --password-stdin\n> X-Acme-Key: "+value+"\nmongosh -u bob -p "+value+" shop\n", true)}, nil)
	text, summary := issueText(t, runDir, l, "ASK-001")
	if strings.Contains(text, value) {
		t.Errorf("the made-up value is in the text:\n%s", text)
	}
	if got := compactJSON(summary["masked"]); got != `{"secret":4}` {
		t.Errorf("masked = %s", got)
	}
	for _, want := range []string{`["docker", "login", "-u", "bob", "-p", "<secret removed>"]`,
		"echo <secret removed> | docker login --password-stdin\n> X-Acme-Key: <secret removed>\nmongosh -u bob -p <secret removed> shop"} {
		if !strings.Contains(text, want) {
			t.Errorf("%q is not in the text:\n%s", want, text)
		}
	}
}

// TestValueIsHiddenWhereItsNameDoesNotStand: what a command that names a
// secret prints, a value shown once beside its name and again without it, also
// as base64, and a value that was cut off when the run was recorded.
func TestValueIsHiddenWhereItsNameDoesNotStand(t *testing.T) {
	value, other := madeUpValues[1], "Kq8wFakePw7"
	encoded := base64.StdEncoding.EncodeToString([]byte(other))
	runDir, l := issueRun(t, []any{askOf("ASK-001", "Login fails", "E-001", "E-002", "E-003", "E-004", "E-005")}, []util.M{
		tool("E-001", "kubectl get secret db -o jsonpath='{.data.password}' | base64 -d", value, true),
		tool("E-002", "DB_PASSWORD="+other, "", true),
		tool("E-003", "./run.sh", "started with "+other+"\nand "+encoded, true),
		tool("E-004", "./dump.sh", strings.Repeat("x ", 700)+"psql postgres://bob:hunter... [40 more chars]", true),
		tool("E-005", "kubectl get pods", "api-6d5f7c9b8-x2x7q   1/1   Running", true)}, nil)
	text, _ := issueText(t, runDir, l, "ASK-001")
	for _, bad := range []string{value, other, encoded, "hunter"} {
		mustNotContain(t, text, bad, "issue text")
	}
	mustContain(t, text, "started with <secret removed>\nand <secret removed>\n", "issue text")
	mustContain(t, text, "api-6d5f7c9b8-x2x7q   1/1   Running", "issue text")
	if !strings.HasPrefix(text, "> **Read this whole text once before you post it.** AJX cannot know every secret: a password, a token or a key\n") {
		t.Errorf("the text must open with the warning:\n%.300s", text)
	}
}

func TestWhatIsFoundOnceIsKnownInOtherFormsAndCountedOnce(t *testing.T) {
	value := "Kq8wFakePw7"
	if known := knownValues([]string{base64.StdEncoding.EncodeToString([]byte("bob:" + value))}); !slices.Contains(known, value) {
		t.Errorf("what is base64 of a value: %q", known)
	}
	ordinary := "see build api2server9 createOAuth2Client(x)"
	if found := wholeValues(ordinary, 0, len(ordinary)); len(found) != 0 {
		t.Errorf("ordinary words: %q", found)
	}
	if found := wholeValues("hunter22!", 0, 9); !slices.Equal(found, []string{"hunter22!", "hunter22"}) {
		t.Errorf("with and without the sign at the end: %q", found)
	}
	counts := map[string]int{}
	if got := Mask("was <secret removed>\ue001\napi_token "+value, counts); got != "was <secret removed>\ufffd\napi_token <secret removed>" || counts["secret"] != 1 {
		t.Errorf("Mask = %q, %v", got, counts)
	}
	if got := (&masker{}).mask("done\n "+value+" x\n", true); got != "done\n <secret removed> x\n" {
		t.Errorf("the output of a command that names a secret: %q", got)
	}
}

// TestHiddenOnceIsHiddenEverywhere: issues of three texts, a command with a
// made-up password and two sentences that repeat it. The list is shared with
// the Python CLI's tests; {C} stands for curl, as the file must pass the secret
// scan.
func TestHiddenOnceIsHiddenEverywhere(t *testing.T) {
	data, err := os.ReadFile(filepath.Join(paritytest.Root(), "skills", "ajx", "tests", "fixtures", "issue-hidden-everywhere.json"))
	if err != nil {
		t.Fatal(err)
	}
	var issues []struct {
		Value       string
		Texts, Want []string
	}
	if err := json.Unmarshal(bytes.ReplaceAll(data, []byte("{C}"), []byte("curl")), &issues); err != nil || len(issues) < 60 {
		t.Fatal(err, len(issues))
	}
	for _, issue := range issues {
		first := newWriter(nil, nil)
		for _, text := range issue.Texts {
			first.quotedOutput(text, false)
		}
		second := newWriter(nil, knownValues(first.found))
		for i, text := range issue.Texts {
			if got := second.quotedOutput(text, false); got != issue.Want[i] || strings.Contains(got, issue.Value) {
				t.Errorf("%q: got %q, want %q", text, got, issue.Want[i])
			}
		}
	}
}

// TestWhatNoRuleHidesIsNamed: the list is shared with the Python CLI.
func TestWhatNoRuleHidesIsNamed(t *testing.T) {
	data, err := os.ReadFile(filepath.Join(paritytest.Root(), "skills", "ajx", "tests", "fixtures", "issue-left.json"))
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Text         string
		Hidden, Want []string
	}
	if err := json.Unmarshal(data, &cases); err != nil || len(cases) < 20 {
		t.Fatal(err, len(cases))
	}
	for _, c := range cases {
		got := []string{}
		for i := range c.Hidden {
			c.Hidden[i] = plainMark + c.Hidden[i]
		}
		for _, word := range wordsLeft("a\n"+c.Text, c.Hidden) {
			got = append(got, word.word)
			if len(word.lines) != 1 || word.lines[0] != int64(2) {
				t.Errorf("%q: lines %v", c.Text, word.lines)
			}
		}
		if strings.Join(got, "\n") != strings.Join(c.Want, "\n") {
			t.Errorf("%q: got %q, want %q", c.Text, got, c.Want)
		}
	}
}

// A plain word is not hidden everywhere: postgres is also the name of the image. A list of words is not taken for a phrase.
func TestAWordHiddenAtOnePlaceIsNamedAtTheOther(t *testing.T) {
	packages := "curl make wget nano tree gawk grep patch sudo zip unzip rsync"
	runDir, l := issueRun(t, []any{askOf("ASK-001", "Login fails", "E-001", "E-002", "E-003")}, []util.M{
		tool("E-001", "docker run -e POSTGRES_PASSWORD=postgres -e MYSQL_PASSWORD=my_secret_pw db", "", true), tool("E-002", "apt-get install -y "+packages+" && psql -U postgres", "", true),
		tool("E-003", "DB_PASSWORD=butterfly ./app; echo '<password>tigermoon</password>'", "no butterfly, no tigermoon, no my_secret_pw", true)}, nil)
	text, summary := issueText(t, runDir, l, "ASK-001")
	mustContain(t, text, "apt-get install -y "+packages+" && psql -U postgres", "issue text")
	named := ""
	for _, item := range util.List(summary["could_be_secret"]) {
		named += util.Str(util.Map(item)["word"]) + "|"
	}
	if named != "postgres|my_secret_pw|"+packages+"|tigermoon|butterfly|" {
		t.Errorf("named: %s", named)
	}
}

// A key in groups is hidden whole or its rest is named, and a plain word that was hidden in any form is named where it
// stands again. The list is shared with the Python CLI; {C} stands for curl, {V} and {U} for a password in
// base64, as the file must pass the secret scan.
func TestNoPartOfAHiddenValueStandsInSilence(t *testing.T) {
	data, err := os.ReadFile(filepath.Join(paritytest.Root(), "skills", "ajx", "tests", "fixtures", "issue-words-again.json"))
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Command, Output, Prose string
		Gone, Named            []string
	}
	encoded := func(text string) string { return base64.StdEncoding.EncodeToString([]byte(text)) }
	list := strings.NewReplacer("{C}", "curl", "{V}", encoded("tigermoon"), "{U}", encoded("app:tigermoon")).Replace(string(data))
	if err := json.Unmarshal([]byte(list), &cases); err != nil || len(cases) < 20 {
		t.Fatal(err, len(cases))
	}
	for _, c := range cases {
		ask := askOf("ASK-001", "Login fails", "E-001")
		ask["how_observed"] = c.Prose
		runDir, l := issueRun(t, []any{ask}, []util.M{tool("E-001", c.Command, c.Output, true)}, nil)
		text, summary := issueText(t, runDir, l, "ASK-001")
		named := []string{}
		for _, item := range util.List(summary["could_be_secret"]) {
			named = append(named, util.Str(util.Map(item)["word"]))
		}
		if !slices.Equal(named, c.Named) {
			t.Errorf("%s: named %q, want %q", c.Command, named, c.Named)
		}
		_, body, _ := strings.Cut(text, "\n\n# ")
		for _, piece := range c.Gone {
			if strings.Contains(body, piece) {
				t.Errorf("%s: %q stands in the text", c.Output, piece)
			}
		}
	}
}

// TestTheLogOfAnInstallPushesNoWordOut: the list is shared with the Python CLI.
func TestTheLogOfAnInstallPushesNoWordOut(t *testing.T) {
	text := "I replaced changeme with Welcome@123, not dragon22.\nOutput:\n\n```text\n"
	for n := 10; n < 15; n++ {
		text += fmt.Sprintf("  libfont%d  libx%d  libgtk%d  libssl%d\n", n, n, n, n)
	}
	text += "RUN bundle config gems.x.dev app:shop-dev-2024! && bundle install\n```"
	want := `Still in ASK-001-issue.md are 23 words, and AJX cannot tell what they are. Most are harmless; take out what is a secret before you post. The most likely first:
  line 1: Welcome@123
  line 1: dragon22
  line 10: app:shop-dev-2024!
  lines 5 to 9: 20 words in lines that are alike, such as libfont10, libx10, libgtk10, libssl10, libfont11
All 23 words are in ASK-001-words.txt, in the same folder. Look there too before you post.`
	left := leftItems(text, nil)
	if got := LeftLines(left, "ASK-001-issue.md"); got != want {
		t.Errorf("got\n%s", got)
	}
	if all := allLeft(left, "ASK-001-issue.md"); !strings.HasPrefix(all, "Words in ASK-001-issue.md that ") ||
		!strings.Contains(all, "\n\nline 1: Welcome@123\nline 1: dragon22\nline 10: app:shop-dev-2024!\nline 5: libfont10\n") || strings.Count(all, "\n") != 25 {
		t.Errorf("the whole list:\n%s", all)
	}
	// The one that is unlike the others of its crowd comes first; a log that somebody pasted is not typed by hand.
	hosts, pasted := "x\n", "```text\n"
	for n := 10; n < 40; n++ {
		host := fmt.Sprintf("webnode%d", n)
		if n == 30 {
			host = "dragon22"
		}
		hosts += fmt.Sprintf("web%d = %s\n", n, host)
		if n < 22 {
			pasted += fmt.Sprintf("%dae%dbb8f010b8e %s\n", n, n, strings.Repeat("X", n))
		}
	}
	for _, text := range []string{hosts, pasted + "```\nOutput:\n\n```text\nas dragon22\n```"} {
		if first := wordsLeft(text, nil)[0]; first.word != "dragon22" || (first.crowd == 1) != (text == hosts) {
			t.Errorf("first: %+v", first)
		}
	}
}

// The same as the Python CLI's test: a key that no rule hid, not a MAC address, an IPv6 address or a time.
func TestRowsOfHexThatAreLeftAreNamed(t *testing.T) {
	row := strings.TrimSuffix(strings.Repeat("a4:b1:c2:", 5), ":")
	text := "x\nOutput:\n<li>priv:</li>\n[32m    " + row + ":\n    " + row + ":\n    a4:b1:c2:<secret removed>\n    0c:0d\n" +
		"link/ether 02:42:ac:11:00:02 brd ff:ff:ff:ff:ff:ff at 10:00:01, inet6 fe80:0000:0000:0000:42:acff:fe11:2\nSHA1 Fingerprint=" + row + "\n| 0c:0d |\nok 10:00:01"
	_, got, _ := strings.Cut(LeftLines(append(leftItems("Falcon2019!", nil), rowsLeft(text)...), "x.md"), "\n")
	want := `  line 1: Falcon2019!
In x.md, each of these rows of bytes could be a key, a password or only a fingerprint. Take out what is a secret before you post, and the rows right above and below that belong to it:
  lines 4 to 7: a4:b1:c2:a4:b1:c2:a4:b1...
  lines 9 to 10: a4:b1:c2:a4:b1:c2:a4:b1...`
	if got != want {
		t.Errorf("got\n%s", got)
	}
}

// The list is shared with the Python CLI's test.
func TestTheBytesOfADumpAreHiddenOrNamed(t *testing.T) {
	data, err := os.ReadFile(filepath.Join(paritytest.Root(), "skills", "ajx", "tests", "fixtures", "issue-bytes.json"))
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		What, Text string
		Masked     any
		Rows       [][]int64
	}
	if err := json.Unmarshal(data, &cases); err != nil || len(cases) < 20 {
		t.Fatal(len(cases), err)
	}
	for _, c := range cases {
		want, hidden := c.Masked.(string)
		if !hidden {
			want = c.Text
		}
		got := Mask(c.Text, nil)
		rows := [][]int64{}
		for _, item := range rowsLeft(got) {
			lines := []int64{}
			for _, line := range util.List(item.(M)["lines"]) {
				lines = append(lines, line.(int64))
			}
			rows = append(rows, lines)
		}
		if got != want || !reflect.DeepEqual(rows, c.Rows) {
			t.Errorf("%s: rows %v, want %v\n%s", c.What, rows, c.Rows, got)
		}
	}
}

func TestTheWholeListIsWrittenBesideATextWithManyWords(t *testing.T) {
	tmp := t.TempDir()
	runDir, dest := filepath.Join(tmp, "x-r1"), filepath.Join(tmp, "share")
	list := filepath.Join(dest, "ASK-001-words.txt")
	write := func(words string, force bool) (string, error) {
		writeFile(t, filepath.Join(runDir, "asks.json"), `{"asks": [{"id": "ASK-001", "title": "x", "how_observed": "`+words+`"}]}`)
		summary, err := ExportAskIssue(runDir, dest, "ASK-001", force, ExportOpts{Home: tmp})
		return strings.Join(util.Strings(summary["files"]), " "), err
	}
	many := ""
	for n := 10; n < 32; n++ {
		many += fmt.Sprintf(" Falcon%d", n)
	}
	if files, err := write("It took Welcome@123.", false); err != nil || files != "ASK-001-issue.md" {
		t.Fatal(files, err)
	}
	files, err := write(many, true)
	if data, _ := os.ReadFile(list); err != nil || files != "ASK-001-issue.md ASK-001-words.txt" || !strings.Contains(string(data), ": Falcon31\n") {
		t.Errorf("%q %v %s", files, err, data)
	}
	if err := os.Remove(filepath.Join(dest, "ASK-001-issue.md")); err != nil {
		t.Fatal(err)
	}
	if _, err := write(many, false); err == nil || !strings.HasSuffix(err.Error(), "ASK-001-words.txt exists; pass --force to overwrite it") {
		t.Errorf("an older list is not overwritten without --force: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(dest, "ASK-001-issue.md")); err == nil {
		t.Error("a refused export writes nothing")
	}
	_, err = write("It took Welcome@123.", true) // the list of the export before does not stay
	if data, _ := os.ReadFile(list); err != nil || strings.Contains(string(data), "Falcon") {
		t.Errorf("%v %s", err, data)
	}
}

func TestMiddleOfAVeryLongTextIsLeftOutBeforeTheMask(t *testing.T) {
	if got := shorten(strings.Repeat("a b", 30000)); len(got) > 41000 || !regexp.MustCompile(`\n\[\.\.\. [0-9]+ characters cut by ajx \.\.\.\]\n`).MatchString(got) {
		t.Errorf("%d characters", len(got))
	}
	// A line of the tail whose name went with the middle is not shown.
	if got := shorten(strings.Repeat("é ", 6000) + "password:\n" + strings.Repeat("x", 9990) + "\nend of it\nlast\n"); !strings.HasSuffix(got, " characters cut by ajx ...]\nlast\n") {
		t.Errorf("the tail: %q", got[len(got)-60:])
	}
	if got := shorten("curl -u 'bob:hunt... [7 more chars]"); got != "curl -u '... [15 more chars]" {
		t.Errorf("a value that was cut stays: %q", got)
	}
}

// TestUUIDKeepsItsLastGroup: twelve digits inside a UUID are not an account id.
func TestUUIDKeepsItsLastGroup(t *testing.T) {
	for _, text := range []string{"request id 123e4567-e89b-12d3-a456-426614174000 failed",
		"X-Request-Id: 00000000-0000-4000-8000-123456789012", "trace=ABCDEF01-2345-6789-ABCD-123456789012."} {
		if got := Mask(text, nil); got != text {
			t.Errorf("Mask(%q) = %q, want it kept", text, got)
		}
	}
	if got := Mask("id 123456789012 and a456-426614174000", nil); got != "id <account removed> and a456-<account removed>" {
		t.Errorf("a bare 12-digit run: %q", got)
	}
}

// TestPlainExportBytesAreUnchanged pins the three files of an export without
// the new flags to the bytes the code before this change wrote for the same
// synthetic run (hashes recorded from main at 1ac6cf1).
func TestPlainExportBytesAreUnchanged(t *testing.T) {
	l := layout("/srv/fixed")
	tmp := t.TempDir()
	runDir := makeRunDir(t, filepath.Join(tmp, "out"), l, true)
	writeFile(t, filepath.Join(runDir, "asks.json"), `{"asks": [{"id": "ASK-001", "title": "x"}]}`)
	writeFile(t, filepath.Join(runDir, "events.jsonl"), "{}\n")
	dest := filepath.Join(tmp, "share")
	summary, err := ExportRun(runDir, dest, ExportOpts{Home: l.home})
	if err != nil {
		t.Fatal(err)
	}
	entries, _ := os.ReadDir(dest)
	if len(entries) != 3 {
		t.Errorf("files: %v", entries)
	}
	got := compactJSON(summary["files"]) + compactJSON(summary["replacements"]) + compactJSON(summary["replacement_order"]) + compactJSON(summary["warnings"])
	for _, name := range []string{"report.html", "journey.html", "asks.md"} {
		data, err := os.ReadFile(filepath.Join(dest, name))
		if err != nil {
			t.Fatal(err)
		}
		got += fmt.Sprintf(" %s:%x", name, sha256.Sum256([]byte(util.UnmarkPage(string(data)))))
	}
	const want = `["report.html","journey.html","asks.md"]{"/agent-home":1,"/agent-home/.cache":1,"/agent-home/.config/harness":3,"/agent-home/attempt":1,"/agent-home/attempts":0,"/workspace":5,"~":2}["/agent-home/.config/harness","/agent-home/.cache","/workspace","/agent-home","/agent-home/attempt","/agent-home/attempts","~"][]` +
		" report.html:cadaaa7ece43272766ce977932f9551532390d614f63682eff14df02298104bb" +
		" journey.html:0d33497e1f58641ca9f15b3f0b58b5999887a37d3e6f71e0a5dd65bf31b1fd54" +
		" asks.md:cfc3eeafc2d3af6f892369a38c4f4bd8fd7b635d8f44ab6d07cb9bf4fff87e16"
	if got != want {
		t.Errorf("plain export changed:\n got %s\nwant %s", got, want)
	}
}

func TestSpanNeverSplitsAMarker(t *testing.T) {
	if got := span(Mask(strings.Repeat("é", 189)+" password=FakePw1", nil)); !strings.HasSuffix(got, "password=<secret removed>...`") &&
		!strings.HasSuffix(got, "password=<secret removed>`") {
		t.Errorf("span split a marker: %q", got[len(got)-60:])
	}
}

func TestCutNeverSplitsAMarker(t *testing.T) {
	line := Mask(strings.Repeat("é", 190)+" token=FakeTok123 trailing", nil)
	got := cut(line)
	if !strings.HasPrefix(got, strings.Repeat("é", 190)+" token=<secret removed> [... ") || !strings.HasSuffix(got, " more characters cut by ajx]") {
		t.Errorf("cut split a marker: %q", got[len(got)-80:])
	}
}

func TestExportAskIssueRefusesADestThatIsAFile(t *testing.T) {
	runDir, l := issueRun(t, []any{askOf("ASK-001", "One")}, nil, nil)
	dest := filepath.Join(filepath.Dir(runDir), "a-file")
	writeFile(t, dest, "x")
	if _, err := ExportAskIssue(runDir, dest, "ASK-001", true, ExportOpts{Home: l.home}); err == nil ||
		!strings.HasSuffix(err.Error(), "/a-file is not a directory") {
		t.Errorf("dest is a file: %v", err)
	}
}

// The runner writes "exit" for a worker that ended by itself: that run did complete.
func TestIssueTextOfAGoodRunDoesNotSayItWasCutOff(t *testing.T) {
	for stop, cut := range map[string]bool{"exit": false, "completed": false, "": false, "exit_1": true, "timeout": true, "running": true, "unknown": false} {
		runDir, l := issueRun(t, []any{askOf("ASK-001", "Good", "E-001")}, []util.M{tool("E-001", "tool", "ok", false)},
			func(run, state util.M) {
				run["task_stop_reason"], state["execute"] = stop, util.M{"stop_reason": stop}
			})
		if text, _ := issueText(t, runDir, l, "ASK-001"); strings.Contains(text, "did not complete") != cut {
			t.Errorf("stop reason %q, cut off %v:\n%s", stop, cut, text)
		} else if strings.Contains(text, "it is not known how the agent's run ended") != (stop == "unknown") {
			t.Errorf("stop reason %q:\n%s", stop, text)
		}
	}
}
