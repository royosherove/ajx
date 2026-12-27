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
	told     sync.Map
	noClone  map[uint64]bool
	open     map[string]bool // attempts that have not looked again
}

// KeptFor is the store of an output folder.
func KeptFor(out string) *Kept {
	out = Resolve(out)
	k, _ := keptStores.LoadOrStore(KeptHome()+"\x00"+out, newKept(out))
	return k.(*Kept)
}

func newKept(out string) *Kept {
	return &Kept{out: out, dir: filepath.Join(KeptHome(), keptID(out)), have: map[[2]string]string{}, noClone: map[uint64]bool{}, open: map[string]bool{}}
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
	if _, err := (util.OwnFolder{Ours: true}).Make(place); err != nil { // a .env can be in it, and the home folder can be a git repository
		return err
	}
	if err := util.WriteJSON(k.dir+"/of", []any{1, encoded(k.out)}); err != nil {
		return err
	}
	waits := k.waits()
	for _, name := range allsIn(k.dir) {
		path := k.dir + "/" + name
		head, pairs, err := readRecords(path + "/marks")
		if pe := (*fs.PathError)(nil); errors.As(err, &pe) && !os.IsNotExist(err) {
			return err
		}
		folder, ok := storedPath(head, 1)
		held := lexistsThere(path + "/held")
		if err != nil || !ok || !waits && !held && !slices.ContainsFunc(pairs, func(pair [2]string) bool { return !untouched(folder+"/"+pair[0], pair[1]) }) {
			dropKept(path) // a half one, or nobody needs it
			continue
		}
		for _, pair := range pairs {
			if copied := path + "/f/" + pair[0]; lexistsThere(copied) {
				k.have[pair] = copied
			}
		}
		if !waits && !held { // its attempt is gone, and nobody was told what it changed
			_ = os.WriteFile(path+"/held", nil, 0o600)
			say(fmt.Sprintf("NOTE an earlier run of this trial ended before ajx could see what it changed in %s. The files as they were before it "+
				"lie in `%s/f`. Delete `%s` when you do not need them.", folder, path, path))
		}
	}
	runs, err := os.ReadDir(k.dir + "/runs")
	if err != nil {
		return err
	}
	for _, e := range runs {
		if strings.HasSuffix(e.Name(), ".tmp") || keptName.MatchString(e.Name()) && !lexistsThere(k.dir+"/runs/"+e.Name()+"/to") {
			dropKept(k.dir + "/runs/" + e.Name())
		}
	}
	mine, back, roots := keptRuns(k.dir), true, []string{}
	for _, folder := range mine {
		_, own, _, _ := readKept(folder)
		roots = append(roots, own...)
	}
	for _, folder := range allKeptRuns() { // not one by one: what an older one holds tells about a newer one, also of another trial
		_, own, _, _ := readKept(folder)
		if slices.Contains(mine, folder) || slices.ContainsFunc(own, func(root string) bool { return slices.Contains(roots, root) }) {
			_, _, _, _ = keptTodo(folder)
			settled, _ := os.ReadFile(folder + "/back")
			back = back && strings.HasPrefix(string(settled), "all")
		}
	}
	for _, folder := range mine {
		if back {
			k.DropRun(folder)
		}
	}
	k.begun = true
	sweepKept(place, k.dir)
	return nil
}

// waits: an attempt has not looked again yet.
func (k *Kept) waits() bool {
	runs, _ := os.ReadDir(filepath.Join(k.out, "runs"))
	return slices.ContainsFunc(runs, func(e os.DirEntry) bool { return lexistsThere(filepath.Join(k.out, "runs", e.Name(), "project-files")) })
}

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
		if err := k.begin(func(string) {}); err != nil { // an ajx that was stopped made it
			return "", nil, err
		}
	} else {
		k.have = map[[2]string]string{} // a command of the trial removed it
	}
	l := &lostFiles{k: k, before: before, now: now, items: map[[2]string]lostItem{}, repos: map[string]string{}}
	for _, files := range before.repos {
		maps.Copy(l.repos, files)
	}
	l.find()
	slices.Sort(l.missing)
	l.missing = slices.Compact(l.missing)
	if len(l.items) == 0 {
		return "", l.missing, nil
	}
	folder, err := writeLost(l, attempt)
	return folder, l.missing, err
}

// DropRun removes what is kept for one attempt.
func (k *Kept) DropRun(folder string) {
	if filepath.Dir(folder) == k.dir+"/runs" && keptName.MatchString(filepath.Base(folder)) {
		dropKept(folder)
	}
}

// Opens: an attempt goes on that an ajx before this one looked at first. Closes: it has looked again.
func (k *Kept) Opens(attempt string) { k.mu.Lock(); k.open[attempt] = true; k.mu.Unlock() }

// Closes ends that.
func (k *Kept) Closes(attempt string) { k.mu.Lock(); delete(k.open, attempt); k.mu.Unlock() }

// Hold: these copies stay, until a person removes them. It gives where they lie, "" when there are none.
func (k *Kept) Hold() string {
	k.mu.Lock()
	defer k.mu.Unlock()
	alls := allsIn(k.dir)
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
	if !k.begun || len(k.open) > 0 || k.waits() {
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

// untouched: a file of a repository only has to be there, for each commit changes some.
func untouched(path, state string) bool {
	st, err := os.Stat(path)
	return err == nil && (fileState(st) == state || strings.Contains(path, "/.git/"))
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

// allKeptRuns are those of all stores.
func allKeptRuns() (runs []string) {
	stores, _ := os.ReadDir(KeptHome())
	for _, e := range stores {
		runs = append(runs, keptRuns(KeptHome()+"/"+e.Name())...)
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
		_, _ = os.Remove(path+"/marks"), os.Remove(path+"/to") // first: a stop half way leaves nothing that counts
		_ = util.RemoveOwnTree(path)
	}
}

func dropEmptyKept(folder string) {
	if runs, err := os.ReadDir(folder + "/runs"); err == nil && len(runs) == 0 && len(allsIn(folder)) == 0 {
		_ = os.Remove(folder + "/of")
		_ = os.Remove(folder + "/runs")
		_ = os.Remove(folder)
	}
}

// sweepKept: what no report tells of any more goes when it is 90 days old: reports can be moved, or lie on a disk that is not there now.
func sweepKept(place, mine string) {
	stores, _ := os.ReadDir(place)
	for _, e := range stores {
		folder := filepath.Join(place, e.Name())
		out, ok := storedPath(readList(folder+"/of"), 1)
		if !e.IsDir() || !ok || e.Name() != keptID(out) {
			continue // none of ajx's
		}
		old := func(path, reports string) {
			if st, err := os.Lstat(path); err == nil && !isDir(reports) && time.Since(st.ModTime()) > keptForgotten {
				dropKept(path)
			}
		}
		for _, name := range allsIn(folder) {
			old(folder+"/"+name, out)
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
}

func (c *keptCopy) run() (err error) {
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
	var want []sized
	for name, mark := range c.look.marks {
		state := contentState(mark)
		if state == "" || c.k.have[[2]string{name, state}] != "" || quietFiles.MatchString(name) {
			continue
		}
		again := false
		for dir := filepath.Dir(name); len(made) > 0 && !again && dir != "."; dir = filepath.Dir(dir) {
			again = made[dir]
		}
		if !again {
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
	for _, repo := range util.SortedKeys(c.look.repos) {
		if err := c.repo(repo, c.look.repos[repo]); err != nil {
			return err
		}
	}
	if len(c.marks) == 0 {
		return nil
	}
	return writeRecords(c.dir+"/marks", []any{1, encoded(c.look.Folder), len(c.marks)}, c.marks) // last: only now it counts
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
		if files[name][0] == 'd' || c.k.have[[2]string{name, files[name]}] != "" {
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
			clear(files)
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
	if st, err := os.Lstat(source); err == nil { // not gone: closed to this person, or written all the time
		c.left = append(c.left, sized{size: st.Size(), name: name})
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
	if !cloned {
		if c.copied+st.Size() > c.room {
			return "", false, nil
		}
		if err := c.bytes(in, target); err != nil {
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

func (c *keptCopy) bytes(in *os.File, target string) error {
	out, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	defer out.Close()
	for err == nil {
		if c.stopped() {
			return util.ErrInterrupted
		}
		_, err = io.CopyN(out, in, 1<<26)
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

type lostItem struct {
	name, kind, value string // kind: f, l or d; value: the copy, or where a link leads
}

// lostFiles is what an attempt changed or removed, by the place where it lies for real: a folder, and the name in it.
type lostFiles struct {
	k           *Kept
	before, now *ProjectFiles
	repos       map[string]string
	missing     []string
	items       map[[2]string]lostItem
}

// place: behind a link that leads out it is another folder than the project's.
func (l *lostFiles) place(name string) [2]string {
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
	if st, err := os.Lstat(at[0] + "/" + at[1]); err == nil && fileState(st) == state {
		return // only the way to it is another one
	}
	if kept := l.k.have[[2]string{name, state}]; kept != "" {
		l.add(at, lostItem{name, "f", kept})
	} else {
		l.missing = append(l.missing, name)
	}
}

func (l *lostFiles) find() {
	torn := map[string]bool{}
	for _, name := range l.now.lost {
		was, now := l.before.marks[name], l.now.marks[name]
		switch state := l.repos[name]; {
		case was[0] == 'f' || was[0] == 'g' && state != "":
			l.file(name, util.OrStr(state, was), l.place(name))
		case was[0] == 'g':
			l.missing = append(l.missing, name)
		case was[0] == 'd' && now != "" && now[0] != 'd': // what is found below it now is another folder's
			for below, mark := range l.before.marks {
				if strings.HasPrefix(below, name+"/") && mark[0] == 'f' {
					l.file(below, mark, l.place(below))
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
				l.file(name, state, [2]string{filepath.Clean(dir), base})
			}
		case now == "" && was[0] == 'x':
			torn[filepath.Dir(name)] = true
		case now == "" && was[0] == 'd':
			l.add(l.place(name), lostItem{name, "d", ""})
		}
	}
	for repo := range torn {
		whole := false
		for name, state := range l.repos {
			if !strings.HasPrefix(name, repo+"/") {
				continue
			}
			whole = true
			if at := l.place(name); l.now.marks[repo+"/HEAD"] != "" && lexistsThere(at[0]+"/"+at[1]) {
				continue
			} else if state[0] == 'd' {
				l.add(at, lostItem{name, "d", ""})
			} else {
				l.file(name, state, at)
			}
		}
		if !whole {
			l.missing = append(l.missing, repo)
		}
	}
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
	older := olderKept(l.before.At)
	made := map[string][2]string{} // a folder here -> the one that it stands for, and its name in the look
	places := slices.Collect(maps.Keys(l.items))
	slices.SortFunc(places, func(a, b [2]string) int { return strings.Compare(a[0]+"/"+a[1], b[0]+"/"+b[1]) })
	for _, at := range places {
		item, root, rel := l.items[at], at[0], at[1]
		if !slices.Contains(roots, root) {
			roots = append(roots, root)
		}
		top := fmt.Sprintf("%s/%d", tmp, slices.Index(roots, root))
		if inTheWay(root, rel, item.kind) || len(othersThan(older[root+"/"+rel], item.kind, item.value)) > 0 {
			top = fmt.Sprintf("%s/by-hand/%d", tmp, slices.Index(roots, root))
		}
		parent := rel
		if item.kind != "d" {
			parent = filepath.Dir(rel)
		}
		if err := os.MkdirAll(filepath.Join(top, parent), 0o700); err != nil {
			return "", err
		}
		for ; parent != "."; parent = filepath.Dir(parent) {
			made[top+"/"+parent] = [2]string{root + "/" + parent, item.name[:max(0, len(item.name)-len(rel))] + parent}
		}
		made[top] = [2]string{root, "."}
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
	}
	for _, path := range slices.Backward(util.SortedKeys(made)) { // cp gives a folder that is there the mode and the time of this one
		real, name := made[path][0], made[path][1]
		if st, err := os.Lstat(real); err == nil && st.IsDir() {
			// 0700: ajx has to read it. Where the person's lacks that, all in it is by hand.
			if err := errors.Join(takeAttributes(path, st), syscall.Chmod(path, dirMode(st)|0o700)); err != nil {
				return "", err
			}
			continue
		}
		mode := uint64(0o755)
		if mark := util.OrStr(l.repos[name], l.before.marks[name]); strings.HasPrefix(mark, "d ") {
			mode, _ = strconv.ParseUint(mark[2:], 8, 32)
		}
		if err := syscall.Chmod(path, uint32(mode)|0o700); err != nil {
			return "", err
		}
	}
	list := []any{}
	for _, root := range roots {
		list = append(list, encoded(root))
	}
	if err := util.WriteJSON(tmp+"/to", []any{1, l.before.At, list}); err != nil {
		return "", err
	}
	return folder, os.Rename(tmp, folder)
}

func dirMode(st fs.FileInfo) uint32 {
	mode, _ := strconv.ParseUint(strings.TrimPrefix(fileState(st), "d "), 8, 32)
	return uint32(mode)
}

func copyKept(source, target string) error {
	in, err := os.Open(source)
	if err != nil {
		return err
	}
	defer in.Close()
	st, err := in.Stat()
	if err == nil {
		err = (&keptCopy{stopped: func() bool { return false }}).bytes(in, target)
	}
	if err == nil {
		err = takeAttributes(target, st)
	}
	return err
}

// inTheWay: in the person's folder something is in the way now: `cp` would fail there, or write through a link, also a hard one.
func inTheWay(root, rel, kind string) bool {
	if Resolve(root) != root {
		return true
	}
	at := root
	for _, part := range strings.Split(rel, "/") {
		if st, err := os.Lstat(at); err != nil {
			return false // nothing is there
		} else if !st.IsDir() || st.Mode()&0o700 != 0o700 {
			return true
		}
		at += "/" + part
	}
	st, err := os.Lstat(at)
	if err != nil {
		return false
	}
	own, ok := st.Sys().(*syscall.Stat_t)
	return !(kind == "f" && st.Mode().IsRegular() && ok && own.Nlink == 1 || kind == "d" && st.IsDir())
}

type keptItem struct {
	kept, kind, root string
	byHand, settled  bool // settled: all of that attempt was back once
}

// readKept is what an attempt lost: when it began, the folders, and what lay at each place.
func readKept(folder string) (when string, roots []string, items map[string]keptItem, err error) {
	head := readList(folder + "/to")
	if len(head) != 3 {
		return "", nil, nil, Errorf("damaged")
	}
	list, _ := head[2].([]any)
	items = map[string]keptItem{}
	for i := range list {
		root, ok := storedPath(list, i)
		if !ok {
			return "", nil, nil, Errorf("damaged")
		}
		roots = append(roots, root)
		for _, hand := range []string{"", "by-hand/"} {
			top := fmt.Sprintf("%s/%s%d", folder, hand, i)
			err := filepath.WalkDir(top, func(path string, d fs.DirEntry, err error) error {
				if err != nil {
					if path == top && os.IsNotExist(err) {
						return nil
					}
					return err
				}
				kind := "f"
				if d.IsDir() {
					if inner, err := os.ReadDir(path); err != nil || len(inner) > 0 {
						return err
					}
					kind = "d"
				} else if d.Type()&os.ModeSymlink != 0 {
					kind = "l"
				}
				items[root+path[len(top):]] = keptItem{path, kind, root, hand != "", false}
				return nil
			})
			if err != nil {
				return "", nil, nil, err
			}
		}
	}
	return util.S(head[1]), roots, items, nil
}

// isBack: the place holds what was kept. The one answer to "is it back already".
func isBack(item keptItem, place string) bool {
	st, err := os.Lstat(place)
	kept, keptErr := os.Lstat(item.kept)
	if err != nil || keptErr != nil {
		return false
	}
	switch item.kind {
	case "d":
		return st.IsDir()
	case "l":
		a, errA := os.Readlink(place)
		b, errB := os.Readlink(item.kept)
		return errA == nil && errB == nil && a == b
	}
	if !st.Mode().IsRegular() || st.Size() != kept.Size() {
		return false
	}
	one, err := os.Open(item.kept)
	if err != nil {
		return false
	}
	defer one.Close()
	two, err := os.Open(place)
	if err != nil {
		return false
	}
	defer two.Close()
	a, b := make([]byte, 1<<20), make([]byte, 1<<20)
	for {
		n, errA := io.ReadFull(one, a)
		m, errB := io.ReadFull(two, b)
		if !bytes.Equal(a[:n], b[:m]) || errA != errB {
			return false
		}
		if errA != nil {
			return errA == io.EOF || errA == io.ErrUnexpectedEOF
		}
	}
}

// olderKept is what attempts of any trial that began before then found at each place. Not of one that was all back by then:
// what lay there since is the person's work.
func olderKept(when string) map[string][]keptItem {
	older := map[string][]keptItem{}
	for _, folder := range allKeptRuns() {
		settled, _ := os.ReadFile(folder + "/back")
		if began, _, items, err := readKept(folder); err == nil && began < when && !(len(settled) > 4 && string(settled[4:]) < when) {
			for place, item := range items {
				item.settled = len(settled) > 4
				older[place] = append(older[place], item)
			}
		}
	}
	return older
}

// othersThan are those that are not the same as value: a file in the store, or where a link leads.
func othersThan(older []keptItem, kind, value string) (others []keptItem) {
	for _, one := range older {
		same := one.kind == kind && kind == "d"
		if one.kind == kind && kind == "l" {
			to, err := os.Readlink(one.kept)
			same = err == nil && to == value
		} else if one.kind == kind && kind == "f" {
			same = isBack(one, value)
		}
		if !same {
			others = append(others, one)
		}
	}
	return others
}

// keptTodo is what is not back yet: what one cp puts back, what is left to a hand, and what an older attempt has another
// copy of. The older one counts, for the newer can be the damage: no cp may write it over the older. That all is back is
// noted once, with the time: what the person changes after that is theirs. "old": for some of it an older attempt's is back.
func keptTodo(folder string) (plain, hand, later []string, err error) {
	if lexistsThere(folder + "/back") {
		return nil, nil, nil, nil
	}
	when, _, items, err := readKept(folder)
	if err != nil {
		return nil, nil, nil, err
	}
	older, state, whole := olderKept(when), "all ", true // whole: one cp may take all that is not by hand
	for place, item := range items {
		if isBack(item, place) {
			continue
		}
		state = "old "
		value := item.kept
		if item.kind == "l" {
			value, _ = os.Readlink(item.kept)
		}
		if others := othersThan(older[place], item.kind, value); len(others) > 0 {
			whole = whole && item.byHand
			if !slices.ContainsFunc(others, func(other keptItem) bool { return other.settled }) { // the person put the older one back since
				later = append(later, place)
			}
		} else if item.byHand || inTheWay(item.root, place[len(item.root)+1:], item.kind) {
			whole = whole && item.byHand
			hand = append(hand, place)
		} else {
			plain = append(plain, place)
		}
	}
	if len(plain)+len(hand)+len(later) == 0 {
		_ = os.WriteFile(folder+"/back", []byte(state+util.Now()), 0o600)
	}
	if !whole {
		plain, hand = nil, append(plain, hand...)
	}
	return plain, hand, later, nil
}

// KeptWords is what a person is told of what these attempts changed: how to put it back, and of what ajx has no copy. Only
// folders of this person's own store count, whatever a record says.
func KeptWords(records ...any) string {
	var all []M
	for _, record := range records {
		if rec := util.Map(record); rec != nil {
			all = append(all, rec)
		}
	}
	slices.SortStableFunc(all, func(a, b M) int { return strings.Compare(util.S(a["since"]), util.S(b["since"])) })
	var said, cps, hands, hand, later, missing []string
	count, more, stays, home := 0, 0, M(nil), KeptHome()
	for _, rec := range all {
		for _, folder := range util.Strings(rec["kept"]) {
			if filepath.Dir(filepath.Dir(filepath.Dir(folder))) != home {
				continue
			}
			plain, byHand, others, err := keptTodo(folder)
			_, roots, items, readErr := readKept(folder)
			if err != nil || readErr != nil {
				continue
			}
			for _, item := range items {
				if len(plain) > 0 && !item.byHand {
					count++
				}
			}
			for i, root := range roots {
				from, first := fmt.Sprintf("%s/%d", folder, i), ""
				if len(plain) == 0 || !isDir(from) {
					continue
				}
				if !isDir(root) {
					first = "mkdir -p " + util.ShellQuote(root) + " && "
				}
				cps = append(cps, first+"cp -Rpf "+util.ShellQuote(from+"/.")+" "+util.ShellQuote(root+"/"))
			}
			if len(byHand) > 0 {
				hands = append(hands, folder)
			}
			hand, later = append(hand, byHand...), append(later, others...)
		}
		lost := util.MapOr(rec["no_copy"])
		names := util.Strings(lost["files"])
		missing, more = util.Uniq(append(missing, names...)), max(more, util.Int(lost["count"], 0)-len(names))
		if held := util.Map(rec["stays"]); held != nil && filepath.Dir(util.S(held["in"])) == home && len(allsIn(util.S(held["in"]))) > 0 {
			stays = held
		}
	}
	shown := func(places []string) string {
		slices.Sort(places)
		places = slices.Compact(places)
		for i := range places {
			places[i] = ProjectName(places[i])
		}
		return firstFive(places, 0)
	}
	if len(cps) > 0 {
		s := "s"
		if count == 1 {
			s = ""
		}
		said = append(said, fmt.Sprintf("ajx kept what was there before (%d file%s), and puts nothing back by itself: this also writes over what "+
			"you changed there yourself since. To put it back: `%s`.", count, s, strings.Join(cps, " && ")))
	}
	if len(hand) > 0 {
		from := home
		if len(hands) == 1 {
			from = hands[0]
		}
		said = append(said, fmt.Sprintf("To put back by hand from `%s`, for a link, a folder or a closed folder is in the way there now: %s.", from, shown(hand)))
	}
	if len(later) > 0 {
		said = append(said, fmt.Sprintf("A later attempt found other content there than the first one. In case that was your own edit, it lies in `%s`: %s.", home, shown(later)))
	}
	if len(missing) > 0 {
		said = append(said, "ajx has no earlier copy of "+firstFive(missing, more)+".")
	}
	if stays != nil {
		said = append(said, fmt.Sprintf("%s, so ajx removed none of its copies: your files as they were before lie in `%s`. Delete that folder when you "+
			"do not need them.", util.S(stays["why"]), util.S(stays["in"])))
	}
	return strings.Join(said, " ")
}

var (
	refFiles = regexp.MustCompile(`(?s)^/(?:HEAD|packed-refs|refs/.*|logs/refs/stash)$`)
	commitID = regexp.MustCompile(`[0-9a-f]{40,64}`)
)

// CommitsGone are the repositories that miss a commit which a branch, a tag or the stash named before. A branch that a
// person deletes keeps its commits until git cleans up.
func (k *Kept) CommitsGone(before, now *ProjectFiles) (gone []string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	for _, head := range util.SortedKeys(now.marks) {
		repo := strings.TrimSuffix(head, "/HEAD")
		if !strings.HasSuffix(head, "/HEAD") || now.marks[head] != "x" {
			continue
		}
		whole, named := true, map[string]bool{}
		for _, files := range before.repos {
			for name, state := range files {
				if !strings.HasPrefix(name, repo+"/") || state[0] != 'f' {
					continue
				}
				whole = whole && lexistsThere(now.Folder+"/"+name)
				if copied := k.have[[2]string{name, state}]; copied != "" && refFiles.MatchString(name[len(repo):]) {
					for _, id := range commitID.FindAllString(smallText(copied), -1) {
						named[id] = true
					}
				}
			}
		}
		delete(named, strings.Repeat("0", 40)) // before the first stash there was none
		if whole || len(named) == 0 {
			continue
		}
		said, problem := askGit(now.Folder+"/"+repo, time.Now().Add(20*time.Second), strings.Join(util.SortedKeys(named), "\n")+"\n", "--git-dir=.", "cat-file", "--batch-check")
		if problem != "" || strings.Contains(said, " missing") {
			gone = append(gone, repo)
		}
	}
	return gone
}
