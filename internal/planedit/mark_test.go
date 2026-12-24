package planedit

import (
	"slices"
	"testing"
)

// A byte order mark is no part of the first line: an edit that moves or removes that line leaves the mark in front.
func TestAByteOrderMarkStaysInFrontOfWhatAnEditMoves(t *testing.T) {
	const text = "[[cells]]\nid = \"a\"\nharness = \"codex\"  # why codex\n\n# the second worker\n[[cells]]\nid = \"b\"\n" +
		"harness = \"claude-code\"\n\n[trial]\nid = \"x\"\nproduct = \"p\"\n[task]\nprompt_file = \"task-prompt.md\"\n"
	trial := t.TempDir() + "/trial.toml"
	for _, start := range []string{"", "# top\n"} {
		for what, edit := range map[string]func([]any) []any{
			"reversed":          func(workers []any) []any { slices.Reverse(workers); return workers },
			"first one removed": func(workers []any) []any { return workers[1:] },
		} {
			edited := func(mark string) string {
				whole := mark + start + text
				model, err := ReadModelText(trial, whole)
				if err != nil {
					t.Fatal(err)
				}
				model.Set("workers", edit(model.Get("workers").([]any)))
				out, err := Render(trial, model, RenderOpts{Text: &whole})
				if err != nil {
					t.Fatalf("%s, %q first: %v", what, start, err)
				}
				return out.Text
			}
			if got, want := edited("\ufeff"), "\ufeff"+edited(""); got != want {
				t.Errorf("%s, %q first:\n%q\nwant\n%q", what, start, got, want)
			}
		}
	}
}
