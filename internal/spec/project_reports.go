package spec

import (
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/royosherove/ajx/internal/util"
)

// The folders that ajx writes to can be the person's: a shared reports/ was there before the trial. So the look (project.go) leaves
// out what ajx wrote there and not the folder. The Python CLI does the same (project_files.py).

var (
	// what ajx writes in an output folder beside the attempts
	matrixFile  = regexp.MustCompile(`^(?:index\.html|matrix\.(?:md|json)|matrix-plan\.json|input-files\.json|task-prompt\.md|synthesis|ci-(?:result\.json|summary\.md|doctor\.txt)|junit\.xml)$`)
	ofSynthesis = regexp.MustCompile(`^(?:synthesize\.(?:raw\.jsonl|stderr\.txt|response\.txt|(?:process|schema)\.json|reporter)(?:\..*)?|clusters\.json\..*tmp|\.process-.*)$`)
	// those that a run makes again or brings back (kept_reports.go)
	madeAnew = regexp.MustCompile(`^(?:index|matrix|input-files|task-prompt)`)
	// what comes and goes while ajx works
	passing     = regexp.MustCompile(`^(?:\.lock|\.report\.lock|\.ajx-room|\.ajx-console|\.ajx-workspaces|__pycache__|\.?(?:index|matrix|input-files|task-prompt|ci-|junit).*\.tmp|\.task-prompt-.*)$`)
	workspaceID = regexp.MustCompile(`^[0-9a-f]{10}$`)                                                                           // runner.randHex
	begins      = regexp.MustCompile(`^state\.json\..*tmp$`)                                                                     // all that the folder of an attempt holds before its state
	takesAway   = regexp.MustCompile(`^(?:\.ajx-room|docker-guard|no-shell-startup|environment-(?:[0-9a-f]+\.json|docker-.*))$`) // when an attempt ends, also of another ajx at work
	// ajx makes these there too, and nobody misses them; one that is not in this list is only named when it is gone
	noNote = regexp.MustCompile(`^(?:\.ajx-room|\.gitignore|docker-guard|no-shell-startup|prompt-input\.txt|SIGN-IN-MOVED\.txt|(?:auth|older-worker|agent-configuration|runner\..*|environment-[0-9a-f]+|[a-z]+\.schema)\.json|[a-z]+\.response\.txt)(?:/|$)`)
)

// pages that ajx writes without its mark, so nobody can tell whose they are now; the workspace is the worker's
var noMark = regexp.MustCompile(`(?:^|/)(?:task-prompt|ci-summary|digest(?:\.narrator)?|(?:narrate|extract)\.prompt)\.md$|/runs/[^/]+/workspace(?:\.previous-\d+)?/`)

const manyMore = 5000 // files that one look takes beside the reports themselves; of the rest there is no copy, and its loss is told

// among looks at a folder that ajx writes to: visit gets what ajx did not write.
func (p *ProjectFiles) among(sp M, dir, name string, keep bool, visit func(path, name string, all bool)) {
	output, _, _, workspaces, _ := ownFolders(sp)
	real, entries, linked := Resolve(dir), p.list(dir, name), KeptFor(output).linkedRuns()
	out := real == output || isFile(dir+"/matrix-plan.json") || len(util.GlobIn(dir, "runs/*/state.json")) > 0
	if out || real == workspaces {
		p.outs = append(p.outs, name)
	}
	other := func(e os.DirEntry, dir, name string) {
		path, name, outs := dir+"/"+e.Name(), name+"/"+e.Name(), len(p.outs)
		if !e.IsDir() || repoParts[e.Name()] != nil {
			visit(path, name, false) // a link can lead to what ajx wrote
			return
		}
		p.among(sp, path, name, keep, visit)
		if st, err := e.Info(); err == nil && len(p.outs) == outs { // else ajx made it, for what is in it
			p.marks[name] = fileState(st)
		}
	}
	for _, e := range entries {
		switch base := e.Name(); {
		case base == ".gitignore" && util.IgnoreMarked(dir): // without it git would take in the reports that come back
			if keep && real != output {
				p.report(dir+"/"+base, name+"/"+base, true)
			}
		case (base == "auth.json" || holdsSignIns.MatchString("/"+base)) && filepath.Base(filepath.Dir(dir)) == "runs" && (isFile(dir+"/execute.process.json") || isFile(dir+"/setup-left.json")):
			if keep { // an attempt that lost its state: a sign-in can lie there, so no copy of that
				p.reports[name+"/"+base] = noCopy
			}
		case passing.MatchString(base), real == workspaces && e.IsDir() && workspaceID.MatchString(base):
		case out && base == "runs" && e.IsDir(), linked == real+"/"+base:
			dir, name, mine := dir+"/"+base, name+"/"+base, real == output || linked == real+"/"+base
			for _, e := range p.list(dir, name) {
				run := dir + "/" + e.Name()
				var state M
				if e.IsDir() {
					state = attemptIn(run)
				}
				if state == nil {
					if e.IsDir() && !slices.ContainsFunc(p.list(run, name+"/"+e.Name()), func(e os.DirEntry) bool {
						return !begins.MatchString(e.Name()) && !(e.Name() == ".gitignore" && util.IgnoreMarked(run))
					}) {
						continue
					}
					other(e, dir, name)
					continue
				}
				p.attempt(run, name+"/"+e.Name(), state, keep, mine)
			}
		case out && base == "synthesis" && e.IsDir():
			p.among(sp, dir+"/"+base, name+"/"+base, keep, visit)
		case out && matrixFile.MatchString(base) && ofMatrix(dir+"/"+base), filepath.Base(dir) == "synthesis" && (ofSynthesis.MatchString(base) || ajxFile(dir+"/"+base)):
			if keep && (real != output || !madeAnew.MatchString(base)) && !holdsSignIns.MatchString("/"+base) && !strings.HasSuffix(base, ".process.json") {
				p.report(dir+"/"+base, name+"/"+base, true)
			}
		default:
			other(e, dir, name)
		}
	}
}

// ofMatrix: ajx wrote this file of the matrix, by what is in it: a person has a junit.xml or an index.html, too. The name decides of the prompt,
// the plan and the record, which nobody else writes there, and of another file that is too big to be read.
func ofMatrix(path string) bool {
	st, err := os.Lstat(path)
	if err != nil || !st.Mode().IsRegular() {
		return false
	}
	if base := filepath.Base(path); st.Size() > 8<<20 && base == "junit.xml" { // tests can print much, and ajx's own begins with its mark
		head := make([]byte, 1<<16)
		if f, err := os.Open(path); err == nil {
			_, _ = io.ReadFull(f, head)
			f.Close()
		}
		return strings.Contains(string(head), ajxMarks[base])
	}
	return slices.Contains(outFiles, filepath.Base(path)) || st.Size() > 8<<20 || ajxFile(path)
}

var stageNames = strings.Fields("prepare execute verify teardown normalize narrate release extract measure render archive") // runner.Stages

// attempt leaves out what ajx wrote in the folder of an attempt, and keeps it. mine: of this trial, kept_reports.go does that.
func (p *ProjectFiles) attempt(run, name string, state M, keep, mine bool) {
	for _, at := range util.MapOr(state["paths"]) {
		if rel, err := filepath.Rel(p.Folder, util.S(at)); util.S(at) != "" && err == nil && rel != "." && !strings.HasPrefix(rel, "../") {
			p.own = append(p.own, rel, filepath.Join(filepath.Dir(rel), ".gitignore")) // ajx writes that beside them
		}
	}
	done := util.Get(state, "stages", "archive", "status") == "done"
	if keep && !mine { // of this trial kept_reports.go keeps them
		p.report(run, name, done)
	}
	if keep && !done && !cutOff(run) { // the rest has no copy, for a sign-in can lie there; while a stage runs, ajx takes files away itself
		p.more, p.notes = p.notes, p.more
		p.below(run, name, func(at, name string) {
			if !noNote.MatchString(at[len(run)+1:]) {
				p.reports[name] = noCopy
			}
		})
		p.more, p.notes = p.notes, p.more
	}
}

// attemptIn is the state of the attempt in this folder, nil when it holds none: what ajx writes there tells, never a name.
func attemptIn(folder string) M {
	if !isFile(folder + "/state.json") {
		return nil
	}
	state := util.ReadMap(folder + "/state.json")
	stages := util.Map(state["stages"])
	if stages == nil || slices.ContainsFunc(util.SortedKeys(stages), func(name string) bool { return util.Map(stages[name]) == nil || !slices.Contains(stageNames, name) }) {
		return nil
	}
	return state
}

// report takes up what ajx wrote. whole: else a sign-in can lie there, and only the files that ajx itself writes count.
func (p *ProjectFiles) report(path, name string, whole bool) {
	take := func(at string) {
		if st, err := os.Lstat(at); err == nil && st.Mode().IsRegular() {
			p.reports[name+at[len(path):]] = fileState(st)
		}
	}
	take(path)
	for _, file := range ownFiles {
		if file != "project-files" { // ajx takes that away
			take(path + "/" + file)
		}
	}
	if whole && isDir(path) {
		p.below(path, name, func(at, _ string) { take(at) })
	}
}

// below calls with the files in the folder of an attempt that are not of ownFiles.
func (p *ProjectFiles) below(path, name string, take func(at, name string)) {
	for _, e := range p.list(path, name) { // the workspace, for one
		top := path + "/" + e.Name()
		if slices.Contains(ownFiles, e.Name()) || holdsSignIns.MatchString(top) || strings.HasSuffix(top, ".process.json") || takesAway.MatchString(e.Name()) { // the third says what runs now
			continue
		}
		_ = filepath.WalkDir(top, func(at string, d fs.DirEntry, err error) error {
			if p.more > manyMore { // all of it or nothing
				maps.DeleteFunc(p.reports, func(one, _ string) bool { return inside(one, name+"/"+e.Name()) })
				p.reports[name+"/"+e.Name()] = noCopy
				return filepath.SkipAll
			} else if err == nil && !d.IsDir() {
				p.more++
				take(at, name+at[len(path):])
			}
			return nil
		})
	}
}

// wentOn: an ajx worked on the attempt that this file lay in since the first look, and takes files away itself, or moved it to replaced/.
func (l *lostFiles) wentOn(name string) bool {
	at := l.place(name)
	for up := filepath.Dir(at[0] + "/" + at[1]); len(up) > len(at[0]); up = filepath.Dir(up) {
		if filepath.Dir(up) == l.k.runs() {
			moved, _ := os.ReadDir(l.k.out + "/replaced")
			if slices.ContainsFunc(moved, func(e os.DirEntry) bool {
				return strings.HasPrefix(e.Name(), filepath.Base(up)+"-") && lexistsThere(l.k.out+"/replaced/"+e.Name()+(at[0] + "/" + at[1])[len(up):])
			}) {
				return true
			}
		}
		if attemptIn(up) != nil {
			return lastTime(up) > `"`+l.before.At
		}
	}
	return false
}

// comesAgain: the folder of an attempt of this trial. kept_reports.go puts it back, without what ajx did not write there.
func (l *lostFiles) comesAgain(name string) bool {
	at := l.place(name)
	return filepath.Dir(at[0]+"/"+at[1]) == l.k.runs()
}

func (p *ProjectFiles) list(dir, name string) []os.DirEntry {
	entries, err := os.ReadDir(dir)
	if err != nil && !os.IsNotExist(err) {
		p.missing = append(p.missing, util.OrStr(strings.TrimSuffix(name, "/"), "."))
	}
	return entries
}
