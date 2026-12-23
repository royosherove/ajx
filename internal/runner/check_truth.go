package runner

import (
	"fmt"
	"io/fs"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/royosherove/ajx/internal/plugin"
	"github.com/royosherove/ajx/internal/spec"
	"github.com/royosherove/ajx/internal/util"
)

// What makes a check's answer say something else than it seems to (Python
// runner._judge): another attempt's server, git that refused to look, files
// that the check may not use. Each leaves a note beside the verdict.

func (r *Run) ports(check M) map[int]util.PortServer {
	out := map[int]util.PortServer{}
	if check["type"] != "shell" { // an http check looks while it is connected
		return out
	}
	for _, port := range r.askedPorts(check) {
		out[port] = util.ServerOwner(r.RunDir, netip.Addr{}, port)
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

// notePorts keeps which servers held the checks' ports before the attempt
// began: before its worker, [[setup]] and [[preflight]].
func (r *Run) notePorts() {
	held := M{}
	for _, check := range util.Maps(r.Spec["verify"]) {
		for _, port := range r.askedPorts(check) {
			if marks := util.ServerMarks(netip.Addr{}, port); len(marks) > 0 {
				held[fmt.Sprint(port)] = anyList(marks)
			}
		}
	}
	r.State["ports_held_before"] = held
}

var asksService = regexp.MustCompile(`(?:^|[^\w.-])(?:curl|wget)\s`)

// meant: a [[setup]] or [[preflight]] command asks the port with curl or wget,
// so what answers there before the worker comes is there on purpose. A command
// that only names it (`echo URL=http://localhost:3000 > .env`) says no such thing.
func (r *Run) meant(port int) bool {
	for _, command := range append(util.Maps(r.Spec["setup"]), util.Maps(r.Spec["preflight"])...) {
		if run := util.S(command["run"]); asksService.MatchString(run) && slices.Contains(spec.LocalPorts(run), port) {
			return true
		}
	}
	return false
}

// wasThere says what held the port before the attempt began and still does. ip
// is the address that a check reached; the zero Addr means that only the port
// is known, and then one old server on any address can have answered.
func (r *Run) wasThere(ip netip.Addr, port int) string {
	before, now := util.Strings(util.Get(r.State, "ports_held_before", fmt.Sprint(port))), util.ServerMarks(ip, port)
	all := len(now)
	old := slices.DeleteFunc(now, func(mark string) bool { return !slices.Contains(before, mark) })
	if len(old) == 0 || ip.IsValid() && len(old) < all {
		return ""
	}
	return fmt.Sprintf("port %d was in use before this attempt began, by %s: that program can have answered, and not what the worker made. "+
		"If it is your own service, ask it in a [[preflight]] command (`curl -fs http://localhost:%d/`), and ajx does not say this again",
		port, util.ServerNames(port, old), port)
}

// checkServers are what the checks of ended attempts may have left while
// another attempt was at work, and could be using it.
var checkServers struct {
	mu    sync.Mutex
	later []func()
}

// endCheckServers ends the servers that checks left in a session of their own
// and names what else of theirs still runs. While another attempt is at work
// that waits, for its checks can be using such a server.
func (r *Run) endCheckServers() {
	if !r.checksRan {
		return
	}
	r.checksRan = false
	var ports []int
	for _, check := range util.Maps(r.Spec["verify"]) {
		ports = append(ports, r.askedPorts(check)...)
	}
	token := util.S(r.State["run_token"]) // now: another attempt's thread can run this later
	end := func() {
		if left := util.EndMarked(token, ports); len(left) > 0 {
			r.Log(fmt.Sprintf("[%s] a [[verify]] command left programs running that ajx does not end: %s. End them yourself if "+
				"you do not need them: one that holds a port can answer the next attempt's checks", r.RunID, strings.Join(left, ", ")))
		}
		for _, port := range ports {
			util.ForgetServers(port)
		}
	}
	if util.OtherWorkerLives(r.RunDir) {
		checkServers.mu.Lock()
		checkServers.later = append(checkServers.later, end)
		checkServers.mu.Unlock()
		return
	}
	end()
	endOwedCheckServers()
}

func endOwedCheckServers() {
	checkServers.mu.Lock()
	later := checkServers.later
	checkServers.later = nil
	checkServers.mu.Unlock()
	for _, end := range later {
		end()
	}
}

var (
	notUsable = regexp.MustCompile(`(?i)permission denied|dubious ownership|operation not permitted|EACCES`)
	// Git's own words when it does not read a repository, and a command that
	// hides them. (`git diff --no-index` and `git clone` do not read this one.)
	gitRefused = regexp.MustCompile(`dubious ownership|fatal: .*[Pp]ermission denied|[Nn]ot a git repository|--find-renames\[`)
	// One git command that hides them, alone or as `test -z "$(git ...)"`.
	hidesError = regexp.MustCompile(`^\s*(?:!\s*|(?:test|\[)\s+-z\s+"?\$\()?git\s+(?:status|diff|log|ls-files|diff-index)\b[^|;&()]*(?:2>|&>)[^|;()]*\)?"?\s*\]?\s*$`)
	readsGit   = regexp.MustCompile(`(?:^|[^\w.-])git\s+(?:status|diff|log|show|ls-files|diff-index|diff-files|rev-parse|branch|describe)\b`)
	otherRepo  = regexp.MustCompile(`safe\.directory|--no-index|\bGIT_DIR=`)
)

// judge looks at a check's answer again and returns the note to it, "" when
// there is nothing to say. before is what listened on its ports when it began.
// It turns a verdict only on certain evidence, and starts no program.
func (r *Run) judge(check, res M, before map[int]util.PortServer, ctx *plugin.Ctx) string {
	attempts := len(util.List(r.Spec["cells"])) * util.Int(util.Get(r.Spec, "trial", "repetitions"), 1)
	// What an earlier attempt left can answer too: a container, a server of its own user.
	together := util.Int(util.Get(r.Spec, "trial", "parallel"), 1) > 1 && attempts > 1 || util.OtherAttemptRan(r.RunDir)
	passed := util.Truthy(res["passed"])
	if server := util.Map(res["server"]); check["type"] == "http" && server != nil {
		port, owner := util.Int(server["port"], 0), util.S(server["owner"])
		ip, _ := netip.ParseAddr(util.S(server["address"]))
		switch {
		case util.Truthy(server["mine"]):
		case owner != "" && util.Truthy(server["sure"]):
			res["passed"] = false
			return othersServer(port, owner)
		case owner != "":
			return perhapsOthers(port, owner)
		case !util.Truthy(server["unknown"]) || r.meant(port):
		case r.wasThere(ip, port) != "":
			return r.wasThere(ip, port)
		case passed && together:
			return cannotTell(port)
		}
	}
	if check["type"] == "shell" {
		after := r.ports(check)
		for _, port := range r.askedPorts(check) {
			was, is := before[port], after[port]
			if !together { // else it can be another attempt's that came up meanwhile
				util.NoteServers(r.RunDir, port, was.Pids, is.Pids)
			}
			switch owner := util.OrStr(was.Owner, is.Owner); {
			case was.Mine || is.Mine:
			// A command's text does not prove what it asked, but for the plainest one.
			case was.Sure && is.Sure && was.Owner == is.Owner && slices.Equal(was.Pids, is.Pids) && spec.OnlyAsks(util.S(check["run"]), port):
				res["passed"] = false
				return othersServer(port, owner)
			case owner != "":
				return perhapsOthers(port, owner)
			case !was.Listening && !is.Listening || r.meant(port):
			case r.wasThere(netip.Addr{}, port) != "":
				return r.wasThere(netip.Addr{}, port)
			case passed && together:
				return cannotTell(port)
			}
		}
	}
	if check["type"] == "shell" && util.S(check["location"]) != "environment" {
		if note := ctx.Git.Note(util.S(check["run"]), passed); note != "" {
			return note
		}
	}
	if r.EnvironmentProfile != nil || r.Runner.Name() == "local" || os.Geteuid() == 0 {
		return ""
	}
	owned, foreign := r.foreignFiles(ctx.Workspace)
	if !foreign {
		return ""
	}
	run, stderr := util.S(check["run"]), util.S(res["stderr"])
	refused, perhaps := false, false
	if git := filepath.Join(ctx.Workspace, ".git"); readsGit.MatchString(run) && !otherRepo.MatchString(run) && lexists(git) {
		_, theirs := util.ForeignOwner(git)
		// Git refuses such a repository, unless the person's settings allow it.
		if perhaps = gitRefused.MatchString(stderr); !perhaps && theirs && strings.Contains(run, ">") {
			perhaps = !r.gitAllowsForeign(ctx)
			refused = perhaps && hidesError.MatchString(run)
		} else if perhaps {
			refused = !strings.Contains(run, "||") && !strings.ContainsAny(strings.TrimSpace(run), ";\n") // else another command can have answered
		}
	}
	switch {
	case refused:
		res["passed"] = false
		return "git refused to read the repository in the workspace, so this check saw nothing of it: " + owned
	case perhaps:
		return "git refuses to read the repository in the workspace, so what this check saw of it can be nothing: " + owned
	case notUsable.MatchString(stderr):
		return "the check was refused a file: " + owned
	case !passed:
		return "this can be a refused file and not the work: " + owned
	}
	return ""
}

// gitAllowsForeign: the person's own git settings let git read this repository
// of another user.
func (r *Run) gitAllowsForeign(ctx *plugin.Ctx) bool {
	text, _ := util.Output(ctx.Context(), []string{"git", "-C", "/", "config", "--get-all", "safe.directory"}, 10*time.Second, nil)
	folders := []string{ctx.Workspace, resolvePath(ctx.Workspace)}
	for _, line := range strings.Split(text, "\n") {
		under, all := strings.CutSuffix(line, "*")
		if line == "*" || slices.Contains(folders, strings.TrimSuffix(line, "/")) ||
			all && strings.HasSuffix(under, "/") && (strings.HasPrefix(folders[0], under) || strings.HasPrefix(folders[1], under)) {
			return true
		}
	}
	return false
}

func perhapsOthers(port int, owner string) string {
	return fmt.Sprintf("the server of %s held port %d while this check ran: what it saw can be that one's", owner, port)
}

func othersServer(port int, owner string) string {
	return fmt.Sprintf("port %d belongs to the server of %s, so this says nothing about this attempt", port, owner)
}

func cannotTell(port int) string {
	return fmt.Sprintf("ajx cannot tell whose server answered on port %d, and other attempts worked on this machine too: it can be one of theirs", port)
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
