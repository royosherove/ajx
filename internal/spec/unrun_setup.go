package spec

import (
	"fmt"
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
// that setup is cleaned up all the same, git can bring such a file back later, and a setup can have changed another one: its
// [[teardown]] would then work on the person's. (Python: unrun_setup.py.)

// Undone is a file in the workspace that still leads to the person's own things, though Setup, a command of the trial, changes
// that. Remove: by removing it.
type Undone struct {
	File   string
	Setup  M
	Remove bool
}

// StillLeads are such files in the workspace now. since: when the attempt began, zero when that is not known. done: the
// commands of [[setup]] that ended well. ended: when all had, zero when not; then a live server counts, and what git brought back.
func StillLeads(sp, cell M, workspace string, since, ended time.Time, done []string) (out []Undone) {
	fixture := util.S(util.Get(sp, "task", "fixture_dir"))
	setup := slices.DeleteFunc(slices.Clone(util.Maps(sp["setup"])), func(cmd M) bool { return !canCure.MatchString(util.S(cmd["run"])) })
	if fixture == "" || len(setup) == 0 {
		return nil
	}
	text := ""
	for _, cmd := range setup {
		text += util.S(cmd["run"]) + "\n"
	}
	named := func(rel string) bool { return strings.Contains(text, rel) || removedBy(text, rel) } // else the whole workspace is read, and links in a ring make very many ways
	list, set := realThings(), map[string]string{}
	if auth, err := AuthFor(sp, cell, ""); err == nil {
		set = WorkerEnv(sp, cell, auth)
	}
	b := waysBack{fixture: Resolve(fixture), typed: fixture, root: Resolve(workspace), copied: true, inner: named}
	b.leaveOut = func(path string) bool { rel, _ := filepath.Rel(b.root, path); return !named(filepath.ToSlash(rel)) }
	working, its := workingIn(b.fixture), workingIn(b.root)
	maps.DeleteFunc(working, func(pid, _ int) bool { return its[pid] != 0 })
	made := func(path string) bool { return !ended.IsZero() && !b.cameBack(path, ended) }
	b.seen = func(path, rel string) {
		yours := filepath.Join(b.fixture, rel)
		if stackFile.MatchString(rel) {
			if own := supabaseID(smallText(path)); own != "" && own == supabaseID(smallText(yours)) && !strings.HasPrefix(own, "env(") && !stopsOwnStack(sp) && (ended.IsZero() || b.cameBack(path, ended)) {
				if i := slices.IndexFunc(setup, func(cmd M) bool { return stackSettled(util.S(cmd["run"]), rel, own) }); i >= 0 {
					out = append(out, Undone{File: rel, Setup: setup[i]})
				}
			}
			return
		}
		i := slices.IndexFunc(setup, func(cmd M) bool { return removedBy(besideCd(util.S(cmd["run"])), rel) })
		if i < 0 {
			return
		}
		run := util.S(setup[i]["run"])
		remove := removedIn(besideCd(run), rel) || !settledIn(besideCd(run), rel) // else it writes an override
		text, theirs := smallText(path), smallText(yours)
		if ended.IsZero() && remove && besideCd(run) == run && slices.Contains(done, run) && (text == "" || text != theirs) {
			return // it was gone: what is there now is the attempt's own, or git brought it back
		}
		// The copy keeps the time of a file, and the person can have changed theirs since.
		copied := !ended.IsZero() || text != "" && (text == theirs || wroteAt(path).Before(since) && !wroteAt(yours).Before(since))
		still := func(part string) bool { // also when an earlier [[setup]] changed the file elsewhere
			return copied || holdsPart(theirs, part)
		}
		server := serversIn(path, rel, working) > 0
		leads := server
		if !list.Skip.MatchString(rel) {
			for _, f := range list.Files {
				part := f.Holds.FindString(text)
				if environment := "/environment"; strings.HasSuffix(rel, ".terraform/terraform.tfstate") { // what `terraform init` wrote, and the workspace
					if part = initConfig.FindString(text); smallText(filepath.Dir(path)+environment) != smallText(filepath.Dir(yours)+environment) {
						continue
					}
				} else if f.What != "Terraform backend" {
					part = lineage.FindString(text)
				}
				leads = leads || f.Name.MatchString(rel) && f.Holds.MatchString(text) && still(part)
			}
			their := list.Assignment.FindAllStringSubmatch(theirs, -1)
			for _, m := range list.Assignment.FindAllStringSubmatch(text, -1) {
				same := slices.ContainsFunc(their, func(t []string) bool { return t[1] == m[1] && t[2] == m[2] })
				_, own := set[m[1]]
				leads = leads || !own && list.Dotenv.MatchString(rel) && leadsElsewhere(m[1], m[2]) && (copied || same)
			}
		}
		if store := bigDatabase(path); store != "" { // the attempt's own store has its files in another place
			place := b.artifacts(store + smallText(path+"-wal"))
			leads = place != "" && place == b.artifacts(bigDatabase(yours)+smallText(yours+"-wal"))
		}
		if leads && (remove || !hasOverride(filepath.Dir(path), filepath.Dir(yours), made)) && (ended.IsZero() || server || !remove || b.cameBack(path, ended)) {
			out = append(out, Undone{rel, setup[i], remove})
		}
	}
	b.look(b.root)
	return out
}

// cameBack: the file was written after that time, and the person's git has these bytes for it, in the index, a commit, a branch or a
// stash. Or it tracks the file, and it is as in the person's folder (a filter can stand between).
func (b *waysBack) cameBack(path string, ended time.Time) bool {
	data, err := os.ReadFile(path)
	rel, _ := filepath.Rel(b.root, Resolve(path))
	ask := func(input string, args ...string) string {
		said, _ := askGit(b.fixture, time.Now().Add(20*time.Second), input, args...)
		return strings.TrimSpace(said)
	}
	if err != nil || !wroteAt(path).After(ended) {
		return false
	}
	tracked := ask("", "--literal-pathspecs", "ls-files", "-s", "--", rel)
	yours, _ := os.ReadFile(filepath.Join(b.fixture, rel))
	return tracked != "" && string(yours) == string(data) ||
		slices.ContainsFunc([]string{string(data), strings.ReplaceAll(string(data), "\r\n", "\n")}, func(text string) bool {
			id := ask(text, "hash-object", "--stdin")
			return id != "" && (strings.Contains(tracked, id) ||
				ask("", "--literal-pathspecs", "log", "--all", "--reflog", "--full-history", "-m", "-1", "--format=%H", "--no-show-signature", "--find-object="+id, "--", rel) != "")
		})
}

// stopsOwnStack: each [[teardown]] only stops the Supabase stack with the attempt's own name.
func stopsOwnStack(sp M) bool {
	return !slices.ContainsFunc(util.Maps(sp["teardown"]), func(cmd M) bool { return !stopsOwn.MatchString(util.S(cmd["run"])) })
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

// hasOverride: a file in dir gives Terraform another backend, not the one that it gives in the person's folder theirs, or a setup made it so.
func hasOverride(dir, theirs string, made func(path string) bool) bool {
	entries, _ := os.ReadDir(dir)
	return slices.ContainsFunc(entries, func(e os.DirEntry) bool {
		text := smallText(filepath.Join(dir, e.Name()))
		return overrideFile.MatchString(e.Name()) && saysBackend.MatchString(text) &&
			(!holdsPart(smallText(filepath.Join(theirs, e.Name())), saysBackend.FindString(text)) || made(filepath.Join(dir, e.Name())))
	})
}

// holdsPart: part stands in text, whatever the white space.
func holdsPart(text, part string) bool {
	squeeze := func(s string) string { return strings.Join(strings.Fields(s), "") }
	return part != "" && strings.Contains(squeeze(text), squeeze(part))
}

var (
	canCure      = regexp.MustCompile(`\brm\b|-delete|backend|project_id`)
	stopsOwn     = regexp.MustCompile("^\\s*supabase stop(?: --no-backup)? --project-id[ =][\"']?[\\w-]*\\$(?:AJX_RUN_TOKEN(?:-[\\w-]*)?|\\{AJX_RUN_TOKEN\\}[\\w-]*)[\"']?(?: --no-backup)?(?: \\|\\| true)?\\s*$")
	lineage      = regexp.MustCompile(`"lineage":\s*"[^"]+"`) // each new Terraform state has its own
	initConfig   = regexp.MustCompile(`"config":\s*\{(?:[^{}]|\{(?:[^{}]|\{[^{}]*\})*\})*\}`)
	saysBackend  = regexp.MustCompile(`(?m)^[^#/\n]*\bbackend\b[^{\n]*\{?`)
	overrideFile = regexp.MustCompile(`^(?:\w*_)?override\.(?:tf|tofu)(?:\.json)?$`)
)

// StepFor is what the person can do in the workspace in place of the [[setup]] of the first of them.
func StepFor(undone []Undone, workspace, token string) string {
	if !undone[0].Remove {
		return fmt.Sprintf("In %s do only that part of `%s` which changes it", workspace,
			strings.NewReplacer("${AJX_RUN_TOKEN}", token, "$AJX_RUN_TOKEN", token).Replace(util.S(undone[0].Setup["run"])))
	}
	step := "rm -f"
	for _, one := range undone {
		if one.Remove {
			step += " " + util.ShellQuote("./"+one.File)
		}
	}
	return fmt.Sprintf("Type `(cd %s && %s)`", util.ShellQuote(workspace), step)
}
