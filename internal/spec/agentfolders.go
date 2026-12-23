package spec

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/royosherove/ajx/internal/builtin"
	"github.com/royosherove/ajx/internal/util"
)

// A skill or a memory file in the person's own agent folder (~/.kiro/skills)
// belongs to no trial, but the worker may load it. An attempt records one digest
// per such folder as its worker starts, never a name or a text from it, and a
// change is named later.
//
// skills/ajx/lib/ajx/inputfiles.py has the same table; the state is shared.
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
// folders that ajx does not know: another agent, a container, a machine behind ssh, another HOME.
func agentFolderMarks(sp, cell M, seen M) M {
	if util.Truthy(cellOrTrial(sp, cell, "agent_configuration")) { // a profile names its skills, and the run copies them
		return M{}
	}
	if env := EnvironmentFor(sp, cell); env != nil {
		if env["backend"] == "local" {
			return M{} // it has a home folder of its own
		}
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
	if kind == "wrapper" { // ssh, sudo: on another machine or as another user are other folders
		made, err := RunnerFor(sp, cell)
		if err != nil {
			return nil
		}
		if prefix := builtin.WrapperPrefixOf(made); prefix != nil {
			if _, _, here := prefix.Reach(); !here || prefix.SetsHome() {
				return nil
			}
		}
	}
	auth, err := AuthFor(sp, cell, "")
	if err != nil {
		return nil
	}
	env := util.ChildEnv(WorkerEnv(sp, cell, auth), auth.Unset())
	look := func(name string) string { return env[name] }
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

// AgentFolders are the marks for an attempt whose worker starts now; the runner
// keeps them in its state.json.
func AgentFolders(sp, cell M) any {
	if marks := agentFolderMarks(sp, cell, M{}); marks != nil {
		return marks
	}
	return nil // not looked at
}

// attemptFolders is what AgentFolders gave when the attempt's worker started; nil when that is not known.
func attemptFolders(out, id string) M {
	marks, _ := util.ReadMap(filepath.Join(out, "runs", id, "state.json"))["agent_folders"].(M)
	return marks
}

// compareAgentFolders names the folders that hold something else now than
// when the worker of an attempt started.
func (c *InputCheck) compareAgentFolders(sp M) {
	out := util.S(util.Get(sp, "trial", "output_dir"))
	plan, err := RunPlan(sp, nil)
	if err != nil {
		return
	}
	seen, named := M{}, map[string]bool{}
	for _, it := range plan {
		was := attemptFolders(out, fmt.Sprintf("%s-r%d", util.Str(it.Cell["id"]), it.Rep))
		if len(was) == 0 {
			continue
		}
		now := agentFolderMarks(sp, it.Cell, seen)
		for folder, mark := range was {
			if mark != nil && now[folder] != nil && util.S(mark) != util.S(now[folder]) {
				named[folder] = true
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
