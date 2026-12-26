package spec

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/royosherove/ajx/internal/util"
)

// A [[setup]] can take out of the workspace what leads to the person's own servers or data. An attempt that ended before
// that setup is cleaned up all the same, and its [[teardown]] would then work on the person's. (Python: unrun_setup.py.)

// newName is the name that a [[setup]] gives a Supabase stack.
var newName = regexp.MustCompile(`project_id.*?([\w.-]*)['"]*\$\{?AJX_RUN_TOKEN\}?['"]*([\w.-]*)`)

// BeforeTeardown does in the workspace what a [[setup]] of the trial says and has not done: it removes the copied note of a
// server that runs and a store of MLflow, and gives a Supabase stack another name. done: the commands of [[setup]] that ended
// well. said: what it did. stays: why no [[teardown]] command may run, "" when they may.
func BeforeTeardown(sp M, workspace, token string, done []string) (said []string, stays string) {
	fixture, all, open, never := util.S(util.Get(sp, "task", "fixture_dir")), "", "", ""
	for _, cmd := range util.Maps(sp["setup"]) {
		run := util.S(cmd["run"])
		all += run + "\n"
		if slices.Contains(done, run) && !otherFolder.MatchString(run) { // one with cd can have removed another file
			continue
		}
		for _, line := range strings.Split(run, "\n") {
			if !otherFolder.MatchString(line) { // as removed() reads it: what is silent before the start is done here
				open += line + "\n"
				if !slices.Contains(done, run) {
					never += line + "\n"
				}
			}
		}
	}
	if fixture == "" || !strings.Contains(all, "project_id") && !strings.Contains(open, "rm") {
		return nil, ""
	}
	b := waysBack{fixture: Resolve(fixture), typed: fixture, root: Resolve(workspace), copied: true, inner: true, leaveOut: func(string) bool { return false }}
	var took []string
	working, its := workingIn(b.fixture), workingIn(b.root)
	maps.DeleteFunc(working, func(pid, _ int) bool { return its[pid] != 0 })
	failed := func(rel string) {
		stays = fmt.Sprintf("ajx did not run this command: %s in %s still leads to your own servers or data. Its [[setup]] had not run, and ajx could not do it. Do that there yourself, then repeat the cleanup", rel, b.root)
	}
	b.seen = func(path, rel string) {
		if stackFile.MatchString(rel) {
			text := smallText(path)
			own := supabaseID(text)
			if own == "" || own != supabaseID(smallText(filepath.Join(b.fixture, rel))) || strings.HasPrefix(own, "env(") || !stackSettled(all, rel, own) {
				return
			}
			name := "ajx-" + token
			for _, line := range strings.Split(all, "\n") {
				if m := newName.FindStringSubmatch(line); m != nil && strings.Contains(line, rel) {
					name = m[1] + token + m[2]
				}
			}
			text = regexp.MustCompile(`(project_id["']?\s*[=:]\s*["'])`+regexp.QuoteMeta(strings.Trim(own, "'"))+`(["'])`).ReplaceAllString(text, "${1}"+name+"${2}")
			if st, err := os.Stat(path); err == nil {
				_ = os.Chmod(path, st.Mode().Perm()|0o200) // `sed -i` writes a new file, whatever the old one allows
			}
			if supabaseID(text) == own || os.WriteFile(path, []byte(text), 0o644) != nil {
				failed(rel)
				return
			}
			said = append(said, fmt.Sprintf("%s in the workspace had your own project_id. Before the cleanup ajx wrote %s there, so that no command takes your own stack from that file", rel, name))
			return
		}
		if !settledIn(open, rel) {
			return
		}
		leads := serversIn(path, rel, working) > 0
		if store := bigDatabase(path); store != "" && settledIn(never, rel) { // the attempt's own store has its files in another place
			its, yours := b.artifacts(store+smallText(path+"-wal")), filepath.Join(b.fixture, rel)
			leads = its != "" && its == b.artifacts(bigDatabase(yours)+smallText(yours+"-wal"))
		}
		if leads && os.Remove(path) != nil {
			failed(rel)
		} else if leads {
			took = append(took, rel)
		}
	}
	b.look(b.root)
	if len(took) > 0 {
		said = append(said, fmt.Sprintf("%s was still in the workspace, though a [[setup]] removes that. ajx removed it before the cleanup, because it leads to your own servers or data", someOf(took)))
	}
	return said, stays
}
