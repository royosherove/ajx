package spec

import (
	"bytes"
	"cmp"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/royosherove/ajx/internal/util"
)

// The bytes of the person's files, kept from before an attempt, so that what a
// command of the trial changes or removes in their own folder can be put back
// (project.go sees it). ajx puts nothing back by itself. The Python CLI does the
// same (kept.py, which draws the folders), and each goes on with what the other left.

var (
	keptLimit  = int64(2 << 30) // of bytes that are copied, for one look; a clone takes no room
	keptSlow   = 3 * time.Second
	cloneFile  = clone
	writeLost  = (*lostFiles).write
	keptStores sync.Map
)

const keptForgotten = 90 * 24 * time.Hour

// installRecords are written by an installer into the node_modules that it makes, and makes again.
var installRecords = []string{".package-lock.json", ".modules.yaml", ".yarn-integrity", ".yarn-state.yml"}

const cacheTag = "Signature: 8a477f597d28d172789f06886806bc55"

var (
	keptName  = regexp.MustCompile(`(?s)^(?:all|.+)-[0-9a-f]{8}$`)
	stateTail = regexp.MustCompile(` (?:d [0-7]+|f [0-7]+ \d+ -?\d+ -?\d+ \d+)$`)
)

// errNoClone: the file systems cannot share the bytes of these two.
var errNoClone = errors.New("no clone")

func cloneError(err error) error {
	for _, never := range []error{syscall.EXDEV, syscall.EOPNOTSUPP, syscall.ENOTSUP, syscall.ENOTTY, syscall.ENOSYS} {
		if errors.Is(err, never) {
			return errNoClone
		}
	}
	return err
}

// KeptHome is the folder of all stores, whether it is there or not; "" when nothing says where.
func KeptHome() string {
	base := os.Getenv("XDG_STATE_HOME")
	if !filepath.IsAbs(base) {
		if base = os.Getenv("HOME"); !filepath.IsAbs(base) {
			return ""
		}
		base += "/.local/state"
	}
	return filepath.Join(Resolve(base), "ajx", "kept")
}

// Kept is what is kept for one output folder. One ajx at a time works there: the lock of its reports sees to it.
type Kept struct {
	out, dir string
	mu       sync.Mutex
	have     map[[2]string]string // name and state -> the copy
	begun    bool
	held     bool // also when that cannot be written down
	told     sync.Map
	noClone  map[uint64]bool
	open     map[string]bool // attempts that have not looked again
	owner    M               // the folder of its trial (owner.go), nil when none is known
}

// keptAt is the store in the folder dir, for this output folder: KeptFor finds it.
func keptAt(out, dir string) *Kept {
	k, _ := keptStores.LoadOrStore(dir+"\x00"+out, newKept(out, dir))
	return k.(*Kept)
}

func newKept(out, dir string) *Kept {
	return &Kept{out: out, dir: dir, have: map[[2]string]string{}, noClone: map[uint64]bool{}, open: map[string]bool{}}
}

func keptID(out string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(out)))[:12] }

func (k *Kept) once(what, text string, say func(string)) {
	if _, told := k.told.LoadOrStore(what, true); !told {
		say(text)
	}
}

// begin makes the folders, takes up what an ajx that was stopped left, and removes what nobody needs.
func (k *Kept) begin(say func(string)) error {
	if k.begun {
		return nil
	}
	place := KeptHome()
	if place == "" {
		return Errorf("HOME is not set to a full path")
	}
	base := filepath.Dir(filepath.Dir(place))
	above := base
	for !lexistsThere(above) {
		above = filepath.Dir(above)
	}
	if st, err := os.Stat(above); err != nil || ownerOf(st) != 0 && ownerOf(st) != os.Geteuid() {
		return Errorf("%s belongs to another user", above)
	}
	if err := os.MkdirAll(base, 0o777); err != nil {
		return err
	}
	for _, folder := range []string{filepath.Dir(place), place, k.dir, k.dir + "/runs"} {
		if err := os.MkdirAll(folder, 0o700); err != nil && !lexistsThere(folder) {
			return err
		}
		st, err := os.Lstat(folder)
		if err != nil {
			return err
		}
		if !st.IsDir() || ownerOf(st) != os.Geteuid() {
			return Errorf("%s is a link or belongs to another user", folder)
		}
		if err := os.Chmod(folder, 0o700); err != nil {
			return err
		}
	}
	if err := os.WriteFile(k.dir+"/.gitignore", []byte("*\n"), 0o600); err != nil { // the home can be a repository, and a copy a .env
		return err
	}
	if !lexistsThere(k.dir + "/of") { // else Follow sees to it
		if err := util.WriteJSON(k.dir+"/of", []any{1, encoded(k.out)}); err != nil {
			return err
		}
	}
	if record := k.ownerNow(); record != nil && filepath.Base(k.dir) != keptID(k.out) && !lexistsThere(k.dir+"/"+ownerFile) {
		if err := util.WriteJSON(k.dir+"/"+ownerFile, record); err != nil {
			return err
		}
	}
	forgetFound()
	waits := k.waits()
	for _, name := range allsIn(k.dir) {
		path := k.dir + "/" + name
		head, pairs, err := readRecords(path + "/marks")
		if pe := (*fs.PathError)(nil); errors.As(err, &pe) && !os.IsNotExist(err) {
			return err
		}
		folder, ok := storedPath(head, 1)
		held, away := lexistsThere(path+"/held"), inAnother(path, folder, "f")
		if err != nil || !ok || !waits && !held && away == "" && !slices.ContainsFunc(pairs, func(pair [2]string) bool { return !untouched(folder+"/"+pair[0], pair[1]) }) {
			dropKept(path) // a half one, or nobody needs it
			continue
		}
		for _, pair := range pairs {
			if copied := path + "/f/" + pair[0]; lexistsThere(copied) {
				k.have[pair] = copied
			}
		}
		if !waits && !held { // its attempt is gone, and nobody was told what it changed
			if _ = os.WriteFile(path+"/held", nil, 0o600); away != "" {
				say("NOTE an earlier run of this trial ended before ajx looked again. " + away)
				continue
			}
			say(fmt.Sprintf("NOTE an earlier run of this trial ended before ajx could see what it changed in %s. The files as they were before it "+
				"lie in `%s/f`. Delete `%s` when you do not need them.", folder, path, path))
		}
	}
	runs, err := os.ReadDir(k.dir + "/runs")
	if err != nil {
		return err
	}
	for _, e := range runs {
		st, err := e.Info() // .put: an ajx put-back makes something there now, or was killed
		if strings.HasSuffix(e.Name(), ".tmp") || strings.HasSuffix(e.Name(), ".put") && err == nil && time.Since(st.ModTime()) > 24*time.Hour {
			dropKept(k.dir + "/runs/" + e.Name())
		}
	}
	for _, folder := range keptRuns(k.dir) {
		units, away, err := readKept(folder, "")
		if err == nil && len(missingOf(away)) == 0 && !slices.ContainsFunc(util.SortedKeys(units), func(place string) bool { return !units[place].isBack(place, true) }) {
			k.DropRun(folder) // the same bytes stand in the project
		}
	}
	k.begun = true
	sweepKept(place, k.dir, say)
	return nil
}

// waits: an attempt has not looked again yet.
func (k *Kept) waits() bool { return len(k.looks()) > 0 }

// Keep sees to it that the bytes of all files of the look are at hand. What goes wrong stops no attempt: it is said. The
// one error is a stop.
func (k *Kept) Keep(look *ProjectFiles, attempt string, say func(string), stopped func() bool) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	timer := time.AfterFunc(keptSlow, func() {
		k.once("slow", "ajx first keeps a copy of your folder, so that what an attempt changes there can be put back. This takes a moment.",
			func(text string) { fmt.Fprintln(os.Stderr, text) })
	})
	defer timer.Stop()
	c := &keptCopy{k: k, look: look, stopped: stopped}
	err := k.begin(say)
	if err == nil {
		k.open[attempt] = true
		err = c.run()
	}
	if util.Interrupted(err) {
		delete(k.open, attempt)
		return err
	}
	if err != nil {
		k.once("none", "NOTE ajx can keep no copy of your folder in "+KeptHome()+", so what a command of the trial changes there cannot be put back: "+KeptWhy(err), say)
		return nil
	}
	if len(c.left) == 0 {
		return nil
	}
	total, names, it := int64(0), []string{}, "it"
	slices.SortFunc(c.left, func(a, b sized) int { return cmp.Or(cmp.Compare(b.size, a.size), cmp.Compare(a.name, b.name)) })
	for _, one := range c.left {
		total, names = total+one.size, append(names, ProjectName(one.name))
	}
	if len(names) > 1 {
		it = "them"
	}
	size := fmt.Sprintf("%d MB", max(1, total/1e6))
	if total >= 1e9 {
		size = fmt.Sprintf("%d.%d GB", total/1e9, total%1e9/1e8)
	}
	k.once("left", fmt.Sprintf("NOTE ajx keeps no copy of %s of your folder: %s. Back %s up if a command of the trial could change %s.", size, firstFive(names, 0), it, it), say)
	return nil
}

// Lost puts what the look before had and the folder has no more aside for the attempt: its folder or "", and the names of
// which ajx has no copy.
func (k *Kept) Lost(before, now *ProjectFiles, attempt string) (string, []string, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if isDir(k.dir) {
		if err := k.begin(func(text string) { fmt.Fprintln(os.Stderr, text) }); err != nil { // an ajx that was stopped made it
			return "", nil, err
		}
	} else {
		k.have = map[[2]string]string{} // a command of the trial removed it
	}
	l := &lostFiles{k: k, before: before, now: now, items: map[[2]string]lostItem{}, repos: map[string]string{}, inRepos: map[string]string{}, noRepo: map[string]bool{}}
	for _, files := range before.repos {
		maps.Copy(l.inRepos, files)
	}
	for name, state := range l.inRepos {
		if state != noCopy {
			l.repos[name] = state
		}
	}
	l.gitRepos = gitReposIn(l.inRepos)
	l.find()
	if len(l.items)+len(l.refs) == 0 {
		return "", l.missing, nil
	}
	folder, err := writeLost(l, attempt)
	return folder, l.missing, err
}

// SetAside looks for names of the project, which now stands at project, in what an earlier look of this attempt put aside: the folders that have some of
// them, and those of which there is no copy.
func (k *Kept) SetAside(attempt, project string, names []string) (folders, missing []string) {
	for _, folder := range keptRuns(k.dir) {
		name, moved := filepath.Base(folder), ""
		if len(names) == 0 || name[:len(name)-9] != attempt {
			continue
		} else if isOfFolder(folder, project) {
			moved = project
		}
		units, _, err := readKept(folder, moved)
		if err != nil {
			continue
		}
		has := func(name string) bool {
			for place, unit := range units {
				if _, part := unit.parts[project+"/"+name]; part || strings.HasPrefix(project+"/"+name+"/", place+"/") {
					return true
				}
			}
			return false
		}
		if slices.ContainsFunc(names, has) {
			folders, names = append(folders, folder), slices.DeleteFunc(slices.Clone(names), has)
		}
	}
	return folders, names
}

// DropRun removes what is kept for one attempt.
func (k *Kept) DropRun(folder string) {
	if filepath.Dir(folder) == k.dir+"/runs" && keptName.MatchString(filepath.Base(folder)) {
		dropKept(folder)
	}
}

// Opens: an attempt goes on that an ajx before this one looked at first. Closes: it has looked again.
func (k *Kept) Opens(attempt string) { k.mu.Lock(); k.open[attempt] = true; k.mu.Unlock() }

// Closes ends that. The second name of the look goes first, else it would come back.
func (k *Kept) Closes(attempt string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	delete(k.open, attempt)
	if attempt != "" && KeptHome() != "" {
		_ = os.Remove(k.Reports() + "/runs/" + attempt + "/project-files")
	}
}

// Hold: these copies stay, until a person removes them. It gives where they lie, "" when there are none.
func (k *Kept) Hold() string {
	k.mu.Lock()
	defer k.mu.Unlock()
	alls := allsIn(k.dir)
	k.held = true
	for _, name := range alls {
		_ = os.WriteFile(k.dir+"/"+name+"/held", nil, 0o600)
	}
	if len(k.have) == 0 || len(alls) == 0 {
		return ""
	}
	return k.dir
}

// Finish: at the end of an ajx run the copy of all goes, unless an attempt still has to look again.
func (k *Kept) Finish() {
	k.mu.Lock()
	defer k.mu.Unlock()
	if !k.begun || k.held || len(k.open) > 0 || k.waits() {
		return
	}
	k.have, k.begun = map[[2]string]string{}, false
	for _, name := range allsIn(k.dir) {
		if !lexistsThere(k.dir + "/" + name + "/held") {
			dropKept(k.dir + "/" + name)
		}
	}
	dropEmptyKept(k.dir)
}

// KeptWhy is an error in the words of the Python CLI.
func KeptWhy(err error) string {
	if errno := syscall.Errno(0); errors.As(err, &errno) {
		return strings.ToUpper(errno.Error()[:1]) + errno.Error()[1:]
	}
	return err.Error()
}

func encoded(path string) string { return base64.StdEncoding.EncodeToString([]byte(path)) }

func lexistsThere(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

func ownerOf(st fs.FileInfo) int {
	if own, ok := st.Sys().(*syscall.Stat_t); ok {
		return int(own.Uid)
	}
	return -1
}

func untouched(path, state string) bool {
	st, err := os.Stat(path)
	return err == nil && fileState(st) == state
}

// keptRuns are the folders of attempts in a store.
func keptRuns(store string) (runs []string) {
	entries, _ := os.ReadDir(store + "/runs")
	for _, e := range entries {
		if keptName.MatchString(e.Name()) {
			runs = append(runs, store+"/runs/"+e.Name())
		}
	}
	return runs
}

func allsIn(folder string) (names []string) {
	entries, _ := os.ReadDir(folder)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "all-") && keptName.MatchString(e.Name()) {
			names = append(names, e.Name())
		}
	}
	return names
}

func randomName() string {
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	return fmt.Sprintf("%x", b)
}

// firstFive lists five names; more: how many there are beside them.
func firstFive(names []string, more int) string {
	shown := names[:min(5, len(names))]
	if more += len(names) - len(shown); more > 0 {
		return fmt.Sprintf("%s and %d more", strings.Join(shown, ", "), more)
	}
	return strings.Join(shown, ", ")
}

// dropKept removes a folder of ajx's own in the store, never through a link.
func dropKept(path string) {
	if st, err := os.Lstat(path); err == nil && st.IsDir() {
		if (filepath.Base(filepath.Dir(path)) == "runs" || filepath.Base(path) == "reports") && !strings.HasSuffix(path, ".tmp") && os.Rename(path, path+".tmp") == nil {
			path += ".tmp" // first: a stop half way leaves nothing that counts
		}
		_ = os.Remove(path + "/marks")
		_ = util.RemoveOwnTree(path)
	}
}

func dropEmptyKept(folder string) {
	_ = os.Remove(folder + "/apart")
	if runs, err := os.ReadDir(folder + "/runs"); err == nil && len(runs) == 0 && len(allsIn(folder)) == 0 && !lexistsThere(folder+"/reports") && !lexistsThere(folder+"/apart") {
		_ = os.Remove(folder + "/.gitignore")
		_ = os.Remove(folder + "/of")
		_ = os.Remove(folder + "/" + ownerFile)
		_ = os.Remove(folder + "/runs")
		_ = os.Remove(folder)
	}
}

// sweepKept: what no report tells of any more goes when it is 90 days old: reports can be moved, or lie on a disk that is not there now.
func sweepKept(place, mine string, say func(string)) {
	for _, s := range Stores() {
		folder, out := s.Dir, s.Of
		if at := util.S(util.Get(s.Owner, "trial", "path")); at != "" && !SameFolder(util.Map(s.Owner["trial"]), at, s.written) {
			out = folder + "/none" // another folder stands there, or nothing: the days count
		}
		old := func(path, reports string) {
			if st, err := os.Lstat(path); err != nil || !st.IsDir() {
				return
			} else if isDir(reports) {
				_ = os.Remove(path + "/gone")
			} else if st, err := os.Stat(path + "/gone"); err != nil {
				_ = os.WriteFile(path+"/gone", nil, 0o600) // the days are counted from now on
			} else if time.Since(st.ModTime()) <= keptForgotten {
				return
			} else if strings.HasPrefix(filepath.Base(path), "all-") && !lexistsThere(path+"/held") { // nobody was told of them
				if os.WriteFile(path+"/held", nil, 0o600) == nil && os.Chtimes(path+"/gone", time.Now(), time.Now()) == nil {
					say(fmt.Sprintf("NOTE an ajx was killed in `%s`, and nobody looked since. The files of the project as they were then lie in `%s/f`. Take what you need: ajx deletes them in 90 days.", out, path))
				}
			} else {
				dropKept(path)
			}
		}
		for _, name := range append(allsIn(folder), "reports") {
			old(folder+"/"+name, out)
		}
		for _, place := range util.GlobIn(folder, "apart/*") {
			old(place, "") // the days are counted from the start
		}
		runs, _ := os.ReadDir(folder + "/runs")
		for _, run := range runs {
			if name := run.Name(); keptName.MatchString(name) {
				old(folder+"/runs/"+name, out+"/runs/"+name[:len(name)-9])
			}
		}
		if folder != mine && !isDir(out) {
			dropEmptyKept(folder)
		}
	}
}

func readList(path string) (list []any) {
	data, _ := os.ReadFile(path)
	_ = json.Unmarshal(data, &list)
	return list
}

func storedPath(list []any, at int) (string, bool) {
	if at >= len(list) {
		return "", false
	}
	path, err := base64.StdEncoding.DecodeString(util.S(list[at]))
	return string(path), err == nil && filepath.IsAbs(string(path))
}

// contentState is the part of a mark that stands for the bytes of a file; of a link, for those that it leads to.
func contentState(mark string) string {
	if strings.HasPrefix(mark, "l ") {
		mark = strings.TrimPrefix(stateTail.FindString(mark), " ")
	}
	if strings.HasPrefix(mark, "f ") {
		return mark
	}
	return ""
}

func linkText(mark string) string { return stateTail.ReplaceAllString(mark[2:], "") }

// diskStep: a kernel stamps files at most every 10 ms.
const diskStep = 12 * time.Millisecond

// stepLeft is at most one step: the disk's clock can be ahead by hours.
func stepLeft(written time.Time) time.Duration {
	return min(diskStep, time.Until(written.Add(diskStep)))
}

// writtenAt is when a file was last changed.
func writtenAt(state string) time.Time {
	n, _ := strconv.ParseInt(strings.Split(state+"    ", " ")[4], 10, 64)
	return time.Unix(0, n)
}

func stateSize(state string) int64 {
	if parts := strings.Split(state, " "); parts[0] == "f" && len(parts) > 2 {
		n, _ := strconv.ParseInt(parts[2], 10, 64)
		return n
	}
	return 0
}

type sized struct {
	size        int64
	name, state string
}

// keptCopy is one round of copying: what is not at hand yet.
type keptCopy struct {
	k            *Kept
	look         *ProjectFiles
	stopped      func() bool
	dir          string
	marks        [][2]string
	left         []sized
	room, copied int64
	began        time.Time
	links        bool // nobody writes to these files again, so a second name does where there is no clone
}

func (c *keptCopy) run() (err error) {
	c.began = time.Now()
	defer func() {
		if err != nil {
			for _, pair := range c.marks {
				delete(c.k.have, pair)
			}
			if c.dir != "" {
				dropKept(c.dir)
			}
		}
	}()
	made := c.madeAgain()
	skip := func(name string) bool {
		again := quietFiles.MatchString(name)
		for dir := filepath.Dir(name); len(made) > 0 && !again && dir != "."; dir = filepath.Dir(dir) {
			again = made[dir]
		}
		return again
	}
	var want []sized
	for name, mark := range c.look.marks {
		if state := contentState(mark); state != "" && c.k.have[[2]string{name, state}] == "" && !skip(name) {
			want = append(want, sized{stateSize(state), name, state})
		}
	}
	var space syscall.Statfs_t
	if err := syscall.Statfs(c.k.dir, &space); err != nil {
		return err
	}
	c.room = min(keptLimit, int64(space.Bavail)*int64(space.Bsize)/4)
	slices.SortFunc(want, func(a, b sized) int { return cmp.Or(cmp.Compare(a.size, b.size), cmp.Compare(a.name, b.name)) }) // many small ones before a large one
	for _, one := range want {
		mark := c.look.marks[one.name]
		now, fits, err := c.put(one.name, mark[0] == 'l')
		if err != nil {
			return err
		}
		if !fits {
			c.left = append(c.left, one)
		} else if now != "" { // it can have changed since the look
			c.look.marks[one.name] = strings.TrimSuffix(mark, one.state) + now
		}
	}
	if err := c.databases(skip); err != nil {
		return err
	}
	for _, repo := range util.SortedKeys(c.look.repos) {
		if err := c.repo(repo, c.look.repos[repo]); err != nil {
			return err
		}
	}
	c.links = true
	for _, name := range util.SortedKeys(c.look.reports) {
		if state := c.look.reports[name]; state != noCopy && c.k.have[[2]string{name, state}] == "" {
			said := len(c.left)
			now, fits, err := c.put(name, false)
			for try := 0; now == "" && fits && err == nil; try++ { // another ajx can write it anew just now
				st, gone := os.Lstat(c.look.Folder + "/" + name)
				if gone != nil || fileState(st) == state {
					break
				} else if c.left = c.left[:said]; try == 5 {
					delete(c.look.reports, name) // that one sees to it
					break
				}
				time.Sleep(5 * time.Millisecond)
				state = fileState(st)
				now, fits, err = c.put(name, false)
			}
			if c.look.reports[name] == "" {
				continue
			}
			if err != nil {
				return err
			} else if !fits {
				c.left = append(c.left, sized{stateSize(state), name, state})
			}
			if c.look.reports[name] = util.OrStr(now, noCopy); now == "" && !lexistsThere(c.look.Folder+"/"+name) {
				delete(c.look.reports, name)
			}
		}
	}
	if len(c.marks) == 0 {
		return nil
	}
	return cmp.Or(util.WriteJSON(c.dir+"/"+folderFile, M{"dev": c.look.Dev, "ino": c.look.Ino, "born": c.look.Born}), writeRecords(c.dir+"/marks", []any{1, encoded(c.look.Folder), len(c.marks)}, c.marks)) // last: only now it counts
}

// databases sees to it that the files of a database are of one moment: none changed between the first copy and the last.
func (c *keptCopy) databases(skip func(string) bool) error {
	marks, head := c.look.marks, func(name string) string { return headOf(c.look.Folder + "/" + name) }
	bases := databasesIn(marks, head)
	for _, base := range util.SortedKeys(bases) {
		if bases[base] != base || skip(base) {
			continue
		}
		dir := strings.TrimSuffix(base, filepath.Base(base))
		for begun, try := time.Now(), 0; ; try++ {
			if c.stopped() {
				return util.ErrInterrupted
			}
			now, of := map[string]string{}, map[string]string{}
			entries, _ := os.ReadDir(c.look.Folder + "/" + dir)
			for _, e := range entries {
				if st, err := e.Info(); err == nil && st.Mode().IsRegular() {
					now[dir+e.Name()] = fileState(st)
				}
			}
			for name, first := range databasesIn(now, head) {
				if first == base {
					of[name] = now[name]
				}
			}
			if now[base] != "" { // alone, when its program ended just now
				of[base] = now[base]
			}
			for name, first := range bases {
				if first == base && now[name] == "" {
					delete(marks, name) // gone since the look
				}
			}
			whole, size := true, int64(0)
			for name, state := range of {
				whole = whole && (holdsNothing(name) || marks[name] == state && c.k.have[[2]string{name, state}] != "")
				size += stateSize(state)
			}
			for name, state := range of { // a disk counts times in steps: what was written again within one step, only the bytes tell
				if whole && !holdsNothing(name) && writtenAt(state).After(c.began.Add(-2*diskStep)) {
					time.Sleep(stepLeft(writtenAt(state)))
					for name, state := range of {
						st, err := os.Lstat(c.look.Folder + "/" + name)
						whole = whole && (holdsNothing(name) || keptSame(c.k.have[[2]string{name, state}], c.look.Folder+"/"+name) && err == nil && fileState(st) == state)
					}
					break
				}
			}
			if whole {
				c.left = slices.DeleteFunc(c.left, func(one sized) bool { return of[one.name] != "" })
				break
			}
			last := try > 3 && time.Since(begun) > time.Second
			for name := range of {
				pair := [2]string{name, contentState(marks[name])}
				if at := slices.Index(c.marks, pair); at >= 0 {
					_ = os.Remove(c.k.have[pair])
					c.marks = slices.Delete(c.marks, at, at+1)
				}
				if delete(c.k.have, pair); last {
					continue
				}
				if state, _, err := c.put(name, false); err != nil {
					return err
				} else if state != "" {
					marks[name] = state
				}
			}
			if last {
				c.left = append(slices.DeleteFunc(c.left, func(one sized) bool { return of[one.name] != "" }), sized{size: size, name: base})
				break
			}
		}
	}
	return nil
}

// madeAgain are folders whose maker says that it makes them again: an install, a virtual environment, a cache.
func (c *keptCopy) madeAgain() map[string]bool {
	made := map[string]bool{}
	for name := range c.look.marks {
		switch dir, base := filepath.Dir(name), filepath.Base(name); {
		case filepath.Base(dir) == "node_modules" && slices.Contains(installRecords, base):
			made[dir] = true
		case base == "pyvenv.cfg":
			for at := range c.look.marks {
				if strings.HasSuffix(at, "/site-packages") && filepath.Dir(filepath.Dir(filepath.Dir(at))) == dir {
					made[at] = true
				}
			}
		case base == "CACHEDIR.TAG" && dir != ".":
			if f, err := os.Open(filepath.Join(c.look.Folder, name)); err == nil {
				head := make([]byte, len(cacheTag))
				n, _ := io.ReadFull(f, head)
				made[dir] = string(head[:n]) == cacheTag
				f.Close()
			}
		}
	}
	return made
}

// repo keeps a repository whole or not at all. Its objects come last: what names one is never newer than they are.
func (c *keptCopy) repo(repo string, files map[string]string) error {
	begun, names := len(c.marks), util.SortedKeys(files)
	slices.SortStableFunc(names, func(a, b string) int {
		return strings.Compare(fmt.Sprint(strings.Contains(a, "/objects/")), fmt.Sprint(strings.Contains(b, "/objects/")))
	})
	for _, name := range names {
		if files[name][0] != 'f' || c.k.have[[2]string{name, files[name]}] != "" {
			continue
		}
		now, fits, err := c.put(name, false)
		if err != nil {
			return err
		}
		if !fits {
			for _, pair := range c.marks[begun:] {
				_ = os.Remove(c.k.have[pair])
				delete(c.k.have, pair)
			}
			c.marks = c.marks[:begun]
			size := int64(0)
			for _, state := range files {
				size += stateSize(state)
			}
			c.left = append(c.left, sized{size: size, name: repo})
			for name, state := range files { // what of it is gone later is said
				if state[0] != 'd' {
					files[name] = noCopy
				}
			}
			return nil
		}
		if now != "" {
			files[name] = now
		}
	}
	return nil
}

// put gives the state of what was copied, or ""; fits is false when it is too large.
func (c *keptCopy) put(name string, link bool) (state string, fits bool, err error) {
	if c.stopped() {
		return "", true, util.ErrInterrupted
	}
	if c.dir == "" {
		dir := c.k.dir + "/all-" + randomName()
		if err := os.Mkdir(dir, 0o700); err != nil {
			return "", true, err
		}
		c.dir = dir
	}
	source, target := c.look.Folder+"/"+name, c.dir+"/f/"+name
	if link {
		source = Resolve(source)
	}
	err = os.MkdirAll(filepath.Dir(target), 0o700)
	for try := 0; try < 2 && err == nil; try++ {
		if state, fits, err = c.once(source, target); state != "" || !fits {
			break
		}
	}
	if state != "" {
		pair := [2]string{name, state}
		c.marks = append(c.marks, pair)
		c.k.have[pair] = target
		return state, true, nil
	}
	if fits || err != nil {
		_ = os.Remove(target)
	}
	if util.Interrupted(err) || errors.Is(err, syscall.ENOSPC) || errors.Is(err, syscall.EDQUOT) || errors.Is(err, syscall.EROFS) {
		return "", true, err
	}
	if !fits && err == nil {
		return "", false, nil
	}
	if st, err := os.Lstat(source); err == nil { // closed to this person, or written all the time
		c.left = append(c.left, sized{size: st.Size(), name: name})
	} else if !link {
		delete(c.look.marks, name) // gone since the look, so no command of the trial took it
	}
	return "", true, nil
}

// once copies a file one time; no state when it was written meanwhile.
func (c *keptCopy) once(source, target string) (string, bool, error) {
	in, err := os.OpenFile(source, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return "", true, err
	}
	defer in.Close()
	st, err := in.Stat()
	if err != nil {
		return "", true, err
	}
	if !st.Mode().IsRegular() {
		return "", true, fs.ErrInvalid
	}
	device := uint64(0)
	if own, ok := st.Sys().(*syscall.Stat_t); ok {
		device = uint64(own.Dev)
	}
	cloned := false
	if !c.k.noClone[device] {
		err := cloneFile(in, source, target)
		cloned, c.k.noClone[device] = err == nil, errors.Is(err, errNoClone)
	}
	if !cloned && c.links && os.Link(source, target) == nil {
		cloned = true
		if st, err = in.Stat(); err != nil {
			return "", true, err
		}
	}
	if !cloned {
		if c.copied+st.Size() > c.room {
			return "", false, nil
		}
		if err := c.bytes(in, target, st.Size()); err != nil {
			return "", true, err
		}
		c.copied += st.Size()
	}
	after, err := in.Stat()
	if err != nil {
		return "", true, err
	}
	if kept, err := os.Lstat(target); err != nil || kept.Size() != st.Size() || fileState(after) != fileState(st) {
		return "", true, os.Remove(target) // it was written just now
	}
	return fileState(st), true, takeAttributes(target, st)
}

// bytes takes no more than size: a file can grow all the time.
func (c *keptCopy) bytes(in *os.File, target string, size int64) error {
	out, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	defer out.Close()
	for from := io.LimitReader(in, size); err == nil; {
		if c.stopped() {
			return util.ErrInterrupted
		}
		_, err = io.CopyN(out, from, 1<<26)
	}
	if err == io.EOF {
		return out.Close()
	}
	return err
}

// takeAttributes sets only what differs: a clone of APFS has most of it, and each call costs there.
func takeAttributes(path string, st fs.FileInfo) error {
	mine, err := os.Lstat(path)
	if err != nil {
		return err
	}
	mode, differs := uint32(st.Mode().Perm()), true
	if want, ok := st.Sys().(*syscall.Stat_t); ok {
		mode = uint32(want.Mode) & 0o7777
		if own, ok := mine.Sys().(*syscall.Stat_t); ok {
			differs = uint32(own.Mode)&0o7777 != mode
			if own.Uid != want.Uid || own.Gid != want.Gid {
				_, differs = os.Chown(path, int(want.Uid), int(want.Gid)), true
			}
		}
	}
	if differs {
		if err := syscall.Chmod(path, mode); err != nil {
			return err
		}
	}
	if mine.ModTime().Equal(st.ModTime()) {
		return nil
	}
	return os.Chtimes(path, time.Time{}, st.ModTime())
}

// noCopy stands for the state of what ajx keeps no copy of.
const noCopy = "-"

type lostItem struct {
	name, kind, value string // kind: f, l or d; value: the copy, or where a link leads
}

// lostFiles is what an attempt changed or removed, by the place where it lies for real: a folder, and the name in it.
type lostFiles struct {
	k           *Kept
	before, now *ProjectFiles
	repos       map[string]string // what ajx has copies of
	inRepos     map[string]string // all
	gitRepos    map[string]bool
	noRepo      map[string]bool // repositories without a copy
	refs        []lostRef
	missing     []string
	items       map[[2]string]lostItem
	bases       map[string]string // the files of databases
	pages       map[string]bool   // of reports, in which the person wrote
}

// place: behind a link that leads out it is another folder than the project's.
func (l *lostFiles) place(name string) [2]string {
	if name[0] == '/' { // the repository of a worktree or a submodule
		return [2]string{filepath.Dir(name), filepath.Base(name)}
	}
	for i := len(name) - 1; i > 0; i-- {
		if real := l.before.real[name[:i]]; name[i] == '/' && real != "" {
			return [2]string{real, name[i+1:]}
		}
	}
	return [2]string{l.before.Folder, name}
}

func (l *lostFiles) add(at [2]string, item lostItem) {
	if _, there := l.items[at]; !there {
		l.items[at] = item
	}
}

func (l *lostFiles) file(name, state string, at [2]string) {
	if kept := l.k.have[[2]string{name, state}]; lexistsThere(kept) { // a command of the trial can have removed it
		l.add(at, lostItem{name, "f", kept})
	} else {
		l.missing = append(l.missing, name)
	}
}

func (l *lostFiles) there(name string) bool {
	at := l.place(name)
	return lexistsThere(at[0] + "/" + at[1])
}

// beside is what is gone from a repository of git that is there, and that git does not remove by itself: a name that says it,
// and its files. Also of one inside another, as a submodule's, or the entry of a worktree. What one is, its content tells.
func (l *lostFiles) beside() map[string][]string {
	gone, lost := map[string][]string{}, map[string]bool{}
	below := func(dir string) (names []string) {
		for name := range l.inRepos {
			if name == dir || strings.HasPrefix(name, dir+"/") {
				names = append(names, name)
			}
		}
		return names
	}
	above := func(name, last string) string {
		for name = filepath.Dir(name); name != "." && name != "/"; name = filepath.Dir(name) {
			if l.gitRepos[name] || name == last {
				return name
			}
		}
		return ""
	}
	for repo := range l.gitRepos {
		parts := repoParts[".git"]
		if l.inRepos[repo+"/commondir"] != "" {
			parts = []string{"HEAD"}
		}
		outer := above(repo, repoOf(repo)) // one of Jujutsu holds one of git
		if slices.ContainsFunc(parts, func(part string) bool { return !l.there(repo + "/" + part) }) && (l.there(repo) || outer != "" && l.there(outer) && l.misses(repo)) {
			gone[repo] = below(repo)
		}
	}
	for name, state := range l.inRepos {
		if state[0] == 'd' || l.before.marks[name] != "" || name[0] == '/' {
			continue
		}
		repo := above(name, "")
		if repo == "" || gone[repo] != nil || goesByItself.MatchString(name[len(repo):]) || l.there(name) || !l.there(repo) {
			continue
		}
		top, _, _ := strings.Cut(name[len(repo)+1:], "/")
		if top = repo + "/" + top; l.there(top) || l.before.marks[top] != "" {
			gone[name] = []string{name}
		} else {
			lost[top] = true
		}
	}
	for top := range lost {
		gone[top] = below(top)
	}
	for _, dir := range append(slices.Clone(l.before.missing), l.now.missing...) { // could not be read
		maps.DeleteFunc(gone, func(name string, _ []string) bool { return dir == "." || strings.HasPrefix(name, dir+"/") })
	}
	return gone
}

// misses: the entry of a worktree is of no use when that was removed too, as `git worktree remove` does, and it was not in the
// project's folder; but a submodule of it has its commits there.
func (l *lostFiles) misses(repo string) bool {
	for other := range l.gitRepos {
		if strings.HasPrefix(other, repo+"/") {
			return true
		}
	}
	state := l.repos[repo+"/gitdir"]
	gitdir, entry := l.k.have[[2]string{repo + "/gitdir", state}], l.before.Folder+"/"+repo
	at := worktreeOf(gitdir, entry)
	rel, inside := strings.CutPrefix(at, l.before.Folder+"/")
	return ofWorktree(gitdir, entry) || !lexistsThere(at) && inside && l.before.marks[rel] != ""
}

func (l *lostFiles) find() {
	marks, torn, databases := l.before.marks, map[string]bool{}, map[string]bool{}
	files := maps.Clone(marks)
	for name, mark := range l.now.marks {
		if marks[name] == "" && stateSize(mark) > 0 {
			files[name] = mark
		}
	}
	bases := databasesIn(files, func(name string) string {
		return headOf(util.OrStr(l.k.have[[2]string{name, marks[name]}], l.before.Folder+"/"+name))
	})
	l.bases, l.pages = bases, map[string]bool{}
	changed := func(name, state string, at [2]string) {
		if st, err := os.Lstat(at[0] + "/" + at[1]); err == nil {
			if copied := l.k.have[[2]string{name, state}]; fileState(st) == state || linkedOnly(state, fileState(st)) && (copied == "" || keptSame(copied, at[0]+"/"+at[1])) {
				return // only the way to it is another one, or it got another name
			}
		}
		if base := bases[name]; base == "" {
			l.file(name, state, at)
		} else if !holdsNothing(name) && !(isIdle(l.k.have[[2]string{name, state}]) && isIdle(at[0]+"/"+at[1])) {
			databases[base] = true
		}
	}
	filled := map[string]bool{}
	for name := range marks {
		if !quietFiles.MatchString(name) {
			filled[filepath.Dir(name)] = true
		}
	}
	for _, name := range l.now.lost {
		was, now := marks[name], l.now.marks[name]
		switch state := l.repos[name]; {
		case was[0] == 'f' || was[0] == 'g' && state != "":
			changed(name, util.OrStr(state, was), l.place(name))
		case was[0] == 'g':
			if at := l.place(name); !lexistsThere(at[0] + "/" + at[1]) { // a link led there, and only that is gone
				l.missing = append(l.missing, name)
			}
		case was[0] == 'd' && now != "" && now[0] != 'd': // what is found below it now is another folder's
			for below, mark := range marks {
				if strings.HasPrefix(below, name+"/") && mark[0] == 'f' {
					changed(below, mark, l.place(below))
				} else if strings.HasPrefix(below, name+"/") && mark == "x" {
					torn[filepath.Dir(below)] = true
				}
			}
		case was[0] == 'l':
			if now == "" || now[0] != 'l' || linkText(now) != linkText(was) {
				l.add(l.place(name), lostItem{name, "l", linkText(was)})
			}
			if state := contentState(was); state != "" {
				dir, base := filepath.Split(l.before.real[name])
				changed(name, state, [2]string{filepath.Clean(dir), base})
			}
		case now == "" && was[0] == 'x':
			torn[filepath.Dir(name)] = true
		case now == "" && was[0] == 'd' && !filled[name]: // else what was in it brings it back, or has no copy
			l.add(l.place(name), lostItem{name, "d", ""})
		}
	}
	for name, base := range bases { // what a server of the trial wrote to a database is in a new file beside it at first
		databases[base] = databases[base] || marks[name] == "" && !holdsNothing(name) && !isIdle(l.before.Folder+"/"+name)
	}
	for name, base := range bases { // all of it
		if databases[base] && marks[name] != "" {
			l.file(name, marks[name], l.place(name))
		}
	}
	for name, state := range l.repos { // git writes an object once: other bytes in it are damage
		if state[0] != 'f' {
			continue
		}
		if once := writtenOnce.FindStringIndex(name); once != nil && !torn[name[:once[0]]] {
			at, copied := l.place(name), l.k.have[[2]string{name, state}]
			st, err := os.Lstat(at[0] + "/" + at[1])
			torn[name[:once[0]]] = err == nil && copied != "" && fileState(st) != state && !keptSame(copied, at[0]+"/"+at[1])
		}
	}
	l.now.Lacks = l.k.commitsGone(l.before, l.now)
	for _, repo := range l.now.Lacks {
		torn[repo] = true
	}
	beside := l.beside()
	for repo := range beside {
		if torn[repo] = true; marks[repo+"/HEAD"] != "" {
			continue // Since names it
		} else if l.there(repo) {
			l.now.Beside = append(l.now.Beside, ProjectName(repo)+" (changed)")
		} else {
			l.now.Beside = append(l.now.Beside, ProjectName(repo)+" (gone)")
		}
	}
	for name, state := range l.inRepos {
		if name[0] == '/' && !lexistsThere(name) {
			name = strings.TrimPrefix(name, l.before.Folder+"/")
			l.missing, l.now.Beside = append(l.missing, name), append(l.now.Beside, ProjectName(name)+" (gone)")
		} else if state[0] == 'f' && neverGoes.MatchString(name) && !l.there(name) {
			torn[repoOf(name)] = true
		}
	}
	for repo, is := range torn { // all of it, too
		if !is {
			continue
		}
		whole := false
		names := beside[repo]
		if names == nil {
			names = slices.Collect(maps.Keys(l.repos))
		}
		if beside[repo] != nil && !slices.ContainsFunc(names, func(name string) bool { return l.repos[name] != "" && l.repos[name][0] != 'd' }) {
			names = nil // without a copy
		}
		for _, name := range names {
			state := l.repos[name]
			if state == "" || beside[repo] == nil && !strings.HasPrefix(name, repo+"/") {
				continue
			}
			if whole = whole || state[0] != 'd'; state[0] != 'f' {
				l.add(l.place(name), lostItem{name, state[:1], state[2:]})
			} else {
				l.file(name, state, l.place(name))
			}
		}
		there := beside[repo] == nil // then only the link that led to it is gone
		for name, mark := range marks {
			there = there && (mark != "x" || filepath.Dir(name) != repo || l.there(name))
		}
		if !whole && (!there || slices.Contains(l.now.Lacks, repo)) {
			l.missing, l.noRepo[repo] = append(l.missing, repo), beside[repo] == nil || l.gitRepos[repo]
		}
	}
	l.findRefs(torn)
	for name, state := range l.before.reports {
		if at, copied := l.place(name), l.k.have[[2]string{name, state}]; copied != "" && l.there(name) && !noMark.MatchString(name) && editedSince(copied, at[0]+"/"+at[1]) && !l.wentOn(name) {
			l.file(name, state, at)
			l.pages[name] = true
			l.now.Beside = append(l.now.Beside, ProjectName(name)+" (changed)")
			continue
		}
		if l.there(name) || slices.ContainsFunc(append(slices.Clone(l.before.missing), l.now.missing...), func(dir string) bool { return dir == "." || inside(name, dir) }) {
			continue
		} else if state == noCopy {
			if l.wentOn(name) {
				continue
			}
			l.missing = append(l.missing, name)
		} else {
			l.file(name, state, l.place(name))
		}
		for up := filepath.Dir(name); up != "." && !l.there(up) && !l.comesAgain(up); up = filepath.Dir(up) {
			name = up
		}
		l.now.Beside = append(l.now.Beside, ProjectName(name)+" (gone)")
	}
	all := map[string]bool{}
	for _, name := range l.missing {
		all[name] = true
	}
	l.missing = slices.DeleteFunc(util.SortedKeys(all), func(name string) bool { // what is in a folder that is missing itself says nothing
		for dir := filepath.Dir(name); dir != "." && dir != "/"; dir = filepath.Dir(dir) {
			if all[dir] {
				return true
			}
		}
		return false
	})
}

// databasesIn gives each file that is only a part of a database, and that database: SQLite and DuckDB keep what they wrote last
// in files beside it that they name after it (x.db, x.db-wal), and LevelDB makes one of a whole folder, which its CURRENT
// stands for. What a file is, its first bytes tell; a copy that a person keeps beside it (x.db.gz) is a file of its own.
func databasesIn(marks map[string]string, head func(name string) string) map[string]string {
	of, folders := map[string]string{}, map[string]string{}
	for name, mark := range marks {
		if filepath.Base(name) == "CURRENT" && mark[0] == 'f' && strings.HasPrefix(head(name), "MANIFEST-") {
			folders[filepath.Dir(name)] = name
		}
	}
	for name, mark := range marks {
		if mark[0] != 'f' {
			continue
		} else if first := folders[filepath.Dir(name)]; first != "" && inLevelDB.MatchString(filepath.Base(name)) {
			of[name] = first
			continue
		}
		if base := besideIt.ReplaceAllString(name, ""); base != name && strings.HasPrefix(marks[base], "f ") && isDatabase(head(base)) {
			if own := head(name); own == "" || strings.HasPrefix(own, hotJournal) || strings.Contains(own, "\x00") && !isDatabase(own) { // an open server's log is empty at first
				of[name], of[base] = base, base
			}
		}
	}
	return of
}

// hotJournal begins a journal of SQLite; one that it is done with, it keeps with zeros there.
const hotJournal = "\xd9\xd5\x05\xf9\x20\xa1\x63\xd7"

// isIdle: a journal of SQLite that it is done with.
func isIdle(path string) bool {
	return strings.HasSuffix(path, "-journal") && !strings.HasPrefix(headOf(path), hotJournal)
}

func isDatabase(head string) bool {
	return strings.HasPrefix(head, "SQLite format 3\x00") || len(head) > 12 && head[8:12] == "DUCK"
}

// holdsNothing: a program that only reads a database writes there too, and what it says can be made again.
func holdsNothing(name string) bool {
	return strings.HasSuffix(name, "-shm") || slices.Contains([]string{"LOG", "LOG.old", "LOCK"}, filepath.Base(name))
}

// withoutCopy is what is gone and has no copy: the outermost folder that is gone with nothing kept in it, or a file; and how
// many files; 0: a repository.
func (l *lostFiles) withoutCopy() map[string]int {
	holds, lost, count := map[string]bool{}, map[string]int{}, map[string]int{}
	for _, item := range l.items {
		for dir := filepath.Dir(item.name); dir != "." && dir != "/"; dir = filepath.Dir(dir) {
			holds[dir] = true
		}
	}
	for _, name := range l.missing {
		if at := l.place(name); l.noRepo[name] {
			if !isWhole(at[0] + "/" + at[1]) {
				count[name] = 0
			}
		} else if !l.there(name) {
			lost[name] = 1
		}
	}
	for _, name := range l.now.quietGone {
		for other, mark := range l.before.marks {
			if mark[0] == 'f' && strings.HasPrefix(other, name+"/") {
				lost[name]++
			}
		}
	}
	for name, files := range lost {
		for up := filepath.Dir(name); name[0] != '/' && up != "." && !holds[up] && !l.there(up) && !l.comesAgain(up); up = filepath.Dir(up) {
			name = up
		}
		count[name] += files
	}
	return count
}

func (l *lostFiles) write(attempt string) (folder string, err error) {
	folder = l.k.dir + "/runs/" + attempt + "-" + randomName()
	tmp := folder + ".tmp"
	if err := os.Mkdir(tmp, 0o700); err != nil {
		return "", err
	}
	defer func() {
		if err != nil {
			dropKept(tmp)
		}
	}()
	var roots []string
	var list []any
	var copied [][2]string      // a copy that is missing later is not taken for one that was never made
	made := map[string]string{} // a folder here -> the mark of the one that it stands for
	places := slices.Collect(maps.Keys(l.items))
	slices.SortFunc(places, func(a, b [2]string) int { return strings.Compare(a[0]+"/"+a[1], b[0]+"/"+b[1]) })
	for _, at := range places {
		item, root, rel := l.items[at], at[0], at[1]
		if !slices.Contains(roots, root) {
			roots, list = append(roots, root), append(list, encoded(root))
		}
		top, parent := fmt.Sprintf("%s/%d", tmp, slices.Index(roots, root)), rel
		if item.kind != "d" {
			parent = filepath.Dir(rel)
		}
		if err := os.MkdirAll(filepath.Join(top, parent), 0o700); err != nil {
			return "", err
		}
		for ; parent != "."; parent = filepath.Dir(parent) {
			name := item.name[:max(0, len(item.name)-len(rel))] + parent
			if made[top+"/"+parent] = util.OrStr(l.repos[name], l.before.marks[name]); made[top+"/"+parent] == "" && l.before.reports[item.name] != "" {
				made[top+"/"+parent] = "d 700" // a workspace can be closed to others
			}
		}
		if root == l.before.Folder {
			made[top] = l.before.marks["."]
		}
		switch item.kind {
		case "f":
			if os.Link(item.value, top+"/"+rel) != nil { // a disk without a second name for a file
				err = copyKept(item.value, top+"/"+rel)
			}
		case "l":
			err = os.Symlink(item.value, top+"/"+rel)
		}
		if err != nil {
			return "", err
		}
		mark := copyMark(top + "/" + rel)
		if item.kind == "f" && l.bases[item.name] != "" && !holdsNothing(item.name) {
			mark = "b" + mark[1:] // its database is not whole without it
		}
		if item.kind == "f" && l.before.reports[item.name] != "" && !l.pages[item.name] {
			mark = "k" + mark[1:] // ajx itself can write it anew
		}
		copied = append(copied, [2]string{(top + "/" + rel)[len(tmp)+1:], mark})
	}
	for _, one := range l.refs {
		at := l.place(one.repo)
		if !slices.Contains(roots, at[0]) {
			roots, list = append(roots, at[0]), append(list, encoded(at[0]))
			if err := os.Mkdir(fmt.Sprintf("%s/%d", tmp, len(roots)-1), 0o700); err != nil {
				return "", err
			}
		}
		copied = append(copied, [2]string{fmt.Sprintf("%d/%s/%s", slices.Index(roots, at[0]), at[1], one.ref), "c " + one.id + " " + one.ref + " " + l.keepCommits(tmp, one.repo) + " " + encoded(one.top) + "\n" + one.text})
	}
	for name := range l.gitRepos { // what of it lies here goes only into it
		at := l.place(name)
		if i := slices.Index(roots, at[0]); i >= 0 && lexistsThere(fmt.Sprintf("%s/%d/%s", tmp, i, at[1])) {
			copied = append(copied, [2]string{fmt.Sprintf("%d/%s", i, at[1]), "r"})
		}
	}
	without := l.withoutCopy()
	for _, name := range util.SortedKeys(without) { // an ajx put-back says it too
		at := l.place(name)
		if !slices.Contains(roots, at[0]) {
			roots, list = append(roots, at[0]), append(list, encoded(at[0]))
		}
		copied = append(copied, [2]string{fmt.Sprintf("%d/%s", slices.Index(roots, at[0]), at[1]), fmt.Sprintf("%s %d", noCopy, without[name])})
	}
	for path, mark := range made {
		mode := uint64(0o755)
		if strings.HasPrefix(mark, "d ") {
			mode, _ = strconv.ParseUint(mark[2:], 8, 32)
		}
		if err := syscall.Chmod(path, uint32(mode)|0o700); err != nil { // ajx has to read it
			return "", err
		}
	}
	head := []any{1, l.before.At, list, encoded(l.before.Folder)}
	if !isDir(l.before.Folder) {
		head[0] = 2 // the folder itself was gone: it is made again
	}
	if err := cmp.Or(writeRecords(tmp+"/names", append(slices.Clone(head), len(copied)), copied), util.WriteJSON(tmp+"/to", head), util.WriteJSON(tmp+"/"+folderFile, M{"dev": l.before.Dev, "ino": l.before.Ino, "born": l.before.Born})); err != nil {
		return "", err
	}
	return folder, os.Rename(tmp, folder)
}

func copyKept(source, target string) error {
	in, err := os.Open(source)
	if err != nil {
		return err
	}
	defer in.Close()
	st, err := in.Stat()
	if err == nil && cloneFile(in, source, target) != nil {
		err = (&keptCopy{stopped: func() bool { return false }}).bytes(in, target, st.Size())
	}
	if err == nil {
		err = takeAttributes(target, st)
	}
	return err
}

// repoParts: what each kind of repository cannot do without. The first of them is in the store only with all the rest.
var (
	repoParts = map[string][]string{".git": {"objects", "HEAD", "refs"}, ".hg": {"store"}, ".svn": {"wc.db"}, ".jj": {"repo"}}
	repoPath  = regexp.MustCompile(`(?s)^(?:.*?/)?\.(?:git|hg|svn|jj)(?:/|$)`)
)

func partOfRepo(name string) int {
	if repo := repoOf(name); repo == "" || repo == name {
		return 0
	}
	return 1
}

// repoOf is the outermost repository that a name lies in, or "".
func repoOf(name string) string { return strings.TrimSuffix(repoPath.FindString(name), "/") }

// isRepo: a repository of git, or the entry of a worktree in one.
func isRepo(path string) bool {
	return lexistsThere(path+"/HEAD") && (lexistsThere(path+"/commondir") || lexistsThere(path+"/objects") && lexistsThere(path+"/refs"))
}

// worktreeOf is the file .git of the worktree that this file of its entry names, "" for none.
func worktreeOf(gitdir, entry string) string {
	text := ""
	if gitdir != "" {
		text = strings.TrimRight(smallText(gitdir), "\n")
	}
	if text == "" {
		return ""
	} else if filepath.IsAbs(text) {
		return filepath.Clean(text)
	}
	return filepath.Join(entry, text)
}

// repositoryNamed is the folder that a file .git names as its repository, "" for none.
func repositoryNamed(place string) string {
	found := namesRepo.FindStringSubmatch(smallText(place))
	if found == nil {
		return ""
	}
	if filepath.IsAbs(found[1]) {
		return filepath.Clean(found[1])
	}
	return filepath.Join(filepath.Dir(place), found[1])
}

// ofWorktree: a worktree still names this entry as its repository, or that cannot be told: at its place can be another one now.
func ofWorktree(gitdir, entry string) bool {
	at := worktreeOf(gitdir, entry)
	return at == "" || repositoryNamed(at) == entry
}

func isWhole(path string) bool {
	if parts := repoParts[filepath.Base(path)]; parts != nil {
		return !slices.ContainsFunc(parts, func(part string) bool { return !lexistsThere(path + "/" + part) })
	}
	return isRepo(path)
}

// gitReposIn are the repositories of git and the entries of worktrees among the files of repositories.
func gitReposIn(names map[string]string) map[string]bool {
	repos := map[string]bool{}
	for name := range names {
		if repo, is := strings.CutSuffix(name, "/HEAD"); is && (names[repo+"/commondir"] != "" || names[repo+"/objects"] != "" && names[repo+"/refs"] != "") {
			repos[repo] = true
		}
	}
	return repos
}

// repoBack: the repository at the place has each file, or the same commits, and what git does not remove by itself.
func repoBack(kept, place string, strict bool) bool {
	packed, refs, git := false, []string{}, isRepo(kept)
	err := filepath.WalkDir(kept, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel := path[len(kept):]
		there := lexistsThere(place + rel)
		if rel != "" && d.IsDir() && isRepo(path) {
			if there && !repoBack(path, place+rel, strict) {
				return fs.ErrNotExist
			} else if !there && (strict || ofWorktree(path+"/gitdir", place+rel)) { // else it went with its worktree
				return fs.ErrNotExist
			}
			return filepath.SkipDir
		}
		if !there {
			if strict || slices.Contains([]string{"", "/objects", "/refs", "/store", "/repo"}, rel) || !d.IsDir() && (git && !goesByItself.MatchString(rel) || !git && neverGoes.MatchString(path)) {
				return fs.ErrNotExist
			}
		} else if (strict || writtenOnce.MatchString(rel)) && !keptSame(path, place+rel) {
			return fs.ErrNotExist
		}
		if packed = packed || !there; refFiles.MatchString(rel) {
			refs = append(refs, path)
		}
		return nil
	})
	return err == nil && (!packed || !git || !lacksCommits(place, refs))
}

// keptUnit is what comes back, or is named, as one. kind: f a file, l a link, d an empty folder, r a whole repository, p a part
// of one, b a database with the files beside it. root: the folder it was in, top: what stands for that in the store.
type keptUnit struct {
	kept, kind, root, top string
	repo                  string            // the one that it is a part of
	report                bool              // of another trial: what stands there now is as good
	ref, text, own        string            // of a commit, c, which kept names: its branch, tag or stash, the text of a stash, a repository of ajx's with it
	files                 string            // of a stash: the folder of the repository's files
	told                  time.Time         // and when ajx saw that it is gone
	parts                 map[string]string // of a database: each file in its place, and its copy; "": there was none
}

// copyMark is enough to know a copy again that the person moved to its place.
func copyMark(path string) string {
	st, err := os.Lstat(path)
	if err != nil {
		return ""
	} else if st.IsDir() {
		return "d"
	} else if st.Mode()&os.ModeSymlink != 0 {
		text, _ := os.Readlink(path)
		return "l " + text
	}
	return fmt.Sprintf("f %d %d", st.Size(), st.ModTime().UnixNano())
}

// missingOf names those that the person did not move to their places.
func missingOf(away map[string]string) (names []string) {
	for _, place := range util.SortedKeys(away) {
		if mark := copyMark(place); away[place][:1] != noCopy && mark != away[place] && "b"+strings.TrimPrefix(mark, "f") != away[place] && (away[place][:1] != "k" || mark == "") {
			names = append(names, ProjectName(place))
		}
	}
	return names
}

// neverOf names what is gone and never had a copy, and gives each the number of its files.
func neverOf(away map[string]string, project string) map[string]string {
	gone := map[string]string{}
	for place, mark := range away {
		if there := lexistsThere(place); mark[:1] != noCopy || there && (mark[2:] != "0" || isWhole(place)) {
			continue
		}
		name := ProjectName(strings.TrimPrefix(place, project+"/"))
		if gone[name] = name; mark[2:] > "1" {
			gone[name] = name + " (" + mark[2:] + " files)"
		}
	}
	return gone
}

// keptHead: a number, when, the folders that the copies are from, and the project. It is written twice.
func keptHead(folder string) []any {
	if head := readList(folder + "/to"); len(head) > 2 {
		return head
	}
	if head, _, err := readRecords(folder + "/names"); err == nil && len(head) > 4 {
		return head[:4]
	}
	return nil
}

// readKept is what an attempt lost, by the place where it lay. away: what was copied, but is not in the store any more, by its
// place, and what it was; nil when an older ajx wrote no list of it, or that is damaged. moved: where that very project stands now, "" for the path of then.
func readKept(folder, moved string) (units map[string]keptUnit, away map[string]string, err error) {
	head := keptHead(folder)
	if head == nil {
		return nil, nil, Errorf("damaged")
	}
	project, top := projectIn(folder)
	list, _ := head[2].([]any)
	today := func(path string) string {
		if rest, in := strings.CutPrefix(path+"/", project+"/"); in && moved != "" {
			return strings.TrimSuffix(moved+"/"+rest, "/")
		}
		return path
	}
	if moved != "" {
		for i := range list {
			if root, ok := storedPath(list, i); ok {
				list[i] = encoded(today(root))
			}
		}
	} else if away := inAnother(folder, project, top); away != "" { // so no reader of copies has to ask
		units, gone, err := readKept(folder, project)
		if err == nil && len(missingOf(gone)) == 0 && !slices.ContainsFunc(util.SortedKeys(units), func(place string) bool { return !units[place].isBack(place, false) }) {
			return units, gone, nil // it has all of them: nobody is to hear of it
		}
		return nil, nil, anotherFolder(away)
	}
	repos, commits, reports := map[string]bool{}, map[string]keptUnit{}, map[string]bool{}
	if _, copied, err := readRecords(folder + "/names"); err == nil {
		away = map[string]string{}
		var told time.Time
		if st, err := os.Stat(folder + "/names"); err == nil {
			told = st.ModTime()
		}
		for _, one := range copied {
			top, rel, _ := strings.Cut(one[0], "/")
			i, _ := strconv.Atoi(top)
			root, ok := storedPath(list, i)
			if !ok {
				return nil, nil, Errorf("damaged")
			} else if strings.HasPrefix(one[1], "c ") {
				first, text, _ := strings.Cut(one[1][2:], "\n")
				words := strings.Split(first+"   ", " ")
				id, ref := words[0], words[1]
				repo := root + "/" + strings.TrimSuffix(rel, "/"+ref)
				if common := filepath.Dir(filepath.Dir(repo)); isStaged(ref) && filepath.Base(filepath.Dir(repo)) == "worktrees" && isRepo(common) { // the entry goes with its worktree, the repository stays
					repo = common
				}
				files, there := storedPath([]any{words[3]}, 0)
				if files = today(files); !there { // an ajx before this one wrote it
					files = filepath.Dir(repo)
				}
				commits[root+"/"+rel] = keptUnit{kept: id, kind: "c", root: root, top: folder + "/" + top, repo: repo, ref: ref, text: text, own: folder + "/" + words[2], files: files, told: told}
			} else if one[1] == "r" {
				repos[root+"/"+rel] = true
			} else if !lexistsThere(folder + "/" + one[0]) {
				away[root+"/"+rel] = one[1]
			}
			reports[root+"/"+rel] = one[1][0] == 'k'
		}
	}
	units = map[string]keptUnit{}
	for i := range list {
		root, ok := storedPath(list, i)
		if !ok {
			return nil, nil, Errorf("damaged")
		}
		top := fmt.Sprintf("%s/%d", folder, i)
		if len(away) > 0 && !lexistsThere(top) {
			continue
		}
		err := filepath.WalkDir(top, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			unit, rel := keptUnit{kept: path, kind: "f", root: root, top: top}, strings.TrimPrefix(path[len(top):], "/")
			repo := repoOf(rel)
			if repo != "" && rel != repo {
				for unit.repo = filepath.Dir(root + "/" + rel); !repos[unit.repo] && unit.repo != root+"/"+repo; {
					unit.repo = filepath.Dir(unit.repo)
				}
			}
			if d.IsDir() && repo != "" && (rel == repo && lexistsThere(path+"/"+repoParts[d.Name()][0]) || isRepo(path)) {
				unit.kind = "r"
				units[root+"/"+rel] = unit
				return filepath.SkipDir
			}
			if d.IsDir() {
				if inner, err := os.ReadDir(path); err != nil || len(inner) > 0 || path == top {
					return err
				}
				unit.kind = "d"
			} else if d.Type()&os.ModeSymlink != 0 {
				unit.kind = "l"
			}
			if repo != "" && rel != repo && (filepath.Base(repo) != ".git" || repoSettings.MatchString(rel)) { // a worktree has a file of that name
				unit.kind = "p"
			}
			unit.report = reports[root+"/"+rel]
			units[root+"/"+rel] = unit
			return nil
		})
		if err != nil {
			return nil, nil, err
		}
	}
	maps.Copy(units, commits)
	files, listed := map[string]string{}, map[string]bool{} // what is kept, and what stands beside its place
	for place, unit := range units {
		if unit.kind == "f" {
			files[place] = "f " + unit.kept
			if dir := filepath.Dir(place); !listed[dir] {
				listed[dir] = true
				entries, _ := os.ReadDir(dir)
				for _, e := range entries {
					if at := dir + "/" + e.Name(); e.Type().IsRegular() && files[at] == "" {
						files[at] = "f " + at
					}
				}
			}
		}
	}
	bases := databasesIn(files, func(place string) string { return headOf(files[place][2:]) })
	for place, unit := range units {
		if unit.kind == "f" && bases[place] == "" && isDatabase(headOf(unit.kept)) {
			bases[place] = place
		}
	}
	databases := map[string]keptUnit{}
	for place, base := range bases {
		unit, kept := units[place]
		database := databases[base]
		if database.parts == nil {
			database = keptUnit{kind: "b", parts: map[string]string{}}
		}
		if kept {
			database.kept, database.root, database.top = unit.kept, unit.root, unit.top
		}
		database.parts[place] = unit.kept
		databases[base] = database
		delete(units, place)
	}
	for base, unit := range databases {
		if unit.kept == "" { // nothing of it was lost
			continue
		} else if filepath.Base(base) == "CURRENT" { // the folder is the database
			base = filepath.Dir(base)
		}
		units[base] = unit
	}
	return units, away, nil
}

// headOf is enough to tell a text from other files.
func headOf(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	head := make([]byte, 4096)
	n, _ := io.ReadFull(f, head)
	return string(head[:n])
}

// isBack: at the place stands what was kept. strict: byte for byte; else a repository only has to have each file, or
// the same commits, and no object with other bytes: a commit or a clean-up of git changes the rest.
func (u keptUnit) isBack(place string, strict bool) bool {
	if u.kind == "c" && isStaged(u.ref) {
		return isRepo(u.repo) && lostRef{id: u.kept, text: u.text}.stands("", u.repo, "--git-dir=.", "--work-tree=.") // its folder can be another one now
	} else if u.kind == "c" {
		return isRepo(u.repo) && len(looseRefs(u.repo, []lostRef{u.lost()})) == 0
	}
	if dir := filepath.Dir(place); Resolve(dir) != dir { // it is seen through a link that came since: another folder's
		return false
	}
	if u.report {
		return lexistsThere(place)
	}
	switch u.kind {
	case "r":
		return repoBack(u.kept, place, strict)
	case "b":
		return !slices.ContainsFunc(slices.Collect(maps.Keys(u.parts)), func(part string) bool {
			a, errA := os.Stat(u.parts[part])
			b, errB := os.Stat(part)
			empty := (errA != nil || a.Size() == 0 || isIdle(u.parts[part])) && (errB != nil || b.Size() == 0 || isIdle(part))
			return !holdsNothing(part) && !empty && !keptSame(u.parts[part], part)
		})
	}
	return keptSame(u.kept, place)
}

func (u keptUnit) lost() lostRef {
	return lostRef{ref: u.ref, id: u.kept, text: u.text, top: u.files, told: u.told}
}

func keptSame(kept, place string) bool {
	a, errA := os.Lstat(kept)
	b, errB := os.Lstat(place)
	if errA != nil || errB != nil || a.Mode().Type() != b.Mode().Type() {
		return false
	}
	if a.Mode()&os.ModeSymlink != 0 {
		to, errA := os.Readlink(kept)
		is, errB := os.Readlink(place)
		return errA == nil && errB == nil && to == is
	}
	return a.IsDir() || a.Mode().IsRegular() && a.Size() == b.Size() && sameBytes(kept, place)
}

var (
	keptBuffers = [2][]byte{make([]byte, 1<<16), make([]byte, 1<<16)}
	keptReads   sync.Mutex
)

func sameBytes(kept, place string) bool { return sameUpTo(kept, place, math.MaxInt64) }

// sameUpTo: the first size bytes of kept are all that is at place.
func sameUpTo(kept, place string, size int64) bool {
	keptReads.Lock()
	defer keptReads.Unlock()
	one, err := os.Open(kept)
	if err != nil {
		return false
	}
	defer one.Close()
	two, err := os.Open(place)
	if err != nil {
		return false
	}
	defer two.Close()
	a, b, first := keptBuffers[0], keptBuffers[1], io.LimitReader(one, size)
	for {
		n, errA := io.ReadFull(first, a)
		m, errB := io.ReadFull(two, b)
		if !bytes.Equal(a[:n], b[:m]) || errA != errB {
			return false
		}
		if errA != nil {
			return errA == io.EOF || errA == io.ErrUnexpectedEOF
		}
	}
}

// comesBack: `ajx put-back` makes it again. Never where something stands now or the way there leads through a link, and never a
// database or a setting of a repository: what stands beside it can be newer.
func (u keptUnit) comesBack(place string, made func(repo string) bool) bool {
	if u.kind == "b" || u.kind == "c" || u.kind == "p" {
		return false
	}
	within := u.repo != "" // what is in it only while it is there, and no branch without its commits
	if within && (!isWhole(u.repo) || filepath.Base(place) == "packed-refs" && lacksCommits(u.repo, []string{u.kept})) {
		return false
	}
	for at := place; ; at = filepath.Dir(at) {
		if st, err := os.Lstat(at); err == nil {
			for up := at; !within && up != u.root && up != "/"; up = filepath.Dir(up) { // a repository of any name
				if !slices.ContainsFunc(repoParts[".git"], func(part string) bool { return !lexistsThere(up + "/" + part) }) && !made(up) {
					return false
				}
			}
			return at != place && st.IsDir() && Resolve(at) == at
		} else if !os.IsNotExist(err) {
			return false
		}
	}
}

// madeFrom: a repository in which nothing stands but what is kept there too, as after a put-back that was stopped half way.
func madeFrom(units map[string]keptUnit) func(repo string) bool {
	asked := map[string]bool{}
	return func(repo string) bool {
		made, known := asked[repo]
		if !known {
			made = filepath.WalkDir(repo, func(path string, d fs.DirEntry, err error) error {
				if unit, kept := units[path]; err == nil && !d.IsDir() && (!kept || !keptSame(unit.kept, path)) {
					return fs.ErrExist
				}
				return err
			}) == nil
			asked[repo] = made
		}
		return made
	}
}

// putBack makes it whole in the store, or beside its place when that is another disk, then moves it there in one step that fails
// when something stands there by then.
func (u keptUnit) putBack(place string) error {
	if err := u.foldersTo(filepath.Dir(place)); err != nil {
		return err
	}
	if u.kind == "l" {
		return bring(u.kept, place)
	}
	move := os.Rename // a folder takes no place but that of an empty one
	if u.kind == "f" {
		move = os.Link
	}
	for _, tmp := range []string{filepath.Dir(filepath.Dir(u.top)) + "/" + randomName() + ".put", filepath.Dir(place) + "/.ajx-put-back-" + randomName()} {
		err := os.Mkdir(tmp, 0o700)
		if err == nil {
			err = bring(u.kept, tmp+"/x")
		}
		if err == nil {
			err = move(tmp+"/x", place)
		}
		_ = util.RemoveOwnTree(tmp)
		if err == nil || lexistsThere(place) || u.kind != "f" && !errors.Is(err, syscall.EXDEV) {
			return err
		}
	}
	return bring(u.kept, place) // a disk without a second name for a file
}

// foldersTo makes the folders on the way, with the modes that they had.
func (u keptUnit) foldersTo(folder string) error {
	if lexistsThere(folder) {
		return nil
	}
	if err := u.foldersTo(filepath.Dir(folder)); err != nil {
		return err
	}
	if err := os.Mkdir(folder, 0o777); err != nil {
		return err
	}
	if rel, err := filepath.Rel(u.root, folder); err == nil && !strings.HasPrefix(rel, "../") && rel != ".." {
		if st, err := os.Stat(filepath.Join(u.top, rel)); err == nil {
			return os.Chmod(folder, st.Mode())
		}
	}
	return nil
}

// bring copies to a place where nothing is.
func bring(from, to string) error {
	st, err := os.Lstat(from)
	if err != nil {
		return err
	}
	if st.Mode()&os.ModeSymlink != 0 {
		text, err := os.Readlink(from)
		if err == nil {
			err = os.Symlink(text, to)
		}
		return err
	}
	if !st.IsDir() {
		if !st.Mode().IsRegular() { // a pipe would wait for ever
			return syscall.ENOTSUP
		}
		return copyKept(from, to)
	}
	entries, err := os.ReadDir(from)
	if err == nil {
		err = os.Mkdir(to, 0o700)
	}
	for _, e := range entries {
		if err == nil {
			err = bring(from+"/"+e.Name(), to+"/"+e.Name())
		}
	}
	if err == nil {
		err = takeAttributes(to, st)
	}
	return err
}

// folderFile lies beside copies of a project and says which folder that was, by its number on the disk: a clone or another project can stand at its path now.
const folderFile = "place.json"

func inoOf(copies string) string { return util.S(util.ReadMap(copies + "/" + folderFile)["ino"]) }

// inAnother is what to say when another folder stands at the path of the project that these copies are of, "" when it is that one, nothing, or not known.
func inAnother(copies, project, top string) string {
	if file := copies + "/" + folderFile; !IsAnother(util.ReadMap(file), project, file) {
		return ""
	}
	return fmt.Sprintf("Another folder stands at `%s` now, not the one that these files came from, so ajx puts nothing into it. %s Or move your project back to that path (and what stands there now aside), and ask `ajx status` again.",
		project, liesIn(copies, top))
}

// IsAnother: another folder stands at the path that the one of this record had then. No record, or nothing there: that is not known.
func IsAnother(then M, project string, written ...string) bool {
	then = util.Copy(then)
	then["path"] = Resolve(project)
	return util.S(then["ino"]) != "" && lexistsThere(project) && !SameFolder(then, project, written...)
}

// liesIn prints no command: ajx lays copies nowhere but back into the very folder that they came from. In another one a database of two times loses
// what was written since, and git can take a file there that it ignored in the project.
func liesIn(copies, top string) string {
	files := ""
	if inner, _ := os.ReadDir(copies + "/" + top); len(inner) > 0 {
		files = " The files of the project are in `" + util.ShellQuote(copies+"/"+top) + "`."
	}
	return "What ajx kept lies in `" + util.ShellQuote(copies) + "`, closed to other users and left out by git." + files +
		" Take from there what you need. Never mix the files of a database or a repository from two times."
}

// projectIn is the project, and the folder in these copies that stands for the project itself.
func projectIn(copies string) (project, top string) {
	head := keptHead(copies)
	if head == nil { // deleted since
		return "", "-"
	}
	list, _ := head[2].([]any)
	project, _ = storedPath(head, 3)
	return project, fmt.Sprint(slices.Index(list, any(encoded(project))))
}

// anotherFolder is the error of readKept for copies that came from another folder than the one that stands there now: it says so to the person.
type anotherFolder string

func (a anotherFolder) Error() string { return string(a) }

// PutBack makes again what is gone, from the folder of an attempt. said is for the person.
func PutBack(folder string) (said string, err error) {
	real := Resolve(folder)
	if filepath.Dir(filepath.Dir(filepath.Dir(real))) != KeptHome() || !lexistsThere(real) {
		return "", Errorf("%s is no folder of an attempt in %s. Type the command as `ajx status` prints it", folder, KeptHome())
	}
	units, away, err := readKept(real, "")
	if _, away := err.(anotherFolder); away {
		return "", err
	} else if err != nil {
		return "", Errorf("%s", cannotRead(real))
	}
	head := keptHead(real)
	project, ok := storedPath(head, 3)
	if ok && !isDir(project) && (util.Int(head[0], 0) != 2 || !isDir(filepath.Dir(project))) {
		_, top := projectIn(real)
		return "", Errorf("%s is not there, so nothing was brought back: ajx cannot tell where your project is now. If it was renamed or moved, move it back to that path, type this command again, and then give it its new name again. %s", project, liesIn(real, top))
	}
	var back, failed []string
	// asked before the first is back: a repository of any name takes nothing more once it is one again
	made := madeFrom(units)
	places := slices.DeleteFunc(util.SortedKeys(units), func(place string) bool { return !units[place].comesBack(place, made) })
	ino, all := inoOf(real), []string{real}
	if ok { // what came back can have the damage of an earlier attempt
		if all, _ = KeptOf(project); !slices.Contains(all, real) { // the project was moved, or the store does not say what it is for
			all = append(all, real)
		}
	}
	if ino == "" && len(places) > 0 {
		fmt.Fprintf(os.Stderr, "NOTE ajx has no note of which folder these copies came from (an older ajx made none), so it cannot tell whether `%s` is still the folder that they came from. It writes there.\n", project)
	}
	if first := slices.IndexFunc(places, func(place string) bool { return units[place].root == project }); !isDir(project) && first >= 0 && units[places[first]].foldersTo(project) == nil {
		now := Folder(project) // before anything is in it: a put-back that is stopped can go on
		for _, folder := range all {
			if ino != "" && inoOf(folder) == ino {
				_ = util.WriteJSON(folder+"/"+folderFile, M{"dev": now["dev"], "ino": now["ino"], "born": now["born"]})
			}
		}
	}
	for _, place := range places {
		if err := units[place].putBack(place); err == nil {
			back = append(back, ProjectName(place))
		} else if lexistsThere(place) {
			failed = append(failed, ProjectName(place)+" (something came there meanwhile)")
		} else {
			failed = append(failed, ProjectName(place)+" ("+KeptWhy(err)+")")
		}
	}
	for _, name := range missingOf(away) {
		failed = append(failed, name+" (its copy is not in the store any more)")
	}
	said = "Nothing to bring back: what can be is there."
	if len(back)+len(failed) > 0 {
		said = strings.Join(append([]string{fmt.Sprintf("Brought back %d of %d:", len(back), len(back)+len(failed))}, back...), "\n  ")
	}
	now := NotBack(all, nil, &Asked{Project: project})
	unsure := " ajx cannot tell whether a copy is missing there, for it has no list of them."
	if away != nil {
		unsure = ""
	}
	if len(now.Left) == 0 || now.onlyNever { // the copies stay: a run that is at work can take the files again, or they went to the place of a disk that is away
		what := "All that ajx named is back."
		if ok { // no more than this folder was looked at
			what = "All that ajx named is back in `" + project + "`."
		}
		if away == nil {
			what = "What lies there is back."
		} else if len(now.Left) > 0 {
			what = "All that ajx kept is back."
		}
		now.Lines = append(now.Lines, what+" The copies stay in `"+real+"`."+unsure+" Delete that folder when you go on with your work: else ajx tells what you change there as not as before.")
	} else if away == nil {
		now.Lines = append(now.Lines, "The copies stay in `"+real+"`."+unsure)
	}
	said = strings.Join(append([]string{said}, now.Lines...), "\n")
	if len(failed) > 0 {
		err = errors.New("not brought back: " + strings.Join(failed, ", "))
	}
	return said, err
}

func cannotRead(folder string) string {
	return "ajx cannot read all of its copies in `" + folder + "`: look there for what is missing in your folder"
}

// NotBack: what of these folders does not stand in its place now, the newest folder first. Every place that tells a person of
// it asks here, and nothing remembers an answer. What other attempts on the project took of the same files is told with it: each
// alone would send the person from one copy to the next, and the last can have the damage of an earlier attempt. told: places
// that another answer beside this one tells of.
func NotBack(folders []string, told map[string]bool, asked *Asked) (now Now) {
	if asked == nil {
		asked = &Asked{}
	}
	type copied struct {
		name, top    string
		database     bool
		stand, whole []string // of a database: what stands there now, and the files of the copy; those of two moments do not fit
	}
	var said, gone, from, torn, movedIn []string
	movedGone := map[string][]string{} // by folder: of the project under an earlier path
	own, lost := map[string]map[string]keptUnit{}, map[string]map[string]string{}
	now.Told, now.never = map[string]bool{}, map[string]string{}
	for _, folder := range folders {
		units, away, err := asked.read(folder)
		if err != nil {
			if another, is := err.(anotherFolder); is {
				now.Away, said = append(now.Away, folder), append(said, string(another))
			} else if lexistsThere(folder) {
				now.Left, said = append(now.Left, folder), append(said, cannotRead(folder)+".")
			}
			continue
		}
		own[folder], lost[folder] = units, away
		for place, unit := range units {
			if !told[place] && !asked.isBack(unit, place) {
				now.Told[place] = true
				for part := range unit.parts {
					now.Told[part] = true
				}
			}
		}
	}
	links := map[[2]string]bool{}                                             // that stand in the place of a folder: root and name
	loose, looseAt, looseIn := map[string]*keptUnit{}, []string{}, []string{} // commits that nothing leads to
	taken, lefts, earlier := map[string]keptUnit{}, map[string][]copied{}, map[string][]copied{}
	const isLeft, isEarlier = 1, 2
	is, brought := map[string]int{}, map[string]bool{} // by place; what the newer folders bring back, and the folders on the way
	for _, folder := range asked.withOthers(folders, now.Told) {
		units, mine := own[folder]
		away := lost[folder]
		if !mine {
			units, away, _ = asked.read(folder)
		}
		made, brings := madeFrom(units), map[string]bool{}
		for _, place := range asked.places(folder) {
			unit := units[place]
			if !mine && !now.Told[place] && unit.kind != "c" {
				continue
			}
			if unit.kind == "c" {
				if !told[place] && (mine && !asked.isBack(unit, place) || asked.takesOut(unit, now.Told, told)) {
					now.Told[place] = true
					if loose[place] == nil {
						loose[place], looseAt = &unit, append(looseAt, place)
						looseIn = append(looseIn, folder)
					}
					if mine && !slices.Contains(now.Left, folder) {
						now.Left = append(now.Left, folder)
					}
				}
				continue
			}
			name, newer := ProjectName(strings.TrimPrefix(place[len(unit.root):], "/")), taken[place]
			same := func(one copied) bool { return one.name == name }
			if told[place] || asked.isBack(unit, place) {
				if is[place] != isLeft {
					continue
				}
				is[place] = isEarlier
				for _, one := range lefts[unit.root] { // two attempts wrote to it: the earlier one may have made the version that is missed
					if same(one) {
						earlier[unit.root] = append(earlier[unit.root], one)
					}
				}
				lefts[unit.root] = slices.DeleteFunc(lefts[unit.root], same)
				continue
			}
			if mine && !slices.Contains(now.Left, folder) { // also when a newer one has the same: it speaks when that is deleted
				now.Left = append(now.Left, folder)
			}
			if is[place] == isEarlier || newer.kept != "" && asked.isBack(unit, newer.kept) {
				continue
			}
			if newer.kept == "" && unit.comesBack(place, made) && !inNewer(brought, unit, place) {
				for at := place; at != unit.root && !brings[at]; at = filepath.Dir(at) {
					brings[at] = true
				}
				if asked.units[folder].moved {
					if taken[place] = unit; movedGone[folder] == nil {
						movedIn = append(movedIn, folder)
					}
					movedGone[folder] = append(movedGone[folder], name)
					continue
				}
				taken[place], gone, from = unit, append(gone, name), append(from, "ajx put-back "+util.ShellQuote(folder))
				continue
			}
			for at := filepath.Dir(place); len(at) > len(unit.root); at = filepath.Dir(at) {
				if _, err := os.Readlink(at); err == nil {
					links[[2]string{unit.root, ProjectName(at[len(unit.root)+1:])}] = true
				}
			}
			one := copied{name: name, top: "`" + unit.top + "`"}
			if unit.kind == "b" && slices.ContainsFunc(slices.Collect(maps.Keys(away)), func(part string) bool {
				return away[part][0] == 'b' && (part == place || strings.HasPrefix(part, place) && strings.IndexByte("-._/", part[len(place)]) >= 0)
			}) {
				torn = append(torn, fmt.Sprintf("%s can be a database, and its copy in `%s` is not whole: a file of it is missing there.", name, unit.top))
			} else if unit.kind == "b" {
				one.database = true
				if unit.parts[place] == "" { // a folder
					unit.parts = map[string]string{place: unit.kept}
				}
				for part, kept := range unit.parts {
					if lexistsThere(part) {
						one.stand = append(one.stand, ProjectName(part[len(unit.root)+1:]))
					}
					if kept != "" {
						one.whole = append(one.whole, ProjectName(part[len(unit.root)+1:]))
					}
				}
			}
			lefts[unit.root], is[place] = append(lefts[unit.root], one), isLeft
		}
		maps.Copy(brought, brings)
	}
	if len(gone) > 0 {
		slices.SortStableFunc(gone, func(a, b string) int { return cmp.Compare(partOfRepo(a), partOfRepo(b)) }) // the person's own files first
		now.Command = strings.Join(slices.Compact(from), "; ")                                                  // each of them, also when one before it misses a copy
		said = slices.Insert(said, 0, fmt.Sprintf("ajx kept what is gone now: %s. This brings it back and writes over nothing: `%s`.", firstFive(gone, 0), now.Command))
	}
	for _, folder := range movedIn {
		_, top := projectIn(folder)
		said = append(said, fmt.Sprintf("ajx kept what is gone now: %s. Your project had another path then, and `ajx put-back` knows only that one. %s", firstFive(movedGone[folder], 0), liesIn(folder, top)))
	}
	if len(loose) > 0 {
		var shown, steps []string
		refs, staged, popped, all, show := map[string]map[string]lostRef{}, false, false, true, "" // all: of these is an index
		for _, place := range looseAt {
			unit := loose[place]
			what, name := "branch", unit.ref[strings.Index(unit.ref[5:], "/")+6:]
			if all = all && isStaged(unit.ref); isStaged(unit.ref) {
				_, path, _ := strings.Cut(unit.text, "\n")
				what, name = "staged version of", path
			} else if unit.text != "" {
				what, name = "stash", unit.text
			} else if strings.HasPrefix(unit.ref, "refs/tags/") {
				what = "tag"
			}
			cleaned, step := "", ""
			if refs[unit.repo] == nil {
				refs[unit.repo] = refsAt(unit.repo)
			}
			if !isRepo(unit.repo) {
				cleaned = "; its repository `" + unit.repo + "` is not there now, and once it is back `ajx status` says how"
			} else if step = unit.bringsRef(refs[unit.repo]); step != "" {
				if isStaged(unit.ref) && show == "" {
					show = " Then `" + unit.git() + " show refs/tags/" + stagedTag(unit.kept) + "` shows what was staged."
				}
				if !slices.Contains(steps, step) { // the oldest stash first
					steps = append(steps, step)
				}
				staged = staged || unit.text != "" && !isStaged(unit.ref) && unit.hasStaged()
				popped = popped || unit.text != "" && !isStaged(unit.ref) && slices.ContainsFunc(unit.stashTops(), func(top string) bool {
					return stands(unit.repo, lostRef{id: unit.kept, top: top}, time.Now().Add(20*time.Second))
				})
			} else {
				cleaned = ", which git has cleaned up since, and ajx has no copy"
			}
			shown = append(shown, "the "+what+" "+ProjectName(name)+" ("+unit.kept[:12]+cleaned+")")
		}
		how := ""
		if len(steps) > 0 {
			how = " To bring it back, which writes over nothing, type `" + strings.Join(steps, " && ") + "`." + show
			if popped {
				how += " What a stash held stands in your files now, as after `git stash pop`: type that before you copy an earlier version over them."
			}
			if staged {
				how += " Then `git stash pop --index` brings the staged part of a stash back too; when git refuses, `git diff 'stash@{0}^1' 'stash@{0}^2'` shows it."
			}
		}
		gone := "Deleted while the attempt ran, and no branch or tag leads to its commits now"
		if all {
			gone = "Dropped while the attempt ran, and no file and no commit has it now"
		}
		said = append(said, fmt.Sprintf("%s: %s.%s If that was you, and you need nothing else from there, delete `%s`, "+
			"and ajx says no more of it.", gone, firstFive(shown, 0), how, strings.Join(util.Uniq(looseIn), "` and `")))
	}
	named := func(all []copied) (names, places []string) {
		for _, one := range all {
			names, places = append(names, one.name), append(places, one.top)
		}
		return util.Uniq(names), slices.Compact(places)
	}
	const order = " (the newest first; the last is from before the first loss)"
	for _, root := range util.SortedKeys(lefts) {
		names, places := named(lefts[root])
		if len(names) == 0 {
			continue
		}
		end := "."
		if len(places) > 1 {
			end = ": take each from one place only" + order + "."
		}
		type group struct{ names, stand, copies []string } // of databases with copies in the same places
		groups, bases, together := map[string]*group{}, []string{}, []string{}
		for _, name := range names {
			var one group
			tops := ""
			for _, got := range lefts[root] {
				if got.database && got.name == name {
					one.stand, one.copies, tops = append(one.stand, got.stand...), append(one.copies, strings.Join(util.Uniq(got.whole), ", ")), tops+"\x00"+got.top
				}
			}
			if tops == "" {
				continue
			}
			bases = append(bases, name)
			all := groups[tops]
			if all == nil {
				all = &group{copies: make([]string, len(one.copies))}
				groups[tops], together = all, append(together, tops)
			}
			all.names, all.stand = append(all.names, name), append(all.stand, one.stand...)
			for i, whole := range one.copies {
				all.copies[i] = strings.TrimPrefix(all.copies[i]+", "+whole, ", ")
			}
		}
		if len(bases) < len(names) {
			end += " End each program that writes to one of them before you copy it back."
		}
		said = append(said, fmt.Sprintf("Not as before in `%s`, and for you to decide: %s. What stood there before lies under the same names in %s%s",
			root, firstFive(names, 0), strings.Join(places, ", "), end))
		for _, tops := range together {
			of, move, what := groups[tops], "", ""
			if len(of.stand) > 0 {
				move = "move " + strings.Join(util.Uniq(of.stand), ", ") + " away, "
			}
			for i, top := range strings.Split(tops[1:], "\x00") {
				what += "; from " + top + ": " + of.copies[i]
			}
			if what = what[2:]; len(of.copies) > 1 {
				what = "all from one place only" + order + ": " + what
			}
			said = append(said, fmt.Sprintf("Before you open %s again: it can be a database, which is whole only with all its files. End the programs that use it, %sthen copy back %s.",
				firstFive(of.names, 0), move, what))
		}
	}
	for _, root := range util.SortedKeys(earlier) {
		names, places := named(earlier[root])
		said = append(said, fmt.Sprintf("In `%s`, now as before an earlier attempt: %s. If you put that back, there is nothing more to do for it. If not: what a later attempt found there lies under the same names in %s.",
			root, firstFive(names, 0), strings.Join(places, ", ")))
	}
	for _, link := range slices.SortedFunc(maps.Keys(links), func(a, b [2]string) int { return slices.Compare(a[:], b[:]) }) {
		said = append(said, fmt.Sprintf("In `%s`, %s is a link now: what you copy there goes into the folder that it leads to. Move it away, then ask `ajx status` again: ajx can bring back what stood there.",
			link[0], link[1]))
	}
	said = append(said, torn...)
	leave := func(folder string) {
		if !slices.Contains(now.Left, folder) {
			now.Left = append(now.Left, folder)
		}
	}
	for _, folder := range folders {
		if names := missingOf(lost[folder]); len(names) > 0 {
			said = append(said, fmt.Sprintf("Copies that ajx kept are not in `%s` any more: %s.", folder, firstFive(names, 0)))
			leave(folder)
		}
		project, _ := projectIn(folder)
		if asked.units[folder].moved {
			project = asked.Project
		}
		if names := neverOf(lost[folder], project); len(names) > 0 {
			maps.Copy(now.never, names)
			leave(folder)
		}
	}
	if len(now.never) > 0 {
		var names []string
		for _, name := range util.SortedKeys(now.never) {
			names = append(names, now.never[name])
		}
		now.onlyNever = len(said) == 0
		said = append(said, "Gone, and ajx has no copy: "+firstFive(names, 0)+". What an install or a build made, it makes again.")
	}
	now.Lines = said
	return now
}

// KeptWords is what a person is told of what these attempts changed: how to bring it back, and of what ajx has no copy. Only
// folders of this person's own store count, whatever a record says.
func KeptWords(records ...any) string { return strings.Join(KeptLines(records...), " ") }

// KeptLines are the same, one for each thing to do.
func KeptLines(records ...any) []string { return KeptNow(records...).Lines }

// KeptNow is NotBack for what these attempts have on record, with the rest that a person is told of them.
func KeptNow(records ...any) Now { return KeptNowAsked(nil, records...) }

// KeptNowAsked is KeptNow for one of several questions at once.
func KeptNowAsked(asked *Asked, records ...any) Now {
	var all []M
	for _, record := range records {
		if rec := util.Map(record); rec != nil {
			all = append(all, rec)
		}
	}
	slices.SortStableFunc(all, func(a, b M) int { return strings.Compare(util.S(a["since"]), util.S(b["since"])) })
	var folders, missing []string
	more, stays, home, unasked := 0, M(nil), KeptHome(), []string(nil)
	for _, rec := range all {
		for _, folder := range util.Strings(rec["kept"]) {
			if filepath.Dir(filepath.Dir(filepath.Dir(folder))) == home {
				folders = append(folders, folder)
			}
		}
		lost := util.MapOr(rec["no_copy"])
		names := util.Strings(lost["files"])
		if in := util.S(lost["in"]); in != "" {
			unasked = append(unasked, fmt.Sprintf("ajx did not look for its copies of %s: it put them into `%s`, and works with another store now. Look there.", firstFive(names, util.Int(lost["count"], 0)-len(names)), util.ShellQuote(in)))
			names, lost = nil, nil
		}
		missing, more = util.Uniq(append(missing, names...)), max(more, util.Int(lost["count"], 0)-len(names))
		if held := util.Map(rec["stays"]); held != nil && filepath.Dir(util.S(held["in"])) == home && len(allsIn(util.S(held["in"]))) > 0 {
			stays = held
		}
	}
	slices.Reverse(folders)
	now := NotBack(folders, nil, asked)
	said := now.Lines
	missing = slices.DeleteFunc(missing, func(name string) bool { // told above, in short
		for one := range now.never {
			if strings.HasPrefix(name+"/", one+"/") {
				more = 0
				return true
			}
		}
		return false
	})
	if len(missing) > 0 {
		said = append(said, "ajx has no earlier copy of "+firstFive(missing, more)+".")
	}
	said = append(said, util.Uniq(unasked)...)
	if stays != nil {
		said = append(said, fmt.Sprintf("%s, so ajx removed none of its copies: your files as they were before lie in `%s`. Delete that folder when you "+
			"do not need them.", util.S(stays["why"]), util.S(stays["in"])))
	}
	now.Lines = said
	return now
}

var (
	refFiles = regexp.MustCompile(`(?s)^/(?:HEAD|packed-refs|refs/.*|logs/refs/stash)$`)
	commitID = regexp.MustCompile(`[0-9a-f]{40,64}`)
	// what git writes once
	writtenOnce = regexp.MustCompile(`/objects/(?:[0-9a-f]{2}/[0-9a-f]{38,}|pack/pack-[0-9a-f]+\.(?:pack|idx))$`)
	// of Mercurial and Subversion
	neverGoes = regexp.MustCompile(`(?s)(?:^|/)\.(?:hg|svn)/(?:hgrc|store/(?:data/.*|meta/.*|00.*)|wc\.db)$`)
	// what git and the programs beside it remove by themselves: they pack it, are done with it, or make it again; the rest says that something is lost
	goesByItself = matchBut{regexp.MustCompile(`(?s)^/(?:[^/]*|(?:objects|refs|logs|reftable|rebase-[^/]*|sequencer|NOTES_MERGE_WORKTREE|fsmonitor--daemon)/.*|(?:.*/)?(?:[^/]*(?:tmp|cache)[^/]*|incomplete)/.*|(?:.*/)?[^/]*(?:\.lock|\.sw[a-z]|~))$`),
		regexp.MustCompile(`^/(?:HEAD|index|packed-refs|config|config\.worktree|description|commondir|gitdir|logs/HEAD|reftable/tables\.list)$`)}
	// these decide what git does: only the person brings them back
	repoSettings = regexp.MustCompile(`(?s)/(?:config|config\.worktree|info/[^/]*|hooks(?:/.*)?)$`)
	besideIt     = regexp.MustCompile(`(?:-(?:wal|shm|journal|mj[0-9A-F]+)|\.wal)$`)                                                          // SQLite, DuckDB
	inLevelDB    = regexp.MustCompile(`^(?:CURRENT|LOCK|LOG(?:\.old.*)?|IDENTITY|(?:MANIFEST|OPTIONS)-\d+|\d+\.(?:log|ldb|sst|blob|dbtmp))$`) // RocksDB, too
	namesRepo    = regexp.MustCompile(`^gitdir: ([^\r\n]+)`)
)

// matchBut matches what the first does and the second does not.
type matchBut [2]*regexp.Regexp

func (m matchBut) MatchString(text string) bool {
	return m[0].MatchString(text) && !m[1].MatchString(text)
}

// commitsGone are the repositories that miss a commit which a branch, a tag or the stash named before. A branch that a
// person deletes keeps its commits until git cleans up.
func (k *Kept) commitsGone(before, now *ProjectFiles) (gone []string) {
	all := map[string]string{}
	for _, files := range before.repos {
		maps.Copy(all, files)
	}
	for _, repo := range util.SortedKeys(gitReposIn(all)) {
		whole, refs, place := true, []string{}, now.Folder+"/"+repo
		for name, state := range all {
			if !strings.HasPrefix(name, repo+"/") || state[0] == 'd' {
				continue
			}
			whole = whole && lexistsThere(now.Folder+"/"+name)
			if ref := util.OrStr(k.have[[2]string{name, state}], now.Folder+"/"+name); refFiles.MatchString(name[len(repo):]) && isFile(ref) {
				refs = append(refs, ref)
			}
		}
		if !whole && isRepo(place) && lacksCommits(place, refs) { // else nothing is gone, or it is told as a whole
			gone = append(gone, repo)
		}
	}
	return gone
}

// lacksCommits: of those that these files name, the repository misses one, or it cannot be asked.
func lacksCommits(repo string, refs []string) bool {
	named := map[string]bool{}
	for _, file := range refs {
		for _, id := range commitID.FindAllString(smallText(file), -1) {
			named[id] = true
		}
	}
	delete(named, strings.Repeat("0", 40)) // before the first stash there was none
	delete(named, strings.Repeat("0", 64))
	if len(named) == 0 && isDir(repo+"/reftable") { // only git reads that
		said, _ := askGit(repo, time.Now().Add(20*time.Second), "", "--git-dir=.", "--work-tree=.", "for-each-ref", "--format=%(objectname)")
		for _, id := range strings.Fields(said) {
			named[id] = true
		}
	}
	if len(named) == 0 {
		return false
	}
	ids := strings.Join(util.SortedKeys(named), "\n") + "\n"
	said, problem := askGit(repo, time.Now().Add(20*time.Second), ids, "--git-dir=.", "--work-tree=.", "cat-file", "--batch-check")
	if problem == "" { // and what these commits lead to
		if _, problem = askGit(repo, time.Now().Add(20*time.Second), ids, "--git-dir=.", "--work-tree=.", "rev-list", "--objects", "--quiet", "--exclude-promisor-objects", "--stdin"); problem == "time" {
			problem = "" // a very large one: it has the commits
		}
	}
	return problem != "" || strings.Contains(said, " missing")
}
