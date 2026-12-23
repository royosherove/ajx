package runner

import (
	"fmt"
	"io/fs"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"strconv"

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
}

func (r *Run) ports(check M) map[int]portState {
	out := map[int]portState{}
	if check["type"] == "shell" && util.S(check["location"]) != "environment" {
		for _, port := range spec.LocalPorts(util.S(check["run"])) {
			owner, mine, listening := util.ServerOwner(r.RunDir, netip.Addr{}, port)
			out[port] = portState{owner, mine, listening}
		}
	}
	return out
}

var (
	callsGit  = regexp.MustCompile(`(?:^|[^\w.-])git(?:$|[^\w.-])`)
	notUsable = regexp.MustCompile(`(?i)permission denied|dubious ownership|operation not permitted|EACCES`)
)

// judge looks at a check's answer again and returns the note to it, "" when
// there is nothing to say. before is what listened on its ports when it began.
func (r *Run) judge(check, res M, before map[int]portState, ctx *plugin.Ctx) string {
	attempts := len(util.List(r.Spec["cells"])) * util.Int(util.Get(r.Spec, "trial", "repetitions"), 1)
	together := util.Int(util.Get(r.Spec, "trial", "parallel"), 1) > 1 && attempts > 1
	together = together || util.OtherWorkerLives(r.RunDir) // --stages can keep an earlier attempt's server up
	passed := util.Truthy(res["passed"])
	servers := before
	after := r.ports(check)
	if server := util.Map(res["server"]); server != nil {
		servers = map[int]portState{util.Int(server["port"], 0): {util.S(server["owner"]), util.Truthy(server["mine"]), true}}
		after = servers
	}
	for _, key := range util.SortedKeys(portNames(servers)) {
		port, _ := strconv.Atoi(key)
		was, is := servers[port], after[port]
		if was.mine || is.mine {
			continue
		}
		owner := util.OrStr(was.owner, is.owner)
		if owner != "" {
			res["passed"] = false
			return fmt.Sprintf("port %d belongs to the server of %s, so this says nothing about this attempt", port, owner)
		}
		if together && passed && (was.listening || is.listening) {
			return fmt.Sprintf("ajx cannot tell whose server answered on port %d, and another attempt is at work too: "+
				"it can be that one's", port)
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
	if host && check["type"] == "shell" && callsGit.MatchString(util.S(check["run"])) && lexists(filepath.Join(ctx.Workspace, ".git")) {
		quiet := ctx.Clone()
		quiet.WatchStdout, quiet.LeftRunning = nil, nil
		look := plugin.ContextShell("GIT_OPTIONAL_LOCKS=0 git status --porcelain", quiet, 60, "host")
		if !exitZero(look) {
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
	switch {
	case foreign && notUsable.MatchString(util.S(res["stderr"])):
		return "the check was refused a file: " + owned
	case foreign && !util.Truthy(res["passed"]):
		return "this can be a refused file and not the work: " + owned
	}
	return ""
}

func portNames(m map[int]portState) map[string]bool {
	out := map[string]bool{}
	for port := range m {
		out[fmt.Sprintf("%05d", port)] = true
	}
	return out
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
