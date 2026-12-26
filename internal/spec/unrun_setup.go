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
		yours := filepath.Join(b.fixture, rel)
		if stackFile.MatchString(rel) {
			if own := supabaseID(smallText(path)); own != "" && own == supabaseID(smallText(yours)) && !strings.HasPrefix(own, "env(") {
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
		// The copy keeps the time of a file, and the person can have changed theirs since.
		text, theirs := smallText(path), smallText(yours)
		copied := text != "" && (text == theirs || wroteAt(path).Before(since) && !wroteAt(yours).Before(since))
		still := func(part string) bool { // also when an earlier [[setup]] changed the file elsewhere
			return copied || part != "" && strings.Contains(theirs, part)
		}
		leads := serversIn(path, rel, working) > 0
		if !list.Skip.MatchString(rel) {
			for _, f := range list.Files {
				part := strings.TrimSpace(f.Holds.FindString(text))
				if f.What != "Terraform backend" {
					part = lineage.FindString(text)
				}
				leads = leads || f.Name.MatchString(rel) && f.Holds.MatchString(text) && still(part)
			}
			for _, m := range list.Assignment.FindAllStringSubmatch(text, -1) {
				_, own := set[m[1]]
				leads = leads || !own && list.Dotenv.MatchString(rel) && leadsElsewhere(m[1], m[2]) && still(m[2])
			}
		}
		if store := bigDatabase(path); store != "" { // the attempt's own store has its files in another place
			place := b.artifacts(store + smallText(path+"-wal"))
			leads = place != "" && place == b.artifacts(bigDatabase(yours)+smallText(yours+"-wal"))
		}
		remove := removedIn(besideCd(util.S(setup[i]["run"])), rel)
		if leads && (remove || !hasOverride(filepath.Dir(path), filepath.Dir(yours))) {
			out = append(out, Undone{rel, setup[i], remove})
		}
	}
	b.look(b.root)
	return out
}

func wroteAt(path string) time.Time {
	st, err := os.Stat(path)
	if err != nil {
		return time.Now()
	}
	return st.ModTime()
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

// hasOverride: a file in dir, and not as it is in the person's folder theirs, gives Terraform another backend.
func hasOverride(dir, theirs string) bool {
	entries, _ := os.ReadDir(dir)
	return slices.ContainsFunc(entries, func(e os.DirEntry) bool {
		text := smallText(filepath.Join(dir, e.Name()))
		return overrideFile.MatchString(e.Name()) && saysBackend.MatchString(text) && text != smallText(filepath.Join(theirs, e.Name()))
	})
}

var (
	lineage      = regexp.MustCompile(`"lineage":\s*"[^"]+"`) // each new Terraform state has its own
	saysBackend  = regexp.MustCompile(`(?m)^[^#/\n]*\bbackend\b`)
	overrideFile = regexp.MustCompile(`^(?:\w*_)?override\.(?:tf|tofu)(?:\.json)?$`)
	// Each text fits in one way only: Python would search for very long else.
	onlyFiles = func() *regexp.Regexp {
		const word = "(?:[\\w./*=:,%+@~\\[\\]-]|\\$(?:\\{\\w+\\}|\\w)|'[^']*'|\"(?:[^\"`\\\\$]|\\\\.|\\$(?:\\{\\w+\\}|\\w))*\")+"
		script := func(quote, text string) string { // of sed, which can start programs too: only `s` and `d` count
			var by []string
			for _, d := range []string{"/", `\|`, "#", ",", ":", "@"} {
				by = append(by, "s"+d+strings.Repeat(`(?:[^`+d+text+")*"+d, 2)+"[gpI0-9]*")
			}
			one := `[ \t]*(?:(?:[0-9,]+|/(?:[^/` + text + `)*/)[ \t]*)?(?:d|` + strings.Join(by, "|") + `)[ \t]*`
			return quote + one + "(?:;" + one + ")*" + quote
		}
		sed := `sed(?:[ \t]+(?:-[Enr]*i?|-i\.\w+|''|""))*[ \t]+(?:` + script("'", `\\\n']|\\.`) + "|" + script(`"`, "\\\\\\n\"`$]|\\\\[^\\\\\\n]|\\$\\{?AJX_RUN_TOKEN\\}?") + `)(?:[ \t]+[\w./*](?:` + word + ")?)*"
		command := `(?:(?:rm|mv|cp|printf|echo|cat|mkdir|rmdir|touch|chmod|ls|test|\[|true|cd|set|exit)(?:[ \t]+` + word + `|[ \t]*(?:>>?|<)[ \t]*` + word + `|[ \t]*>&[0-9])*|` + sed + `)`
		here := "(?:[ \\t]*<<[ \\t]*(?:'EOF'|EOF)[ \\t]*\\n(?:(?:[^E\\n$`][^\\n$`]*)?\\n)*EOF)?" // its text has no line that begins with E
		note := `(?:[ \t]+#[^\n]*)?`
		return regexp.MustCompile(`^[ \t\n]*(?:#[^\n]*\n[ \t\n]*)*` + command + here + note + `(?:[ \t]*(?:(?:&&|\|\||\|)[ \t\n]*|;[ \t]*|(?:;[ \t]*)?\n[ \t\n]*(?:#[^\n]*\n[ \t\n]*)*)` + command + here + note + `)*[ \t]*;?[ \t\n]*$`)
	}()
)

// OnlyFiles reports whether a command does nothing but read and write files, so that it can run in a cleanup too. What it
// does not know in full is a no.
func OnlyFiles(run string) bool { return onlyFiles.MatchString(run) }

// StepFor is what the person can type in the workspace in place of the [[setup]] of the first of them, "" when that does more.
func StepFor(undone []Undone, token string) string {
	run := util.S(undone[0].Setup["run"])
	if !undone[0].Remove {
		if !OnlyFiles(run) {
			return ""
		}
		return strings.NewReplacer("${AJX_RUN_TOKEN}", token, "$AJX_RUN_TOKEN", token).Replace(run)
	}
	step := "rm -f"
	for _, one := range undone {
		if one.Remove {
			step += " " + util.ShellQuote("./"+one.File)
		}
	}
	return step
}
