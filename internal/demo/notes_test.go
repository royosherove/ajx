package demo

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Faults CA17-3 and CA17-4: a note above the first line of matrix.md or index.html, or other line ends, made it a file "that ajx did not
// write", and nothing went on. And the example wrote over notes in its own files without a word.
func TestAChangedPageIsKeptAndDoesNotStopTheNextReport(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "example")
	again := func() error { _, err := Generate(out); return err }
	kept := func(name string, n int) string {
		ext := filepath.Ext(name)
		return filepath.Join(out, strings.TrimSuffix(name, ext)+".earlier"+[]string{"", "-2"}[n]+ext)
	}
	write := func(path, text string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		if err := again(); err != nil {
			t.Fatal(err)
		}
	}
	if found, _ := filepath.Glob(filepath.Join(out, "runs", "*", "*.earlier*")); len(found) > 0 || exists(kept("README.md", 0)) || exists(kept("matrix.md", 0)) {
		t.Fatal("copies of files that nobody changed", found)
	}
	run := filepath.Join("runs", "baseline-codex-r1")
	for _, name := range []string{"matrix.md", "index.html", "README.md", "task-prompt.md", filepath.Join(run, "journey.md"), filepath.Join(run, "digest.md")} {
		mine := "\ufeffmy note\r\n\r\n" + strings.ReplaceAll(read(t, filepath.Join(out, name)), "\n", "\r\n")
		write(filepath.Join(out, name), mine)
		if err := again(); err != nil {
			t.Fatal(name, err)
		}
		if read(t, kept(name, 0)) != mine || strings.Contains(read(t, filepath.Join(out, name)), "my note") {
			t.Fatal(name, "is not kept beside the new one")
		}
	}
	for _, name := range []string{"matrix.md", "index.html"} { // the page lies elsewhere, and a link leads there
		page, elsewhere := filepath.Join(out, name), filepath.Join(dir, name)
		was := read(t, page)
		if err := os.Rename(page, elsewhere); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(elsewhere, page); err != nil {
			t.Fatal(err)
		}
		if err := again(); err != nil {
			t.Fatal(name, err)
		}
		info, err := os.Lstat(page)
		if to, _ := os.Readlink(kept(name, 1)); err != nil || !info.Mode().IsRegular() || to != elsewhere || read(t, elsewhere) != was {
			t.Fatal(name, "was written through a link, or the link is gone", to)
		}
		write(page, "mine\n")
		if err := again(); err == nil || !strings.Contains(err.Error(), "ajx did not write "+page) || read(t, page) != "mine\n" {
			t.Fatal("a file that is not ajx's", err)
		}
		if err := os.Remove(page); err != nil {
			t.Fatal(err)
		}
		write(elsewhere, "mine\n")
		if err := os.Symlink(elsewhere, page); err != nil {
			t.Fatal(err)
		}
		if err := again(); err == nil || read(t, elsewhere) != "mine\n" {
			t.Fatal("a link to a file that is not ajx's", err)
		}
		if err := os.Remove(page); err != nil {
			t.Fatal(err)
		}
	}
}

func exists(path string) bool { _, err := os.Lstat(path); return err == nil }
