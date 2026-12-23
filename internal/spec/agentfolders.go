package spec

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/royosherove/ajx/internal/util"
)

// A skill or a memory file in the person's own agent folder (~/.kiro/skills)
// belongs to no trial, but the worker may load it. A run records one digest per
// such folder and attempt, never a name or a text from it, and a change is named later.
//
// skills/ajx/lib/ajx/inputfiles.py has the same table; the record is shared.
var agentFolders = map[string][]struct {
	path string
	env  string // sets the folder in place of the first part of path
	user bool   // only read with config = "user"
}{
	"codex":       {{"~/.agents/skills", "", false}, {"~/.codex/skills", "CODEX_HOME", true}, {"~/.codex/prompts", "CODEX_HOME", true}, {"~/.codex/AGENTS.md", "CODEX_HOME", true}},
	"claude-code": {{"~/.claude/skills", "CLAUDE_CONFIG_DIR", true}, {"~/.claude/commands", "CLAUDE_CONFIG_DIR", true}, {"~/.claude/agents", "CLAUDE_CONFIG_DIR", true}, {"~/.claude/CLAUDE.md", "CLAUDE_CONFIG_DIR", true}},
	"kiro-cli":    {{"~/.kiro/skills", "KIRO_HOME", false}, {"~/.kiro/agents", "KIRO_HOME", false}, {"~/.kiro/steering", "KIRO_HOME", false}},
}

// agentFolderMarks are the digests of today for one cell: "none" where nothing
// is, nil for a folder with too many files. nil for a cell whose worker reads
// folders that ajx does not know: another agent, a container.
func agentFolderMarks(sp, cell M, seen M) M {
	if util.Truthy(cellOrTrial(sp, cell, "agent_configuration")) { // a profile names its skills, and the run copies them
		return M{}
	}
	if env := EnvironmentFor(sp, cell); env != nil && env["backend"] != "local" {
		return nil
	}
	runner := util.Or(cell["runner"], sp["runner"])
	kind, isText := runner.(string)
	if !isText {
		kind = util.OrStr(util.S(util.MapOr(runner)["type"]), "local")
	}
	folders, known := agentFolders[util.S(cell["harness"])]
	if kind = util.OrStr(kind, "local"); kind != "local" && kind != "wrapper" || !known {
		return nil
	}
	look := func(name string) string {
		for _, env := range []M{util.MapOr(cell["env"]), util.MapOr(sp["env"])} {
			if v := util.S(env[name]); v != "" {
				return v
			}
		}
		return os.Getenv(name)
	}
	out := M{}
	for _, folder := range folders {
		if folder.user && cell["config"] != "user" {
			continue
		}
		path := filepath.Join(look("HOME"), folder.path[2:])
		if folder.env != "" && look(folder.env) != "" {
			path = filepath.Join(look(folder.env), filepath.Base(folder.path))
		} else if look("HOME") == "" {
			return nil
		}
		if _, ok := seen[path]; !ok {
			seen[path] = folderMark(sp, path)
		}
		out[folder.path] = seen[path]
	}
	return out
}

// attemptFolders are the marks per attempt: of today for one that did not start
// its worker yet, else those it was started with; nil where that is not known.
func attemptFolders(sp M, recorded M) M {
	plan, err := RunPlan(sp, nil)
	if err != nil {
		return recorded
	}
	out, seen := M{}, M{}
	for id, marks := range recorded {
		out[id] = marks
	}
	for _, it := range plan {
		id := fmt.Sprintf("%s-r%d", util.Str(it.Cell["id"]), it.Rep)
		if workerStarted(sp, id) {
			if _, ok := out[id]; !ok {
				out[id] = nil
			}
		} else if marks := agentFolderMarks(sp, it.Cell, seen); marks != nil {
			out[id] = marks
		} else {
			out[id] = nil
		}
	}
	return out
}

func workerStarted(sp M, id string) bool {
	state := util.ReadMap(filepath.Join(util.S(util.Get(sp, "trial", "output_dir")), "runs", id, "state.json"))
	return util.MapOr(state["stages"])["execute"] != nil
}

func folderMark(sp M, path string) any {
	info, err := os.Stat(path)
	if err != nil {
		return "none"
	}
	path = Resolve(path)
	h := sha256.New()
	if !info.IsDir() {
		h.Write([]byte(fileMark(path, info, info.Size() <= maxWholeFile)))
		return hex.EncodeToString(h.Sum(nil))
	}
	files, _ := inputTree(sp, path, func(string) bool { return false })
	if files == nil {
		return nil
	}
	if len(files) == 0 {
		return "none"
	}
	for _, name := range util.SortedKeys(files) {
		h.Write([]byte(name + "\x00" + util.S(files[name]) + "\n"))
	}
	return hex.EncodeToString(h.Sum(nil))
}

// compareAgentFolders names the folders that hold something else now than
// when an attempt was started.
func (c *InputCheck) compareAgentFolders(sp M) {
	attempts, seen, named := util.MapOr(c.Record["agent_folders"]), M{}, map[string]bool{}
	for _, cell := range util.Maps(sp["cells"]) {
		var now M
		for id, was := range attempts {
			was, ok := was.(M)
			if attemptCell(id) != util.Str(cell["id"]) || !ok || !workerStarted(sp, id) {
				continue
			}
			if now == nil {
				now = agentFolderMarks(sp, cell, seen)
			}
			for folder, mark := range was {
				if mark != nil && now[folder] != nil && mark != now[folder] {
					named[folder] = true
				}
			}
		}
	}
	for _, folder := range util.SortedKeys(named) {
		c.Unsure = append(c.Unsure, "your own "+folder+" (changed)")
	}
}

// attemptCell is the cell of an attempt's name: <cell>-r<N>.
func attemptCell(id string) string {
	if i := strings.LastIndex(id, "-r"); i >= 0 {
		return id[:i]
	}
	return id
}
