package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/royosherove/ajx/internal/testenv"
	"github.com/royosherove/ajx/internal/util"
)

// A worker behind a prefix: run and ci say what validate says before it
// starts, and no record calls its configuration isolated or clean when ajx
// cannot know that. The Python twin is test_prefix_far_side.py.
func TestRunAndRecordsTellTheTruthAboutAWorkerBehindAPrefix(t *testing.T) {
	const cannotTell, dropped = "WARNING cell cc: ajx cannot tell whether runner.prefix (my-box ...) keeps", "what ajx sets here: AWS_PROFILE ([env]), CLAUDE_CONFIG_DIR (config folder)"
	for _, tc := range []struct {
		prefix   string
		isolated any
		config   string
		says     []string
	}{
		{`["ssh", "h", "cd {workspace} &&"]`, nil, "clean asked for, not known", []string{dropped}},
		{`["my-box"]`, nil, "clean asked for, not known", []string{cannotTell, dropped}},
		{`["nice"]`, true, "clean", nil},
	} {
		t.Run(strings.Trim(strings.Fields(tc.prefix)[0], `[",]`), func(t *testing.T) {
			offline(t)
			dir := t.TempDir()
			for name, text := range map[string]string{
				"bin/claude": "#!/bin/sh\n[ \"$1\" = --version ] || cat > /dev/null\necho '{\"type\":\"result\",\"subtype\":\"success\",\"is_error\":false,\"result\":\"done\"}'\n",
				"bin/ssh":    "#!/bin/sh\nshift\nexec sh -c \"$*\"\n",
				"bin/my-box": "#!/bin/sh\nexec \"$@\"\n",
				"task.md":    "Say hello.\n",
				"trial.toml": "[trial]\nid = \"t\"\nproduct = \"p\"\nworkspace_root = \"" + dir + "/ws\"\noutput_dir = \"" + dir + "/out\"\n[task]\nprompt_file = \"task.md\"\n" +
					"[env]\nAWS_PROFILE = \"sandbox\"\n[runner]\ntype = \"wrapper\"\nprefix = " + tc.prefix + "\n[reporter]\nharness = \"claude-code\"\nauth = \"mine\"\n[auth.mine]\ntype = \"env\"\n" +
					"[[cells]]\nid = \"cc\"\nharness = \"claude-code\"\nauth = \"mine\"\n[[verify]]\nname = \"v\"\ntype = \"shell\"\nrun = \"test 1 = 1\"\n",
			} {
				path := filepath.Join(dir, name)
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(text), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			t.Setenv("PATH", filepath.Join(dir, "bin")+string(os.PathListSeparator)+testenv.SystemPath())
			trial := filepath.Join(dir, "trial.toml")
			for _, args := range [][]string{{"doctor", trial}, {"run", trial}, {"ci", trial, "--output", filepath.Join(dir, "ci")}} {
				_, out, stderr := run(t, args...)
				if strings.Contains(out, "sandbox") {
					t.Errorf("%s shows a value: %s", args[0], out)
				}
				for _, says := range tc.says {
					if !strings.Contains(out, says) {
						t.Errorf("%s does not say %q:\n%s%s", args[0], says, out, stderr)
					}
				}
				if len(tc.says) == 0 && strings.Contains(out, "runner.prefix") {
					t.Errorf("%s warns about nothing:\n%s", args[0], out)
				}
			}
			if _, out, _ := run(t, "run", trial); strings.Contains(out, cannotTell) {
				t.Errorf("warns although no worker starts: %s", out)
			}
			attempt := filepath.Join(dir, "out", "runs", "cc-r1")
			state, record := util.ReadMap(filepath.Join(attempt, "state.json")), util.ReadMap(filepath.Join(attempt, "run.json"))
			isolated, there := util.MapOr(state["execute"])["config_isolated"]
			config, prior := util.Get(record, "agent", "settings", "config"), util.Str(util.Get(record, "starting_conditions", "prior_context"))
			if !there || isolated != tc.isolated || config != tc.config || strings.Contains(prior, "isolated") != (tc.isolated == true) {
				t.Errorf("state %v %v, run.json %v, %q", there, isolated, config, prior)
			}
			page, err := os.ReadFile(filepath.Join(attempt, "report.html"))
			if err != nil || strings.Contains(string(page), "configuration clean.") != (tc.isolated == true) {
				t.Errorf("report: %v", err)
			}
		})
	}
}
