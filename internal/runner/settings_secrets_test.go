package runner

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/royosherove/ajx/internal/plugin"
	"github.com/royosherove/ajx/internal/util"
)

type echoCheck struct{ plugin.Check }

func (echoCheck) Run(check M, ctx *plugin.Ctx) (M, error) {
	return plugin.ContextShell(util.S(check["run"]), ctx, 20, "host"), nil
}

// Also when a later ajx goes on with it; skills/ajx/tests/test_known_values.py has the same.
func TestAProjectThatSetupBroughtIsReadBeforeEachLaterCommand(t *testing.T) {
	out := t.TempDir()
	attempt := func() *Run {
		return &Run{Spec: M{"path": filepath.Join(out, "trial.toml")}, State: M{"given": M{}}, OutDir: out, RunDir: out, StatePath: filepath.Join(out, "state.json")}
	}
	for i, run := range []func(M, *plugin.Ctx) (M, error){
		func(cmd M, ctx *plugin.Ctx) (M, error) { return attempt().command(cmd, ctx, "host") },
		func(cmd M, ctx *plugin.Ctx) (M, error) { return attempt().runCheck(echoCheck{}, cmd, ctx) },
	} {
		value, named, project := []string{"Made7UpLater", "Made7UpAtCheck"}[i], []string{"Made7UpNamed", "Made7UpNamedToo"}[i], t.TempDir()
		for file, text := range map[string]string{".claude/settings.json": `{"env": {"W_TOKEN": "` + value + `"}}`, ".codex/config.toml": "env_key = \"BY_LATER\"\n"} {
			if err := os.Mkdir(filepath.Dir(filepath.Join(project, file)), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(project, file), []byte(text), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		t.Setenv("BY_LATER", named)
		res, err := run(M{"run": "echo it is " + value + "; echo and " + named, "timeout": 20}, &plugin.Ctx{Spec: M{}, Workspace: project, Env: map[string]string{}})
		if err != nil || res["stdout"] != "it is <redacted>\nand <redacted>\n" {
			t.Errorf("%v %v", res, err)
		}
	}
}
