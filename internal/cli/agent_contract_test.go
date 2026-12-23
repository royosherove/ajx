package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/royosherove/ajx/internal/runner"
	"github.com/royosherove/ajx/internal/util"
)

func TestRunRefusalsHaveActionableErrorTypes(t *testing.T) {
	for _, tc := range []struct {
		err  error
		code int
		kind string
	}{
		{&runner.StageRefusalError{RunID: "demo-r1", Stages: []string{"execute"}}, 2, "stage_refused"},
		{&runner.ProcessRecoveryError{RunID: "demo-r1", Reason: "owner unavailable"}, 1, "cleanup_unconfirmed"},
	} {
		code, kind, message := ExitCode(tc.err)
		if code != tc.code || kind != tc.kind || !strings.Contains(message, "demo-r1") {
			t.Fatalf("error mapping: %d %s %s", code, kind, message)
		}
	}
}

func TestJSONUsageErrorsAreMachineReadable(t *testing.T) {
	offline(t)
	cases := [][]string{
		{"validate", "--json"},
		{"init", "--no-input", "--json"},
		{"init", "unused", "--product", "Demo", "--timeout", "abc", "--json"},
		{"plugins", "--oops", "--json"},
		{"init", "unused", "--product", "Demo", "--wizard", "--json"},
	}
	for _, args := range cases {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			code, text, diagnostic := run(t, args...)
			doc := decode(t, text)
			if code != 2 || doc["ok"] != false || doc["command"] != args[0] ||
				util.Int(doc["exit_code"], 0) != 2 || util.Get(doc, "error", "type") != "usage" ||
				!strings.Contains(diagnostic, "error:") {
				t.Fatalf("code %d; document %s; stderr %s", code, text, diagnostic)
			}
		})
	}
	code, text, _ := run(t, "validate", "--help", "--json")
	if code != 0 || !strings.HasPrefix(text, "usage:") {
		t.Fatalf("help must remain help: %d %s", code, text)
	}
	code, text, _ = run(t, "plugins", "--", "--json")
	if code != 2 || text != "" {
		t.Fatalf("literal --json after delimiter is not a flag: %d %s", code, text)
	}
}

// The JSON message of a usage error is the whole sentence the text mode prints
// after "error: ", however many ": " it holds.
func TestJSONUsageErrorCarriesTheWholeMessage(t *testing.T) {
	offline(t)
	for _, tc := range []struct {
		args []string
		want string
	}{
		// no ": " in the message
		{[]string{"update", "--cli-only", "--with-skills", "--json"}, "choose --cli-only or --with-skills, not both"},
		{[]string{"docs", "nope", "--json"}, "unknown documentation topic nope; run `ajx docs` to list topics"},
		// one ": "
		{[]string{"init", "h", "--json"}, "the following arguments are required: --product"},
		{[]string{"init", "--json"}, "the following arguments are required: dir, --product"},
		{[]string{"plugins", "--oops", "--json"}, "unrecognized arguments: --oops"},
		{[]string{"status", "x", "--tail", "--json"}, "argument --tail: expected one argument"},
		{[]string{"export", "x", "--json"}, "the following arguments are required: --run"},
		{[]string{"validate", "--json"}, "the following arguments are required: trial"},
		{[]string{"run", "--json"}, "the following arguments are required: trial"},
		{[]string{"report", "--json"}, "the following arguments are required: trial"},
		{[]string{"results", "--json"}, "the following arguments are required: trial"},
		{[]string{"doctor", "--json", "--bogus"}, "unrecognized arguments: --bogus"},
		{[]string{"version", "--json", "extra"}, "unrecognized arguments: extra"},
		// two ": "
		{[]string{"status", "x", "--tail", "abc", "--json"}, "argument --tail: invalid int value: 'abc'"},
		{[]string{"init", "d", "--product", "p", "--timeout", "a: b", "--json"}, "argument --timeout: invalid int value: 'a: b'"},
	} {
		t.Run(strings.Join(tc.args, " "), func(t *testing.T) {
			code, text, diagnostic := run(t, tc.args...)
			doc := decode(t, text)
			if got := util.Get(doc, "error", "message"); got != tc.want {
				t.Fatalf("message %q, want %q", got, tc.want)
			}
			if !strings.HasSuffix(diagnostic, "error: "+tc.want+"\n") {
				t.Fatalf("stderr does not end with the same sentence: %s", diagnostic)
			}
			if code != 2 || util.Int(doc["exit_code"], 0) != 2 || doc["ok"] != false ||
				util.Get(doc, "error", "type") != "usage" || doc["command"] != tc.args[0] {
				t.Fatalf("code %d; document %s", code, text)
			}
		})
	}
}

// Errors that are not usage errors keep their message without the kind's prefix.
func TestJSONErrorMessageOfOtherKindsIsUnchanged(t *testing.T) {
	offline(t)
	missing := filepath.Join(t.TempDir(), "missing")
	code, text, diagnostic := run(t, "status", missing, "--json")
	got, _ := util.Get(decode(t, text), "error", "message").(string)
	if code != 2 || !strings.HasPrefix(got, "status input does not exist") ||
		diagnostic != "trial file error: "+got+"\n" {
		t.Fatalf("code %d; message %q; stderr %s", code, got, diagnostic)
	}
}

func TestStatusRejectsMissingAndUnrelatedDirectories(t *testing.T) {
	offline(t)
	dir := t.TempDir()
	for _, path := range []string{dir, filepath.Join(dir, "missing")} {
		code, text, _ := run(t, "status", path, "--json")
		doc := decode(t, text)
		if code != 2 || doc["ok"] != false || util.Get(doc, "error", "type") != "trial_file_error" {
			t.Fatalf("unrecognized path reported success: %d %s", code, text)
		}
	}
	trial := filepath.Join(t.TempDir(), "unstarted")
	code, _, errText := run(t, "init", trial, "--product", "Demo", "--no-input")
	if code != 0 {
		t.Fatal(errText)
	}
	code, text, _ := run(t, "status", trial, "--json")
	if code != 0 || len(util.List(decode(t, text)["runs"])) != 0 {
		t.Fatalf("valid unstarted trial must remain queryable: %d %s", code, text)
	}
}

func TestStatusCleanupAndStaleRunnerAreHonest(t *testing.T) {
	offline(t)
	out := t.TempDir()
	dir := filepath.Join(out, "runs", "fake-r1")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "state.json")
	save := func(state util.M) {
		t.Helper()
		data, err := util.MarshalIndent(state)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	save(util.M{"stages": util.M{"execute": util.M{"status": "running"}}})
	atWork(t, out)
	code, text, _ := run(t, "status", out, "--json")
	rows := util.Maps(decode(t, text)["runs"])
	if code != 0 || len(rows) != 1 || rows[0]["cleanup_confirmed"] != false {
		t.Fatalf("cleanup has not happened: %d %s", code, text)
	}
	host, _ := os.Hostname()
	lock, _ := util.MarshalIndent(util.M{"host": host, "pid": 2147483647})
	if err := os.WriteFile(filepath.Join(out, ".lock"), lock, 0o644); err != nil {
		t.Fatal(err)
	}
	code, text, _ = run(t, "status", out, "--json")
	doc := decode(t, text)
	rows = util.Maps(doc["runs"])
	if code != 1 || util.Get(doc, "runner", "state") != "stale" ||
		rows[0]["runner_state"] != "stale" || util.Get(rows[0], "stages", "execute") != "interrupted" {
		t.Fatalf("dead runner still shown live: %d %s", code, text)
	}
	// another command took the dead lock away: the same answer
	if err := os.Remove(filepath.Join(out, ".lock")); err != nil {
		t.Fatal(err)
	}
	code, text, _ = run(t, "status", out, "--json")
	row := util.Maps(decode(t, text)["runs"])[0]
	if code != 1 || util.Get(row, "stages", "execute") != "interrupted" || util.Get(row, "abandoned", "stage") != "execute" || util.Get(row, "abandoned", "cleanup") != "not_run" {
		t.Fatalf("dead attempt without a lock shown live: %d %s", code, text)
	}
	data, _ := os.ReadFile(path)
	if !strings.Contains(string(data), `"running"`) {
		t.Fatal("status must not rewrite recorded evidence")
	}
	save(util.M{"stages": util.M{"execute": util.M{"status": "done"}, "teardown": util.M{"status": "done"}},
		"teardown": util.M{"status": "ok"}})
	_, text, _ = run(t, "status", out, "--json")
	if util.Maps(decode(t, text)["runs"])[0]["cleanup_confirmed"] != true {
		t.Fatal("completed cleanup not recognized:", text)
	}
	// a run that started leaves more than its state; an empty folder is a planned run
	if err := os.WriteFile(filepath.Join(dir, "run.json"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	code, text, _ = run(t, "status", out, "--json")
	if code != 2 || decode(t, text)["ok"] != false {
		t.Fatalf("missing attempt state reported success: %d %s", code, text)
	}
}
