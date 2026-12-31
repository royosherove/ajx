package parity

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// TestParityWhoPaysTheReportIsSaid: the cell is on a plan, [reporter] names no sign-in, so a key of the shell pays the report calls. It is said
// once, before the first worker, with the line that changes it. That line is true: with it no call has the key. Who is not touched reads nothing new.
func TestParityWhoPaysTheReportIsSaid(t *testing.T) {
	const plan, says = "auth = \"claude-subscription\"\n", "he report calls are paid with "
	const line = "The report calls are paid with ANTHROPIC_API_KEY of your shell, the agent of cell c is not. To put them on the sign-in of cell c too, write `auth = \"claude-subscription\"` under [reporter]"
	const command, file = "run = \"test -f made.txt\"\n", "type = \"file_exists\"\npath = \"made.txt\"\n"
	table := "[auth.mine]\ntype = \"claude-bedrock\"\nenv = { AWS_REGION = \"eu-west-1\" }\n"
	for _, c := range []struct {
		name, check, cell, reporter, more string
		shell                             []string
		want                              string // "" for not a word
		runs                              bool
	}{
		{name: "no command", check: file, cell: plan, shell: []string{"ANTHROPIC_API_KEY"}, want: "NOTE " + line + "\n", runs: true},
		{name: "a command: one NOTE", check: command, cell: plan, shell: []string{"ANTHROPIC_API_KEY"}, want: "write `env -u ANTHROPIC_API_KEY` before it. " + line + "\n", runs: true},
		{name: "the token is first", check: file, cell: plan, shell: []string{"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN"}, want: strings.Replace(line, "_API_KEY", "_AUTH_TOKEN", 1) + "\n"},
		{name: "a table of the trial", check: file, cell: "auth = \"mine\"\n", more: table, shell: []string{"ANTHROPIC_API_KEY"}, want: strings.Replace(line, "claude-subscription", "mine", 1) + "\n"},
		{name: "what unset names", check: command, cell: "auth = \"mine\"\n", more: "[auth.mine]\ntype = \"claude-subscription\"\nunset = [\"ANTHROPIC_*\"]\n", shell: []string{"ANTHROPIC_API_KEY"}, want: "NOTE " + strings.Replace(line, "claude-subscription", "mine", 1) + "\n"},
		{name: "inherit is no sign-in", check: file, cell: plan, reporter: "auth = \"inherit\"\n", shell: []string{"ANTHROPIC_API_KEY"}, want: line},
		{name: "two cells", check: file, cell: plan, more: "[[cells]]\nid = \"d\"\nharness = \"claude-code\"\n" + plan, shell: []string{"ANTHROPIC_API_KEY"}, want: "the agent of cells c, d is not. "},
		{name: "another key in the table", check: file, cell: "auth = \"mine\"\n", more: "[auth.mine]\ntype = \"anthropic-api\"\nenv = { ANTHROPIC_API_KEY = \"${OTHER_KEY}\" }\n", shell: []string{"ANTHROPIC_API_KEY", "OTHER_KEY=2"},
			want: strings.Replace(line, "claude-subscription", "mine", 1) + "\n"},
		{name: "the same key in the table", check: file, cell: "auth = \"mine\"\n", more: "[auth.mine]\ntype = \"anthropic-api\"\nenv = { ANTHROPIC_API_KEY = \"${ANTHROPIC_API_KEY}\" }\n", shell: []string{"ANTHROPIC_API_KEY"}},
		{name: "the account stands in the cell's env", check: file, cell: plan + "env = { CLAUDE_CONFIG_DIR = \"/x\" }\n", shell: []string{"ANTHROPIC_API_KEY"},
			want: line + ". The reporter gets no [env] and no env of a cell: when that account needs CLAUDE_CONFIG_DIR, give it in an [auth.*] table and name that table there\n"},
		{name: "the reporter is on the plan", check: file, cell: plan, reporter: plan, shell: []string{"ANTHROPIC_API_KEY"}, runs: true},
		{name: "the reporter names the key", check: file, cell: plan, reporter: "auth = \"anthropic-api\"\n", shell: []string{"ANTHROPIC_API_KEY"}},
		{name: "the reporter has a key of its own", check: file, cell: plan, reporter: "auth = \"mine\"\n", more: "[auth.mine]\ntype = \"inherit\"\nenv = { ANTHROPIC_API_KEY = \"${OTHER_KEY}\" }\n", shell: []string{"ANTHROPIC_API_KEY", "OTHER_KEY"}},
		{name: "no key in the shell", check: file, cell: plan},
		{name: "the key pays both", check: file, shell: []string{"ANTHROPIC_API_KEY"}},
		{name: "the switch of the shell pays first", check: file, cell: "auth = \"mine\"\n", more: table, shell: []string{"ANTHROPIC_API_KEY", "CLAUDE_CODE_USE_BEDROCK"}},
		{name: "another agent", check: file, cell: plan, reporter: "#", shell: []string{"CODEX_API_KEY"}},
	} {
		for _, which := range []string{"py", "go"} {
			t.Run(which+" "+c.name, func(t *testing.T) {
				t.Parallel()
				dir := realpath(t.TempDir())
				at := func(name string) string { return filepath.Join(dir, name) }
				standin, err := os.ReadFile(filepath.Join(root, "skills", "ajx", "tests", "fixtures", "agent-standin"))
				if err != nil {
					t.Fatal(err)
				}
				for name, text := range map[string]string{"bin/claude": string(standin), "task-prompt.md": "Make made.txt\n",
					"trial.toml": "[trial]\nid = \"t\"\nproduct = \"p\"\nworkspace_root = \"" + at("ws") + "\"\n[task]\nprompt_file = \"task-prompt.md\"\n[[verify]]\nname = \"v\"\n" + c.check +
						"[reporter]\nharness = \"claude-code\"\n" + c.reporter + "\n[[cells]]\nid = \"c\"\nharness = \"claude-code\"\n" + c.cell + c.more} {
					_ = os.MkdirAll(filepath.Dir(at(name)), 0o755)
					if err := os.WriteFile(at(name), []byte(text), 0o755); err != nil {
						t.Fatal(err)
					}
				}
				_ = os.Mkdir(at("home"), 0o700)
				argv := []string{goBin}
				if which == "py" {
					argv = []string{python, "-I", filepath.Join(root, "skills", "ajx", "bin", "ajx")}
				}
				ajx := func(args ...string) string {
					cmd := exec.Command(argv[0], append(append(argv[1:], args[0], at("trial.toml")), args[1:]...)...)
					cmd.Env = append(env(), "HOME="+at("home"), "PATH="+at("bin")+":"+os.Getenv("PATH"), "STANDIN_REC="+at("rec"))
					for _, name := range c.shell {
						if !strings.Contains(name, "=") {
							name += "=1"
						}
						cmd.Env = append(cmd.Env, name+"-made-up-value")
					}
					out, _ := cmd.CombinedOutput()
					return string(out)
				}
				see := func(what, out string) {
					if n := strings.Count(out, says); c.want == "" && n > 0 || c.want != "" && (n != 1 || !strings.Contains(out, c.want)) || strings.Contains(out, "-made-up-value") {
						t.Errorf("%s: said %d times, not once %q\n%s", what, n, c.want, out)
					}
				}
				see("validate", ajx("validate"))
				see("run --dry-run", ajx("run", "--dry-run"))
				if !c.runs {
					return
				}
				start := map[string]string{"go": "ci", "py": "run"}[which] // ci is in the native CLI alone
				out := ajx(start)
				see(start, out)
				if at := strings.Index(out, says); at > strings.Index(out, "stage execute: running") {
					t.Errorf("said after the start\n%s", out)
				}
				lines, _ := os.ReadFile(at("rec"))
				with, calls := 0, 0
				for _, line := range strings.Split(strings.TrimSpace(string(lines)), "\n") {
					var call struct{ Env []string }
					if json.Unmarshal([]byte(line), &call) == nil {
						if calls++; slices.Contains(call.Env, "ANTHROPIC_API_KEY") {
							with++
						}
					}
				}
				if calls < 3 || (with > 0) != (c.want != "") || with == calls {
					t.Errorf("%d of %d calls have the key\n%s", with, calls, out)
				}
				if again := ajx("run"); strings.Contains(again, says) {
					t.Errorf("said when no report is owed\n%s", again)
				}
			})
		}
	}
}
