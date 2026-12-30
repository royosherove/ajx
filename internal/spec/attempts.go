package spec

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/royosherove/ajx/internal/util"
)

var archives = regexp.MustCompile(`^(?:workspace(?:\..*)?|harness-config|agent-home|\.process-.*)$`) // what the archive stage moves in, and a process record in the making

// NothingBegan: the folder of an attempt holds nothing that only a started one has. ajx makes the folders of all attempts first, and its hidden files can
// stand in one before the first stage, or alone after `rm -rf runs/a-r1/*`. A branch switch leaves empty folders, and a desktop its own files.
func NothingBegan(folder string) bool {
	return filepath.WalkDir(folder, func(path string, e fs.DirEntry, err error) error {
		if err != nil && !os.IsNotExist(err) || err == nil && !e.IsDir() && (path == folder || !e.Type().IsRegular() || e.Name() != ".gitignore" && e.Name() != ".ajx-room" && !quietFiles.MatchString(path[len(folder)+1:])) {
			return fs.ErrExist
		}
		return nil
	}) == nil
}

// NoState is the way out when the state of an attempt is gone: nobody knows whether it ran. The cheap one first.
func NoState(folder string) string {
	return "its state is gone or unreadable. If this attempt never ran, or you do not need it: `rm -r " + util.ShellQuote(folder) + "`. The other attempts stay, and `ajx run` makes this one. " +
		"Or keep the folder as evidence and use a new output folder: all attempts are paid again there"
}

// AttemptsIn names the attempts in the output folder, sorted: the folders in runs/, or links to one, without those of the person
// (notes, exp-r1, .idea). Everything that lists runs/ asks here. sp is the trial, nil: the one that the folder has on record.
func AttemptsIn(out string, sp M) ([]string, error) {
	entries, err := os.ReadDir(out + "/runs")
	var ids []string
	for _, e := range entries {
		if isDir(out+"/runs/"+e.Name()) && !OfPerson(out, sp, e.Name()) {
			ids = append(ids, e.Name())
		}
	}
	return ids, err
}

// OfPerson: the folder id in runs/ is no attempt. An attempt that lost its state stays one: it is in the plan, or ajx left something in it.
func OfPerson(out string, sp M, id string) bool {
	dir := out + "/runs/" + id
	if attemptIn(dir) != nil {
		return false
	}
	own := ownIn(dir)
	if isFile(dir + "/state.json") {
		if state, err := util.ReadJSON(dir+"/state.json", nil); err == nil && util.Truthy(state) { // whole, and of another tool
			own--
		}
	}
	if looksLikeAttempt(dir, own) {
		return false
	} else if !repeatName.MatchString(id) {
		return true
	}
	entries, err := os.ReadDir(dir)
	return err == nil && len(entries) > 0 && !slices.ContainsFunc(entries, func(e os.DirEntry) bool {
		name := e.Name()
		if name == ".gitignore" {
			return util.IgnoreMarked(dir)
		}
		return archives.MatchString(name) || takesAway.MatchString(name) || begins.MatchString(name) || noNote.MatchString(name) || holdsSignIns.MatchString("/"+name) || strings.HasSuffix(name, ".process.json")
	}) && !slices.Contains(ReportsLeft(out), id) && !slices.Contains(util.List(util.ReadMap(out + "/matrix-plan.json")["order"]), any(id)) && !InPlan(out, sp, id)
}

// InPlan: the trial plans the attempt id. When its file is gone or has an error, the last run planned it; true when that is not known either.
func InPlan(out string, sp M, id string) bool {
	plan := util.ReadMap(out + "/matrix-plan.json")
	if sp == nil {
		sp, _ = Load(util.S(plan["trial_file"]), LoadOpts{CleanupOnly: true})
	}
	if sp["cells"] == nil {
		return plan["order"] == nil || slices.Contains(util.List(plan["order"]), any(id))
	}
	items, _ := RunPlan(sp, nil)
	return slices.ContainsFunc(items, func(it PlanItem) bool { return fmt.Sprintf("%s-r%d", util.Str(it.Cell["id"]), it.Rep) == id })
}
