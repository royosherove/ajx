package util

import (
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
)

// The sign-in files that ajx copies, and its copies, each as it was when it was
// last read. A command of the trial can print one: Hide knows the secrets in it.
var signIns = struct {
	sync.Mutex
	files map[string]os.FileInfo
}{files: map[string]os.FileInfo{}}

var (
	// A name and its text, a text alone, or a name before something else.
	inJSON = regexp.MustCompile(`"((?:[^"\\]|\\(?s:.))*)(?:"[ \t\r\n]*:[ \t\r\n]*"((?:[^"\\]|\\(?s:.))*)"?|"([ \t\r\n]*:)?|)`)
	humped = regexp.MustCompile(`([a-z])([A-Z])`)
	// A date, a mail address and a number are no secret, whatever they stand beside.
	neverSecret = regexp.MustCompile(`^(?:[0-9]{4}-[0-9]{2}-[0-9]{2}([T ][0-9:.,]+ ?(Z|[+-][0-9:]+)?)?|[^\s@:/]+@[A-Za-z0-9-]+(\.[A-Za-z0-9-]+)+|[0-9.]+)$`)
	uuid        = regexp.MustCompile(`^[0-9a-fA-F]{8}(-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{12}$`)
)

// SignInFile: from now on the secrets in this sign-in file are hidden, also those
// that a renewal writes into it.
func SignInFile(file string) {
	signIns.Lock()
	defer signIns.Unlock()
	if _, there := signIns.files[file]; !there {
		signIns.files[file] = nil
	}
}

// noteSignIns reads each file again when it changed: Codex renews its tokens as it
// runs. What was read before stays hidden.
func noteSignIns() {
	signIns.Lock()
	defer signIns.Unlock()
	for file, was := range signIns.files {
		now, err := os.Stat(file)
		if err != nil || was != nil && os.SameFile(was, now) && was.Size() == now.Size() && was.ModTime().Equal(now.ModTime()) &&
			changeTime(was.Sys().(*syscall.Stat_t)).Equal(changeTime(now.Sys().(*syscall.Stat_t))) {
			continue
		}
		data, err := readSignIn(file)
		if err != nil { // a container's own user wrote it
			continue
		}
		for _, m := range inJSON.FindAllStringSubmatch(toValidUTF8(string(data)), -1) { // no json.Unmarshal: it can be read while it is written
			if m[3] != "" || max(RuneLen(m[1]), RuneLen(m[2])) > 1<<16 { // no token is so long
				continue
			}
			if m[2] == "" {
				m[1], m[2] = "", m[1]
			}
			name, value := humped.ReplaceAllString(unquoted(m[1]), "${1}_$2"), strings.TrimSpace(unquoted(m[2]))
			up := strings.ToUpper(name)
			if otherName.MatchString(up) || publicName.MatchString(up) || neverSecret.MatchString(value) || RuneLen(value) < 12 && plainWord.MatchString(value) ||
				!TypedSecret(name) && (uuid.MatchString(value) || !slices.ContainsFunc(strings.Fields(value), func(word string) bool { return RuneLen(word) >= LongSecret && !nameLike.MatchString(word) })) {
				continue
			}
			giveFrom("auth.json", name, value, LongSecret)
		}
		if time.Since(now.ModTime()) > time.Second { // a disk's clock is coarse: a new text can come with the same time
			signIns.files[file] = now
		}
	}
}
