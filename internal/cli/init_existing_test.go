package cli

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/royosherove/ajx/internal/wizard"
)

type answers struct{ lines []string }

func (a *answers) Read(p []byte) (int, error) {
	if len(a.lines) == 0 {
		return 0, io.EOF
	}
	n := copy(p, a.lines[0]+"\n")
	a.lines = a.lines[1:]
	return n, nil
}

// A second `ajx init` for one folder: the person learns before the plan that a
// trial is there, nothing of it changes without a yes, and what is shown at the
// end is what the printed `ajx run` starts.
func TestWizardOnAFolderThatHoldsATrial(t *testing.T) {
	const old, other = "Delete the staging bucket", "List the buckets only"
	new := []string{other, "", "", "", "", "", "1", "test -f new", "60", "", "", "1", "y", "3"} // from the task on
	for name, c := range map[string]struct {
		lines    []string
		pre      func(t *testing.T, dir string)
		flags    []string
		code     int
		oldStays bool
		dir      string // of the plan and the commands, beside the old one
		says     []string
	}{
		"keep is the default": {lines: []string{"", "3"}, oldStays: true, dir: "jq",
			says: []string{"already holds a trial", "Delete the staging bucket", "Nothing was written"}},
		"another folder": {lines: append([]string{"2", ""}, new...), oldStays: true, dir: "jq-2", says: []string{"Enter takes"}},
		"replace": {lines: append([]string{"3"}, new...), dir: "jq",
			says: []string{"Replace trial.toml and task-prompt.md in", "is lost"}},
		"--force":        {lines: new, flags: []string{"--force"}, dir: "jq", says: []string{"Replace trial.toml and task-prompt.md in"}},
		"replace and no": {lines: append([]string{"3"}, append(new[:12:12], "n")...), oldStays: true, code: 1},
		"input is ended": {oldStays: true, dir: "jq", lines: []string{"", "3"}},
		"only the task is there": {lines: append([]string{""}, append([]string{""}, new[2:]...)...), dir: "jq",
			pre:  func(t *testing.T, dir string) { os.Remove(filepath.Join(dir, "trial.toml")) },
			says: []string{"already holds a task-prompt.md", "Write trial.toml? task-prompt.md stays as it is."}},
		"attempts are there": {lines: append([]string{"2", ""}, new...), oldStays: true, dir: "jq-2", flags: []string{"--force"},
			pre: func(t *testing.T, dir string) {
				os.MkdirAll(filepath.Join(dir, "ajx-reports", "jq", "jq", "runs", "a-r1"), 0o755)
			},
			says: []string{"A run refuses a new plan beside them"}},
		"the task and attempts are there": {lines: append([]string{""}, new...), oldStays: true, dir: "jq-2",
			pre: func(t *testing.T, dir string) {
				os.MkdirAll(filepath.Join(dir, "ajx-reports", "jq", "jq", "runs", "a-r1"), 0o755)
				os.Remove(filepath.Join(dir, "trial.toml"))
			}, says: []string{"already holds a task-prompt.md", "A run refuses a new plan beside them"}},
		"only attempts are there": {lines: append([]string{""}, new...), dir: "jq-2",
			pre: func(t *testing.T, dir string) {
				os.MkdirAll(filepath.Join(dir, "ajx-reports", "jq", "jq", "runs", "a-r1"), 0o755)
				os.Remove(filepath.Join(dir, "trial.toml"))
				os.Remove(filepath.Join(dir, "task-prompt.md"))
			}, says: []string{"already holds attempts of an earlier trial"}},
	} {
		t.Run(name, func(t *testing.T) {
			offline(t)
			root, _ := filepath.EvalSymlinks(t.TempDir())
			dir := filepath.Join(root, "jq")
			if code, _, errText := run(t, "init", dir, "--product", "jq", "--harness", "kiro-cli", "--no-input",
				"--task", old, "--check", "test -f old", "--timeout", "7200"); code != 0 {
				t.Fatal(errText)
			}
			if c.pre != nil {
				c.pre(t, dir)
			}
			read := func() string {
				a, _ := os.ReadFile(filepath.Join(dir, "trial.toml"))
				b, _ := os.ReadFile(filepath.Join(dir, "task-prompt.md"))
				return string(a) + "\x00" + string(b)
			}
			before := read()
			oldInteractive, oldIO := interactive, wizardIO
			defer func() { interactive, wizardIO = oldInteractive, oldIO }()
			var form bytes.Buffer
			interactive = func() bool { return true }
			wizardIO = wizard.IO{In: &answers{append([]string{"jq"}, c.lines...)}, Out: &form, Accessible: true}
			code, out, errText := run(t, append([]string{"init", dir, "--harness", "kiro-cli", "--wizard"}, c.flags...)...)
			all := form.String() + out + errText
			if code != c.code {
				t.Fatalf("exit %d, want %d\n%s", code, c.code, all)
			}
			if (read() == before) != c.oldStays && name != "only attempts are there" {
				t.Errorf("the old files stayed: %v, want %v", read() == before, c.oldStays)
			}
			for _, want := range c.says {
				if !strings.Contains(all, want) {
					t.Errorf("not said: %q\n%s", want, all)
				}
			}
			if c.dir == "" {
				return
			}
			trial := filepath.Join(root, c.dir)
			if !strings.Contains(out, "ajx run '"+filepath.Join(trial, "trial.toml")+"'") {
				t.Errorf("another run command\n%s", out)
			}
			// The last plan that was shown names the task that is on disk.
			prompt, _ := os.ReadFile(filepath.Join(trial, "task-prompt.md"))
			shown := all[max(strings.LastIndex(all, "Review"), strings.LastIndex(all, "Nothing was written")):]
			for _, task := range []string{old, other} {
				if strings.Contains(string(prompt), task) != strings.Contains(shown, task) {
					t.Errorf("shown and on disk differ about %q\nshown: %s\ndisk: %s", task, shown, prompt)
				}
			}
		})
	}
}

// A trial that another program writes while the person answers is not run
// under the plan the person saw.
func TestWizardSeesATrialThatAppearsMeanwhile(t *testing.T) {
	dir := t.TempDir()
	o := wizard.Options{Dir: dir}
	if names := wizard.Appeared(o); len(names) != 0 {
		t.Fatal(names)
	}
	os.WriteFile(filepath.Join(dir, "task-prompt.md"), []byte("x"), 0o644)
	if o.KeepPrompt, o.Task = true, "y"; len(wizard.Appeared(o)) != 1 {
		t.Fatal("the prompt changed since it was read")
	}
	if o.Task = "x"; len(wizard.Appeared(o)) != 0 {
		t.Fatal("the kept prompt is no surprise")
	}
	os.WriteFile(filepath.Join(dir, "trial.toml"), []byte("x"), 0o644)
	if names := wizard.Appeared(o); len(names) != 1 || names[0] != "trial.toml" {
		t.Fatal(names)
	}
}
