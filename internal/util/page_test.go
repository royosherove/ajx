package util

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAPageAPersonChangedIsKept(t *testing.T) {
	var notes []string
	note := PageNote
	PageNote = func(line string) { notes = append(notes, line) }
	defer func() { PageNote = note }()
	dir := t.TempDir()
	page := filepath.Join(dir, "asks.md")
	read := func(name string) string {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	write := func(text string) {
		t.Helper()
		if err := WritePage(page, text); err != nil {
			t.Fatal(err)
		}
	}
	put := func(text string) {
		if err := os.WriteFile(page, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// The same mark as test_export.py: a page of one CLI is known by the other.
	if got, want := MarkPage("a\n"), "a\n<!-- ajx page 87428fc522803d31065e7bce3cf03fe475096631e5e07bbd7a0fde60c4cf25c7 -->\n"; got != want {
		t.Fatalf("mark %q, want %q", got, want)
	}
	write("one\n")
	write("two\n")
	put("")
	write("three\n") // an empty file holds nothing to keep
	put("Generated 2026-01-01T00:00:00Z\n")
	write("Generated 2026-02-02T00:00:00Z\n") // an older ajx, the same page
	if len(notes) != 0 || len(KeptPages(dir)) != 0 {
		t.Fatalf("an untouched page was kept: %v %v", notes, KeptPages(dir))
	}
	mine := read("asks.md") + "my note\n"
	put(mine)
	write("four\n")
	put(strings.Replace(read("asks.md"), "four", "4", 1)) // the mark stays, the text above it changed
	write("five\n")
	put("no mark\n")
	write("six\n")
	if read("asks.earlier.md") != mine || !strings.HasPrefix(read("asks.earlier-2.md"), "4\n") || read("asks.earlier-3.md") != "no mark\n" ||
		UnmarkPage(read("asks.md")) != "six\n" || len(KeptPages(dir)) != 3 {
		t.Fatalf("kept %v", KeptPages(dir))
	}
	if len(notes) != 3 || !strings.Contains(notes[0], "was changed after ajx wrote it. That version is kept as asks.earlier.md") ||
		!strings.Contains(notes[2], "an older ajx wrote it. That version is kept as asks.earlier-3.md") {
		t.Fatalf("notes %q", notes)
	}
	if err := os.Chmod(page, 0o640); err != nil {
		t.Fatal(err)
	}
	write("six\n")
	if info, _ := os.Stat(page); info.Mode().Perm() != 0o640 {
		t.Fatalf("the page's mode changed to %v", info.Mode())
	}
	// A link is moved, and what it points to is not written.
	target := filepath.Join(dir, "target.txt")
	os.WriteFile(target, []byte("theirs"), 0o644)
	os.Remove(page)
	os.Symlink(target, page)
	write("seven\n")
	if read("target.txt") != "theirs" || UnmarkPage(read("asks.md")) != "seven\n" {
		t.Fatal("wrote through a link")
	}
}
