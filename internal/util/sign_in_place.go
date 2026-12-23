package util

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
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
)

// An agent runs as the person, so it can move the person's own Codex sign-in
// anywhere. ajx does not look where it went. It notes the places before an agent
// runs, and looks at them before it archives or removes anything of that
// attempt: when one is not as it was, all stays where it is (runner/held.go).

// SignInPlace is a sign-in file, or the folder it lies in, as it was.
type SignInPlace struct {
	Path, Real string // as named, and where its links led; Real "" when that was not noted
	Number     string // of a folder: what the disk calls it
	seen       bool   // by this process: the content below is known. It is never written or told
	sum        [32]byte
	info       os.FileInfo
	renewed    time.Time
	link       bool // the file's own name was a link
	turn       int  // how many commands of trials had begun; -1: one ran just then
}

var signInPlaces = struct {
	mu    sync.Mutex
	known map[string]SignInPlace // as this process first saw them, or as they were when the last attempt began
	sums  map[[32]byte]bool      // all that a sign-in held while this process looked
	trial map[string]bool        // places that a command of the trial made: not the person's
	made  map[string]bool        // the same in the person's own folder: looked after, until a command of the trial removes it
	ended map[string]bool        // those that one removed
	setup map[string]bool        // all that were ever in made: when one is written again, that is a setup's doing too
	busy  int                    // commands of trials that run now
	turn  int                    // how many have begun
	fresh map[string]bool        // not there when one of those began
}{known: map[string]SignInPlace{}, sums: map[[32]byte]bool{}, trial: map[string]bool{}, made: map[string]bool{}, ended: map[string]bool{}, setup: map[string]bool{}, fresh: map[string]bool{}}

// readSignIn reads what can be a sign-in: a regular file, not large.
func readSignIn(file string) ([]byte, error) {
	f, err := os.OpenFile(file, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if info, err := f.Stat(); err != nil || !info.Mode().IsRegular() || info.Size() > 1<<20 {
		return nil, errors.Join(err, os.ErrInvalid)
	}
	var data bytes.Buffer
	_, err = data.ReadFrom(f)
	return data.Bytes(), err
}

func signInPlace(path string, folder bool) (p SignInPlace, err error) {
	p = SignInPlace{Path: path, seen: true}
	if p.Real, err = filepath.EvalSymlinks(path); err != nil {
		return p, err
	}
	if folder {
		p.Number, err = FolderNumber(p.Real)
		return p, err
	}
	p.link = p.Real != filepath.Join(RealPath(filepath.Dir(path)), filepath.Base(path))
	data, err := readSignIn(p.Real)
	p.sum = sha256.Sum256(data)
	if err == nil {
		p.info, err = os.Stat(p.Real)
	}
	if date, _, dated, dateErr := lastRenewal(p.Real, 0); err == nil && dateErr == nil && dated {
		p.renewed = date
	}
	return p, err
}

// FolderNumber is the number the disk gave a folder.
func FolderNumber(path string) (string, error) {
	info, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.IsDir() {
		return "", os.ErrInvalid
	}
	return fmt.Sprintf("%d:%d", st.Dev, st.Ino), nil
}

// WatchSignIns notes the places of the sign-ins that a trial can copy, for an
// attempt or a report call that begins now. away is one that was there earlier
// in this process and is not now: an agent of another attempt may have it.
func WatchSignIns(sp M) (places []SignInPlace, away string) {
	signInPlaces.mu.Lock()
	defer signInPlaces.mu.Unlock()
	noted := map[string]bool{}
	for _, file := range SignInFiles(sp) {
		for i, path := range []string{filepath.Dir(file), file} {
			if noted[path] || signInPlaces.trial[path] {
				continue
			}
			noted[path] = true
			if i == 1 {
				NoteOriginal(path) // keeps it open, for originalLives
			}
			was, known := signInPlaces.known[path]
			now, err := signInPlace(path, i == 0)
			if known && err != nil && signInPlaces.ended[path] && was.moved() == "" { // a teardown is removing it
				delete(signInPlaces.known, path)
				known = false
			}
			if known && !signInPlaces.made[path] && (!signInPlaces.setup[path] || was.moved() != "") && (err != nil || now.Real != was.Real && was.Away("") != "") {
				away = path
			} else if err == nil {
				if now.turn = signInPlaces.turn; signInPlaces.busy > 0 {
					now.turn = -1
				}
				signInPlaces.known[path] = now
				if i == 1 && now.info.Size() >= 20 { // "{}" is not known by its content
					signInPlaces.sums[now.sum] = true
				}
				places = append(places, now)
			}
		}
	}
	return places, away
}

// Away says why the place is not as it was; "" when it is. A later renewal of
// the sign-in in its place is no change. copied is ajx's copy of the file, when
// the attempt had one: after a kill, only that tells what the file held.
func (p SignInPlace) Away(copied string) string {
	now, err := signInPlace(p.Path, p.Number != "")
	switch {
	case errors.Is(err, fs.ErrPermission):
		return "ajx cannot look at " + p.Path + " any more"
	case err != nil:
		return p.Path + " is not there any more"
	case p.Real != "" && now.Real != p.Real && p.seen && p.Number == "" && now.renewed.After(p.renewed) &&
		filepath.Dir(now.Real) == RealPath(filepath.Dir(p.Path)): // a new sign-in took the place of the person's link
		return ""
	case p.Real != "" && now.Real != p.Real:
		return p.Path + " now leads to another place"
	case now.Number != p.Number && (p.seen || !strings.HasSuffix(now.Number, p.Number[strings.Index(p.Number, ":")+1:])):
		// a restart can give the disk another number, before the colon
		return p.Path + " is another folder now"
	case p.seen && now.sum != p.sum && !now.renewed.After(p.renewed):
		return p.Path + " holds something else now"
	case p.seen && p.info != nil && now.sum == p.sum && !os.SameFile(now.info, p.info) && originalLives(p.info): // what lay beside it can have gone with it
		return p.Path + " is a copy of the file that was there, and that one is somewhere else now"
	case !p.seen && copied != "": // without that copy (a restart can empty its folder) only a missing file tells something
		if data, err := readSignIn(copied); !errors.Is(err, fs.ErrNotExist) && (err != nil || sha256.Sum256(data) != now.sum) {
			return p.Path + " is not the same as ajx's copy of it, so one of the two was changed"
		}
	}
	return ""
}

// moved is Away for a place that setups write or remove meanwhile. What it holds
// then tells nothing, but a file that lives on elsewhere was not written anew.
// What a link led to rightly lives on.
func (p SignInPlace) moved() string {
	now, err := signInPlace(p.Path, p.Number != "")
	switch {
	case !p.seen || p.link:
		return ""
	case err == nil && now.Real != p.Real:
		return p.Path + " now leads to another place"
	case p.info != nil && (err != nil || !os.SameFile(now.info, p.info)) && originalMoved(p.info):
		return "the file that was at " + p.Path + " is somewhere else now"
	}
	return ""
}

// SignInAway is the first Away of places. copied is the copy of the file copyOf.
func SignInAway(places []SignInPlace, copyOf, copied string) string {
	for _, p := range places {
		if trialsOwn(p.Path) {
			continue
		}
		if setupsOwn(p) {
			if why := p.moved(); why != "" {
				return why
			}
			continue
		}
		mine := ""
		if p.Path == copyOf {
			mine = copied
		}
		if why := p.Away(mine); why != "" {
			return why
		}
	}
	return ""
}

// LastCopyIn: a setup made a place, now or earlier, and since p was noted it was
// written anew, by another setup or by an agent. Then a copy in folders of what it
// held can be the only one. ours is ajx's own copy.
func LastCopyIn(places []SignInPlace, ours string, folders ...string) string {
	for _, p := range places {
		if _, gone := os.Lstat(p.Path); gone != nil || p.info == nil || p.info.Size() < 20 || trialsOwn(p.Path) || !setupsOwn(p) || p.Away("") == "" {
			continue
		}
		var found []string
		for _, folder := range folders {
			if folder != "" {
				eachFile(folder, true, func(path string, data []byte) {
					if sha256.Sum256(data) == p.sum && path != ours {
						found = append(found, path)
					}
				})
			}
		}
		if len(found) > 0 {
			return p.Path + " does not hold any more what it held, and a copy of that is at " + listed(found)
		}
	}
	return ""
}

// setupsOwn: a setup made it, now or earlier, and it is there, or a teardown can
// have removed it. Setups of attempts that run at once can each write it. When no
// command of a trial ran since p was noted, only an agent can have changed it.
func setupsOwn(p SignInPlace) bool {
	path := p.Path
	signInPlaces.mu.Lock()
	defer signInPlaces.mu.Unlock()
	if p.seen && p.turn == signInPlaces.turn {
		return false
	}
	_, err := os.Stat(path)
	_, gone := os.Lstat(path)
	return signInPlaces.setup[path] && err == nil || signInPlaces.ended[path] && gone != nil
}

func trialsOwn(path string) bool {
	signInPlaces.mu.Lock()
	defer signInPlaces.mu.Unlock()
	return signInPlaces.trial[path]
}

// TrialCommands is called before commands of the trial's own run, as its setup,
// and what it returns after them.
//   - own: the places that were not there before and that they made. Those are the
//     trial's own from then on, also for the other attempts. A new link to a file
//     that is older is not: that can be an account of the person.
//   - removed: the places that were there before and are gone. No agent of this
//     attempt ran meanwhile, so for this attempt that is no loss. An agent of
//     another attempt can have done it: that attempt still looks for them.
//   - made: as own, but in the person's own folder. Such a sign-in is looked after
//     as the person's, until a command of the trial removes it again.
func TrialCommands(sp M) func() (own, removed, made []string) {
	var paths []string
	for _, file := range SignInFiles(sp) {
		for _, path := range []string{filepath.Dir(file), file} {
			if !Contains(paths, path) {
				paths = append(paths, path)
			}
		}
	}
	there, began := map[string]bool{}, time.Now().Add(-time.Second) // a disk's clock can be behind
	signInPlaces.mu.Lock()
	for _, path := range paths {
		_, err := os.Lstat(path)
		there[path] = err == nil
		if _, known := signInPlaces.known[path]; err != nil && !known { // one that is known is only away for a while
			signInPlaces.fresh[path] = true
		}
		if err == nil && signInPlaces.busy == 0 && !signInPlaces.made[path] { // no command wrote what is there: the person signed in
			delete(signInPlaces.setup, path)
			delete(signInPlaces.ended, path)
		}
		if signInPlaces.setup[path] { // from now on it can go at any moment, also for an attempt beside this one
			signInPlaces.ended[path] = true
		}
	}
	signInPlaces.busy++
	signInPlaces.turn++
	signInPlaces.mu.Unlock()
	return func() (own, removed, made []string) {
		signInPlaces.mu.Lock()
		defer signInPlaces.mu.Unlock()
		signInPlaces.busy--
		for _, path := range paths {
			_, err := os.Lstat(path)
			home := path
			if filepath.Base(path) == "auth.json" {
				home = filepath.Dir(path)
			}
			personal := home == filepath.Join(Home(), ".codex") || home == OwnCodexHome()
			if err == nil && (signInPlaces.fresh[path] || signInPlaces.setup[path]) && changedSince(path, began) {
				if personal {
					signInPlaces.made[path], signInPlaces.setup[path] = true, true
				} else {
					signInPlaces.trial[path] = true
				}
			}
			if signInPlaces.trial[path] {
				own = append(own, path)
			} else if there[path] && errors.Is(err, fs.ErrNotExist) {
				removed = append(removed, path)
				delete(signInPlaces.known, path) // it is no reason to refuse later attempts
				delete(signInPlaces.made, path)
			} else if err == nil && signInPlaces.busy == 0 { // else a teardown beside this one can still remove it
				delete(signInPlaces.ended, path)
			}
			if signInPlaces.made[path] {
				made = append(made, path)
			}
		}
		if signInPlaces.busy == 0 {
			clear(signInPlaces.fresh)
		}
		return own, removed, made
	}
}

// changedSince: what path leads to was made or changed since then.
func changedSince(path string, then time.Time) bool {
	info, err := os.Stat(path)
	if err != nil {
		return false
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	return ok && !changeTime(st).Before(then)
}

// TrialSignIns is for a later process: what TrialCommands returned as own and made.
func TrialSignIns(paths, made []string) {
	signInPlaces.mu.Lock()
	defer signInPlaces.mu.Unlock()
	for _, path := range made {
		signInPlaces.setup[path] = true
		if _, err := os.Lstat(path); err == nil {
			signInPlaces.made[path] = true
		} else { // a teardown can have removed it, of this attempt or of another
			signInPlaces.ended[path] = true
		}
	}
	for _, path := range paths {
		signInPlaces.trial[path] = true
		delete(signInPlaces.known, path)
	}
}

// KnownSignInAway asks that of all places this process knows.
func KnownSignInAway() string {
	signInPlaces.mu.Lock()
	defer signInPlaces.mu.Unlock()
	for _, path := range SortedKeys(signInPlaces.known) {
		if why := signInPlaces.known[path].Away(""); why != "" {
			return why
		}
	}
	return ""
}

// PlacesRecord is what state.json holds of places: where, never what.
func PlacesRecord(places []SignInPlace) []any {
	all := []any{}
	for _, p := range places {
		all = append(all, M{"path": p.Path, "real": p.Real, "number": p.Number})
	}
	return all
}

// PlacesFrom reads a PlacesRecord.
func PlacesFrom(record any) (places []SignInPlace) {
	for _, one := range Maps(record) {
		places = append(places, SignInPlace{Path: S(one["path"]), Real: S(one["real"]), Number: S(one["number"])})
	}
	return places
}

// RenewedSince: file has a later renewal than copied. So with a copied that is
// still as ajx made it, the person's own Codex can have renewed file.
func RenewedSince(file, copied string) bool {
	now, err := signInPlace(file, false)
	before, copyErr := signInPlace(copied, false)
	return err == nil && copyErr == nil && !before.renewed.IsZero() && now.renewed.After(before.renewed)
}

// MountsReach: one of words, the mounts and arguments of a container, names a
// folder of this machine in which one of places lies, or the file itself.
func MountsReach(words []string, base string, places []SignInPlace) bool {
	for _, word := range words {
		word = strings.TrimPrefix(word, "-v") // docker also takes -v/folder:/place
		for _, path := range strings.FieldsFunc(word, func(r rune) bool { return r == ':' || r == ',' || r == '=' }) {
			if rest, home := strings.CutPrefix(path, "~"); home {
				path = Home() + rest
			}
			if !filepath.IsAbs(path) {
				if !strings.HasPrefix(path, ".") {
					continue
				}
				path = filepath.Join(base, path)
			}
			path = RealPath(path)
			for _, p := range places {
				if real := RealPath(p.Path); p.Number == "" && (path == "/" || real == path || strings.HasPrefix(real, path+"/")) {
					return true
				}
			}
		}
	}
	return false
}

// OtherContent: file is not there, or holds something else than data that has no
// date of a renewal. With a date it is a sign-in that came before or after data.
func OtherContent(file string, data []byte) bool {
	now, err := signInPlace(file, false)
	return err != nil || now.sum != sha256.Sum256(data) && now.renewed.IsZero()
}

// SignInContent is what a sign-in file holds, for CopiesIn; nil when it is not
// there.
func SignInContent(file string) []byte {
	data, _ := readSignIn(file)
	return data
}

// CopiesIn looks through the files in dir. It follows no link, and leaves out the
// sign-in in its place.
//   - copies hold one of contents, or what a sign-in had while this process looked.
//   - alike only have the form of a sign-in: a copy whose content is known no more,
//     or another account, of which this can be the only file. So those never go.
//     One that lies in fixture too, the person's folder that dir was made from, is left out.
//   - unread is what it could not look into.
func CopiesIn(dir, fixture string, places []SignInPlace, contents ...[]byte) (copies, alike, unread []string) {
	signInPlaces.mu.Lock()
	sums := maps.Clone(signInPlaces.sums)
	signInPlaces.mu.Unlock()
	own := map[string]bool{}
	for _, p := range places {
		if own[p.Real], own[RealPath(p.Path)] = true, true; p.Number == "" {
			contents = append(contents, SignInContent(p.Path))
		}
	}
	for _, data := range contents {
		if len(data) >= 20 { // "{}" is not known by its content
			sums[sha256.Sum256(data)] = true
		}
	}
	form := map[string][32]byte{}
	unread = eachFile(dir, true, func(path string, data []byte) {
		known := sums[sha256.Sum256(data)]
		if !known && !looksLikeSignIn(data) || own[RealPath(path)] {
			return
		}
		if known {
			copies = append(copies, path)
		} else {
			form[path] = sha256.Sum256(data)
		}
	})
	theirs := map[[32]byte]bool{}
	if fixture != "" && len(form) > 0 {
		eachFile(RealPath(fixture), false, func(_ string, data []byte) {
			theirs[sha256.Sum256(data)] = true
		})
	}
	for path, sum := range form {
		if !theirs[sum] {
			alike = append(alike, path)
		}
	}
	slices.Sort(copies)
	slices.Sort(alike)
	slices.Sort(unread)
	return copies, alike, unread
}

// looksLikeSignIn: data has a form that Codex writes. Such a file is only held, so
// when in doubt it is one. But an app's own settings can have an OPENAI_API_KEY.
func looksLikeSignIn(data []byte) bool {
	if !bytes.Contains(data, []byte(`_token"`)) && !bytes.Contains(data, []byte(`"auth_mode"`)) && !bytes.Contains(data, []byte(`"OPENAI_API_KEY"`)) {
		return false
	}
	var form map[string]any
	if json.Unmarshal(bytes.TrimPrefix(data, []byte("\ufeff")), &form) != nil {
		return false
	}
	tokens := MapOr(form["tokens"])
	token := S(tokens["access_token"])+S(tokens["refresh_token"])+S(tokens["id_token"]) != ""
	if token && S(form["last_refresh"]) != "" {
		return true
	}
	_, mode := form["auth_mode"]
	_, key := form["OPENAI_API_KEY"]
	other := false // a key that Codex does not know
	for name, value := range form {
		switch name {
		case "auth_mode", "OPENAI_API_KEY", "tokens", "last_refresh":
		case "agent_identity", "personal_access_token", "bedrock_api_key":
			if (mode || key) && Truthy(value) {
				return true
			}
		default:
			other = true
		}
	}
	return (token || S(form["OPENAI_API_KEY"]) != "") && (mode || !other && len(form) > 1) // alone it is as often an app's
}

// FileMark tells later whether a file is still the one it was, without a word of
// what it holds. It has no number of the disk: a restart can change that.
func FileMark(path string) string {
	info, err := os.Lstat(path)
	if err != nil {
		return ""
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.Mode().IsRegular() {
		return ""
	}
	return fmt.Sprintf("%d:%d", st.Ino, info.ModTime().UnixNano())
}

// eachFile calls visit with the files below dir that can be a sign-in by their
// size, and returns what it could not look into. What is the caller's own and
// closed to them is opened for that time, when mayOpen.
func eachFile(dir string, mayOpen bool, visit func(path string, data []byte)) (unread []string) {
	var closed []func()
	defer func() {
		for _, again := range slices.Backward(closed) {
			again()
		}
	}()
	open := func(path string, info fs.FileInfo) bool {
		st, ok := info.Sys().(*syscall.Stat_t)
		if !ok || !mayOpen || !info.IsDir() && st.Nlink > 1 { // the other name can be the person's file elsewhere
			return false
		}
		if os.Chmod(path, info.Mode()|0o500) != nil {
			return false
		}
		closed = append(closed, func() { _ = os.Chmod(path, info.Mode()) })
		return true
	}
	for folders := []string{dir}; len(folders) > 0; {
		at := folders[len(folders)-1]
		folders = folders[:len(folders)-1]
		top, err := os.Lstat(at)
		if err == nil && !top.IsDir() { // a link can lead to the person's own folder
			continue
		}
		var entries []fs.DirEntry
		if err == nil {
			if top.Mode().Perm()&0o500 != 0o500 {
				open(at, top)
			}
			entries, err = os.ReadDir(at)
		}
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			unread = append(unread, at)
		}
		for _, entry := range entries {
			path := filepath.Join(at, entry.Name())
			if entry.IsDir() {
				folders = append(folders, path)
				continue
			}
			info, err := os.Lstat(path)
			if err == nil && (!info.Mode().IsRegular() || info.Size() < 20 || info.Size() > 1<<20) {
				continue
			}
			var data []byte
			if err == nil {
				if data, err = readSignIn(path); errors.Is(err, fs.ErrPermission) && open(path, info) {
					data, err = readSignIn(path)
				}
			}
			if err == nil {
				visit(path, data)
			} else if !errors.Is(err, fs.ErrNotExist) {
				unread = append(unread, path)
			}
		}
	}
	return unread
}

// UnsureCall begins what TakeCopiesOut says.
const UnsureCall = "ajx cannot tell whether it is one: "

func inPlaceNow(places []SignInPlace) map[[32]byte]bool {
	sums := map[[32]byte]bool{}
	for _, p := range places {
		if data := SignInContent(p.Path); p.Number == "" && len(data) > 0 {
			sums[sha256.Sum256(data)] = true
		}
	}
	return sums
}

// SameAsInPlace: those of paths that hold the same as a sign-in in its place now,
// and the others: such a one can be the only file.
func SameAsInPlace(paths []string, places []SignInPlace) (same, others []string) {
	inPlace := inPlaceNow(places)
	for _, path := range paths {
		if data, err := readSignIn(path); err == nil && inPlace[sha256.Sum256(data)] {
			same = append(same, path)
		} else {
			others = append(others, path)
		}
	}
	return same, others
}

// OtherSignIn is for what an ajx that was killed left: its folders, that would be
// deleted now. why is not empty when one holds what can be a sign-in and is not the
// same as one that is in its place: the person can have signed in again meanwhile.
// copied: their auth.json was a copy of the person's, so it counts in any form.
// Else an auth plugin can have made it. ours is ajx's own copy, as it made it.
func OtherSignIn(folders []string, copied bool, ours string, places []SignInPlace) (why string) {
	inPlace := inPlaceNow(places)
	var all []string
	for _, folder := range folders {
		copies, alike, unread := CopiesIn(folder, "", places)
		for _, path := range copies { // what this process saw earlier is not what is there now
			if data, err := readSignIn(path); err == nil && !inPlace[sha256.Sum256(data)] {
				alike = append(alike, path)
			}
		}
		all = append(append(all, alike...), unread...)
		for _, path := range []string{filepath.Join(folder, "auth.json"), filepath.Join(folder, "config", "auth.json")} {
			data, err := readSignIn(path)
			if copied && !errors.Is(err, fs.ErrNotExist) && (err != nil || !inPlace[sha256.Sum256(data)]) && !Contains(all, path) {
				all = append(all, path)
			}
		}
	}
	if all = slices.DeleteFunc(all, func(path string) bool { return path == ours }); len(all) > 0 {
		return UnsureCall + listed(all)
	}
	return ""
}

// HasFile: a sign-in file is among places, not only its folder.
func HasFile(places []SignInPlace) bool {
	return slices.ContainsFunc(places, func(p SignInPlace) bool { return p.Number == "" })
}

// TakeCopiesOut takes the copies of a sign-in out of the folder of a report call,
// and says so. why is not empty when there can still be one.
func TakeCopiesOut(dir string, places []SignInPlace, contents ...[]byte) (why string) {
	copies, unsure, unread := CopiesIn(dir, "", places, contents...)
	if RemoveCopies(copies) != nil {
		return UnsureCall + listed(copies)
	}
	if len(copies) > 0 {
		TellSignIn("An agent copied your Codex sign-in into the folder of a report call. ajx took the copy out: " + listed(copies) + ".")
	}
	if unsure = append(unsure, unread...); !HasFile(places) { // no agent could reach one
		return ""
	}
	if len(unsure) > 0 {
		return UnsureCall + listed(unsure)
	}
	return ""
}

func listed(paths []string) string {
	shown := strings.ToValidUTF8(strings.Join(paths[:min(5, len(paths))], ", "), "\ufffd")
	if len(paths) > 5 {
		shown += fmt.Sprintf(" and %d more", len(paths)-5)
	}
	return shown
}

// RemoveCopies removes what CopiesIn found.
func RemoveCopies(copies []string) error {
	for _, path := range copies {
		if st, err := os.Stat(filepath.Dir(path)); err == nil {
			opened(filepath.Dir(path), st)
		}
		if err := os.Remove(path); err != nil {
			return fmt.Errorf("could not take a copy of your sign-in out of %s: %w", path, err)
		}
	}
	return nil
}
