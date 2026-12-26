package spec

import (
	"cmp"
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

var (
	removesFile  = regexp.MustCompile(`\brm\b`)
	overrideFile = regexp.MustCompile(`^\w*override\.(?:tf|tofu)$`)
	// saysTerraform: a command that runs it, or a runner of scripts, whose text is not looked at.
	saysTerraform = regexp.MustCompile(`(?i)terraform|tofu|terragrunt|\b(?:tf|npm|pnpm|yarn|bun|just|task|mise|rake)\b`)
)

// BeforeTeardown does in the workspace what a [[setup]] of the trial says and has not done yet: it removes the copied note of a server that
// runs, an MLflow store, a Terraform state, a .env file, and gives a Supabase stack another name. done: the commands of
// [[setup]] that ended well. said: what it did. hold: why a [[teardown]] command must not run all the same, "" when it may.
func BeforeTeardown(sp M, workspace, token string, done []string) (said []string, hold func(run string) string) {
	fixture, all, open := util.S(util.Get(sp, "task", "fixture_dir")), "", ""
	for _, cmd := range util.Maps(sp["setup"]) {
		for _, line := range strings.Split(util.S(cmd["run"]), "\n") {
			if all += line + "\n"; !otherFolder.MatchString(line) && !slices.Contains(done, util.S(cmd["run"])) {
				open += line + "\n"
			}
		}
	}
	stays, backend := "", ""
	hold = func(run string) string {
		text := run
		for _, file := range filesRun(Resolve(workspace), run) {
			text += "\n" + smallText(file)
		}
		if stays == "" && (backend == "" || !saysTerraform.MatchString(text)) {
			return ""
		}
		return "ajx did not run this command: " + cmp.Or(stays, backend)
	}
	if fixture == "" || !strings.Contains(all, "project_id") && !removesFile.MatchString(open) && !strings.Contains(open, "backend") {
		return nil, hold
	}
	var took []string
	list, working := realThings(), workingIn(Resolve(fixture))
	b := waysBack{fixture: Resolve(fixture), typed: fixture, root: Resolve(workspace), copied: true, leaveOut: func(string) bool { return false }}
	its := workingIn(b.root)
	maps.DeleteFunc(working, func(pid, _ int) bool { return its[pid] != 0 })
	failed := func(rel string) {
		stays = fmt.Sprintf("%s in %s still leads to your own servers or data. Its [[setup]] had not run, and ajx could not do it. Do that there yourself, then repeat the cleanup", rel, b.root)
	}
	b.seen = func(path, rel string) {
		text, yours := smallText(path), smallText(filepath.Join(b.fixture, rel))
		if stackFile.MatchString(rel) {
			if own := supabaseID(text); own != "" && own == supabaseID(yours) && !strings.HasPrefix(own, "env(") && stackSettled(all, rel, own) {
				text = regexp.MustCompile(`(project_id["']?[ \t]*[=:][ \t]*["']?)`+regexp.QuoteMeta(own)+`(["'])`).ReplaceAllString(text, "${1}ajx-"+token+"${2}")
				if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
					failed(rel)
				} else {
					said = append(said, fmt.Sprintf("%s in the workspace had your own project_id. Before the cleanup ajx wrote ajx-%s there, so that no command reaches your own stack", rel, token))
				}
			}
			return
		}
		same, real := text != "" && text == yours, false
		for _, f := range list.Files {
			real = real || same && !list.Skip.MatchString(rel) && f.Name.MatchString(rel) && f.Holds.MatchString(text)
		}
		if !removedIn(open, rel) {
			if real && settledIn(open, rel) && !hasOverride(filepath.Dir(path)) {
				backend = fmt.Sprintf("the [[setup]] that writes another backend beside %s had not run, so this could work on your real things. Run that [[setup]] command in %s yourself, then repeat the cleanup", rel, b.root)
			}
			return
		}
		leads := real || same && list.Dotenv.MatchString(rel) || serversIn(path, rel, working) > 0
		if store := bigDatabase(path); !leads && strings.Contains(store, "artifact_location") {
			place := b.artifacts(store + smallText(path+"-wal"))
			leads = place != "" && !inside(Resolve(place), b.root)
		}
		if leads {
			if err := os.Remove(path); err != nil {
				failed(rel)
			} else {
				took = append(took, rel)
			}
		}
	}
	b.look(b.root)
	if len(took) > 0 {
		said = append(said, fmt.Sprintf("the [[setup]] that removes %s had not run. ajx removed that from the workspace before the cleanup, because it leads to your own servers or data", someOf(took)))
	}
	return said, hold
}

// hasOverride: a file in dir gives Terraform another backend.
func hasOverride(dir string) bool {
	entries, _ := os.ReadDir(dir)
	return slices.ContainsFunc(entries, func(e os.DirEntry) bool {
		return overrideFile.MatchString(e.Name()) && strings.Contains(smallText(filepath.Join(dir, e.Name())), "backend")
	})
}
