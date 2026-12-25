package spec

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/royosherove/ajx/internal/util"
)

// Several links of the starting files can lead to one folder or file outside
// them (`npm link` of one library in two packages, a shared settings file).
// While an attempt runs, that is one for the worker too: it lies in
// util.SharedLinks, beside the workspace as it lies beside the project, and each
// link leads there. What is done to a link is then done to the link alone, as in the person's project. Before the workspace is kept with
// the reports, OwnPlaces gives each link's place a copy of its own: what git
// ignores and what the pages show goes by the place of a file. The Python CLI
// does the same (shared_links.py), and each finishes what the other began.

type startingLink struct{ from, to, real string } // the link, its copy, and where it leads, resolved

// follow finds what links lead out to, and places it: at its one link's place,
// or, when several lead to one of these, all in util.SharedLinks. There the places
// are to each other as they are outside: Node looks for a package's neighbours
// from its real place.
//
// shortcut: files with two names (hard links), a folder mounted at two places
// and links that differ only in case on a Mac are not seen as one.
func (c *ownCopy) follow() error {
	var links []startingLink
	c.outside = map[string]string{}
	var out []string
	seen := map[string]bool{}
	c.eachLink(c.fixture, c.workspace, func(from, to string) string {
		real := Resolve(from)
		links = append(links, startingLink{from, to, real})
		c.targets = append(c.targets, real)
		if c.copied(real) || seen[real] {
			return ""
		}
		seen[real], out = true, append(out, real)
		return real
	})
	sort.Strings(out) // an outer folder before what is in it
	for _, real := range out {
		if c.around(real) == "" {
			c.outside[real] = ""
		}
	}
	ways, common, shared := map[string]int{}, "", false
	lead := slices.DeleteFunc(links, func(l startingLink) bool { return !c.leadsOut(l) })
	for _, l := range lead {
		root := c.around(l.real)
		ways[root]++
		shared = shared || ways[root] > 1
		if c.outside[root] == "" && l.real == root {
			c.outside[root] = l.to
		}
	}
	if !shared {
		return nil
	}
	c.shared = util.SharedLinks(c.workspace)
	for root := range c.outside {
		if common == "" {
			common = filepath.Dir(root)
		}
		for !inside(filepath.Dir(root), common) {
			common = filepath.Dir(common)
		}
	}
	for root := range c.outside {
		rel, err := filepath.Rel(common, root)
		if err != nil {
			return err
		}
		c.outside[root] = filepath.Join(c.shared, rel)
	}
	if err := os.Mkdir(c.shared, 0o755); err != nil {
		return err
	}
	sort.SliceStable(lead, func(i, j int) bool { return lead[i].real < lead[j].real })
	for _, l := range lead {
		to := c.counterpart(l.real)
		if _, err := os.Lstat(to); err != nil {
			if err := moveInto(l.to, to); err != nil {
				return err
			}
		} else if err := removeCopy(l.to); err != nil {
			return err
		}
		if err := withOpen(filepath.Dir(l.to), func() error { return os.Symlink(to, l.to) }); err != nil {
			return err
		}
	}
	for _, l := range lead { // now that each folder is where it stays
		if filepath.IsAbs(readLink(l.from)) {
			continue
		}
		text, err := filepath.Rel(Resolve(filepath.Dir(l.to)), c.counterpart(l.real))
		if err != nil {
			return err
		}
		if err := withOpen(filepath.Dir(l.to), func() error { return errors.Join(os.Remove(l.to), os.Symlink(text, l.to)) }); err != nil {
			return err
		}
	}
	if err := c.neighbours(); err != nil {
		return err
	}
	return c.fallback(lead)
}

// fallback lets a package find what the project has beside the links to it: with
// a copy at the link's place it did, and outside it finds what was installed
// above it, which no link leads to. The packages of the project come last, after all that was copied.
func (c *ownCopy) fallback(lead []startingLink) error {
	own := filepath.Join(c.shared, "node_modules")
	if _, err := os.Lstat(own); err == nil {
		return nil
	}
	var packages, others []string
	for _, l := range lead {
		if dir := Resolve(filepath.Dir(l.to)); !isDir(l.to) {
			continue
		} else if strings.Contains(dir+"/", "/node_modules/") {
			packages = append(packages, dir)
		} else {
			others = append(others, dir)
		}
	}
	if err := c.beside(packages, own); err != nil {
		return err
	}
	return c.beside(others, own)
}

// beside links in own what is installed at dirs and above them: what is near before what is at the top.
func (c *ownCopy) beside(dirs []string, own string) error {
	seen := map[string]bool{}
	for ; len(dirs) > 0; dirs = dirs[1:] {
		if dir := dirs[0]; inside(dir, c.workspace) && !seen[dir] {
			seen[dir] = true
			dirs = append(dirs, filepath.Dir(dir))
			from := filepath.Join(dir, "node_modules")
			for _, name := range packagesIn(from) {
				place := filepath.Join(own, name)
				if _, err := os.Lstat(place); err == nil {
					continue
				}
				if err := os.MkdirAll(filepath.Dir(place), 0o755); err != nil {
					return err
				}
				text, err := filepath.Rel(filepath.Dir(place), filepath.Join(from, name))
				if err != nil {
					return err
				}
				if err := os.Symlink(text, place); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// packagesIn are the names in a node_modules, those of a scope one by one.
func packagesIn(folder string) (names []string) {
	entries, _ := os.ReadDir(folder)
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), "@") {
			if !strings.HasPrefix(e.Name(), ".") {
				names = append(names, e.Name())
			}
			continue
		}
		inner, _ := os.ReadDir(filepath.Join(folder, e.Name()))
		for _, i := range inner {
			names = append(names, filepath.Join(e.Name(), i.Name()))
		}
	}
	return names
}

func readLink(link string) string { text, _ := os.Readlink(link); return text }

// neighbours puts a package beside those that it has beside it outside, when
// they were copied too: pnpm gives each package its dependencies so.
func (c *ownCopy) neighbours() error {
	seen := map[string]bool{}
	for root, at := range c.outside {
		folder, own := filepath.Dir(root), filepath.Dir(at)
		if strings.HasPrefix(filepath.Base(folder), "@") {
			folder, own = filepath.Dir(folder), filepath.Dir(own)
		}
		if filepath.Base(folder) != "node_modules" || seen[folder] {
			continue
		}
		seen[folder] = true
		for _, name := range packagesIn(folder) {
			real, place := Resolve(filepath.Join(folder, name)), filepath.Join(own, name)
			to := c.counterpart(real)
			if _, err := os.Lstat(to); to == "" || err != nil || to == place {
				continue
			}
			if _, err := os.Lstat(place); err == nil {
				continue
			}
			if err := os.MkdirAll(filepath.Dir(place), 0o755); err != nil {
				return err
			}
			text, err := filepath.Rel(filepath.Dir(place), to)
			if err != nil {
				return err
			}
			if err := os.Symlink(text, place); err != nil {
				return err
			}
		}
	}
	return nil
}

// copied reports whether the resolved path has a copy at its own place in the workspace.
func (c ownCopy) copied(path string) bool {
	_, err := os.Lstat(filepath.Join(c.workspace, strings.TrimPrefix(path, c.fixture)))
	return inside(path, c.fixture) && err == nil
}

// leadsOut: the link is a way of its own to something outside. One that leads to
// another copied link, or stays in the folder it is in, is settled by relink.
func (c ownCopy) leadsOut(l startingLink) bool {
	root := c.around(l.real)
	if root == "" || c.around(l.from) == root {
		return false
	}
	if by, there := readStep(l.from); there && c.copied(by) {
		return false // by way of one
	}
	step := linkStep(l.from)
	st, err := os.Lstat(step)
	return err != nil || st.Mode()&os.ModeSymlink == 0 || !c.copied(step) && c.around(step) == ""
}

// around is the outermost place outside that path is in, "" for none.
func (c ownCopy) around(path string) string {
	for ; ; path = filepath.Dir(path) {
		if _, ok := c.outside[path]; ok {
			return path
		} else if path == filepath.Dir(path) {
			return ""
		}
	}
}

// linkStep is where one step of the link leads, its folder resolved.
func linkStep(link string) string {
	step := readLink(link)
	if !filepath.IsAbs(step) {
		step = filepath.Join(Resolve(filepath.Dir(link)), step)
	}
	return filepath.Join(Resolve(filepath.Dir(step)), filepath.Base(step))
}

// readStep is where one step of the link leads as it reads, and whether it does lead there.
func readStep(link string) (string, bool) {
	step := readLink(link)
	if !filepath.IsAbs(step) {
		step = filepath.Join(filepath.Dir(link), step)
	}
	step = filepath.Clean(step)
	was, err := os.Stat(link)
	there, err2 := os.Stat(step)
	return step, err == nil && err2 == nil && os.SameFile(was, there)
}

// eachLink calls visit for each link below the resolved folder src that was
// copied to dst, by name, and goes on in the folder that visit returns.
func (c ownCopy) eachLink(src, dst string, visit func(from, to string) string) {
	entries, _ := os.ReadDir(src) // what cannot be read was not copied either
	repository := isRepository(dst)
	for _, e := range entries {
		from, to := filepath.Join(src, e.Name()), filepath.Join(dst, e.Name())
		if _, err := os.Lstat(to); err != nil || e.Name() == ".git" && !isDir(to) {
			continue // left out of the copy; gitFile
		}
		if c.rest && strings.HasPrefix(e.Name(), "python") && filepath.Base(dst) == "bin" && isVenv(filepath.Dir(dst)) && !isDir(to) {
			continue // venv makes it a link to the interpreter again
		}
		next := ""
		if e.Type()&os.ModeSymlink != 0 {
			next = visit(from, to)
		} else if e.IsDir() {
			next = from
		}
		if next != "" && isDir(next) && !(repository && util.Contains(gitInner, e.Name())) {
			c.eachLink(next, to, visit)
		}
	}
}

// gitInner are the folders of a repository in which no link is looked for.
var gitInner = []string{"objects", "refs", "worktrees"}

func isRepository(dir string) bool {
	return isFile(filepath.Join(dir, "HEAD")) && isDir(filepath.Join(dir, "objects")) && isDir(filepath.Join(dir, "refs"))
}

// reached reports whether a link leads to the folder src, or to one that holds
// it, beside the place of its copy: a program can then see it at another place.
func (c ownCopy) reached(src string) bool {
	ways := 0
	for _, target := range c.targets {
		if inside(src, target) {
			ways++
		}
	}
	if !inside(src, c.fixture) && c.shared == "" {
		ways-- // the place of the copy
	}
	return ways > 0
}

// withOpen lets do change what is in dir, also when nobody may write there.
func withOpen(dir string, do func() error) error {
	st, err := os.Stat(dir)
	if err != nil {
		return err
	}
	if err := os.Chmod(dir, st.Mode().Perm()|0o700); err != nil {
		return err
	}
	defer os.Chmod(dir, st.Mode().Perm())
	return do()
}

func moveInto(from, to string) error {
	if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
		return err
	}
	move := func() error {
		return withOpen(filepath.Dir(from), func() error {
			return withOpen(filepath.Dir(to), func() error { return os.Rename(from, to) })
		})
	}
	st, err := os.Lstat(from)
	if err != nil || !st.IsDir() {
		return errors.Join(err, move())
	}
	if err := os.Chmod(from, st.Mode().Perm()|0o700); err != nil { // its ".." changes
		return err
	}
	return errors.Join(move(), os.Chmod(to, st.Mode().Perm()))
}

// ---------------------------------------------------------------- the kept workspace

// SharedPlace is a place in the workspace, and what of util.SharedLinks it leads to.
type SharedPlace [2]string

// SharedPlaces are all places that lead into util.SharedLinks, also through each other.
func SharedPlaces(workspace string) (out []SharedPlace, err error) {
	g := giver{workspace: Resolve(workspace), dry: true}
	g.shared = util.SharedLinks(g.workspace)
	if isDir(g.shared) {
		err = g.all()
	}
	return g.places, err
}

// OwnPlaces makes each of them a copy, and removes SharedLinks. When it was cut, the next call goes on.
// left: all have their copies, and it could not be removed, as when a container's root owns a part.
// beside: a file that was made beside what the links lead to; it stays there.
func OwnPlaces(workspace string, known []SharedPlace) (left error, beside string, err error) {
	g := giver{workspace: Resolve(workspace)}
	g.shared = util.SharedLinks(g.workspace)
	if !isDir(g.shared) {
		return nil, "", nil
	}
	if err := g.all(); err != nil {
		return nil, "", err
	}
	var kept []string
	_ = filepath.WalkDir(g.shared, func(path string, d os.DirEntry, err error) error {
		rel, _ := filepath.Rel(g.shared, path)
		if slices.ContainsFunc(append(slices.Clone(known), g.places...), func(p SharedPlace) bool { return p[1] == rel }) {
			kept = append(kept, path)
			if d != nil && d.IsDir() {
				return filepath.SkipDir
			}
		} else if err == nil && beside == "" && !d.IsDir() && d.Type()&os.ModeSymlink == 0 {
			beside = path
		}
		return nil
	})
	if beside == "" {
		return removeCopy(g.shared), "", nil
	}
	for _, path := range kept {
		left = errors.Join(left, removeCopy(path))
	}
	return left, beside, nil
}

// SharedLeadsBack is LeadsBack for the workspace and for what lies in
// SharedLinks. Not looked at there is what only links in a node_modules lead to, as in a workspace.
func SharedLeadsBack(sp M, workspace, next string, places []SharedPlace, was string) string {
	shared := util.SharedLinks(Resolve(workspace))
	if was != "" || !isDir(shared) {
		return LeadsBack(sp, workspace, next, was)
	}
	out, seen := []string{}, map[string]bool{"": true}
	add := func(why, link string) {
		if link != "" && why != "" {
			why = "behind the link " + link + ": " + why
		}
		if !seen[why] {
			seen[why], out = true, append(out, why)
		}
	}
	add(LeadsBack(sp, workspace, next, shared), "")
	looked := map[string]bool{}
	for _, p := range places {
		at := filepath.Join(shared, p[1])
		if looked[at] || strings.Contains("/"+p[0], "/node_modules/") {
			continue
		}
		if !isDir(at) { // a file: alone, by the name that it has in the workspace
			add(fileLeadsBack(sp, at, p[0], next, workspace, shared), "")
			continue
		}
		looked[at] = true
		add(LeadsBack(sp, at, next, workspace, shared), p[0])
	}
	return strings.Join(out, "; ")
}

// fileLeadsBack is LeadsBack for one file, whose name in the workspace is name.
func fileLeadsBack(sp M, path, name, next string, own ...string) string {
	if next != "worker" && next != "check" {
		return "" // where a tool only takes source from
	}
	fixture := util.S(util.Get(sp, "task", "fixture_dir"))
	b := waysBack{fixture: Resolve(fixture), typed: fixture, root: own[0], copied: true, was: own}
	b.names(path, name, "")
	var out []string
	for _, f := range b.found {
		out = append(out, f.Text)
	}
	return strings.Join(out, "; ")
}

// LeadBack puts links in SharedLinks's old place, to the copies in moved, the
// saved workspace: a program can hold the path that it had while the attempt ran.
func LeadBack(workspace, moved string, places []SharedPlace) error {
	places = slices.Clone(places)
	sort.SliceStable(places, func(i, j int) bool { return places[i][1] < places[j][1] }) // an outer folder first
	for _, p := range places {
		from, to := filepath.Join(util.SharedLinks(workspace), p[1]), filepath.Join(moved, p[0])
		if _, err := os.Stat(to); err != nil {
			continue
		} else if _, err := os.Lstat(from); err == nil || !inside(Resolve(filepath.Dir(from)), Resolve(util.SharedLinks(workspace))) {
			continue // there already, or by way of an outer one: never into the saved workspace
		}
		if err := os.MkdirAll(filepath.Dir(from), 0o755); err != nil {
			return err
		}
		if err := os.Symlink(to, from); err != nil {
			return err
		}
	}
	return nil
}

// DropBack takes these links away.
func DropBack(workspace, moved string) {
	var dirs []string
	_ = filepath.WalkDir(util.SharedLinks(workspace), func(path string, d os.DirEntry, err error) error {
		if err == nil && d.IsDir() {
			dirs = append(dirs, path)
		} else if err == nil && d.Type()&os.ModeSymlink != 0 && inside(readLink(path), moved) {
			_ = os.Remove(path)
		}
		return nil
	})
	for i := len(dirs) - 1; i >= 0; i-- {
		_ = os.Remove(dirs[i]) // only one that is empty
	}
}

// SamePlaces are the other places that name, a path in the workspace, had
// while the attempt ran. file: it is no folder. What is in a folder that is
// itself a link's place can have been made through any link: see SharedWith.
func SamePlaces(places []SharedPlace, name string, file bool) (out []string) {
	for _, p := range places {
		whole := p[1]
		if rest, below := strings.CutPrefix(name, p[0]+"/"); below {
			whole += "/" + rest
		} else if name != p[0] || !file {
			continue
		}
		for _, other := range places {
			at := other[0]
			if rest, below := strings.CutPrefix(whole, other[1]+"/"); below {
				at += "/" + rest
			} else if whole != other[1] && !strings.HasPrefix(other[1], whole+"/") {
				continue
			}
			if at != name {
				out = append(out, at)
			}
		}
	}
	return util.Uniq(out)
}

// SharedWith are the places that showed what a link's place showed, where name is that place or a folder around it.
func SharedWith(places []SharedPlace, name string) (out []string) {
	for _, p := range places {
		if p[0] != name && !strings.HasPrefix(p[0], name+"/") {
			continue
		}
		for _, other := range places {
			if rest, below := strings.CutPrefix(p[1]+"/", other[1]+"/"); below {
				out = append(out, strings.TrimSuffix(other[0]+"/"+rest, "/"))
			} else if strings.HasPrefix(other[1], p[1]+"/") {
				out = append(out, other[0])
			}
		}
	}
	return util.Uniq(out)
}

type giver struct {
	workspace, shared string
	dry               bool
	places            []SharedPlace
}

const partOf = ".ajx-part-" // a copy that is not whole yet

func (g *giver) all() error {
	var links []string
	if err := filepath.WalkDir(g.workspace, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if name, cut := strings.CutPrefix(d.Name(), partOf); cut && !g.dry {
			whole := filepath.Join(filepath.Dir(path), name)
			if _, there := os.Lstat(whole); there == nil {
				err = removeCopy(path)
			} else {
				err = withOpen(filepath.Dir(path), func() error { return renameClosed(path, whole) })
			}
			if err == nil && d.IsDir() {
				return filepath.SkipDir // as it is: WalkDir knows no wrapped one
			}
			return err
		}
		if d.Type()&os.ModeSymlink != 0 && inside(first(readStep(path)), g.shared) {
			links = append(links, path)
		}
		return nil
	}); err != nil {
		return err
	}
	for _, path := range links {
		real, ok := g.held(path, nil)
		if !ok {
			continue // it leads nowhere for the worker either
		}
		g.note(path, real)
		part := filepath.Join(filepath.Dir(path), partOf+filepath.Base(path))
		give := func() error {
			err := g.give(real, real, path, part, []string{real})
			if g.dry {
				return err
			}
			if _, made := os.Lstat(part); made != nil {
				return err // a pipe, a socket: the link stays
			} else if err != nil {
				_ = removeCopy(part)
				return err
			}
			if err := os.Remove(path); err != nil {
				return err
			}
			return renameClosed(part, path)
		}
		err := error(nil)
		if g.dry {
			err = give()
		} else {
			err = withOpen(filepath.Dir(path), give)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func first(step string, _ bool) string { return step }

func renameClosed(from, to string) error {
	st, err := os.Lstat(from)
	if err != nil || !st.IsDir() {
		return errors.Join(err, os.Rename(from, to))
	}
	if err := os.Chmod(from, st.Mode().Perm()|0o700); err != nil {
		return err
	}
	return errors.Join(os.Rename(from, to), os.Chmod(to, st.Mode().Perm()))
}

func (g *giver) note(place, real string) {
	at, err := filepath.Rel(g.workspace, place)
	of, err2 := filepath.Rel(g.shared, real)
	if err == nil && err2 == nil {
		g.places = append(g.places, SharedPlace{at, of})
	}
}

// held is what the link leads to in util.SharedLinks, unless that is around it: the worker can have made a circle.
func (g *giver) held(link string, around []string) (string, bool) {
	real, err := filepath.EvalSymlinks(link)
	return real, err == nil && inside(real, g.shared) && !slices.ContainsFunc(around, func(outer string) bool { return inside(outer, real) })
}

// give copies src, a part of top, to dst, which will be at place.
func (g *giver) give(src, top, place, dst string, around []string) error {
	st, err := os.Lstat(src)
	if err != nil {
		return err
	}
	if st.Mode()&os.ModeSymlink != 0 {
		text, step := readLink(src), first(readStep(src))
		if inside(step, g.shared) && !inside(step, top) {
			if real, ok := g.held(src, around); ok {
				g.note(place, real)
				return g.give(real, real, place, dst, append(slices.Clone(around), real))
			}
		} else if inside(step, top) {
			text, err = filepath.Rel(filepath.Dir(src), step)
		} else if inside(step, g.workspace) {
			text, err = filepath.Rel(filepath.Dir(place), step)
		}
		if err != nil {
			return err
		}
		if g.dry {
			return nil
		}
		return os.Symlink(text, dst)
	}
	need := os.FileMode(0o400)
	if st.IsDir() {
		need = 0o500
	}
	if !g.dry && st.Mode().Perm()&need != need { // the worker closed it to everybody
		_ = os.Chmod(src, st.Mode().Perm()|need)
		defer os.Chmod(src, st.Mode().Perm())
	}
	if st.Mode().IsRegular() && !g.dry {
		return copyOne(src, dst, st)
	}
	if !st.IsDir() {
		return nil // a socket, a pipe
	}
	entries, err := os.ReadDir(src)
	if err != nil {
		return err
	}
	if !g.dry {
		if err := os.Mkdir(dst, 0o700); err != nil {
			return err
		}
	}
	for _, e := range entries {
		if err := g.give(filepath.Join(src, e.Name()), top, filepath.Join(place, e.Name()), filepath.Join(dst, e.Name()), around); err != nil {
			return err
		}
	}
	if g.dry {
		return nil
	}
	if isVenv(dst) {
		if err := g.venv(src, top, place, dst); err != nil {
			return err
		}
	}
	_ = os.Chtimes(dst, st.ModTime(), st.ModTime())
	return os.Chmod(dst, st.Mode().Perm())
}

// siteStep is a path that editable wrote, as seen from its file.
var siteStep = regexp.MustCompile(`(f_locals\['sitedir'\], |realpath\(__file__ \+ )(?:'([^'\\\n]*)'|"([^"\\\n]*)")`)

// venv turns the paths to the workspace's source in the copy of an environment to its new place.
func (g *giver) venv(src, top, place, dst string) error {
	for _, file := range siteFiles(dst) {
		data, err := os.ReadFile(file)
		if err != nil {
			return err
		}
		rel := strings.TrimPrefix(filepath.Dir(file), dst)
		text := siteStep.ReplaceAllStringFunc(string(data), func(all string) string {
			m := siteStep.FindStringSubmatch(all)
			step, up := m[2]+m[3], ""
			if strings.HasPrefix(m[1], "realpath") {
				if up = "/../"; !strings.HasPrefix(step, up) {
					return all
				}
			}
			to := filepath.Join(src+rel, strings.TrimPrefix(step, up))
			if inside(to, top) {
				return all
			}
			if inside(to, g.shared) {
				at, _ := filepath.Rel(g.shared, to)
				i := slices.IndexFunc(g.places, func(p SharedPlace) bool { return inside(at, p[1]) })
				if i < 0 {
					return all
				}
				to = filepath.Join(g.workspace, g.places[i][0], strings.TrimPrefix(at, g.places[i][1]))
			}
			step, err := filepath.Rel(place+rel, to)
			if err != nil {
				return all
			}
			return m[1] + Repr(up+step)
		})
		if text != string(data) {
			if err := rewrite(file, text); err != nil {
				return err
			}
		}
	}
	return nil
}
