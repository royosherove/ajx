package util

import (
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

// A copy of the launch record of each agent, outside of the output folder: a
// person can remove or move the reports of a killed ajx while its worker goes on
// (`rm -rf ajx-reports`, `git clean -fdx`), and a start must still know of it. It
// goes when the worker is on record as ended. The same files as in
// skills/ajx/lib/ajx/worker_owner.py, in a folder of their own: /tmp can hold
// thousands of others, and the page asks every second. /tmp, not TMPDIR: every
// start must look in one place.
// shortcut: none where /tmp cannot be written.

// LeftDir is where that folder is.
var LeftDir = "/tmp"

// LeftRecord is such a copy.
type LeftRecord struct {
	ProcessRecord
	Output    string         `json:"output"`
	Trial     string         `json:"trial"`
	Run       string         `json:"run"`
	Stage     string         `json:"stage"`
	At        string         `json:"at"`
	Container *LeftContainer `json:"container,omitempty"`
	// TrialFolder is the folder of the trial file by its number on the disk (dev, ino): another folder can get its path.
	TrialFolder any `json:"trial_folder,omitempty"` // a map; any, so that a damaged one does not hide the worker
}

// LeftContainer is where the agent itself runs, when the process that ajx
// started is only its docker client.
type LeftContainer struct {
	ID  string            `json:"id"`
	Env map[string]string `json:"env"`
}

// HeldOutput is an output folder that this process holds: runner.AcquireMatrixLock.
type HeldOutput struct {
	Names         []string // those by which a start finds the folder
	Output, Trial string
	TrialFolder   any // LeftRecord.TrialFolder
}

var heldOutputs sync.Map // folder -> HeldOutput

// HoldOutput notes the folder under each of the paths; done forgets it.
func HoldOutput(held HeldOutput, paths ...string) (done func()) {
	for _, path := range paths {
		heldOutputs.Store(path, held)
	}
	return func() {
		for _, path := range paths {
			heldOutputs.Delete(path)
		}
	}
}

// HoldsOutput: this process works in an output folder.
func HoldsOutput() (holds bool) {
	heldOutputs.Range(func(_, _ any) bool { holds = true; return false })
	return holds
}

// LeftFiles are the copies for one name of an output folder, or those of one
// launch; "": of any.
func LeftFiles(name, token string) []string {
	if info, err := os.Lstat(leftFolder()); err != nil || !info.IsDir() || !ownFolder(leftFolder()) { // anybody can put something under a name in /tmp
		return nil
	}
	files, _ := filepath.Glob(filepath.Join(leftFolder(), LeftName(name, token)))
	return files
}

func leftFolder() string {
	return filepath.Join(LeftDir, fmt.Sprintf(".ajx-left-%d", os.Geteuid()))
}

// LeftName is the name of the copy of one launch for one name of its folder.
func LeftName(name, token string) string {
	key := func(text string) string {
		if text == "" {
			return "*"
		}
		return Sha256Bytes([]byte(text))[:16]
	}
	return key(name) + "-" + key(token) + ".json"
}

// copyLaunch keeps the copies of a launch: one for each name by which a start
// finds the output folder.
func copyLaunch(path string, rec ProcessRecord, container *LeftContainer) {
	dropEndedCopies()
	heldOutputs.Range(func(folder, value any) bool {
		if !strings.HasPrefix(path, folder.(string)+string(filepath.Separator)) {
			return true
		}
		held := value.(HeldOutput)
		whole := LeftRecord{ProcessRecord: rec, Output: held.Output, Trial: held.Trial, Run: filepath.Base(filepath.Dir(path)),
			Stage: strings.TrimSuffix(filepath.Base(path), ".process.json"), At: Now(), Container: container, TrialFolder: held.TrialFolder}
		data, err := json.Marshal(whole)
		for _, name := range held.Names {
			if err == nil && ownFolder(leftFolder()) {
				_ = writeSynced(filepath.Join(leftFolder(), LeftName(name, rec.Token)), append(data, '\n'))
			}
		}
		return false
	})
}

// dropEndedCopies removes the copies whose worker ended while nobody looked: the
// person may never ask for that folder again. A launch waits for it, and there can
// be hundreds: it takes only what is plain at once, and asks no owner anything.
func dropEndedCopies() {
	host, _ := os.Hostname()
	for _, path := range LeftFiles("", "") {
		var old LeftRecord
		if readProcessJSON(path, &old) != nil || old.PID <= 1 || old.Container != nil || lineTo(old.ProcessRecord) != nil {
			continue // (of a container only docker knows, and who asks for its folder asks docker)
		}
		over := old.lastWord()
		if !over && old.Host == host && syscall.Kill(-old.PID, 0) == syscall.ESRCH {
			owner, err := net.DialTimeout("unix", old.Socket, 300*time.Millisecond) // another container can share /tmp, not the numbers
			if over = err != nil; !over {
				owner.Close()
			}
		}
		if over {
			_ = os.Remove(path)
		}
	}
}

// ForgetLeft removes the copies of a launch that has ended, but not the file besides.
func ForgetLeft(token, besides string) {
	if token == "" {
		return
	}
	for _, path := range LeftFiles("", token) {
		if path != besides {
			_ = os.Remove(path)
		}
	}
}

// CopiedRecord: the record came along in a copy of its folder (`cp -r`): the one
// it was copied from is still there.
func CopiedRecord(path string) bool {
	if _, own := launches.Load(path); own {
		return false
	}
	var here, there ProcessRecord
	if readProcessJSON(path, &here) != nil || here.Record == "" {
		return false
	}
	// The folders, not the files: a link that was left where the folder was leads to
	// the same one, and `cp -al` makes a second one with the same files.
	mine, err := os.Stat(filepath.Dir(path))
	if first, firstErr := os.Stat(filepath.Dir(here.Record)); err != nil || firstErr != nil || os.SameFile(mine, first) {
		return false
	}
	return readProcessJSON(here.Record, &there) == nil && there.Token == here.Token
}

func realPath(path string) string {
	if dir, err := filepath.EvalSymlinks(filepath.Dir(path)); err == nil {
		return filepath.Join(dir, filepath.Base(path))
	}
	return path
}

// EndCall ends what the agent of a model call left running (record: its launch
// record), before anybody looks at its folder. On a Mac it can miss a process
// that moved to a session of its own: say tells of one that it saw.
func EndCall(record string, say func(string)) {
	if _, err := os.Lstat(record); err != nil {
		return
	}
	if CopiedRecord(record) { // the call belongs to the folder it was copied from, and may be at work there
		_ = os.Remove(record)
		return
	}
	if err := StopRecordedProcess(record); err != nil {
		TellSignIn("ajx could not end all that the agent of a report call started (" + err.Error() + "): it can still write into " + filepath.Dir(record) + ".")
	} else if rec, err := readLaunch(record); err == nil && len(rec.Left) > 0 && say != nil {
		say(strings.TrimSuffix(filepath.Base(record), ".process.json") + ": " + UnprovenReason(record))
	}
	_ = os.Remove(record)
}
