package runner

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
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
// its content (a move to another disk is a copy) or by what a sign-in of Codex
// looks like: after a kill nothing else is known, and an agent can have signed
// in itself. Only what the person has all the same is removed: a file with the
// content of the one in its place, or of one that was put aside. Anything else
// can be the only one: it goes into a folder of its own, outside the reports and
// any git repository, and the person is told.
// Python: skills/ajx/lib/ajx/moved_sign_in.py.

// signInTree is a folder to look through. home: it is one that ajx gave Codex,
// and the auth.json in it began as a copy of that file. fixture: the starting
// files; what looks like a sign-in there already is a sample. number: the
// util.FolderID that ajx made it with. stays: nothing removes it before the
// archive, and checks and the teardown can need what is in it.
type signInTree struct {
	path, home, fixture, number string
	stays                       bool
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
	homes map[string]bool // also those of whole folders
	made  map[string]bool // where they lie
}{made: map[string]bool{}, paths: map[[32]byte]string{}, homes: map[string]bool{}}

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
	mode := ""
	_ = json.Unmarshal(fields["auth_mode"], &mode)
	codex := codexMode.MatchString(mode)
	object := func(raw json.RawMessage) map[string]json.RawMessage {
		found := map[string]json.RawMessage{}
		_ = json.Unmarshal(raw, &found)
		return found
	}
	tokens := object(fields["tokens"])
	if text(tokens["refresh_token"]) && (keyed || dated || codex) {
		return true
	}
	if !codex {
		return false
	}
	if key := ""; json.Unmarshal(fields["OPENAI_API_KEY"], &key) == nil && key != "" && !strings.HasPrefix(key, "$") {
		return true
	}
	for _, name := range []string{"agent_identity", "personal_access_token", "bedrock_api_key", "bedrock_access_keys"} {
		if text(fields[name]) || len(object(fields[name])) > 0 {
			return true
		}
	}
	return text(tokens["access_token"]) || text(tokens["id_token"])
}

// codexMode: the values that Codex gives auth_mode. Other programs have the
// field too.
var codexMode = regexp.MustCompile(`(?i)^(api_?key|chatgpt|agent|personal|bedrock)`)

// telling: a file with this content can be known by it. "{}" says nothing.
func telling(data []byte) bool { return len(data) >= 20 || looksLikeSignIn(data) }

// unread is the sum of a file that could not be read.
var unread [32]byte

// place is what lies where the person has a sign-in.
type place struct {
	sound bool // it is the one that was noted, or looks like one
	known bool // sum is that of what lies there, and tells it from others
	link  bool // the person's own link is gone, the file it led to is not
	full  bool // it looks like one, and is more than a key
	key   bool // util.KeyOnly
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
	at = place{known: telling(data), sum: sha256.Sum256(data), real: real, info: info, full: looksLikeSignIn(data), key: util.KeyOnly(data)}
	noted := false
	for _, mark := range marks {
		if seen && mark.File == file {
			noted = true
			at.sound = at.sound || mark.Sum == at.sum || at.key && mark.Key
		}
	}
	at.sound = at.sound || at.full || at.key && !noted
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
// folders can tell that: what is in its place may have come later. The same
// goes for a place where ajx knew of no sign-in: the person can have signed in
// since, or another agent had it away for a while.
func settleSignIns(sp M, watch signInWatch, trees []signInTree, all bool, log func(string)) error {
	seen, files, absent := watch.seen, slices.Clone(watch.files), []string{}
	for _, file := range util.SignInFiles(sp) {
		if !util.Contains(files, file) {
			files = append(files, file)
			if at := lookAtPlace(file, trees, nil, false); !at.sound {
				absent = append(absent, file)
			}
		}
	}
	early := !all && seen && !watch.unsettled(trees)
	if early && len(absent) == 0 {
		return nil
	}
	marks := slices.DeleteFunc(util.SignInMarks(), func(mark util.SignInMark) bool { return !util.Contains(files, mark.File) })
	look := signInLook{all: all, seen: seen, marks: marks, absent: absent, moved: util.MovedFolders(watch.folders), places: map[string]place{}, sums: map[[32]byte]string{}}
	for _, file := range files {
		at := lookAtPlace(file, trees, marks, seen)
		look.places[file] = at
		if at.known {
			look.sums[at.sum] = file
		}
		if util.Contains(watch.files, file) {
			if !at.sound {
				look.missing = append(look.missing, file)
			}
			look.keys = look.keys || !at.full && !(seen && slices.ContainsFunc(marks, func(mark util.SignInMark) bool { return mark.File == file }))
		}
		if at.link {
			link, to := file, at.real
			if !lexists(filepath.Dir(file)) && filepath.Base(file) == filepath.Base(to) { // it was the folder that is a link
				link, to = filepath.Dir(file), filepath.Dir(to)
			}
			util.TellSignIn("The link " + link + " is gone. Your Codex sign-in itself is still at " + at.real + ". To put the link back: ln -s " +
				shellQuote(to) + " " + shellQuote(link))
		}
	}
	if seen {
		for _, mark := range marks { // of two with the same content, the one that is gone
			if _, there := look.sums[mark.Sum]; !there || !look.places[mark.File].sound {
				look.sums[mark.Sum] = mark.File
			}
		}
	}
	defer look.close()
	look.findFolders(trees)
	for _, tree := range trees {
		if early && tree.stays {
			continue
		}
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
	gone := one.rank < 2 && one.home != "" && !l.places[one.home].sound // a second place of the person with the same content is no reason
	for file, at := range l.places {
		redundant = redundant || at.known && at.sum == one.sum && (!gone || file == one.home)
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
			if one.folder {
				return fmt.Errorf("your own sign-in, with its whole folder %s, may be at %s; ajx could not move it out of there: %w.%s", one.home, one.path, err, l.wayBack(one.path, one.home))
			}
			return fmt.Errorf("your own sign-in may be at %s; ajx could not move it out of there: %w", one.path, err)
		}
		return fmt.Errorf("your own sign-in may be at %s, and a whole copy of it at %s; ajx could not remove the first: %w", one.path, to, err)
	}
	putAside.made[to] = true
	file := to
	if one.folder { // what lies in it is put aside with it
		l.aside = true
		putAside.homes[one.home] = true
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
	note := l.note(sp, one, to)
	log(note)
	if one.folder { // before what other attempts say of a file that belongs in it
		util.TellSignInFirst(note)
	} else {
		util.TellSignIn(note)
	}
	return nil
}

// note tells the person what lies at to now, and how it gets back.
func (l *signInLook) note(sp M, one foundSignIn, to string) string {
	end := " ajx did not delete it or take it into the reports: it is now at " + to
	for _, short := range []string{"/tmp", "/private/tmp", "/private/var/folders", "/dev/shm", "/run"} {
		if strings.HasPrefix(resolvePath(to), short+"/") {
			end += " (a restart can empty that folder)"
		}
	}
	home := one.home
	if home == "" && len(l.missing) == 1 {
		home = l.missing[0]
	} else if home == "" && len(l.missing) == 0 {
		var sound []string
		for file, at := range l.places {
			if at.sound {
				sound = append(sound, file)
			}
		}
		if len(sound) == 0 && len(l.absent) > 0 {
			home = l.absent[0]
		} else if len(sound) == 1 && !l.seen {
			home = sound[0]
		}
	}
	if one.folder {
		text := "Your folder " + home + " was moved into a folder of the agent." + end + "."
		if one.rank > 0 {
			text = "There is no " + home + " any more, and a folder that looks like it was in a folder of the agent." + end + "."
		}
		if _, err := os.Stat(home); err == nil {
			return text + " There is another " + home + " now: look what is in both before you put it back."
		}
		for _, other := range keptAside(sp) {
			if filepath.Base(other) == "codex" && !putAside.made[other] { // a kill came between the copy to another disk and the end of this one
				return text + " An earlier run put aside " + other + ": this one can be what was left of it. Look what is in both, and put the whole one back to " + home + "."
			}
		}
		return text + l.wayBack(to, home)
	}
	switch {
	case home == "" && len(l.missing) > 1:
		return "Your Codex sign-ins are not in their place any more: " + strings.Join(l.missing, ", ") + ". ajx found one, or a copy of one, in a folder " +
			"of the agent." + end + ". Look whose it is before you put it back."
	case home != "" && l.places[home].sound && (one.rank < 2 || one.given || !l.seen):
		return "A Codex sign-in in a folder of the agent is not the same as what lies at " + home + " now: Codex renewed one of the two, or " +
			"somebody changed one." + end + ". If Codex says that you are signed out, try this one: mv -i " + shellQuote(to) + " " +
			shellQuote(home) + ". If you do not need it, delete it."
	case home == "" || l.places[home].sound:
		return "A file in a folder of the agent is, or looks like, a Codex sign-in that is not the one you have now. It was " + one.path + "." + end +
			". If you do not need it, delete it."
	case util.Contains(l.absent, home):
		return "A file in a folder of the agent looks like a Codex sign-in, and there is none at " + home + ". It was " + one.path + "." + end +
			". If it is not yours, delete it." + l.wayBack(to, home)
	}
	text := "Your Codex sign-in is no longer at " + home + ". ajx found it, or a copy of it, in a folder of the agent." + end + "."
	if _, err := os.Lstat(home); err == nil {
		text = "What lies at " + home + " is not the Codex sign-in you had. ajx found that one, or a copy of it, in a folder of the agent." + end + "."
	} else if errors.Is(err, os.ErrPermission) {
		text = "ajx cannot look at " + home + ": an agent may have closed the folder (to open it: chmod u+rwx " + shellQuote(filepath.Dir(home)) +
			"). A Codex sign-in was in a folder of the agent." + end + ". Do this only if yours is gone."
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
	return text + l.wayBack(to, home)
}

// wayBack is the command that puts from back to home. What an agent left in the
// way is a link: the person's own place was a folder (util.FolderMarks).
func (l *signInLook) wayBack(from, home string) string {
	command, dir := "mv -i "+shellQuote(from)+" "+shellQuote(home), filepath.Dir(home)
	for _, place := range l.moved {
		if st, err := os.Lstat(place); err == nil && st.Mode()&os.ModeSymlink != 0 && (place == home || place == dir) {
			command = "rm " + shellQuote(place) + " && "
			if place == dir {
				command += "mkdir -p " + shellQuote(dir) + " && "
			}
			return " To put it back: " + command + "mv -i " + shellQuote(from) + " " + shellQuote(home)
		}
	}
	if _, err := os.Stat(dir); errors.Is(err, os.ErrNotExist) {
		if to, err := os.Readlink(dir); err == nil { // the person's own link, to a folder that is gone
			if dir = filepath.Join(filepath.Dir(dir), to); filepath.IsAbs(to) {
				dir = to
			}
		}
		command = "mkdir -p " + shellQuote(dir) + " && " + command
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
	all       bool // it is the look before the archive: until then what is known by its looks only stays in the workspace
	seen      bool // by this process, before the agent ran
	marks     []util.SignInMark
	places    map[string]place             // of the person's files
	missing   []string                     // those that are not sound there
	absent    []string                     // the places where ajx knew of none, and there is none
	moved     map[string]string            // the places of the person's folders that are not there, by util.FolderID
	sums      map[[32]byte]string          // the person's files by what they held or hold
	keys      bool                         // the person's own can be util.KeyOnly
	samples   map[string]map[[32]byte]bool // of the starting files by their folder, read when first needed
	found     []foundSignIn
	closed    []func()        // puts the modes back of what an agent closed
	byNumbers map[string]bool // the places of folders that were found by their number
	aside     bool            // a whole folder was put aside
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
	if home, byLooks := l.wholeFolder(dir, tree, st, entries); home != "" {
		one := foundSignIn{path: dir, home: home, folder: true, info: st}
		if byLooks {
			one.rank = 2
		}
		l.found = append(l.found, one)
		return
	}
	for _, e := range entries {
		path := filepath.Join(dir, e.Name())
		info, err := e.Info()
		if err != nil {
			continue
		}
		if info.IsDir() {
			l.folder(path, tree, info)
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

// findFolders notes which folders of the person lie in trees by their number:
// no other is taken for one of them by its looks.
func (l *signInLook) findFolders(trees []signInTree) {
	l.byNumbers = map[string]bool{}
	for _, tree := range trees {
		if len(l.moved) == 0 {
			return
		}
		_ = filepath.WalkDir(tree.path, func(path string, d fs.DirEntry, err error) error {
			if err == nil && d.IsDir() {
				if st, err := d.Info(); err == nil && l.moved[util.FolderID(st)] != "" {
					if entries, _ := os.ReadDir(path); l.byNumber(st, entries) != "" {
						l.byNumbers[l.moved[util.FolderID(st)]] = true
						return fs.SkipDir
					}
				}
			}
			return nil
		})
	}
}

// byNumber is the place of the person's folder with this number. One that this
// process does not hold can be gone, and its number given to another folder: that
// one has no name of Codex in it.
func (l *signInLook) byNumber(st os.FileInfo, entries []os.DirEntry) string {
	id := util.FolderID(st)
	if home := l.moved[id]; home != "" && (util.HeldFolder(id) || count(entries, codexNames) > 0) {
		return home
	}
	return ""
}

var (
	codexNames = []string{"auth.json", "config.toml", "history.jsonl", "sessions", "archived_sessions", "version.json", "models_cache.json",
		"AGENTS.md", "skills", "prompts", "rules", "memories", "log"}
	codexOwnNames = codexNames[1:7] // hardly any other folder has two of them
)

func count(entries []os.DirEntry, names []string) (n int) {
	for _, e := range entries {
		if util.Contains(names, e.Name()) {
			n++
		}
	}
	return n
}

// wholeFolder is the place of the person's folder when dir is that one, moved
// here as a whole. byLooks: a copy, as one on another disk, has another number.
// As long as one is gone and was not found, a folder with a sign-in, with half of
// the names that were in it, or with two of the names that Codex uses is taken
// for it: what else is in it can be the person's only one too. The folder that
// ajx gave Codex looks the same, so its own top is asked that only when an agent
// put another folder in its place.
func (l *signInLook) wholeFolder(dir string, tree signInTree, st os.FileInfo, entries []os.DirEntry) (home string, byLooks bool) {
	if home := l.byNumber(st, entries); home != "" {
		return home, false
	}
	if dir == tree.path && (tree.number == "" || tree.number == util.FolderID(st)) {
		return "", false
	}
	data, _, err := util.ReadSignIn(filepath.Join(dir, "auth.json"))
	if !l.all && tree.stays && (err != nil || !telling(data) || l.sums[sha256.Sum256(data)] == "") {
		return "", false
	}
	gone := slices.Sorted(maps.Values(l.moved))
	if len(gone) == 0 {
		for _, file := range l.missing {
			gone = append(gone, filepath.Dir(file))
		}
	}
	putAside.mu.Lock()
	defer putAside.mu.Unlock()
	gone = slices.DeleteFunc(gone, func(home string) bool {
		_, err := os.Stat(home)
		return l.byNumbers[home] || putAside.homes[home] || err == nil && resolvePath(home) == home
	})
	for _, home := range gone {
		if names := util.FolderNames(home); l.seen && len(names) > 0 && 2*count(entries, names) >= len(names) {
			return home, true
		}
	}
	names := codexOwnNames
	if !l.seen {
		names = codexNames
	}
	if len(gone) > 0 && count(entries, names) > 1 {
		return gone[0], true
	}
	unknown := len(gone) == 0
	for _, file := range l.absent {
		if unknown && !lexists(filepath.Dir(file)) {
			gone = append(gone, filepath.Dir(file))
		}
	}
	if len(gone) == 0 || unknown && count(entries, codexOwnNames) == 0 {
		return "", false
	}
	if err != nil || !looksLikeSignIn(data) && !(l.keys && util.KeyOnly(data)) || l.sample(tree.fixture, sha256.Sum256(data)) {
		return "", false
	}
	return gone[0], true
}

// gitsOwn: a name that git gives in its folder of objects. What it holds is
// packed: nothing there can be known again by content.
var gitsOwn = regexp.MustCompile(`/\.git/objects/(.*/)?([0-9a-f]{38}|[0-9a-f]{62}|(tmp_)?(pack|obj|idx)[-_].*|multi-pack-index.*|commit-graph.*|graph-.*|packs|alternates)$`)

func (l *signInLook) file(path string, info os.FileInfo, tree signInTree) {
	one := foundSignIn{path: path, rank: 3, info: info}
	if tree.home != "" && path == filepath.Join(tree.path, "auth.json") {
		one.given, one.home, one.rank = true, tree.home, 2
		if _, had := l.places[tree.home]; !had || util.Contains(l.absent, tree.home) {
			one.rank = 3 // ajx gave none
		}
	}
	for _, mark := range l.marks {
		if os.SameFile(mark.Info, info) {
			one.rank, one.home, one.given = 0, mark.File, false
		}
	}
	if one.rank > 0 && gitsOwn.MatchString(path) {
		return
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
	if one.rank == 3 && (looksLikeSignIn(data) || l.keys && util.KeyOnly(data)) {
		one.rank = 2
	}
	if one.rank == 2 && !one.given && !l.all && tree.stays {
		return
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
	if l.samples[fixture] == nil {
		if l.samples == nil {
			l.samples = map[string]map[[32]byte]bool{}
		}
		found := map[[32]byte]bool{}
		l.samples[fixture] = found
		if fixture != "" {
			_ = filepath.WalkDir(fixture, func(path string, d fs.DirEntry, err error) error {
				if err != nil || d.IsDir() {
					return nil
				}
				if data, _, err := util.ReadSignIn(path); err == nil && telling(data) {
					found[sha256.Sum256(data)] = true
				}
				return nil
			})
		}
	}
	return l.samples[fixture][sum]
}

// tellPutAside says again where an earlier run put a sign-in, as long as one is
// missing: the command that did it may have been killed before it said so.
func tellPutAside(sp M) {
	var missing []string
	for _, file := range util.SignInFiles(sp) {
		if !lexists(file) && !util.Contains(missing, file) {
			missing = append(missing, file)
		}
	}
	if aside := keptAside(sp); len(missing) > 0 && len(aside) > 0 {
		note := "There is no Codex sign-in at " + strings.Join(missing, ", ") + ". An earlier run put this aside for you: " + strings.Join(aside, ", ") + "."
		if home := missing[0]; len(missing) == 1 && len(aside) == 1 {
			if filepath.Base(aside[0]) == "codex" {
				home = filepath.Dir(home)
			}
			if !lexists(home) && (lexists(filepath.Dir(home)) || filepath.Base(home) == "auth.json") {
				note += (&signInLook{}).wayBack(aside[0], home)
			}
		}
		util.TellSignIn(note)
	}
}

// keptAside is what lies in the folders of settle, also of earlier runs.
func keptAside(sp M) (aside []string) {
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
	return aside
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
			tree := signInTree{path: util.OrStr(util.S(r.archived()[key]), original), number: util.S(util.Get(r.State, "folder_numbers", key))}
			if tree.path != original { // a move to another disk gives another number
				tree.number = ""
			}
			if copier, ok := r.Auth.(plugin.SignInCopier); ok && key == "config_dir" { // another shell can name another place
				if tree.home = util.S(r.State["sign_in_home"]); tree.home == "" {
					tree.home = copier.SignInSource()
				}
			}
			tree.stays = key == "workspace" || key == "cache_dir"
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
	util.RenoteOriginals(r.Spec)
	files, folders := []any{}, []any{}
	if !fresh { // what is gone since an earlier process of this attempt stays known
		files, folders = util.List(r.State["sign_in_files"]), util.List(r.State["sign_in_folders"])
	} else if copier, ok := r.Auth.(plugin.SignInCopier); ok {
		r.State["sign_in_home"] = copier.SignInSource()
	} else {
		delete(r.State, "sign_in_home")
	}
	for _, file := range util.NotedSignIns(r.Spec) { // also one that is not there now: another agent can put it back
		if !util.Contains(util.Strings(files), file) {
			files = append(files, file)
		}
	}
	for _, mark := range util.NotedFolders(r.Spec) {
		if !util.Contains(util.Strings(folders), mark) {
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

// settleSignIns is settleSignIns for this attempt. What is archived was settled
// before, or is the report of an older ajx.
func (r *Run) settleSignIns(all bool) error {
	if r.done("archive") {
		return nil
	}
	return settleSignIns(r.Spec, r.signInWatch(), r.signInTrees(), all, func(m string) { r.Log(fmt.Sprintf("[%s] SIGN-IN: %s", r.RunID, m)) })
}

// signInsSettled writes down that everything of the person's is in its place or
// put aside, once no agent of this attempt runs. As long as it is not, a later
// ajx takes nothing for granted.
func (r *Run) signInsSettled() {
	settled, noted := r.State["sign_ins_settled"]
	if !noted || settled == true || util.WorkerMayRun(r.State) || r.settleSignIns(false) != nil || !r.signInWatch().accounted(r.signInTrees()) {
		return
	}
	r.State["sign_ins_settled"] = true
	_ = r.save()
}

// accounted: what is not in its place was put aside by this process.
func (w signInWatch) accounted(trees []signInTree) bool {
	putAside.mu.Lock()
	defer putAside.mu.Unlock()
	marks := util.SignInMarks()
	for _, home := range util.MovedFolders(w.folders) {
		if !putAside.homes[home] {
			return false
		}
	}
	return !slices.ContainsFunc(w.files, func(file string) bool {
		return !lookAtPlace(file, trees, marks, w.seen).sound && !slices.ContainsFunc(marks, func(mark util.SignInMark) bool {
			return mark.File == file && lexists(putAside.paths[mark.Sum])
		})
	})
}

// settleReporter is settleSignIns for the folders of one report call: the
// private one that held its sign-in, and its working folder in the reports.
func settleReporter(sp M, scratch, private, number string, watch signInWatch) error {
	home := ""
	for _, file := range util.NotedSignIns(sp) {
		if !util.Contains(watch.files, file) {
			watch.files = append(slices.Clone(watch.files), file)
		}
	}
	rep := util.MapOr(sp["reporter"])
	if auth, err := spec.AuthFor(sp, M{"id": "reporter", "harness": rep["harness"], "auth": rep["auth"]}, ""); err == nil {
		if copier, ok := auth.(plugin.SignInCopier); ok && private != "" && lexists(filepath.Join(private, "auth.json")) {
			home = copier.SignInSource() // it was there when the copy was made
			if !util.Contains(watch.files, home) {
				watch.files = append(slices.Clone(watch.files), home)
			}
		}
	}
	trees := []signInTree{{path: scratch}}
	if private != "" {
		trees = append(trees, signInTree{path: private, home: home, number: number})
	}
	return settleSignIns(sp, watch, trees, true, func(string) {})
}

func init() {
	reporter.SettleSignIns = func(sp M, scratch, private, number string) error {
		return settleReporter(sp, scratch, private, number, signInWatch{folders: util.NotedFolders(sp), seen: true})
	}
}
