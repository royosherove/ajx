package util

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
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
}

var signInPlaces = struct {
	mu    sync.Mutex
	known map[string]SignInPlace // as this process first saw them, or as they were when the last attempt began
	sums  map[[32]byte]bool      // all that a sign-in held while this process looked
}{known: map[string]SignInPlace{}, sums: map[[32]byte]bool{}}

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
			if noted[path] {
				continue
			}
			noted[path] = true
			if i == 1 {
				NoteOriginal(path) // keeps it open, for originalLives
			}
			was, known := signInPlaces.known[path]
			now, err := signInPlace(path, i == 0)
			if known && (err != nil || now.Real != was.Real) {
				away = path
			} else if err == nil {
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
	case p.Real != "" && now.Real != p.Real:
		return p.Path + " now leads to another place"
	case now.Number != p.Number:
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

// SignInAway is the first Away of places. copied is the copy of the file copyOf.
func SignInAway(places []SignInPlace, copyOf, copied string) string {
	for _, p := range places {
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

// RemoveCopies removes from dir every file with the content of one of files, or
// that a sign-in had while this process looked. It names those in removed. It
// follows no link, and never removes the sign-in in its place.
func RemoveCopies(dir string, places []SignInPlace, files ...string) (removed []string, err error) {
	signInPlaces.mu.Lock()
	sums := maps.Clone(signInPlaces.sums)
	signInPlaces.mu.Unlock()
	own := map[string]bool{}
	for _, p := range places {
		if own[p.Real], own[RealPath(p.Path)] = true, true; p.Number == "" {
			files = append(files, p.Path)
		}
	}
	for _, file := range files {
		if data, readErr := readSignIn(file); readErr == nil && len(data) >= 20 {
			sums[sha256.Sum256(data)] = true
		}
	}
	if len(sums) == 0 {
		return nil, nil
	}
	err = filepath.WalkDir(dir, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil || !d.Type().IsRegular() {
			return nil
		}
		if info, infoErr := d.Info(); infoErr != nil || info.Size() < 20 || info.Size() > 1<<20 {
			return nil
		}
		data, readErr := readSignIn(path)
		if readErr != nil || !sums[sha256.Sum256(data)] || own[RealPath(path)] {
			return nil
		}
		if st, statErr := os.Stat(filepath.Dir(path)); statErr == nil {
			opened(filepath.Dir(path), st)
		}
		if err := os.Remove(path); err != nil {
			return fmt.Errorf("could not take a copy of your sign-in out of %s: %w", path, err)
		}
		removed = append(removed, path)
		return nil
	})
	return removed, err
}
