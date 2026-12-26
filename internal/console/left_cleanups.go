package console

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/royosherove/ajx/internal/runner"
	"github.com/royosherove/ajx/internal/spec"
	"github.com/royosherove/ajx/internal/util"
)

// ---------------------------------------------------------------- cleanups left in another folder

// cleanupsLeft are the attempts in out whose cleanup is not confirmed: why, the step that comes first (a
// line of it that begins with two spaces is a command), and the command that goes on with it. That one
// names its folder, so it means these attempts whatever the trial file names by then.
func cleanupsLeft(trial, out string) []any {
	left := []any{}
	var sp M
	for _, id := range runDirs(out) {
		dir := filepath.Join(out, "runs", id)
		why, again := runner.LeftCleanup(readMap(filepath.Join(dir, "state.json")), dir)
		if why == "" {
			continue
		}
		named := func(text string) string {
			text = spec.NameOutput(M{"trial": M{"output_dir": out}, "_own_output_dir": "?"}, text)
			return strings.NewReplacer("<trial>", util.ShellQuote(trial), "<attempt>", id).Replace(strings.TrimSuffix(text, "."))
		}
		first := ""
		if again != "" && !strings.Contains(again, " --cleaned-by-hand") {
			if sp == nil {
				if sp, _ = spec.Load(trial, spec.LoadOpts{CleanupOnly: true}); sp != nil {
					util.MapOr(sp["trial"])["output_dir"] = out
				}
			}
			if sp != nil { // else the command says what is wrong with the trial file
				first = strings.TrimPrefix(runner.BeforeCleanup(sp, id), id+": ")
			}
		}
		left = append(left, M{"id": id, "why": named(why), "first": named(first), "command": named(again)})
	}
	return left
}

// foldersLeft are the output folders that a restart or a fresh folder left with such attempts. The page
// shows them until the cleanup is confirmed: nothing else there looks at a folder that is not the trial's.
func foldersLeft(trial, out string, entries []M) []any {
	left, seen := []any{}, map[string]bool{"": true, out: true}
	for _, e := range entries {
		from := util.S(e["from"])
		if seen[from] || e["kind"] != "fresh_output" && e["kind"] != "restart_requested" {
			continue
		}
		seen[from] = true
		if attempts := cleanupsLeft(trial, from); len(attempts) > 0 {
			left = append(left, M{"dir": from, "attempts": attempts})
		}
	}
	return left
}

// LeftSays is what `ajx console again --fresh-folder` says before it leaves an output folder whose
// cleanup is not confirmed; "" when it is.
func LeftSays(trial string) string {
	trial, err := TrialFile(trial)
	if err != nil {
		return ""
	}
	sp, _ := load(trial)
	out := outputDir(trial, sp)
	if said := leftIn(trial, out); said != "" {
		return "a fresh folder does not finish the cleanup of the old one. " + said
	}
	return ""
}

func leftIn(trial, out string) string {
	var ids []string
	for _, a := range util.Maps(cleanupsLeft(trial, out)) {
		ids = append(ids, util.S(a["id"]))
	}
	if len(ids) == 0 {
		return ""
	}
	return "Not confirmed: the cleanup of " + AttemptList(ids) + " in " + out + ". Why, and how to finish it: ajx status " + util.ShellQuote(out) + "\n"
}

// tellOldLogs: the commands that a run in out printed name no folder, so they act on the fresh one from
// now on. Its log says so at its end, once its own last line was read (finishJob).
func tellOldLogs(trial, out string) {
	said := leftIn(trial, out)
	if said == "" {
		return
	}
	entries, _ := readEntries(trial, 0)
	_, finished := jobs(entries)
	var logs, since []string // since: of runs in the folder after it
	for _, e := range entries {
		if e["kind"] == "fresh_output" {
			if util.S(e["from"]) == out {
				logs = since
			}
			since = nil
		} else if e["kind"] == "job_started" && finished[entryN(e)] && util.S(e["log"]) != "" {
			since = append(since, filepath.Base(util.S(e["log"])))
		}
	}
	for _, name := range logs {
		if f, err := os.OpenFile(filepath.Join(StateDir(trial), "logs", name), os.O_APPEND|os.O_WRONLY, 0); err == nil {
			_, _ = f.WriteString("\nThe trial file names a fresh output folder now, and the commands above act on that one. " + said)
			f.Close()
		}
	}
}
