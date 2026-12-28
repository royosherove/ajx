package cli

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/royosherove/ajx/internal/util"
)

// TestExportOneAskAsIssueText drives `export --ask ID --format issue` over a
// copy of the bundled example report.
func TestExportOneAskAsIssueText(t *testing.T) {
	offline(t)
	out := filepath.Join(t.TempDir(), "matrix")
	copyTree(t, filepath.Join(repoRoot(t), "docs", "example-report"), out)
	share := filepath.Join(out, "share", "baseline-codex-r1")
	file := filepath.Join(share, "ASK-001-issue.md")

	code, text, errText := run(t, "export", out, "--run", "baseline-codex-r1", "--ask", "ask-001", "--format", "issue")
	if code != 0 || !strings.HasSuffix(strings.SplitN(text, "\n", 2)[0], "/share/baseline-codex-r1/ASK-001-issue.md") {
		t.Fatalf("issue export: %d\n%s\n%s", code, text, errText)
	}
	if !strings.Contains(errText, "masked by pattern: 0 values (this does not mean that the text holds no secret)\n") ||
		!strings.Contains(errText, "AJX names no word in ASK-001-issue.md. That proves nothing.\nRead ASK-001-issue.md once, from top to bottom, before you post it: AJX cannot know every secret") {
		t.Errorf("stderr must say what was masked and that the text has to be read:\n%s", errText)
	}
	data, err := os.ReadFile(file)
	if err != nil || !strings.HasPrefix(string(data), "> **Read this whole text once before you post it.**") ||
		!strings.Contains(string(data), "\n\n# `Make the quick-start export command executable`\n") {
		t.Fatalf("issue file: %v\n%s", err, data)
	}
	if entries, _ := os.ReadDir(share); len(entries) != 1 {
		t.Errorf("only the issue file is written: %v", entries)
	}

	code, _, errText = run(t, "export", out, "--run", "baseline-codex-r1", "--ask", "ASK-001", "--format", "issue")
	if code != 1 || !strings.Contains(errText, "/ASK-001-issue.md exists; pass --force to overwrite it") {
		t.Errorf("second export: %d %s", code, errText)
	}
	asks := filepath.Join(out, "runs", "baseline-codex-r1", "asks.json")
	data, err = os.ReadFile(asks)
	if err != nil || os.WriteFile(asks, []byte(strings.Replace(string(data), `"how_observed": "`, `"how_observed": "It took Falcon2019! and `, 1)), 0o644) != nil {
		t.Fatal(err)
	}
	code, text, errText = run(t, "export", out, "--run", "baseline-codex-r1", "--ask", "ASK-001", "--format", "issue", "--force", "--json")
	if left := util.List(decode(t, text)["could_be_secret"]); code != 0 || len(left) != 1 || util.Map(left[0])["word"] != "Falcon2019!" ||
		!regexp.MustCompile(`Still in ASK-001-issue.md, .*post:\n  line [0-9]+: Falcon2019!\n`).MatchString(errText) {
		t.Errorf("a word that could be a secret is named: %d %s %s", code, text, errText)
	}
	code, text, errText = run(t, "export", out, "--run", "baseline-codex-r1", "--ask", "ASK-002", "--format", "issue", "--force", "--json")
	doc := decode(t, text)
	if code != 0 || doc["ask_id"] != "ASK-002" || doc["format"] != "issue" || strings.Join(util.Strings(doc["files"]), "|") != "ASK-002-issue.md" ||
		util.Map(doc["masked"]) == nil || doc["masked_order"] == nil || doc["ok"] != true {
		t.Errorf("json: %d %s %s", code, text, errText)
	}
	if !strings.Contains(errText, "masked by pattern: ") {
		t.Errorf("--json keeps the stderr lines: %s", errText)
	}

	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"--ask", "ASK-001"}, "export: --ask needs --format issue\n"},
		{[]string{"--format", "issue"}, "export: --format issue needs --ask with an ask id such as ASK-001\n"},
		{[]string{"--ask", "ASK-001", "--format", "html"}, "export: --format takes issue, not 'html'\n"},
		{[]string{"--format", ""}, "export: --format takes issue, not ''\n"},
		{[]string{"--ask", "../x", "--format", "issue"}, "export: --ask takes an ask id such as ASK-001, not '../x'\n"},
		{[]string{"--ask", "", "--format", "issue"}, "export: --ask takes an ask id such as ASK-001, not ''\n"},
		{[]string{"--ask", "ASK-099", "--format", "issue"},
			"export: ask ASK-099 not found in baseline-codex-r1; asks: ASK-001, ASK-002, ASK-003\n"},
	} {
		code, text, errText := run(t, append([]string{"export", out, "--run", "baseline-codex-r1"}, c.args...)...)
		if code != 1 || errText != c.want || text != "" {
			t.Errorf("%v: %d %q %q, want %q", c.args, code, text, errText, c.want)
		}
	}
	code, text, _ = run(t, "export", out, "--run", "baseline-codex-r1", "--ask", "ASK-099", "--format", "issue", "--json")
	doc = decode(t, text)
	if code != 1 || doc["ok"] != false || !strings.Contains(util.Str(util.Map(doc["error"])["message"]), "asks: ASK-001") {
		t.Errorf("json error: %d %s", code, text)
	}
}
