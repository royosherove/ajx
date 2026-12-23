package runner

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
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
// by what a sign-in of Codex looks like. Only what the person has all the same
// is removed: a file with the content of the one in its place, or of one that
// was put aside. Anything else can be the only one: it goes into a folder of its
// own, outside the reports and any git repository, and the person is told.
// Python: skills/ajx/lib/ajx/moved_sign_in.py.

// signInTree is a folder to look through. home: it is one that ajx gave Codex,
// and the auth.json in it began as a copy of that file. fixture: the starting
// files; what looks like a sign-in there already is a sample.
type signInTree struct {
	path, home, fixture string
}

// signInWatch is what is known of the person's sign-ins from before the agent
// ran: the files that were there, and the folders (util.FolderMarks). seen: by
// this process, so it knows the files themselves too.
type signInWatch struct {
	files, folders []string
	seen           bool
}

type foundSignIn struct {
	path   string
	rank   int    // the surest first: 0 the file or folder itself, 1 its content, 2 its looks
	home   string // the person's place, when it is known
	folder bool   // the person's whole folder
	given  bool   // ajx's own copy, or what an agent put over it
	sum    [32]byte
	info   os.FileInfo
}

// putAside are the sign-ins of this process that lie in a folder of their own,
// by content, and the places that a note told a way back to.
var putAside = struct {
	mu    sync.Mutex
	paths map[[32]byte]string
	homes map[string]bool
}{paths: map[[32]byte]string{}, homes: map[string]bool{}}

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
	_, keyed := fields["OPENAI_API_KEY"]
	_, dated := fields["last_refresh"]
	tokens := map[string]json.RawMessage{}
	_ = json.Unmarshal(fields["tokens"], &tokens)
	if text(tokens["refresh_token"]) && (keyed || dated || text(fields["auth_mode"])) {
		return true
	}
	if !text(fields["auth_mode"]) {
		return false
	}
	for _, name := range []string{"OPENAI_API_KEY", "tokens", "agent_identity", "personal_access_token", "bedrock_api_key", "bedrock_access_keys"} {
		if value := string(fields[name]); value != "" && value != "null" && value != "{}" && value != `""` {
			return true
		}
	}
	return false
}

// telling: a file with this content can be known by it. "{}" says nothing.
func telling(data []byte) bool { return len(data) >= 20 || looksLikeSignIn(data) }

// unread is the sum of a file that could not be read.
var unread [32]byte

// place is what lies where the person has a sign-in.
type place struct {
	sound bool // it is the one that was noted, or looks like one
	known bool // sum is that of what lies there, and tells it from others
	link  bool // the person's own link is gone, the file it led to is not
	sum   [32]byte
	real  string
	info  os.FileInfo
}

// lookAtPlace: seen says that this process noted the files before the agent ran.
// Else what lies there now proves nothing by being there.
func lookAtPlace(file string, trees []signInTree, marks []util.SignInMark, seen bool) (at place) {
	real, err := filepath.EvalSymlinks(file)
	if err != nil {
		for _, mark := range marks {
			if seen && mark.File == file && mark.Real != file && !lexists(file) {
				if data, info, err := util.ReadSignIn(mark.Real); err == nil && mark.Sum == sha256.Sum256(data) {
					return place{sound: true, known: telling(data), link: true, sum: mark.Sum, real: mark.Real, info: info}
				}
			}
		}
		return at
	}
	there := seen && slices.ContainsFunc(marks, func(mark util.SignInMark) bool { return mark.File == file && mark.Real == real })
	for _, tree := range trees {
		if root := resolvePath(tree.path); !there && !strings.HasPrefix(file, root+"/") && (real == root || strings.HasPrefix(real, root+"/")) {
			return at // a link that leads into the agent's folder
		}
	}
	data, info, err := util.ReadSignIn(real)
	if err != nil {
		return at
	}
	at = place{known: telling(data), sum: sha256.Sum256(data), real: real, info: info, sound: looksLikeSignIn(data)}
	for _, mark := range marks {
		at.sound = at.sound || seen && mark.File == file && mark.Sum == at.sum
	}
	return at
}

// unsettled: one of the files is not sound in its place, or a folder of the
// person is gone from its own.
func (w signInWatch) unsettled(trees []signInTree) bool {
	marks := util.SignInMarks()
	return len(util.MovedFolders(w.folders)) > 0 || slices.ContainsFunc(w.files, func(file string) bool {
		at := lookAtPlace(file, trees, marks, w.seen)
		return !at.sound || at.link
	})
}

// settleSignIns does what the comment at the top says. Without all, it does
// nothing while everything of the person is in its place. After a kill only the
// folders can tell that: what is in its place may have come later.
func settleSignIns(sp M, watch signInWatch, trees []signInTree, all bool, log func(string)) error {
	files, seen := watch.files, watch.seen
	if !watch.unsettled(trees) && (!all && seen || len(files) == 0) {
		return nil
	}
	marks := slices.DeleteFunc(util.SignInMarks(), func(mark util.SignInMark) bool { return !util.Contains(files, mark.File) })
	look := signInLook{seen: seen, marks: marks, moved: util.MovedFolders(watch.folders), places: map[string]place{}, sums: map[[32]byte]string{}}
	for _, file := range files {
		at := lookAtPlace(file, trees, marks, seen)
		look.places[file] = at
		if at.known {
			look.sums[at.sum] = file
		}
		if !at.sound {
			look.missing = append(look.missing, file)
		}
		if at.link {
			util.TellSignIn("The link " + file + " is gone. Your Codex sign-in itself is still at " + at.real + ". To put the link back: ln -s " +
				shellQuote(at.real) + " " + shellQuote(file))
		}
	}
	if seen {
		for _, mark := range marks {
			look.sums[mark.Sum] = mark.File
		}
	}
	defer look.close()
	for _, tree := range trees {
		if st, err := os.Lstat(tree.path); err == nil && st.IsDir() {
			look.folder(tree.path, tree, st)
		}
	}
	order := func(one foundSignIn) int { // a folder goes back first: the way back of a file leads into it
		if one.folder {
			return -1
		}
		return one.rank
	}
	slices.SortStableFunc(look.found, func(a, b foundSignIn) int { return order(a) - order(b) })
	var failed error
	for _, one := range look.found {
		if _, err := os.Lstat(one.path); err != nil {
			continue // it went with its folder
		}
		if err := look.settle(sp, one, log); err != nil && failed == nil {
			failed = err
		}
	}
	return failed
}

func (l *signInLook) settle(sp M, one foundSignIn, log func(string)) error {
	putAside.mu.Lock()
	defer putAside.mu.Unlock()
	if at := l.places[one.home]; one.given && at.sound && (l.seen || at.known && at.sum == one.sum) {
		return nil // ajx's own clean-up takes it, when the agent needs it no more
	}
	redundant := false
	for _, at := range l.places {
		redundant = redundant || at.known && at.sum == one.sum
	}
	if aside := putAside.paths[one.sum]; aside != "" && lexists(aside) {
		redundant = true
	}
	if redundant && !one.folder && one.sum != unread {
		if err := writable(filepath.Dir(one.path), func() error { return os.Remove(one.path) }); err != nil {
			return fmt.Errorf("could not take a copy of your own sign-in out of %s: %w", one.path, err)
		}
		if !one.given {
			log("left out of the reports, as it is a copy of your Codex sign-in: " + one.path)
		}
		return nil
	}
	root, err := util.SignInRoot(sp)
	if err != nil {
		return fmt.Errorf("your own sign-in may be at %s; ajx left it there: %w", one.path, err)
	}
	aside, err := os.MkdirTemp(root, "kept-sign-in-")
	if err != nil {
		return fmt.Errorf("your own sign-in may be at %s; ajx left it there: %w", one.path, err)
	}
	to := filepath.Join(aside, "auth.json")
	if one.folder {
		to = filepath.Join(aside, "codex")
	}
	err = writable(filepath.Dir(one.path), func() error {
		if one.folder {
			_ = os.Chmod(one.path, one.info.Mode().Perm()|0o700) // a closed folder cannot go to another one
		}
		copied, err := moveTree(one.path, to)
		if err == nil && copied {
			err = removeOwnTree(one.path)
		}
		return err
	})
	if err != nil {
		if !lexists(to) {
			_ = os.Remove(aside)
			return fmt.Errorf("your own sign-in may be at %s; ajx could not move it out of there: %w", one.path, err)
		}
		return fmt.Errorf("your own sign-in may be at %s, and a whole copy of it at %s; ajx could not remove the first: %w", one.path, to, err)
	}
	file := to
	if one.folder { // what lies in it is put aside with it
		l.aside = true
		file = filepath.Join(to, "auth.json")
		if data, _, err := util.ReadSignIn(file); err == nil && telling(data) {
			one.sum = sha256.Sum256(data)
		} else {
			file = ""
		}
	}
	if file != "" && one.sum != unread {
		putAside.paths[one.sum] = file
	}
	note := l.note(one, to)
	log(note)
	util.TellSignIn(note)
	return nil
}

// note tells the person what lies at to now, and how it gets back.
func (l *signInLook) note(one foundSignIn, to string) string {
	const end = " ajx did not delete it or take it into the reports: it is now at "
	home := one.home
	if home == "" && len(l.missing) == 1 {
		home = l.missing[0]
	}
	switch {
	case one.folder:
		text := "Your folder " + home + " was moved into a folder of the agent." + end + to + "."
		if lexists(home) {
			return text + " There is another " + home + " now: look what is in both before you put it back."
		}
		return text + wayBack(to, home)
	case home == "" && len(l.missing) > 1:
		return "Your Codex sign-ins are not in their place any more: " + strings.Join(l.missing, ", ") + ". ajx found one, or a copy of one, in a folder " +
			"of the agent." + end + to + ". Look whose it is before you put it back."
	case one.given && l.places[home].sound:
		return "A run was killed, and ajx's copy of your Codex sign-in in it is not what lies at " + home + " now: Codex renewed the copy, or an agent " +
			"changed one of the two." + end + to + ". If Codex says that you are signed out, try this one: mv -i " + shellQuote(to) + " " +
			shellQuote(home) + ". If you do not need it, delete it."
	case home == "" || l.places[home].sound:
		return "A file in a folder of the agent is, or looks like, a Codex sign-in that is not the one you have now." + end + to +
			". If you do not need it, delete it."
	}
	text := "Your Codex sign-in is no longer at " + home + ". ajx found it, or a copy of it, in a folder of the agent." + end + to + "."
	if lexists(home) {
		text = "What lies at " + home + " is not the Codex sign-in you had. ajx found that one, or a copy of it, in a folder of the agent." + end + to + "."
	}
	if putAside.homes[home] {
		return text + " There is more than one of them: look which one is right before you put it back."
	}
	putAside.homes[home] = true
	for _, mark := range l.marks {
		if mark.File == home && l.seen && lexists(home) { // past a link of the person's own, such as to a folder of settings
			home = mark.Real
		}
	}
	if l.aside {
		return text + " Put the folder back first, then this file: mv -i " + shellQuote(to) + " " + shellQuote(home)
	}
	return text + wayBack(to, home)
}

func wayBack(from, home string) string {
	command := "mv -i " + shellQuote(from) + " " + shellQuote(home)
	if !lexists(filepath.Dir(home)) {
		command = "mkdir -p " + shellQuote(filepath.Dir(home)) + " && " + command
	}
	return " To put it back: " + command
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
	seen    bool // by this process, before the agent ran
	marks   []util.SignInMark
	places  map[string]place    // of the person's files
	missing []string            // those that are not sound there
	moved   map[string]string   // the places of the person's folders that are not there, by util.FolderID
	sums    map[[32]byte]string // the person's files by what they held or hold
	samples map[[32]byte]bool   // of the starting files, read when first needed
	found   []foundSignIn
	closed  []func() // puts the modes back of what an agent closed
	aside   bool     // a whole folder was put aside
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
	if home := l.wholeFolder(dir, tree, st, entries); home != "" {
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

// inPlace: a person can keep the sign-in in a folder where ajx looks.
func (l *signInLook) inPlace(path string, info os.FileInfo) bool {
	for _, at := range l.places {
		if at.info != nil && os.SameFile(at.info, info) && resolvePath(path) == at.real {
			return true
		}
	}
	return false
}

// wholeFolder is the place of the person's folder when dir is that one, moved
// here as a whole. One that went to another disk has another number: it is
// known by what lies in it. The folder that ajx gave Codex looks the same, so
// its own top is not asked that.
func (l *signInLook) wholeFolder(dir string, tree signInTree, st os.FileInfo, entries []os.DirEntry) string {
	if home := l.moved[util.FolderID(st)]; home != "" {
		return home
	}
	more := false
	for _, e := range entries {
		more = more || util.Contains([]string{"config.toml", "history.jsonl", "sessions"}, e.Name())
	}
	if dir == tree.path || !more {
		return ""
	}
	data, _, err := util.ReadSignIn(filepath.Join(dir, "auth.json"))
	if err != nil || !looksLikeSignIn(data) || l.sample(tree.fixture, sha256.Sum256(data)) {
		return ""
	}
	for _, home := range l.missing {
		if !lexists(filepath.Dir(home)) {
			return filepath.Dir(home)
		}
	}
	return ""
}

func (l *signInLook) file(path string, info os.FileInfo, tree signInTree) {
	one := foundSignIn{path: path, rank: 3, info: info}
	if tree.home != "" && path == filepath.Join(tree.path, "auth.json") {
		if _, had := l.places[tree.home]; !had {
			return // the agent's own: the person had none
		}
		one.given, one.home, one.rank = true, tree.home, 2
	}
	for _, mark := range l.marks {
		if os.SameFile(mark.Info, info) {
			one.rank, one.home, one.given = 0, mark.File, false
		}
	}
	l.open(path, info, 0o400)
	data, _, err := util.ReadSignIn(path)
	if err != nil {
		if one.rank < 3 {
			l.found = append(l.found, one)
		}
		return
	}
	one.sum = sha256.Sum256(data)
	if home, ok := l.sums[one.sum]; ok && one.rank > 1 && telling(data) {
		one.rank, one.home = 1, home
	}
	if one.rank == 3 && looksLikeSignIn(data) {
		one.rank = 2
	}
	if one.rank > 0 && one.rank < 3 && !one.given && l.sample(tree.fixture, one.sum) {
		return
	}
	if one.rank < 3 {
		l.found = append(l.found, one)
	}
}

// sample: the starting files hold a file with this content.
func (l *signInLook) sample(fixture string, sum [32]byte) bool {
	if l.samples == nil {
		l.samples = map[[32]byte]bool{}
		if fixture != "" {
			_ = filepath.WalkDir(fixture, func(path string, d fs.DirEntry, err error) error {
				if err != nil || d.IsDir() {
					return nil
				}
				if data, _, err := util.ReadSignIn(path); err == nil && telling(data) {
					l.samples[sha256.Sum256(data)] = true
				}
				return nil
			})
		}
	}
	return l.samples[sum]
}

// tellPutAside says again where an earlier run put a sign-in, as long as one is
// missing: the command that did it may have been killed before it said so.
func tellPutAside(sp M) {
	var missing, aside []string
	for _, file := range util.SignInFiles(sp) {
		if !lexists(file) && !util.Contains(missing, file) {
			missing = append(missing, file)
		}
	}
	for _, root := range util.SignInRootsOf(sp) {
		for _, name := range []string{"auth.json", "codex"} {
			found, _ := filepath.Glob(filepath.Join(globQuote(root), "kept-sign-in-*", name))
			for _, path := range found {
				if st, err := os.Lstat(path); err == nil {
					if own, ok := st.Sys().(*syscall.Stat_t); ok && int(own.Uid) == os.Geteuid() {
						aside = append(aside, path)
					}
				}
			}
		}
	}
	if len(missing) > 0 && len(aside) > 0 {
		util.TellSignIn("There is no Codex sign-in at " + strings.Join(missing, ", ") + ". An earlier run put this aside for you: " + strings.Join(aside, ", ") + ".")
	}
}

var globMeta = strings.NewReplacer(`\`, `\\`, "*", `\*`, "?", `\?`, "[", `\[`)

func globQuote(path string) string { return globMeta.Replace(path) }

// signInTrees are the folders of this attempt that an agent wrote to.
func (r *Run) signInTrees() (trees []signInTree) {
	for _, key := range []string{"config_dir", "home_dir", "workspace", "cache_dir"} {
		if r.copied && util.S(r.archived()[key]) == "" {
			continue // it belongs to the folder this one is a copy of
		}
		if original := util.S(r.paths()[key]); original != "" && r.ownedPath(original) {
			tree := signInTree{path: util.OrStr(util.S(r.archived()[key]), original)}
			if copier, ok := r.Auth.(plugin.SignInCopier); ok && key == "config_dir" {
				tree.home = copier.SignInSource()
			}
			if key == "workspace" {
				tree.fixture = util.S(util.Get(r.Spec, "task", "fixture_dir"))
			}
			trees = append(trees, tree)
		}
	}
	return trees
}

// watchSignIns notes what there is of the person's before the agent runs. A
// process that goes on with an attempt has seen it too, unless an earlier one
// was killed with its agent.
func (r *Run) watchSignIns(fresh bool) {
	if !fresh && (r.done("archive") || r.Status("execute") != "" && r.State["sign_ins_settled"] != true) {
		return
	}
	files, marks := []any{}, util.SignInMarks()
	for _, file := range util.NotedSignIns(r.Spec) {
		if lookAtPlace(file, nil, marks, true).sound {
			files = append(files, file)
		}
	}
	folders := []any{}
	for _, mark := range util.FolderMarks() {
		if len(util.MovedFolders([]string{mark})) == 0 { // else an earlier attempt settles it
			folders = append(folders, mark)
		}
	}
	// Where, never what: a later ajx can tell whether one is gone.
	r.State["sign_in_files"], r.State["sign_in_folders"], r.State["sign_ins_settled"] = files, folders, false
	r.prepared = true
}

func (r *Run) signInWatch() signInWatch {
	if _, noted := r.State["sign_in_files"]; noted {
		return signInWatch{util.Strings(r.State["sign_in_files"]), util.Strings(r.State["sign_in_folders"]), r.prepared}
	}
	files := util.NotedSignIns(r.Spec)
	if copier, ok := r.Auth.(plugin.SignInCopier); ok { // an attempt of an older ajx
		files = append(files, copier.SignInSource())
	}
	return signInWatch{files: files}
}

// settleSignIns is settleSignIns for this attempt.
func (r *Run) settleSignIns(all bool) error {
	return settleSignIns(r.Spec, r.signInWatch(), r.signInTrees(), all, func(m string) { r.Log(fmt.Sprintf("[%s] SIGN-IN: %s", r.RunID, m)) })
}

// signInsSettled writes down that nothing of the person's is left in the
// folders of this attempt, once no agent of it runs.
func (r *Run) signInsSettled() {
	if settled, noted := r.State["sign_ins_settled"]; noted && settled != true && !util.WorkerMayRun(r.State) && r.settleSignIns(false) == nil {
		r.State["sign_ins_settled"] = true
		_ = r.save()
	}
}

// settleReporter is settleSignIns for the folders of one report call: the
// private one that held its sign-in, and its working folder in the reports.
func settleReporter(sp M, scratch, private string, folders []string, seen bool) error {
	files, home := util.NotedSignIns(sp), ""
	rep := util.MapOr(sp["reporter"])
	if auth, err := spec.AuthFor(sp, M{"id": "reporter", "harness": rep["harness"], "auth": rep["auth"]}, ""); err == nil {
		if copier, ok := auth.(plugin.SignInCopier); ok && private != "" && lexists(filepath.Join(private, "auth.json")) {
			home = copier.SignInSource() // it was there when the copy was made
			if !util.Contains(files, home) {
				files = append(files, home)
			}
		}
	}
	trees := []signInTree{{path: scratch}}
	if private != "" {
		trees = append(trees, signInTree{path: private, home: home})
	}
	return settleSignIns(sp, signInWatch{files, folders, seen}, trees, true, func(string) {})
}

func init() {
	reporter.SettleSignIns = func(sp M, scratch, private string) error {
		return settleReporter(sp, scratch, private, util.FolderMarks(), true)
	}
}
