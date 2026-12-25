package spec

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/royosherove/ajx/internal/util"
)

// The workspace has a copy at the place of each link that leads out of the
// project. Two links to one place are two copies there: what is changed through
// one is not seen through the other. ajx says so before a worker starts, and at
// the checks when the copies differ. The Python CLI does the same (outside_links.py).

type outsideLink struct{ name, path, real string }

type outsideLinks struct {
	fixture string
	leave   func(string) bool
	found   []outsideLink // each has a copy of a place outside
	full    []outsideLink // with a full path, wherever it leads
	open    map[string]bool
}

var (
	envPrograms = regexp.MustCompile(`^(?:bin|Scripts|include)$`) // of a Python environment: links to its Python
	moreCaches  = regexp.MustCompile(`(?:^|/)(?:\.vite|\.parcel-cache|\.coverage)$`)
	gitHook     = regexp.MustCompile(`^GIT_(?:DIR|WORK_TREE|INDEX_FILE|PREFIX|COMMON_DIR)=`)
)

const linksNamed = 3 // so many are named, the rest is counted

func linksOut(sp M) *outsideLinks {
	l := &outsideLinks{open: map[string]bool{}}
	if fixture := util.S(util.Get(sp, "task", "fixture_dir")); fixture != "" {
		l.fixture, l.leave = Resolve(fixture), FixtureLeavesOut(sp)
		l.look(l.fixture, "", "")
	}
	return l
}

// look walks dir as the copy does. linked: the folder outside that a link on the way here leads to.
func (l *outsideLinks) look(dir, rel, linked string) {
	real := Resolve(dir)
	if l.open[real] {
		return
	}
	l.open[real] = true
	defer delete(l.open, real)
	entries, _ := os.ReadDir(dir) // the copy reports what it cannot read
	env := isVenv(dir)
	for _, e := range entries {
		link := outsideLink{filepath.Join(rel, e.Name()), filepath.Join(dir, e.Name()), ""}
		if e.Name() == ".git" || env && envPrograms.MatchString(e.Name()) || l.leave(link.path) {
			continue
		} else if e.IsDir() {
			l.look(link.path, link.name, linked)
			continue
		}
		st, err := os.Stat(link.path)
		if e.Type()&os.ModeSymlink == 0 || err != nil || !st.IsDir() && !st.Mode().IsRegular() {
			continue
		}
		link.real = Resolve(link.path)
		step, _ := os.Readlink(link.path)
		if filepath.IsAbs(step) {
			l.full = append(l.full, link)
		} else {
			step = filepath.Join(real, step)
		}
		if l.stays(link, step, linked, st) {
			continue
		}
		l.found = append(l.found, link)
		if st.IsDir() {
			l.look(link.path, link.name, link.real)
		}
	}
}

// stays: the workspace has a link there too (ownCopy.relink), by which it reaches a copy that has another place.
func (l *outsideLinks) stays(link outsideLink, step, linked string, st os.FileInfo) bool {
	if inside(link.real, l.fixture) || linked != "" && inside(link.real, linked) {
		return true
	}
	for _, target := range []string{filepath.Join(Resolve(filepath.Dir(step)), filepath.Base(step)), step} {
		if there, err := os.Stat(target); err == nil && os.SameFile(st, there) && !isVenv(link.path) &&
			(inside(target, l.fixture) || linked != "" && inside(target, linked)) {
			return true
		}
	}
	return false
}

// together are the links that lead to one place, or into it, the outermost first.
func (l *outsideLinks) together() (out [][]outsideLink) {
	sort.SliceStable(l.found, func(i, j int) bool {
		a, b := l.found[i], l.found[j]
		return len(a.real) < len(b.real) || len(a.real) == len(b.real) && a.name < b.name
	})
	groups := map[string][]outsideLink{}
	for _, link := range l.found {
		at := link.real
		for groups[at] == nil && at != filepath.Dir(at) {
			at = filepath.Dir(at)
		}
		if groups[at] == nil {
			at = link.real
		}
		groups[at] = append(groups[at], link)
	}
	for _, g := range groups {
		if len(g) > 1 {
			out = append(out, g)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i][0].name < out[j][0].name })
	return out
}

// sameAs is where the first link of a group has what link leads to.
func sameAs(first, link outsideLink) string {
	below, _ := filepath.Rel(first.real, link.real)
	return filepath.Join(first.name, below)
}

func firstOf(items []string) []string {
	if more := len(items) - linksNamed; more > 0 {
		return append(slices.Clone(items[:linksNamed]), fmt.Sprintf("%d more", more))
	}
	return items
}

// OutsideLinkWarnings are for validate, doctor and a run before its worker starts.
func OutsideLinkWarnings(sp M) []string {
	l := linksOut(sp)
	var shared, tracked []string
	for _, g := range l.together() {
		names, cure := []string{}, " To have one, put that place in the project and let the links lead to it there."
		for _, link := range g {
			names = append(names, link.name)
			if st, err := os.Stat(link.path); isVenv(link.path) || err == nil && !st.IsDir() && st.Mode()&0o111 != 0 {
				cure = "" // a link to a Python environment is a copy in any case, and a program can need what lies beside it
			}
		}
		shared = append(shared, fmt.Sprintf("starting files: links lead to one place outside your project (%s): %s. Each gets its own copy in the workspace: what is changed through one is not seen through the other.%s",
			g[0].real, strings.Join(firstOf(names), ", "), cure))
	}
	asked := map[string]map[string]bool{}
	for _, link := range l.full {
		top := l.repositoryOf(filepath.Dir(link.path))
		if top == "" || syscall.Access(link.path, 2) != nil { // the worker cannot change it either
			continue
		}
		if asked[top] == nil {
			asked[top] = linksInGit(top)
		}
		if name, _ := filepath.Rel(top, link.path); !asked[top][name] {
			continue
		}
		text, _ := os.Readlink(link.path)
		tracked = append(tracked, fmt.Sprintf("starting files: git tracks the link %s with a full path (%s). In the workspace it leads to a copy, but after `git reset --hard` or `git checkout .` in it the link leads to your own files, "+
			"and the worker can change them. Make it a relative link and commit that, or take it out of git.", link.name, text))
	}
	var out []string
	for _, kind := range [][]string{shared, tracked} {
		if kind = firstOf(kind); len(kind) > linksNamed {
			kind[linksNamed] = "starting files: " + kind[linksNamed] + " of these links"
		}
		out = append(out, kind...)
	}
	return out
}

// linksInGit are the links that git tracks in the repository at top, by their names there.
func linksInGit(top string) map[string]bool {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", "-c", "core.fsmonitor=false", "ls-files", "-s", "-z")
	cmd.Dir, cmd.WaitDelay = top, time.Second
	cmd.Env = slices.DeleteFunc(os.Environ(), gitHook.MatchString)
	listed, _ := cmd.Output()
	names := map[string]bool{}
	for _, line := range strings.Split(string(listed), "\x00") {
		if about, name, ok := strings.Cut(line, "\t"); ok && strings.HasPrefix(about, "120000 ") {
			names[name] = true
		}
	}
	return names
}

// repositoryOf is the folder of the repository that the workspace's copy of dir is in, "" for none: one around the project, or
// around what a link leads to, was not copied.
func (l *outsideLinks) repositoryOf(dir string) string {
	for at := dir; inside(at, l.fixture); at = filepath.Dir(at) {
		if _, err := os.Lstat(filepath.Join(at, ".git")); err == nil {
			return at
		} else if st, err := os.Lstat(at); err != nil || st.Mode()&os.ModeSymlink != 0 {
			break
		}
	}
	return ""
}

// LinkCopies are the pairs of places in a workspace that are copies of one place: each with its two names.
func LinkCopies(sp M) []any {
	out := []any{}
	for _, g := range linksOut(sp).together() {
		for _, link := range g[1:] {
			out = append(out, []any{sameAs(g[0], link), link.name})
		}
	}
	return out
}

// LinkCopiesDiffer is where they differ, by the pair and the name below it: what
// both have there. The worker is no cause of what was so before it. since: a file
// changed before is the same as one of the same size and time; later, two can be written in one tick of the clock.
func LinkCopiesDiffer(workspace string, pairs []any, since time.Time) M {
	out := M{}
	for _, p := range pairs {
		if two := util.Strings(p); len(two) == 2 {
			differ(filepath.Join(workspace, two[0]), filepath.Join(workspace, two[1]), "", two[0]+" and "+two[1], since, out)
		}
	}
	return out
}

func differ(a, b, rel, pair string, since time.Time, out M) {
	if rel != "" && (filepath.Base(rel) == ".git" || pastFiles.MatchString(rel) || pastFiles.MatchString(rel+"/") || moreCaches.MatchString(rel)) {
		return // what git and tools keep for themselves
	}
	sa, sb := statAt(a, rel), statAt(b, rel)
	if sa == nil && sb == nil || sa != nil && sb != nil && os.SameFile(sa, sb) {
		return
	}
	if sa != nil && sb != nil && sa.IsDir() && sb.IsDir() {
		names := map[string]bool{}
		for _, dir := range []string{a, b} {
			entries, _ := os.ReadDir(dir)
			for _, e := range entries {
				names[e.Name()] = true
			}
		}
		for name := range names {
			differ(filepath.Join(a, name), filepath.Join(b, name), filepath.Join(rel, name), pair, since, out)
		}
		return
	}
	if sa == nil || sb == nil || !sameThing(a, b, sa, sb, since) {
		if rel != "" {
			pair += " in " + rel
		}
		out[pair] = stamp(sa) + " " + stamp(sb)
	}
}

// statAt: the place itself can be a link by now.
func statAt(path, rel string) os.FileInfo {
	stat := os.Lstat
	if rel == "" {
		stat = os.Stat
	}
	st, err := stat(path)
	if err != nil {
		return nil
	}
	return st
}

func stamp(st os.FileInfo) string {
	if st == nil {
		return "-"
	} else if st.IsDir() {
		return "folder" // a cache in it changes its time
	}
	return fmt.Sprintf("%d:%d", st.Size(), st.ModTime().UnixNano())
}

func sameThing(a, b string, sa, sb os.FileInfo, since time.Time) bool {
	if sa.Mode().Type() != sb.Mode().Type() || sa.Mode()&0o111 != sb.Mode()&0o111 || sa.Size() != sb.Size() {
		return false
	} else if sa.Mode()&os.ModeSymlink != 0 {
		x, _ := os.Readlink(a)
		y, _ := os.Readlink(b)
		return x == y
	} else if !sa.Mode().IsRegular() || sa.ModTime().Equal(sb.ModTime()) && changedBefore(sa, since) && changedBefore(sb, since) {
		return true
	}
	return sameContent(a, b)
}

func changedBefore(st os.FileInfo, since time.Time) bool {
	return changedAt(st).Before(since.Add(-time.Second)) // the disk's clock is a little behind
}

func sameContent(a, b string) bool {
	x, errA := os.Open(a)
	y, errB := os.Open(b)
	if errA == nil {
		defer x.Close()
	}
	if errB == nil {
		defer y.Close()
	}
	if errA != nil || errB != nil {
		return true // nothing is known
	}
	p, q := make([]byte, 1<<16), make([]byte, 1<<16)
	for {
		n, _ := x.Read(p)
		m, _ := y.Read(q)
		if !bytes.Equal(p[:n], q[:m]) {
			return false
		} else if n == 0 {
			return true
		}
	}
}

// LinkCopiesNote is for each check, "" when the worker changed no such copy. before: LinkCopiesDiffer as it began.
func LinkCopiesNote(before, after M) string {
	var where []string
	for _, name := range util.SortedKeys(after) {
		if after[name] != before[name] {
			where = append(where, name)
		}
	}
	if len(where) == 0 {
		return ""
	}
	return "links to one place outside the project are copies in the workspace, and they differ after the worker (" + strings.Join(firstOf(where), "; ") +
		"): the check can have judged the copy that the worker did not change"
}
