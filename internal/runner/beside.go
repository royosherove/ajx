package runner

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/royosherove/ajx/internal/spec"
	"github.com/royosherove/ajx/internal/util"
)

// What a worker makes beside its workspace (`git worktree add ../feature`) must
// not meet another attempt: that one could pass by it, or fail. So each workspace
// lies in a folder of its own, but where the person keeps files in a
// workspace_root that nobody else can enter: `../x` leads to these. There an attempt
// does not start while something lies there that an earlier one left.
// Python: Run._lies_directly and the like.

// liesDirectly: this attempt's workspace is made in root itself.
func (r *Run) liesDirectly(root string) (bool, error) {
	r.besideBefore = nil
	if r.EnvironmentProfile != nil {
		return true, nil // it closes the workspace itself
	}
	if _, more := util.Admits(root); more {
		return false, nil
	}
	left := map[string]string{} // what attempts left there, and which
	runs := filepath.Dir(r.RunDir)
	entries, _ := os.ReadDir(runs)
	for _, e := range entries {
		for _, name := range util.Strings(util.ReadMap(filepath.Join(runs, e.Name(), "state.json"))["left_beside"]) {
			left[name] = e.Name()
		}
	}
	names := spec.Beside(r.Spec)
	theirs := slices.DeleteFunc(slices.Clone(names), func(name string) bool { return left[name] == "" })
	r.besideBefore = append([]string{}, names...)
	if len(theirs) == len(names) {
		return false, nil
	}
	if len(theirs) > 0 {
		return false, runtimeErr("attempt %s left %s in trial.workspace_root (%s), where this workspace would lie beside it, so its worker and checks "+
			"could take that for their own. Take it away from there, then run the same command again", left[theirs[0]], strings.Join(theirs, ", "), root)
	}
	return true, nil
}

// besideNew is what came into workspace_root since this attempt was prepared.
// shortcut: another ajx process that goes on with the attempt does not know; keep the names on record when that matters (they can be private).
func (r *Run) besideNew() []string {
	if r.besideBefore == nil {
		return nil
	}
	return slices.DeleteFunc(spec.Beside(r.Spec), func(name string) bool { return slices.Contains(r.besideBefore, name) })
}

func (r *Run) noteBeside() {
	if names := r.besideNew(); len(names) > 0 || len(util.List(r.State["left_beside"])) > 0 && r.besideBefore != nil {
		r.State["left_beside"] = anyList(names)
		_ = r.save()
	}
}

// besideNote: attempts at once share the folder around their workspaces, and something new is in it.
func (r *Run) besideNote() string {
	attempts := len(util.List(r.Spec["cells"])) * util.Int(util.Get(r.Spec, "trial", "repetitions"), 1)
	if util.Int(util.Get(r.Spec, "trial", "parallel"), 1) < 2 || attempts < 2 || r.paths()["workspace_parent"] != nil {
		return ""
	}
	names := r.besideNew()
	if len(names) == 0 {
		return ""
	}
	return fmt.Sprintf("%s came into trial.workspace_root while attempts worked there side by side: what this check saw of it can be another attempt's. "+
		"parallel = 1 prevents it", strings.Join(names, ", "))
}

// gitLog has git write down what it answers to a check (spec.FoundNoRepository). It returns
// what reads and empties that log, and what ends it.
func gitLog(env map[string]string) (read func() []byte, ends func()) {
	const name = "GIT_TRACE2_EVENT"
	if os.Getenv(name) != "" || env == nil || env[name] != "" { // the person's own
		return func() []byte { return nil }, func() {}
	}
	dir, err := os.MkdirTemp("", "ajx-git-")
	if err != nil {
		return func() []byte { return nil }, func() {}
	}
	path := filepath.Join(dir, "log")
	env[name] = path
	return func() []byte {
		text, _ := os.ReadFile(path)
		_ = os.Remove(path)
		return text
	}, func() { _ = os.RemoveAll(dir) }
}

// gitNote: the check asked git, which found no repository, or calls files changed that the worker did not touch.
func (r *Run) gitNote(check, res M, log []byte) string {
	run := util.S(check["run"])
	if check["type"] != "shell" {
		return ""
	}
	if names := spec.FoundNoRepository(log, run, util.S(res["stderr"])); len(names) > 0 {
		if isFile(filepath.Join(util.S(r.Ctx().Workspace), ".git", "HEAD")) {
			return "" // it asked about another folder
		}
		note, void := spec.JudgeNoRepository(r.Spec, run, util.Truthy(res["passed"]), names)
		if void {
			res["passed"], res["not_made"], res["detail"] = false, true, "could not check: "+note
			r.Log(fmt.Sprintf("[%s] could not check %s: %s", r.RunID, PyRepr(check["name"]), note))
		}
		return note
	}
	if names := util.Strings(r.State["changed_by_the_copy"]); len(names) > 0 && slices.ContainsFunc(spec.AsksWhatChanged(r.Spec), func(c M) bool { return c["name"] == check["name"] }) {
		return spec.ChangedByTheCopySays(names)
	}
	return ""
}
