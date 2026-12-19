package cli

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/royosherove/ajx/internal/advice"
	"github.com/royosherove/ajx/internal/util"
)

func TestValidateCarriesAdvice(t *testing.T) {
	offline(t)
	dir := filepath.Join(t.TempDir(), "trial")
	if code, _, errText := run(t, "init", dir, "--product", "Demo", "--no-input", "--task", "Install it and print its version."); code != 0 {
		t.Fatal(errText)
	}
	trial := filepath.Join(dir, "trial.toml")
	code, out, errText := run(t, "validate", trial, "--json")
	doc := decode(t, out)
	items := util.Maps(doc["advice"])
	if code != 0 || len(items) != len(advice.IDs) {
		t.Fatalf("validate --json: %d, %d advice items\n%s\n%s", code, len(items), out, errText)
	}
	var todo []string
	for i, item := range items {
		state := util.S(item["state"])
		if item["id"] != advice.IDs[i] || (state != "done" && state != "todo") || util.S(item["title"]) == "" || util.S(item["text"]) == "" {
			t.Fatalf("advice[%d]: %v", i, item)
		}
		fix, _ := item["fix"].(map[string]any)
		if (state == "todo") != (fix != nil) {
			t.Fatalf("a todo item, and only a todo item, carries a fix: %v", item)
		}
		if state == "todo" {
			// The document names the resolved trial file (a temporary folder can sit behind a link).
			resolved, err := filepath.EvalSymlinks(trial)
			if err != nil {
				t.Fatal(err)
			}
			if fix["file"] != resolved || util.S(fix["change"]) == "" {
				t.Fatalf("fix of %v must name the file to edit and the change", item)
			}
			action, _, _ := strings.Cut(util.S(fix["change"]), "; ")
			todo = append(todo, "  TODO "+util.S(item["id"])+": "+util.S(item["title"])+": "+action)
		}
	}
	if len(todo) == 0 {
		t.Fatal("a fresh scaffold has no success check: something must be to do")
	}
	// The fields agents already read are still there.
	for _, key := range []string{"ok", "trial", "prompt", "runs", "warnings", "profiles", "lines", "verify_checks"} {
		if _, ok := doc[key]; !ok {
			t.Fatalf("validate --json lost %q", key)
		}
	}
	code, text, _ := run(t, "validate", trial)
	want := "ADVICE " + plainCount(len(todo), len(items)) + "\n" + strings.Join(todo, "\n") + "\n"
	if code != 0 || !strings.HasSuffix(text, want) {
		t.Fatalf("plain validate must end with the todo items:\nwant suffix:\n%s\ngot:\n%s", want, text)
	}
	if strings.Contains(text, "TODO valid") {
		t.Fatalf("done items stay out of the plain output:\n%s", text)
	}
}

func plainCount(todo, all int) string {
	return util.Str(todo) + " of " + util.Str(all) + " to do for the best result (why, and the file to edit: ajx validate --json)"
}
