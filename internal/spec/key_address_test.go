package spec

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// TestKeyAndItsAddress reads the list that the Python CLI's test reads too: each
// place of a key by each place of its address, and what both say, word for word.
func TestKeyAndItsAddress(t *testing.T) {
	path := filepath.Join("..", "..", "skills", "ajx", "tests", "fixtures", "key-address-cases.json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var cases []map[string]any
	if err := json.Unmarshal(data, &cases); err != nil {
		t.Fatal(err)
	}
	for _, c := range cases {
		t.Run(c["name"].(string), func(t *testing.T) {
			home := t.TempDir()
			for _, name := range []string{"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_BASE_URL", "OPENAI_API_KEY", "OPENAI_BASE_URL", "CODEX_API_KEY",
				"CLAUDE_CONFIG_DIR", "CODEX_HOME", "CLAUDE_CODE_USE_BEDROCK", "CLAUDE_CODE_USE_VERTEX", "CLAUDE_CODE_USE_FOUNDRY"} {
				t.Setenv(name, "")
				os.Unsetenv(name)
			}
			t.Setenv("HOME", home)
			for name, value := range c["shell"].(map[string]any) {
				t.Setenv(name, value.(string))
			}
			dir := filepath.Join(home, "trial")
			head := "[trial]\nid = \"t\"\nproduct = \"p\"\nworkspace_root = \"{HOME}/ws\"\noutput_dir = \"out\"\n[[verify]]\nname = \"v\"\nrun = \"true\"\n[task]\nprompt_file = \"task.md\"\n"
			files := map[string]any{"trial/task.md": "Say hi\n", "trial/trial.toml": strings.ReplaceAll(head, "{HOME}", home) + c["trial"].(string)}
			for name, text := range c["files"].(map[string]any) {
				files[name] = text
			}
			for name, text := range files {
				if err := os.MkdirAll(filepath.Dir(filepath.Join(home, name)), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(home, name), []byte(strings.ReplaceAll(text.(string), "{DIR}", dir)), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			sp, err := Load(filepath.Join(dir, "trial.toml"), LoadOpts{})
			if err != nil {
				t.Fatal(err)
			}
			plan, err := RunPlan(sp, nil)
			if err != nil {
				t.Fatal(err)
			}
			want, says := "go", []any{}
			why, _ := ReporterKeyProblem(sp, nil)
			for _, it := range plan {
				for _, problem := range SettingProblems(sp, it.Cell) {
					want, says = "stop", append(says, problem)
				}
			}
			if why != "" {
				want, says = "stop", append(says, why)
			}
			if notes := keyWarning(sp, plan); len(says) == 0 && len(notes) > 0 {
				want = "note"
				for _, note := range notes {
					says = append(says, note)
				}
			}
			for i := range says {
				says[i] = strings.ReplaceAll(says[i].(string), home, "~")
			}
			if os.Getenv("AJX_KEY_ADDRESS_WRITE") != "" { // look at every line of the difference before it is committed
				c["says"], c["got"] = says, want
				return
			}
			if want != c["want"] || !reflect.DeepEqual(says, c["says"]) {
				t.Errorf("%v, not %v:\n%q\nnot\n%q", want, c["want"], says, c["says"])
			}
		})
	}
	if to := os.Getenv("AJX_KEY_ADDRESS_WRITE"); to != "" {
		text, _ := json.MarshalIndent(cases, "", " ")
		_ = os.WriteFile(to, text, 0o644)
	}
}
