package spec

import (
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
	matrixFile = regexp.MustCompile(`^(?:index\.html|matrix\.(?:md|json)|matrix-plan\.json|input-files\.json|task-prompt\.md|synthesis|ci-(?:result\.json|summary\.md|doctor\.txt)|junit\.xml)$`)
	// those that a run makes again or brings back (kept_reports.go)
	madeAnew = regexp.MustCompile(`^(?:index|matrix|input-files|task-prompt)`)
	// what comes and goes while ajx works
	passing     = regexp.MustCompile(`^(?:\.lock|\.report\.lock|\.ajx-console|\.ajx-workspaces|__pycache__|\.?(?:index|matrix|input-files|task-prompt|ci-|junit).*\.tmp|\.task-prompt-.*)$`)
	attemptName = regexp.MustCompile(`-r[0-9]+$`)
	workspaceID = regexp.MustCompile(`^[0-9a-f]{10}$`) // runner.randHex
)

const manyMore = 5000 // files that one look takes beside the reports themselves; of the rest there is no copy, and its loss is told

// among looks at a folder that ajx writes to: visit gets what ajx did not write.
func (p *ProjectFiles) among(sp M, dir, name string, keep bool, visit func(path, name string, all bool)) {
	output, _, _, workspaces, _ := ownFolders(sp)
	real, entries := Resolve(dir), p.list(dir, name)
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
		case passing.MatchString(base), real == workspaces && e.IsDir() && workspaceID.MatchString(base):
		case out && base == "runs" && e.IsDir():
			for _, e := range p.list(dir+"/runs", name+"/runs") {
				run := dir + "/runs/" + e.Name()
				if !e.IsDir() || !isFile(run+"/state.json") && !attemptName.MatchString(e.Name()) {
					other(e, dir+"/runs", name+"/runs")
					continue
				}
				for _, at := range util.MapOr(util.ReadMap(run + "/state.json")["paths"]) {
					if rel, err := filepath.Rel(p.Folder, util.S(at)); util.S(at) != "" && err == nil && rel != "." && !strings.HasPrefix(rel, "../") {
						p.own = append(p.own, rel, filepath.Join(filepath.Dir(rel), ".gitignore")) // ajx writes that beside them
					}
				}
				if keep && real != output { // of this trial kept_reports.go keeps them
					p.report(run, name+"/runs/"+e.Name(), archived(run))
				}
			}
		case out && matrixFile.MatchString(base):
			if keep && (real != output || !madeAnew.MatchString(base)) {
				p.report(dir+"/"+base, name+"/"+base, true)
			}
		default:
			other(e, dir, name)
		}
	}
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
	if !whole || !isDir(path) {
		return
	}
	for _, e := range p.list(path, name) { // the workspace, for one
		top := path + "/" + e.Name()
		if slices.Contains(ownFiles, e.Name()) || holdsSignIns.MatchString(top) || strings.HasSuffix(top, ".process.json") { // the last says what runs now
			continue
		}
		_ = filepath.WalkDir(top, func(at string, d fs.DirEntry, err error) error {
			if p.more > manyMore { // all of it or nothing
				maps.DeleteFunc(p.reports, func(one, _ string) bool { return inside(one, name+"/"+e.Name()) })
				p.reports[name+"/"+e.Name()] = noCopy
				return filepath.SkipAll
			} else if err == nil && !d.IsDir() {
				p.more++
				take(at)
			}
			return nil
		})
	}
}

func (p *ProjectFiles) list(dir, name string) []os.DirEntry {
	entries, err := os.ReadDir(dir)
	if err != nil && !os.IsNotExist(err) {
		p.missing = append(p.missing, util.OrStr(strings.TrimSuffix(name, "/"), "."))
	}
	return entries
}
