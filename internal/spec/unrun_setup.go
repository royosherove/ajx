package spec

import (
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/royosherove/ajx/internal/util"
)

// A [[setup]] can take out of the workspace what leads to the person's own servers or data. An attempt that ended before
// that setup is cleaned up all the same, and its [[teardown]] would then work on the person's. (Python: unrun_setup.py.)

// Undone is a file in the workspace that still leads to the person's own things, though Setup, a command of the trial, changes
// that. Remove: by removing it.
type Undone struct {
	File   string
	Setup  M
	Remove bool
}

// StillLeads are such files in the workspace now. since: when the attempt began, zero when that is not known.
func StillLeads(sp, cell M, workspace string, since time.Time) (out []Undone) {
	fixture, setup := util.S(util.Get(sp, "task", "fixture_dir")), util.Maps(sp["setup"])
	if fixture == "" || len(setup) == 0 {
		return nil
	}
	list, set := realThings(), map[string]string{}
	if auth, err := AuthFor(sp, cell, ""); err == nil {
		set = WorkerEnv(sp, cell, auth)
	}
	b := waysBack{fixture: Resolve(fixture), typed: fixture, root: Resolve(workspace), copied: true, inner: true, leaveOut: func(string) bool { return false }}
	working, its := workingIn(b.fixture), workingIn(b.root)
	maps.DeleteFunc(working, func(pid, _ int) bool { return its[pid] != 0 })
	b.seen = func(path, rel string) {
		text, yours := smallText(path), filepath.Join(b.fixture, rel)
		if stackFile.MatchString(rel) {
			if own := supabaseID(text); own != "" && own == supabaseID(smallText(yours)) && !strings.HasPrefix(own, "env(") {
				if i := slices.IndexFunc(setup, func(cmd M) bool { return stackSettled(util.S(cmd["run"]), rel, own) }); i >= 0 {
					out = append(out, Undone{File: rel, Setup: setup[i]})
				}
			}
			return
		}
		i := slices.IndexFunc(setup, func(cmd M) bool { return settledIn(besideCd(util.S(cmd["run"])), rel) })
		if i < 0 {
			return
		}
		st, err := os.Stat(path)
		copied := text != "" && (text == smallText(yours) || err == nil && st.ModTime().Before(since)) // the copy keeps the time of a file
		leads := serversIn(path, rel, working) > 0
		if copied && !list.Skip.MatchString(rel) {
			for _, f := range list.Files {
				leads = leads || f.Name.MatchString(rel) && f.Holds.MatchString(text)
			}
			for _, m := range list.Assignment.FindAllStringSubmatch(text, -1) {
				_, own := set[m[1]]
				leads = leads || !own && list.Dotenv.MatchString(rel) && leadsElsewhere(m[1], m[2])
			}
		}
		if store := bigDatabase(path); store != "" { // the attempt's own store has its files in another place
			place := b.artifacts(store + smallText(path+"-wal"))
			leads = place != "" && place == b.artifacts(bigDatabase(yours)+smallText(yours+"-wal"))
		}
		remove := removedIn(besideCd(util.S(setup[i]["run"])), rel)
		if leads && (remove || !hasOverride(filepath.Dir(path))) {
			out = append(out, Undone{rel, setup[i], remove})
		}
	}
	b.look(b.root)
	return out
}

// besideCd is a command without its lines that can work in another folder.
func besideCd(run string) string {
	lines := strings.Split(run, "\n")
	return strings.Join(slices.DeleteFunc(lines, otherFolder.MatchString), "\n")
}

// leadsElsewhere: the variable of a .env leads to another machine.
func leadsElsewhere(name, value string) bool {
	list := realThings()
	for _, v := range list.Variables {
		if value != "" && v.Name.MatchString(name) && v.Leads.MatchString(value) && !v.Harmless.MatchString(value) {
			if host := v.Remote.FindStringSubmatch(value); len(host) > 1 && !list.Here.MatchString(host[1]) {
				return true
			}
		}
	}
	return false
}

// hasOverride: a file in dir gives Terraform another backend.
func hasOverride(dir string) bool {
	entries, _ := os.ReadDir(dir)
	return slices.ContainsFunc(entries, func(e os.DirEntry) bool {
		return overrideFile.MatchString(e.Name()) && strings.Contains(smallText(filepath.Join(dir, e.Name())), "backend")
	})
}

var (
	overrideFile = regexp.MustCompile(`^(?:\w*_)?override\.(?:tf|tofu)$`)
	toStream     = regexp.MustCompile(`\d*>&\d|&>`)
	hereTag      = regexp.MustCompile(`<<-?[ \t]*["']?(\w+)["']?`)
	touchesFiles = regexp.MustCompile(`^(?:rm|mv|cp|sed|printf|echo|cat|mkdir|rmdir|touch|test|\[|true|:|cd|set|[;&|()\n])$`)
)

// OnlyFiles reports whether a command does nothing but read and write files, so that it can run in a cleanup too.
func OnlyFiles(run string) bool {
	if strings.Contains(run, "`") || strings.Contains(run, "$(") || strings.Contains(run, "<(") {
		return false
	}
	text, tag := "", ""
	for _, line := range strings.Split(strings.ReplaceAll(run, "\\\n", " "), "\n") {
		if tag != "" { // what is written, no command
			if strings.TrimSpace(line) == tag {
				tag = ""
			}
			continue
		}
		if m := hereTag.FindStringSubmatch(line); m != nil {
			tag = m[1]
		}
		text += toStream.ReplaceAllString(line, "") + "\n"
	}
	first := true
	for _, word := range commandWord.FindAllString(text, -1) {
		if first && !touchesFiles.MatchString(word) {
			return false
		}
		first = strings.Contains(";&|()\n", word)
	}
	return true
}

// StepFor is what the person can type in the workspace in place of the [[setup]] of the first of them.
func StepFor(undone []Undone, token string) string {
	if !undone[0].Remove {
		return strings.NewReplacer("${AJX_RUN_TOKEN}", token, "$AJX_RUN_TOKEN", token).Replace(util.S(undone[0].Setup["run"]))
	}
	step := "rm -f"
	for _, one := range undone {
		if one.Remove {
			step += " " + util.ShellQuote("./"+one.File)
		}
	}
	return step
}
