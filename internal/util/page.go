package util

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// Every report page ajx writes ends with a mark: a comment with the hash of
// the text above it. A page whose mark does not fit was changed by a person
// (or is from an ajx without marks), and is never replaced without a copy.
// skills/ajx/lib/ajx/util.py writes the same marks.
var pageMark = regexp.MustCompile(`(?m)^<!-- ajx page ([0-9a-f]{64}) -->\n?`)

// pageMade is what differs between two renderings of the same page: when and by which ajx it was made.
var pageMade = regexp.MustCompile(`Generated \d{4}-\d\d-\d\dT[\d:.]+Z|<dt>Skill revision</dt><dd>[^<]*</dd>`)

func samePage(a, b string) bool {
	return pageMade.ReplaceAllString(a, "") == pageMade.ReplaceAllString(b, "")
}

// UnmarkPage is text without its marks.
func UnmarkPage(text string) string { return pageMark.ReplaceAllString(text, "") }

// MarkPage is text with its mark as the last line.
func MarkPage(text string) string {
	if !strings.HasSuffix(text, "\n") {
		text += "\n"
	}
	return text + "<!-- ajx page " + Sha256Bytes([]byte(text)) + " -->\n"
}

// EditedPage reports whether path holds anything but a page exactly as ajx
// wrote it, and what it holds. A missing or empty file is not edited; a link,
// or a file that cannot be read, may be a person's.
func EditedPage(path string) (bool, []byte) {
	info, err := os.Lstat(path)
	if err != nil || info.IsDir() {
		return false, nil // nothing is there, or nothing can be: the write says why
	}
	if !info.Mode().IsRegular() {
		return true, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return true, nil
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return false, nil
	}
	at := bytes.LastIndex(data, []byte("<!-- ajx page "))
	return at < 0 || string(data) != MarkPage(string(data[:at])), data
}

// PageMarked: the page has a mark of ajx, right or not.
func PageMarked(path string) bool {
	data, _ := os.ReadFile(path)
	return Marked(data)
}

// Marked: so has this text.
func Marked(data []byte) bool { return pageMark.Match(data) }

// PageNote tells the person about a page that was kept; tests replace it.
// Standard output is a path or a JSON document, so it goes to standard error.
var PageNote = func(line string) { fmt.Fprintln(Stderr, line) }

// madeFrom names what a page is made from.
func madeFrom(page string) string {
	switch page {
	case "digest.md", "digest.narrator.md":
		return "execute.raw.jsonl and verify.json"
	case "journey.md", "narrate.prompt.md", "extract.prompt.md":
		return "digest.md, digest.narrator.md and journey.md"
	case "matrix.md", "index.html", "ci-summary.md", "ci-doctor.txt":
		return "the files in runs/"
	case "README.md", "task-prompt.md": // of the example: built in
		return ""
	}
	return "asks.json, telemetry.execute.json, run.json, verify.json, digest.md and journey.md"
}

// KeepPage moves a page to <name>.earlier<ext> beside it, never over one that is there, and says so.
func KeepPage(path, why string) error {
	ext := filepath.Ext(path)
	stem := strings.TrimSuffix(path, ext) + ".earlier"
	kept := stem + ext
	for n := 2; exists(kept); n++ {
		kept = fmt.Sprintf("%s-%d%s", stem, n, ext)
	}
	if err := os.Rename(path, kept); err != nil {
		return fmt.Errorf("%s %s. It was not replaced, because that version could not be kept: %w", path, why, err)
	}
	again := ""
	if from := madeFrom(filepath.Base(path)); from != "" {
		again = ". The new page is made from " + from + ": what you took out of the old one can be in it again. Clean those first, then type this again"
	}
	PageNote(fmt.Sprintf("%s %s. That version is kept as %s%s", path, why, filepath.Base(kept), again))
	return nil
}

// WritePage writes a report page with its mark. A page a person changed is
// first moved to <name>.earlier<ext> beside it, and that is said.
func WritePage(path, text string) error {
	if edited, old := EditedPage(path); edited && !samePage(string(old), text) { // the same words: nothing is lost
		why := "was changed after ajx wrote it"
		if !pageMark.Match(old) {
			why = "was changed, or an older ajx wrote it"
		}
		if err := KeepPage(path, why); err != nil {
			return err
		}
	}
	info, statErr := os.Lstat(path)
	if err := WriteFileAtomic(path, []byte(MarkPage(text)), 0o644); err != nil {
		return err
	}
	if statErr == nil { // a page others may read stays one
		return os.Chmod(path, info.Mode().Perm())
	}
	return nil
}

var keptPage = regexp.MustCompile(`^.+\.earlier(-\d+)?\.(md|html|txt)$`)

// KeptPages names the pages in dir that WritePage kept for the person.
func KeptPages(dir string) []any {
	out := []any{}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if keptPage.MatchString(e.Name()) {
			out = append(out, e.Name())
		}
	}
	return out
}

func exists(path string) bool {
	_, err := os.Lstat(path)
	return !errors.Is(err, fs.ErrNotExist)
}
