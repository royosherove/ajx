package spec

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/royosherove/ajx/internal/util"
)

// The rule both CLIs share: these commands exit 0 whatever the worker did.
// The Python suite checks the same table (test_check_never_fails_rule).
func TestNeverFails(t *testing.T) {
	for cmd, want := range map[string]bool{
		"true": true, ":": true, "exit 0": true, "exit": true, "/bin/true": true, "/usr/bin/true": true,
		"  true  ": true, "\ttrue\t": true, " : ": true, "  exit   0 ": true, " /bin/true ": true,
		"true anything": true, ": a comment": true, `echo "hello"`: true, "echo done": true,
		// real checks, among them the ones the init templates write
		"test -s result.txt": false, "test -s response.json": false, "test -s out.csv": false, "jq . out.json": false,
		"exit 1": false, "exit 0 1": false, "exit $?": false, "false": false, "truex": false, "/bin/false": false,
		"./true": false, "bin/true": false, "true && test -f out": false, "true; test -f out": false,
		"true\ntest -f out": false, "echo ok | grep ok": false, "echo ok > out.txt": false, "echo $(cat out)": false,
		"echo `cat out`": false, "printf": false, "printf %d x": false, `printf '\x'`: false, `echo "open`: false,
		"echo it's": false, "": false, "   ": false, "cmp -s out.csv expected.csv": false, "grep -q true out.txt": false,
		"! true": false, "X=1 true": false, "(true)": false, "{ true; }": false,
		// a newline around the command is fine for the shell; other control characters make it another command
		"true\n": true, "\n exit 0\n": true, "true\r": false, "\f:\v": false, "exit\r": false, "/bin/true\f": false, "echo\v": false,
		// quoting the rule does not read: such a command may be a syntax error, which always fails
		`echo "'"'`: false, `true "'"'`: false, `echo \"a"`: false, `echo "a'" 'b`: false, `echo a\ b`: false,
		// printf can fail (an option, a directive, a comment that leaves it bare), and a glob takes in the worker's files
		"printf ok": false, "printf --": false, "printf -x": false, "printf -v 1x foo": false, "printf #x": false,
		"printf *": false, "/bin/true *": false, "echo *": false, "true ?": false, ": [a]": false,
		// only plain ASCII is read
		"echo caf\u00e9": false, "echo a\u00a0b": false, "true \u2028": false, "echo \x01": false,
	} {
		if got := NeverFails(cmd); got != want {
			t.Errorf("NeverFails(%q) = %v, want %v", cmd, got, want)
		}
	}
}

// A command given by its path passes only where that path exists (/bin/true
// does not on macOS), and the warning says so.
func TestNeverFailsWarningWords(t *testing.T) {
	for cmd, want := range map[string]string{
		" true ":        "the check 'true' always passes, so it cannot show whether the task succeeded; ",
		"/bin/true":     "the check '/bin/true' always passes where that command exists, so it cannot show whether the task succeeded; ",
		"/usr/bin/true": "the check '/usr/bin/true' always passes where that command exists, so it cannot show whether the task succeeded; ",
	} {
		if got := NeverFailsWarning(cmd); got != want+"check the outcome instead (for example a file the task creates, or a command that tests it)" {
			t.Errorf("NeverFailsWarning(%q) = %q", cmd, got)
		}
	}
}

func TestWrapperPrefixIsRefusedOrWarnedAboutBeforeARun(t *testing.T) {
	dir := t.TempDir()
	path := write(t, dir, "[runner]\ntype = \"wrapper\"\nprefix = [\"env\", \"TOKEN=hidden\", \"ssh\", \"h\"]\n")
	wantSpecError(t, path, "cell a: ajx cannot tell whether runner.prefix runs ssh")
	if _, err := Load(path, LoadOpts{}); strings.Contains(err.Error(), "hidden") {
		t.Fatal(err)
	}
	if _, err := Load(path, LoadOpts{CleanupOnly: true}); err != nil { // status and cleanup start no worker
		t.Fatal(err)
	}
	for prefix, want := range map[string]string{
		`["my-box", "hidden"]`:                 "cell a: ajx cannot tell whether runner.prefix (my-box ...) keeps",
		`["ssh", "h", "cd {workspace} &&"]`:    "",
		`["sudo", "-u", "x"]`:                  "cell a: sudo in runner.prefix works as another user, who must get into the workspace",
		`["my-box", "x"]` + "\nshell_join = 1": "",
	} {
		sp := mustLoad(t, write(t, dir, "[runner]\ntype = \"wrapper\"\nprefix = "+prefix+"\n"))
		plan, err := RunPlan(sp, nil)
		if err != nil {
			t.Fatal(err)
		}
		got := strings.Join(RunnerWarnings(sp, plan), "\n")
		if (got == "") != (want == "") || !strings.HasPrefix(got, want) || strings.Contains(got, "hidden") {
			t.Errorf("%s: %q, want %q", prefix, got, want)
		}
		if err := os.MkdirAll(filepath.Join(dir, "repo", ".git"), 0o755); err != nil {
			t.Fatal(err)
		}
		util.Map(sp["trial"])["workspace_root"] = filepath.Join(dir, "repo", "ws")
		if got := strings.Join(RunnerWarnings(sp, plan), "\n"); !strings.Contains(got, "is inside the git repository") {
			t.Errorf("%s: no warning about the repository around the workspaces: %q", prefix, got)
		}
		util.Map(sp["task"])["fixture_dir"] = filepath.Join(dir, "repo") // the workspace gets a repository of its own
		if got := strings.Join(RunnerWarnings(sp, plan), "\n"); strings.Contains(got, "is inside the git repository") {
			t.Errorf("%s: %q", prefix, got)
		}
	}
}
