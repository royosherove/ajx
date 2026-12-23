package spec

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"

	"github.com/royosherove/ajx/internal/util"
)

// A skill or a memory file in the person's own agent folder (~/.kiro/skills)
// belongs to no trial, but the worker may load it. A run records one digest per
// such folder, never a name or a text from it, and a change is named later.
//
// skills/ajx/lib/ajx/inputfiles.py has the same table; the record is shared.
var agentFolders = map[string][]struct {
	path string
	env  string // sets the folder in place of the first part of path
	user bool   // only read with config = "user"
}{
	"codex":       {{"~/.agents/skills", "", false}, {"~/.codex/skills", "CODEX_HOME", true}, {"~/.codex/prompts", "CODEX_HOME", true}, {"~/.codex/AGENTS.md", "CODEX_HOME", true}},
	"claude-code": {{"~/.claude/skills", "CLAUDE_CONFIG_DIR", true}, {"~/.claude/commands", "CLAUDE_CONFIG_DIR", true}, {"~/.claude/agents", "CLAUDE_CONFIG_DIR", true}, {"~/.claude/CLAUDE.md", "CLAUDE_CONFIG_DIR", true}},
	"kiro-cli":    {{"~/.kiro/skills", "", false}, {"~/.kiro/agents", "", false}, {"~/.kiro/steering", "", false}},
}

// agentFolderMarks are the digests of today: "none" where nothing is, nil for a folder with too many files.
func agentFolderMarks(sp M) M {
	out := M{}
	for _, cell := range util.Maps(sp["cells"]) {
		if util.Truthy(cellOrTrial(sp, cell, "agent_configuration")) { // a profile names its skills, and the run copies them
			continue
		}
		if env := EnvironmentFor(sp, cell); env != nil && env["backend"] != "local" {
			continue
		}
		runner := util.Or(cell["runner"], sp["runner"])
		if m, ok := runner.(M); util.Truthy(runner) && runner != any("local") && !(ok && m["type"] == "local") {
			continue
		}
		look := func(name string) string {
			for _, env := range []M{util.MapOr(cell["env"]), util.MapOr(sp["env"])} {
				if v := util.S(env[name]); v != "" {
					return v
				}
			}
			return os.Getenv(name)
		}
		for _, folder := range agentFolders[util.S(cell["harness"])] {
			if folder.user && cell["config"] != "user" {
				continue
			}
			path := filepath.Join(look("HOME"), folder.path[2:])
			if folder.env != "" && look(folder.env) != "" {
				path = filepath.Join(look(folder.env), filepath.Base(folder.path))
			}
			out[folder.path] = folderMark(sp, path)
		}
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

// compareAgentFolders names the folders that hold something else now.
func (c *InputCheck) compareAgentFolders(sp M) {
	was, ok := c.Record["agent_folders"].(M)
	if !ok {
		return // recorded by an ajx that did not look at them
	}
	now := agentFolderMarks(sp)
	for _, folder := range util.SortedKeys(now) {
		if mark, then := was[folder]; then && mark != nil && now[folder] != nil && mark != now[folder] {
			c.Unsure = append(c.Unsure, "your own "+folder+" (changed)")
		}
	}
}
