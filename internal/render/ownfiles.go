package render

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/royosherove/ajx/internal/spec"
	"github.com/royosherove/ajx/internal/util"
)

// An output folder can hold files ajx did not write: a CI job's reports/
// folder has another tool's index.html. ajx replaces a file there only when
// the file's own content shows that ajx wrote it; the name proves nothing.
// Every released version (v1.0.0 on) and both CLIs write these marks.

// Foreign reports whether path holds something ajx did not write, which it
// must not replace: a file without the marks own looks for, one that cannot be
// read, or anything but a regular file (ajx makes no link, so a link is the
// person's, wherever it leads). A missing or empty file is free to use.
func Foreign(path string, own func([]byte) bool) bool {
	info, err := os.Lstat(path)
	if err != nil {
		// A path below a file does not exist either; writing there fails with its own message.
		return !errors.Is(err, fs.ErrNotExist) && !strings.Contains(err.Error(), "not a directory")
	}
	if !info.Mode().IsRegular() {
		return true
	}
	data, err := os.ReadFile(path)
	return err != nil || (len(strings.TrimSpace(string(data))) > 0 && !own(data))
}

// ForeignError refuses to replace files that ajx did not write.
type ForeignError struct{ Paths []string }

func (e *ForeignError) Error() string {
	it := "it"
	if len(e.Paths) > 1 {
		it = "them"
	}
	return fmt.Sprintf("ajx did not write %s and will not replace %s: use another output folder or file path, or move %s away",
		strings.Join(e.Paths, ", "), it, it)
}

// A person can have changed these two anywhere, and an editor or a formatter their line ends and blanks. ajx's mark tells (util.MarkPage);
// a page of an older ajx has none, and is known by its own words.
func ownIndex(data []byte) bool {
	return util.Marked(data) || strings.Contains(strings.Join(strings.Fields(string(data)), ""), `<aclass="brand"href="index.html">AJX<small>AgentJourneyExperience</small></a>`)
}

var matrixLine = regexp.MustCompile("Taskpromptsha256`[0-9a-f]{16}…`;[0-9]+run\\(s\\)across")

func ownMatrixMD(data []byte) bool {
	text := strings.Join(strings.Fields(string(data)), "")
	return util.Marked(data) || matrixLine.MatchString(text) && strings.Contains(text, "|Run|Harness|")
}

// foreignPage: as Foreign, but a link to such a page is not foreign. WritePage moves the link itself aside, and writes nothing through it.
func foreignPage(path string, own func([]byte) bool) bool {
	if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() {
		path = spec.Resolve(path)
	}
	return Foreign(path, own)
}

func jsonMap(data []byte) M {
	v, err := util.DecodeJSON(data)
	if err != nil {
		return nil
	}
	return util.Map(v)
}

func ownMatrixJSON(data []byte) bool {
	m := jsonMap(data)
	return m["schema_version"] != nil && util.Map(m["trial"]) != nil && util.Get(m, "consistency", "configuration_note") != nil
}

func ownPlan(data []byte) bool {
	m := jsonMap(data)
	return util.S(m["trial_file"]) != "" && util.S(m["trial_sha256"]) != "" && util.S(m["task_prompt_sha256"]) != ""
}

func ownClusters(data []byte) bool {
	m := jsonMap(data)
	_, clusters := m["clusters"].([]any)
	return clusters && util.Map(m["reporter"]) != nil
}

// ownCapture knows a harness call's output as ajx saves it: each line with its arrival time.
func ownCapture(data []byte) bool {
	line, _, _ := bytes.Cut(bytes.TrimSpace(data), []byte("\n"))
	m := jsonMap(line)
	_, text := m["line"].(string)
	return len(m) == 2 && text && util.S(m["at"]) != ""
}

// foreignSynthesis is what the reporter call for the synthesis would write
// over or through in out, and ajx did not make.
func foreignSynthesis(out string) []string {
	dir := filepath.Join(out, "synthesis")
	for _, folder := range []string{dir, filepath.Join(dir, "synthesize.reporter")} {
		if info, err := os.Lstat(folder); err == nil && !info.IsDir() {
			return []string{folder} // a link leads out of the output folder
		}
	}
	var found []string
	if path := filepath.Join(dir, "clusters.json"); Foreign(path, ownClusters) {
		found = append(found, path)
	}
	capture := filepath.Join(dir, "synthesize.raw.jsonl")
	_, err := os.Lstat(capture)
	own := err == nil && !Foreign(capture, ownCapture)
	if err == nil && !own {
		found = append(found, capture)
	}
	// The error text has no mark of its own: it is ajx's when the capture beside it is, or,
	// when that is gone, when the output folder is ajx's.
	if plan := filepath.Join(out, "matrix-plan.json"); errors.Is(err, fs.ErrNotExist) && isFile(plan) {
		own = !Foreign(plan, ownPlan)
	}
	if path := filepath.Join(dir, "synthesize.stderr.txt"); Foreign(path, func([]byte) bool { return own }) {
		found = append(found, path)
	}
	return found
}

// foreignReports are what a matrix report would replace in out and ajx did not write.
func foreignReports(out string) []string {
	return append(foreignPages(out), foreignSynthesis(out)...)
}

func foreignPages(out string) []string {
	var found []string
	for _, f := range []struct {
		name string
		own  func([]byte) bool
	}{{"index.html", ownIndex}, {"matrix.md", ownMatrixMD}} {
		if path := filepath.Join(out, f.name); foreignPage(path, f.own) {
			found = append(found, path)
		}
	}
	if path := filepath.Join(out, "matrix.json"); Foreign(path, ownMatrixJSON) {
		found = append(found, path)
	}
	return found
}

// ForeignFiles are the files in out that a run would replace and ajx did not
// write. The saved copy of the task prompt has no mark of its own: it is
// ajx's when the plan beside it records one, also when it was changed since: the run keeps that version; a file equal to the prompt
// loses nothing either. A folder under that name has its own refusal.
func ForeignFiles(out, promptSHA string) []string {
	found := foreignReports(out)
	plan := filepath.Join(out, "matrix-plan.json")
	saved := ""
	if Foreign(plan, ownPlan) {
		found = append(found, plan)
	} else if data, err := os.ReadFile(plan); err == nil {
		saved = util.S(jsonMap(data)["task_prompt_sha256"])
	}
	if inputs := filepath.Join(out, spec.InputsFile); Foreign(inputs, spec.OwnInputs) {
		found = append(found, inputs)
	}
	prompt := filepath.Join(out, "task-prompt.md")
	if info, err := os.Lstat(prompt); err == nil && info.IsDir() {
		return found
	}
	if Foreign(prompt, func(data []byte) bool {
		return saved != "" || util.Sha256Bytes(data) == promptSHA
	}) {
		found = append(found, prompt)
	}
	return found
}
