package ci

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/royosherove/ajx/internal/runner"
	"github.com/royosherove/ajx/internal/util"
)

// Every file ajx ci can replace, by the option or folder that leads to it.
var replaced = []string{"ci-result.json", "junit.xml", "ci-summary.md", "ci-doctor.txt", "index.html", "matrix.md",
	"matrix.json", "matrix-plan.json", "task-prompt.md", "input-files.json", "synthesis/clusters.json"}

// A CI job's reports/ folder holds files of other steps. ajx ci refuses before
// doctor and the worker, names each file, and changes none of them, whether
// or not the folder is reused.
func TestFilesOfAnotherToolAreKept(t *testing.T) {
	for _, name := range replaced {
		for _, kind := range []string{"file", "link", "dangling link"} {
			for _, configured := range []bool{false, true} {
				trial := writeTrial(t, 1, oneCheck)
				o := Options{Trial: trial, Output: filepath.Join(t.TempDir(), "reports"), AllowReuse: true}
				out := o.Output
				if configured { // the folder comes from trial.output_dir
					text, _ := os.ReadFile(trial)
					os.WriteFile(trial, []byte(strings.Replace(string(text), "[trial]", "[trial]\noutput_dir = \""+out+"\"", 1)), 0o644)
					o.Output = ""
				}
				path, target := filepath.Join(out, name), filepath.Join(t.TempDir(), "target")
				const mine = "<testsuites name=\"ajx-like\"><testsuite name=\"pytest\"/></testsuites>\n"
				if kind == "file" {
					target = path
				}
				if kind != "dangling link" {
					mustWrite(t, target, mine)
				}
				if kind != "file" {
					os.MkdirAll(filepath.Dir(path), 0o755)
					if err := os.Symlink(target, path); err != nil {
						t.Fatal(err)
					}
				}
				s := New(o, mustNotRun(t))
				code := s.Run(context.Background())
				message := util.S(util.Maps(s.Result()["reasons"])[0]["message"])
				if resolved, err := filepath.EvalSymlinks(out); configured && err == nil {
					path = filepath.Join(resolved, name)
				}
				if code != ExitInvalid || codes(s.Result()) != "output_not_fresh/inconclusive" || !strings.Contains(message, path) ||
					!strings.Contains(message, "nothing was started") {
					t.Errorf("%s %s: exit %d %s", kind, name, code, message)
				}
				info, err := os.Lstat(path)
				if err != nil || info.Mode().IsRegular() != (kind == "file") {
					t.Errorf("%s %s was replaced: %v %v", kind, name, info, err)
				}
				if got, err := os.ReadFile(target); kind == "dangling link" != os.IsNotExist(err) || (err == nil && string(got) != mine) {
					t.Errorf("%s %s: its content is now %q (%v)", kind, name, got, err)
				}
				if left := listDir(t, out); left != strings.Split(name, "/")[0] {
					t.Errorf("%s %s: the folder now holds %s", kind, name, left)
				}
			}
		}
	}
}

func listDir(t *testing.T, dir string) string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return strings.Join(names, " ")
}

func TestStandaloneResultPathsAreHeldToTheSameRule(t *testing.T) {
	trial := writeTrial(t, 1, oneCheck)
	for _, option := range []string{"junit", "result"} {
		path := filepath.Join(t.TempDir(), "tests.out")
		o := Options{Trial: trial, Output: filepath.Join(t.TempDir(), "out")}
		if option == "junit" {
			o.JUnit = path
		} else {
			o.Result = path
		}
		mustWrite(t, path, "another step's file\n")
		if code := New(o, mustNotRun(t)).Run(context.Background()); code != ExitInvalid {
			t.Errorf("%s: exit %d", option, code)
		}
		if got, _ := os.ReadFile(path); string(got) != "another step's file\n" {
			t.Errorf("%s: %q", option, got)
		}
		// An empty file (mktemp) is free to use, and ajx's own is replaced by the next evaluation.
		os.WriteFile(path, nil, 0o644)
		for range 2 {
			o.Output = filepath.Join(t.TempDir(), "out")
			if code := New(o, hooks(0, fakeRun(passedAttempts(), nil))).Run(context.Background()); code != ExitPassed {
				t.Errorf("%s: exit %d for a file ajx may use", option, code)
			}
		}
	}
}

// Files under other names in the folder are no reason to refuse, and stay.
func TestOtherFilesInTheOutputFolderStay(t *testing.T) {
	out := filepath.Join(t.TempDir(), "reports")
	mustWrite(t, filepath.Join(out, "pytest.html"), "mine")
	o := Options{Trial: writeTrial(t, 1, oneCheck), Output: out}
	if code := New(o, hooks(0, fakeRun(passedAttempts(), nil))).Run(context.Background()); code != ExitPassed {
		t.Fatalf("exit %d", code)
	}
	if got, _ := os.ReadFile(filepath.Join(out, "pytest.html")); string(got) != "mine" {
		t.Fatalf("pytest.html: %q", got)
	}
}

// Another step can write one of the names while the worker runs. The final
// write keeps that file, and the evaluation is not a pass.
func TestFileThatAppearsDuringTheRunIsKept(t *testing.T) {
	for _, name := range []string{"ci-result.json", "junit.xml", "ci-summary.md"} {
		out := filepath.Join(t.TempDir(), "out")
		h := hooks(0, func(ctx context.Context, sp util.M, o runner.MatrixOpts, lock *runner.MatrixLock) (util.M, error) {
			mustWrite(t, filepath.Join(out, name), "another step's file\n")
			return fakeRun(passedAttempts(), nil)(ctx, sp, o, lock)
		})
		code := New(Options{Trial: writeTrial(t, 1, oneCheck), Output: out}, h).Run(context.Background())
		if want := name == "ci-summary.md"; (code == ExitPassed) != want { // the summary is no part of the decision
			t.Errorf("%s: exit %d", name, code)
		}
		if got, _ := os.ReadFile(filepath.Join(out, name)); string(got) != "another step's file\n" {
			t.Errorf("%s was replaced: %.80s", name, got)
		}
	}
}

// The proof is in the content. These are the first bytes of what v1.2.3 wrote,
// and look-alikes of other tools.
func TestOwnFileMarks(t *testing.T) {
	junit := func(root, a, b, more string) string {
		return `<?xml version="1.0" encoding="UTF-8"?>` + "\n<testsuites name=\"" + root + "\" tests=\"1\"><testsuite name=\"" + a +
			"\"></testsuite><testsuite name=\"" + b + "\"></testsuite>" + more + "</testsuites>\n"
	}
	for _, c := range []struct {
		own  func([]byte) bool
		text string
		want bool
	}{
		{ownJUnit, junit("ajx t", "ajx.t.runs", "ajx.t.acceptance", ""), true},
		{ownJUnit, junit("ajx t", "ajx.t.runs", "ajx.t.acceptance", `<testsuite name="pytest"/>`), false},
		{ownJUnit, junit("ajx tests", "unit", "e2e", ""), false},
		{ownJUnit, "not xml", false},
		{ownResult, `{"schema_version": 1, "tool": {"name": "ajx", "version": "1.2.3"}, "decision": "failed"}`, true},
		{ownResult, `{"schema_version": 1, "tool": {"name": "other"}, "decision": "failed"}`, false},
		{ownResult, `["ajx"]`, false},
		{ownSummary, "## AJX: ❌ failed\n\nmore", true},
		{ownSummary, "## AJX: our notes\n", false},
		{ownDoctor, "go 1.27.5 (ajx 1.2.3)\nharness x\n", true},
		{ownDoctor, "go 1.27.5 (Red Hat 1.27.5-1.el9) (ajx 1.2.3)\nharness x\n", true},
		{ownDoctor, "all good\ngo 1.27.5 (ajx 1.2.3)\n", false},
	} {
		if got := c.own([]byte(c.text)); got != c.want {
			t.Errorf("%v for %s", got, c.text)
		}
	}
}
