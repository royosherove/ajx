package console

import (
	"fmt"
	"path/filepath"
	"time"

	ajx "github.com/royosherove/ajx"
	"github.com/royosherove/ajx/internal/util"
)

// A console goes on with the program that started it: after an update its page still follows the old
// rules, and can run a cleanup that this ajx holds back. So it is never handed on as today's. Today's
// own console starts beside it, and server.json then has the old one's record under "other", to name
// it until it ends. ajx never ends it by itself: the person may be at work on its page.

// recordOf is what server.json in folder says about the console pid, or nil.
func recordOf(folder string, pid int) M {
	for info := readMapOrNil(filepath.Join(folder, StateDirName, "server.json")); info != nil; info, _ = info["other"].(M) {
		if p, ok := intOf(info["pid"]); ok && p == pid {
			return info
		}
	}
	return nil
}

// otherAjx are the records of the live consoles of trial that another version of ajx started. One
// up to 1.2.3 gave no version.
func otherAjx(trial string) (found []M) {
	trial, err := watchedTrial(trial)
	if err != nil {
		return nil
	}
	for info := readMapOrNil(filepath.Join(filepath.Dir(trial), StateDirName, "server.json")); info != nil; info, _ = info["other"].(M) {
		pid := livePid(info)
		if pid == 0 || info["ajx"] == ajx.Version {
			continue
		}
		if answer := pingIdentity(info, 2*time.Second); answer != nil {
			if p, _ := intOf(answer["pid"]); p == pid && sameTrial(util.S(answer["trial"]), trial) {
				found = append(found, info)
			}
		} else if proven, _ := isThisConsole(pid, info, trial); proven && servesOther(pid, info, trial) == "" {
			found = append(found, info) // busy or stopped with Ctrl-Z
		}
	}
	return found
}

// ajxOf names the ajx that started a console.
func ajxOf(info M) string {
	if v := util.S(info["ajx"]); v != "" {
		return "ajx " + v
	}
	return "an older ajx"
}

// OtherAjxLine is what is said about one console that another ajx started.
func OtherAjxLine(by, short string, pid any) string {
	return fmt.Sprintf("a console that %s started still runs for %s (process %v). Its page follows the rules of that ajx: it can run a cleanup that this one holds back. "+
		"End it with `kill %v`; runs keep going", by, short, pid, pid)
}

// OtherAjxSays are those lines for trial.
func OtherAjxSays(trial string) (lines []string) {
	for _, info := range otherAjx(trial) {
		lines = append(lines, OtherAjxLine(ajxOf(info), ShortTrial(util.S(info["trial"])), livePid(info)))
	}
	return lines
}

// HeldSays goes behind the way on for a cleanup of trial that is held back: "" when no such console runs.
func HeldSays(trial string) (said string) {
	for _, info := range otherAjx(trial) {
		said += fmt.Sprintf(". The page of process %d, a console that %s started, would run it: end that console first with `kill %d`", livePid(info), ajxOf(info), livePid(info))
	}
	return said
}
