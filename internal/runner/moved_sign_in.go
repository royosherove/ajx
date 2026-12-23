package runner

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"

	"github.com/royosherove/ajx/internal/plugin"
	"github.com/royosherove/ajx/internal/reporter"
	"github.com/royosherove/ajx/internal/spec"
	"github.com/royosherove/ajx/internal/util"
)

// An agent can move the person's own Codex sign-in, or copy it, into any folder
// it can write to. Before ajx removes such a folder or takes it into the output
// folder, settleSignIns looks through it. The file is known by its identity, by
// its content (a move to another disk is a copy) or, when ajx was killed since,
// by what a sign-in of Codex looks like. When the person's file is not in its
// place any more, what is found is their only one: it goes into a folder of its
// own, outside the reports and any git repository, and the person is told.
// When it is in its place, what is found is a copy, and it does not go into the
// reports. Python: skills/ajx/lib/ajx/moved_sign_in.py.

// signInTree is a folder to look through. config: it is one that ajx gave
// Codex, so the auth.json in it is a sign-in whatever it holds.
type signInTree struct {
	path    string
	config  bool
	fixture string // the starting files: what looks like a sign-in there already is a sample
}

type foundSignIn struct {
	path   string
	rank   int    // the surest first: 0 the file or folder itself, 1 its content, 2 its looks
	home   string // the person's place, when it is known
	folder bool   // the person's whole folder
	given  bool   // ajx's own copy
	sum    [32]byte
	info   os.FileInfo
}

// keptSums are the sign-ins this process put aside: a second one with the same
// content is a copy.
var keptSums = struct {
	mu   sync.Mutex
	sums map[[32]byte]bool
}{sums: map[[32]byte]bool{}}

// looksLikeSignIn: Codex's own file, by its fields.
func looksLikeSignIn(data []byte) bool {
	fields := map[string]json.RawMessage{}
	if !bytes.HasPrefix(bytes.TrimLeft(data, " \t\r\n"), []byte("{")) || json.Unmarshal(data, &fields) != nil {
		return false
	}
	text := func(raw json.RawMessage) bool {
		s := ""
		return json.Unmarshal(raw, &s) == nil && s != ""
	}
	_, mode := fields["auth_mode"]
	key, keyed := fields["OPENAI_API_KEY"]
	_, dated := fields["last_refresh"]
	tokens := map[string]json.RawMessage{}
	_ = json.Unmarshal(fields["tokens"], &tokens)
	if text(tokens["refresh_token"]) && (mode || keyed || dated) {
		return true
	}
	for name := range fields {
		if !slices.Contains([]string{"auth_mode", "OPENAI_API_KEY", "tokens", "last_refresh"}, name) {
			return false
		}
	}
	return text(key)
}

// inPlace: the person has a sign-in at file, and it does not lie in one of trees.
func inPlace(file string, trees []signInTree, marks []util.SignInMark) bool {
	real, err := filepath.EvalSymlinks(file)
	if err != nil {
		return !errors.Is(err, fs.ErrNotExist)
	}
	there := slices.ContainsFunc(marks, func(mark util.SignInMark) bool { return mark.File == file && mark.Real == real })
	for _, tree := range trees {
		if root := resolvePath(tree.path); !there && (real == root || strings.HasPrefix(real, root+"/")) {
			return false // a link that leads into the agent's folder
		}
	}
	data, info, err := util.ReadSignIn(real)
	if err != nil {
		return errors.Is(err, os.ErrPermission)
	}
	for _, mark := range marks {
		if mark.File == file && (mark.Sum == sha256.Sum256(data) || len(data) > 2 && os.SameFile(mark.Info, info)) {
			return true
		}
	}
	fields := map[string]json.RawMessage{}
	_ = json.Unmarshal(data, &fields)
	for _, name := range []string{"tokens", "OPENAI_API_KEY", "last_refresh"} {
		if value := string(fields[name]); value != "" && value != "null" && value != `""` {
			return true // renewed, or signed in again
		}
	}
	return false
}

// settleSignIns does what the comment at the top says. places are the files of
// the person that were there when the attempt began. Without all, it does
// nothing while each of them is in its place.
func settleSignIns(sp M, places []string, trees []signInTree, all bool, log func(string)) error {
	marks := slices.DeleteFunc(util.SignInMarks(), func(mark util.SignInMark) bool { return !util.Contains(places, mark.File) })
	var missing []string
	there := map[string]os.FileInfo{} // no folder of an agent: a person can keep it where ajx looks
	for _, file := range places {
		if !inPlace(file, trees, marks) {
			missing = append(missing, file)
		} else if real, err := filepath.EvalSymlinks(file); err == nil {
			there[real], _ = os.Stat(real)
		}
	}
	if len(places) == 0 || len(missing) == 0 && !all {
		return nil
	}
	sums := map[[32]byte]string{}
	for _, file := range places {
		if data, _, err := util.ReadSignIn(file); err == nil && len(data) > 2 {
			sums[sha256.Sum256(data)] = file // it can be renewed since the attempt began
		}
	}
	for _, mark := range marks {
		sums[mark.Sum] = mark.File
	}
	look := signInLook{marks: marks, sums: sums, missing: missing, there: there}
	for _, tree := range trees {
		if st, err := os.Lstat(tree.path); err == nil && st.IsDir() {
			look.folder(tree.path, tree, st)
		}
	}
	defer look.close()
	slices.SortStableFunc(look.found, func(a, b foundSignIn) int { return a.rank - b.rank })
	var failed error
	for _, one := range look.found {
		if _, err := os.Lstat(one.path); err != nil {
			continue // it went with its folder
		}
		if err := settleOne(sp, one, missing, log); err != nil && failed == nil {
			failed = err
		}
	}
	return failed
}

func settleOne(sp M, one foundSignIn, missing []string, log func(string)) error {
	home := one.home
	if home == "" && len(missing) > 0 {
		home = missing[0]
	}
	only := util.Contains(missing, home)
	if st, ok := one.sys(); ok && !one.folder && one.rank == 0 && st.Nlink == 1 {
		only = true // the file itself, though another one is in its place now
	}
	keptSums.mu.Lock()
	defer keptSums.mu.Unlock()
	if !only || !one.folder && keptSums.sums[one.sum] {
		if err := writable(filepath.Dir(one.path), func() error { return os.Remove(one.path) }); err != nil {
			return fmt.Errorf("could not take a copy of your sign-in out of %s: %w", one.path, err)
		}
		if !one.given {
			log("left out of the reports, as it is or looks like a copy of a Codex sign-in: " + one.path)
		}
		return nil
	}
	root, err := util.SignInRoot(sp)
	if err != nil {
		return fmt.Errorf("your own sign-in is at %s; ajx left it there: %w", one.path, err)
	}
	aside, err := os.MkdirTemp(root, "kept-sign-in-")
	if err != nil {
		return fmt.Errorf("your own sign-in is at %s; ajx left it there: %w", one.path, err)
	}
	to, back := filepath.Join(aside, filepath.Base(home)), home
	if one.folder {
		to, back = filepath.Join(aside, "codex"), filepath.Dir(home)
	}
	err = writable(filepath.Dir(one.path), func() error {
		copied, err := moveTree(one.path, to)
		if err == nil && copied {
			err = removeOwnTree(one.path)
		}
		return err
	})
	if err != nil {
		if !lexists(to) {
			_ = os.Remove(aside)
		}
		return fmt.Errorf("your own sign-in is at %s; ajx could not move it out of there: %w", one.path, err)
	}
	if one.folder {
		if data, _, err := util.ReadSignIn(filepath.Join(to, filepath.Base(home))); err == nil {
			one.sum = sha256.Sum256(data)
		}
	}
	keptSums.sums[one.sum] = true
	util.TellSignIn(fmt.Sprintf("Your Codex sign-in is no longer at %s. ajx found it, or a copy of it, in a folder of the agent and did not "+
		"delete it or take it into the reports: it is now at %s. To put it back: mv %s %s", home, to, shellQuote(to), shellQuote(back)))
	return nil
}

func (one foundSignIn) sys() (*syscall.Stat_t, bool) {
	st, ok := one.info.Sys().(*syscall.Stat_t)
	return st, ok
}

func shellQuote(path string) string { return "'" + strings.ReplaceAll(path, "'", `'"'"'`) + "'" }

// writable runs act while the owner may change dir, and puts its mode back.
func writable(dir string, act func() error) error {
	if st, err := os.Lstat(dir); err == nil && st.IsDir() && st.Mode()&0o300 != 0o300 {
		if os.Chmod(dir, st.Mode().Perm()|0o700) == nil {
			defer os.Chmod(dir, st.Mode().Perm())
		}
	}
	return act()
}

// signInLook walks folders for sign-ins. It follows no link. What it cannot
// look at, as a folder of another user, it passes over.
type signInLook struct {
	marks   []util.SignInMark
	sums    map[[32]byte]string
	missing []string
	there   map[string]os.FileInfo
	found   []foundSignIn
	closed  []func() // puts the modes back of what an agent closed
}

func (l *signInLook) close() {
	for i := len(l.closed) - 1; i >= 0; i-- {
		l.closed[i]()
	}
}

func (l *signInLook) open(path string, st os.FileInfo, need fs.FileMode) {
	if mode := st.Mode().Perm(); mode&need != need && os.Chmod(path, mode|need) == nil {
		l.closed = append(l.closed, func() {
			if now, err := os.Lstat(path); err == nil && os.SameFile(now, st) {
				_ = os.Chmod(path, mode)
			}
		})
	}
}

func (l *signInLook) folder(dir string, tree signInTree, st os.FileInfo) {
	l.open(dir, st, 0o500)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	if home := l.wholeFolder(dir, st, entries); home != "" {
		l.found = append(l.found, foundSignIn{path: dir, home: home, folder: true, info: st})
		return
	}
	for _, e := range entries {
		path := filepath.Join(dir, e.Name())
		info, err := e.Info()
		if err != nil {
			continue
		}
		if info.IsDir() {
			if e.Name() != "objects" || filepath.Base(dir) != ".git" { // packed: nothing there can be known again
				l.folder(path, tree, info)
			}
		} else if info.Mode().IsRegular() && !l.inPlace(path, info) && info.Size() > 2 && info.Size() <= 1<<20 {
			l.file(path, info, tree)
		}
	}
}

func (l *signInLook) inPlace(path string, info os.FileInfo) bool {
	for real, st := range l.there {
		if st != nil && os.SameFile(st, info) && resolvePath(path) == real {
			return true
		}
	}
	return false
}

// wholeFolder is the person's sign-in file when dir is the folder it lay in,
// moved here as a whole.
func (l *signInLook) wholeFolder(dir string, st os.FileInfo, entries []os.DirEntry) string {
	for _, home := range l.missing {
		if lexists(filepath.Dir(home)) {
			continue
		}
		if util.OriginalFolder(st) {
			return home
		}
		signIn, more := false, false
		for _, e := range entries {
			signIn = signIn || e.Name() == filepath.Base(home)
			more = more || util.Contains([]string{"config.toml", "history.jsonl", "sessions"}, e.Name())
		}
		if signIn && more {
			return home
		}
	}
	return ""
}

func (l *signInLook) file(path string, info os.FileInfo, tree signInTree) {
	given := tree.config && path == filepath.Join(tree.path, "auth.json")
	one := foundSignIn{path: path, rank: 3, info: info, given: given}
	for _, mark := range l.marks {
		if os.SameFile(mark.Info, info) {
			one.rank, one.home = 0, mark.File
		}
	}
	l.open(path, info, 0o400)
	data, _, err := util.ReadSignIn(path)
	if err != nil {
		if one.rank == 0 {
			l.found = append(l.found, one)
		}
		return
	}
	one.sum = sha256.Sum256(data)
	if home, ok := l.sums[one.sum]; ok && one.rank > 1 {
		one.rank, one.home = 1, home
	}
	if one.rank == 3 && (given && len(l.missing) > 0 || looksLikeSignIn(data)) {
		one.rank = 2
	}
	if one.rank == 2 && tree.fixture != "" {
		if sample, err := os.ReadFile(filepath.Join(tree.fixture, strings.TrimPrefix(path, tree.path))); err == nil && bytes.Equal(sample, data) {
			return
		}
	}
	if one.rank < 3 {
		l.found = append(l.found, one)
	}
}

// signInTrees are the folders of this attempt that an agent wrote to.
func (r *Run) signInTrees() (trees []signInTree) {
	for _, key := range []string{"config_dir", "home_dir", "workspace", "cache_dir"} {
		if original := util.S(r.paths()[key]); original != "" && r.ownedPath(original) {
			tree := signInTree{path: util.OrStr(util.S(r.archived()[key]), original), config: key == "config_dir"}
			if key == "workspace" {
				tree.fixture = util.S(util.Get(r.Spec, "task", "fixture_dir"))
			}
			trees = append(trees, tree)
		}
	}
	return trees
}

// signInPlaces are the person's sign-in files that were there when the attempt
// was prepared.
func (r *Run) signInPlaces() []string {
	if _, noted := r.State["sign_in_files"]; noted {
		return util.Strings(r.State["sign_in_files"])
	}
	places := util.NotedSignIns(r.Spec)
	if copier, ok := r.Auth.(plugin.SignInCopier); ok { // an attempt of an older ajx
		places = append(places, copier.SignInSource())
	}
	return places
}

// settleSignIns is settleSignIns for this attempt.
func (r *Run) settleSignIns(all bool) error {
	return settleSignIns(r.Spec, r.signInPlaces(), r.signInTrees(), all, func(m string) { r.Log(fmt.Sprintf("[%s] SIGN-IN: %s", r.RunID, m)) })
}

// signInMissing: one of the person's sign-ins is not in its place any more.
func (r *Run) signInMissing() bool {
	marks, trees := util.SignInMarks(), r.signInTrees()
	return slices.ContainsFunc(r.signInPlaces(), func(file string) bool { return !inPlace(file, trees, marks) })
}

// anySignInMissing asks that of all that this process noted.
func anySignInMissing() bool {
	marks := util.SignInMarks()
	return slices.ContainsFunc(marks, func(mark util.SignInMark) bool { return !inPlace(mark.File, nil, marks) })
}

// settleReporter is settleSignIns for the folders of one report call: the
// private one that held its sign-in, and its working folder in the reports.
func settleReporter(sp M, scratch, private string) error {
	places := util.NotedSignIns(sp)
	rep := util.MapOr(sp["reporter"])
	if auth, err := spec.AuthFor(sp, M{"id": "reporter", "harness": rep["harness"], "auth": rep["auth"]}, ""); err == nil {
		if copier, ok := auth.(plugin.SignInCopier); ok && private != "" && lexists(filepath.Join(private, "auth.json")) {
			places = append(places, copier.SignInSource()) // it was there when the copy was made
		}
	}
	trees := []signInTree{{path: scratch}}
	if private != "" {
		trees = append(trees, signInTree{path: private, config: true})
	}
	return settleSignIns(sp, places, trees, true, func(string) {})
}

func init() { reporter.SettleSignIns = settleReporter }
