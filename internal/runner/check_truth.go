package runner

import (
	"fmt"
	"io/fs"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/royosherove/ajx/internal/plugin"
	"github.com/royosherove/ajx/internal/spec"
	"github.com/royosherove/ajx/internal/util"
)

// What makes a check's answer say something else than it seems to (Python
// runner._judge): another attempt's server, git that refused to look, files
// that the check may not use. Each leaves a note beside the verdict.

type portState struct {
	owner           string
	mine, listening bool
	pids            []int
}

func (r *Run) ports(check M) map[int]portState {
	out := map[int]portState{}
	for _, port := range r.askedPorts(check) {
		owner, mine, listening := util.ServerOwner(r.RunDir, netip.Addr{}, port)
		out[port] = portState{owner, mine, listening, util.Listeners(port)}
	}
	return out
}

// askedPorts are the ports of this machine that a check on it names.
func (r *Run) askedPorts(check M) []int {
	switch {
	case check["type"] == "http":
		return spec.LocalPorts(plugin.Resolve(check["url"]))
	case check["type"] == "shell" && util.S(check["location"]) != "environment":
		return spec.LocalPorts(util.S(check["run"]))
	}
	return nil
}

// endCheckServers ends the servers that checks left in a session of their own
// and names what else of theirs still runs.
func (r *Run) endCheckServers() {
	if !r.checksRan {
		return
	}
	r.checksRan = false
	var ports []int
	for _, check := range util.Maps(r.Spec["verify"]) {
		ports = append(ports, r.askedPorts(check)...)
	}
	if left := util.EndMarked(util.S(r.State["run_token"]), ports); len(left) > 0 {
		r.Log(fmt.Sprintf("[%s] a [[verify]] command left programs running that ajx does not end: %s. End them yourself if "+
			"you do not need them: one that holds a port can answer the next attempt's checks", r.RunID, strings.Join(left, ", ")))
	}
}

var (
	// comparesFiles: git subcommands whose answer a filter can change.
	comparesFiles = regexp.MustCompile(`^\s*(?:\w+=\S*\s+)*(?:\S*/)?git\s+(?:-\S+\s+)*(?:status|diff)\b`)
	callsGit      = regexp.MustCompile(`^\s*(?:\w+=\S*\s+)*(?:\S*/)?git\s+[a-z]`) // with -C or --git-dir it is another repository
	changesFolder = regexp.MustCompile(`^\s*(?:cd|pushd)\b`)
	notUsable     = regexp.MustCompile(`(?i)permission denied|dubious ownership|operation not permitted|EACCES`)
)

// judge looks at a check's answer again and returns the note to it, "" when
// there is nothing to say. before is what listened on its ports when it began.
func (r *Run) judge(check, res M, before map[int]portState, ctx *plugin.Ctx) string {
	attempts := len(util.List(r.Spec["cells"])) * util.Int(util.Get(r.Spec, "trial", "repetitions"), 1)
	// --stages can keep an earlier attempt's server up.
	together := util.Int(util.Get(r.Spec, "trial", "parallel"), 1) > 1 && attempts > 1 || util.OtherWorkerLives(r.RunDir)
	passed := util.Truthy(res["passed"])
	if server := util.Map(res["server"]); check["type"] == "http" && server != nil {
		port, owner := util.Int(server["port"], 0), util.S(server["owner"])
		switch {
		case owner != "" && !util.Truthy(server["mine"]):
			res["passed"] = false
			return othersServer(port, owner)
		case owner == "" && util.Truthy(server["unknown"]) && passed && together:
			return cannotTell(port)
		}
	}
	if check["type"] == "shell" {
		after := r.ports(check)
		for _, port := range r.askedPorts(check) {
			was, is := before[port], after[port]
			if !together { // else it can be another attempt's that came up meanwhile
				util.NoteServers(r.RunDir, port, was.pids)
			}
			if was.mine || is.mine {
				continue
			}
			owner := util.OrStr(was.owner, is.owner)
			switch {
			// Certain only when that server was there from the beginning to the end, and the command is one that asks it.
			case was.owner != "" && was.owner == is.owner && spec.AsksPort(util.S(check["run"]), port):
				res["passed"] = false
				return othersServer(port, owner)
			case passed && owner != "":
				return fmt.Sprintf("the server of %s held port %d too while this check ran: what it saw can be that one's", owner, port)
			case passed && together && (was.listening || is.listening):
				return cannotTell(port)
			}
		}
	}
	if r.EnvironmentProfile == nil && r.Runner.Name() == "local" {
		return ""
	}
	host := util.S(check["location"]) != "environment"
	owned, foreign := "", false
	if os.Geteuid() != 0 && r.EnvironmentProfile == nil {
		owned, foreign = r.foreignFiles(ctx.Workspace)
	}
	run := util.S(check["run"])
	if host && check["type"] == "shell" {
		quiet := ctx.Clone()
		quiet.WatchStdout, quiet.LeftRunning = nil, nil
		if spec.PartMatches(run, callsGit) && !spec.PartMatches(run, changesFolder) && lexists(filepath.Join(ctx.Workspace, ".git")) {
			// It reads the index and the last commit, and no file of the work tree.
			look := plugin.ContextShell("git rev-parse --git-dir >/dev/null && { git diff --cached --quiet --no-ext-diff --no-textconv; test $? -le 1; }", quiet, 60, "host")
			if _, answered := exitCode(look); answered && !exitZero(look) {
				res["passed"] = false
				note := "git cannot read the repository in the workspace, so this check saw nothing"
				if why := firstLine(util.S(look["stderr"]), 120); why != "" {
					note += " (" + why + ")"
				}
				if foreign {
					note += "; " + owned
				}
				return note
			}
		}
		if r.EnvironmentProfile != nil && spec.PartMatches(run, comparesFiles) {
			off := plugin.ContextShell(`git config --show-scope --name-only --get-regexp '^filter\..*\.required$'`, quiet, 60, "host")
			for _, line := range strings.Split(util.S(off["stdout"]), "\n") {
				if name, ok := strings.CutPrefix(line, "command\t"); ok {
					return fmt.Sprintf("the repository's own %s was switched off for this check on your machine, so git can count a file as "+
						"changed that is not, or the other way round; location = \"environment\" runs the check with it", strings.TrimSuffix(name, ".required"))
				}
			}
		}
	}
	switch {
	case foreign && notUsable.MatchString(util.S(res["stderr"])):
		return "the check was refused a file: " + owned
	case foreign && !util.Truthy(res["passed"]):
		return "this can be a refused file and not the work: " + owned
	}
	return ""
}

func othersServer(port int, owner string) string {
	return fmt.Sprintf("port %d belongs to the server of %s, so this says nothing about this attempt", port, owner)
}

func cannotTell(port int) string {
	return fmt.Sprintf("ajx cannot tell whose server answered on port %d, and another attempt is at work too: it can be that one's", port)
}

// foreignFiles says who else owns something in dir, and the way out.
func (r *Run) foreignFiles(dir string) (string, bool) {
	owner := -1
	_ = filepath.WalkDir(dir, func(path string, _ fs.DirEntry, _ error) error {
		if uid, foreign := util.ForeignOwner(path); foreign {
			owner = uid
			return filepath.SkipAll
		}
		return nil
	})
	if owner < 0 {
		return "", false
	}
	who := fmt.Sprintf("uid %d", owner)
	if owner == 0 {
		who = "root"
	}
	return fmt.Sprintf("the worker ran as %s, so its files belong to %s and not to you%s", who, who, r.asYou()), true
}

func (r *Run) asYou() string {
	if r.Runner.Name() != "docker" {
		return ""
	}
	return fmt.Sprintf(`; %s under [runner] prevents it`, spec.RunAsYou())
}
