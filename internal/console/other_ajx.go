package console

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	ajx "github.com/royosherove/ajx"
	"github.com/royosherove/ajx/internal/util"
)

// A console goes on with the program that started it: after an update its page still follows the old
// rules, and can run a cleanup that this ajx holds back. So it is never handed on as today's. Today's
// own console starts beside it, and server.json then has the old one's record under "other", to name
// it until it ends. ajx never ends it by itself: the person may be at work on its page.

// records are what server.json in folder says about its console, then about those that this one started beside.
func records(folder string) (found []M) {
	for info := readMapOrNil(filepath.Join(folder, StateDirName, "server.json")); info != nil; info, _ = info["other"].(M) {
		found = append(found, info)
	}
	return found
}

// chain is the record for server.json that names these consoles and no ended one; nil for none.
func chain(consoles []M) (first M) {
	for i := len(consoles) - 1; i >= 0; i-- {
		info := util.Copy(consoles[i])
		if delete(info, "other"); first != nil {
			info["other"] = first
		}
		first = info
	}
	return first
}

// dropRecord removes server.json, but for the records of live consoles in the folder that another ajx started: nothing else
// may tell of them.
func dropRecord(trial string) {
	if others := chain(otherAjxOf(trial, inFolder)); others == nil || writePrivate(serverPath(trial), others) != nil {
		os.Remove(serverPath(trial))
	}
}

// recordOf is what server.json in folder says about the console pid, or nil.
func recordOf(folder string, pid int) M {
	for _, info := range records(folder) {
		if p, ok := intOf(info["pid"]); ok && p == pid {
			return info
		}
	}
	return nil
}

// otherAjx are the records of the live consoles of trial that another version of ajx started. One
// up to 1.2.3 gave no version.
func otherAjx(trial string) []M {
	trial, err := watchedTrial(trial)
	if err != nil {
		return nil
	}
	return otherAjxOf(trial, sameTrial)
}

// otherAjxOf is otherAjx for the consoles whose trial is ours: this file's, or any in its folder.
func otherAjxOf(trial string, ours func(served, trial string) bool) (found []M) {
	for _, info := range records(filepath.Dir(trial)) {
		pid := livePid(info)
		if pid == 0 || info["ajx"] == ajx.Version {
			continue
		}
		served, kind := servedBy(pid)
		if kind != 1 {
			continue
		}
		if answer := pingIdentity(info, time.Second/2); answer != nil {
			if p, _ := intOf(answer["pid"]); p == pid && ours(util.S(answer["trial"]), trial) {
				found = append(found, info)
			}
		} else if ours(served, trial) || !filepath.IsAbs(served) && ours(util.S(info["trial"]), trial) && wroteRecord(pid, info) {
			found = append(found, info) // busy or stopped with Ctrl-Z
		}
	}
	return found
}

// wroteRecord reports whether pid began shortly before the record of its console was written: a process that took over the
// pid of a dead console began later.
func wroteRecord(pid int, info M) bool {
	at, err := time.Parse(time.RFC3339, util.S(info["started_at"]))
	table, tableErr := listPS()
	if err != nil || tableErr != nil {
		return false
	}
	now := time.Now()
	for _, line := range strings.Split(table, "\n") {
		row := strings.Fields(line)
		if len(row) < 5 || row[0] != strconv.Itoa(pid) {
			continue
		}
		age := 0 // [[days-]hours:]minutes:seconds
		for i, part := range strings.FieldsFunc(row[3], func(r rune) bool { return r == '-' || r == ':' }) {
			n, err := strconv.Atoi(part)
			if err != nil {
				return false
			}
			if age *= 60; i == 1 && strings.Contains(row[3], "-") {
				age = age / 60 * 24
			}
			age += n
		}
		before := at.Sub(now.Add(-time.Duration(age) * time.Second))
		return before > -2*time.Second && before < time.Minute
	}
	return false
}

var versionText = regexp.MustCompile(`^[0-9A-Za-z.+-]{1,40}$`)

// ajxOf names the ajx that started a console.
func ajxOf(info M) string {
	if v := util.S(info["ajx"]); versionText.MatchString(v) {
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
