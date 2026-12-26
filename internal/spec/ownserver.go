package spec

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/royosherove/ajx/internal/plugin"
	"github.com/royosherove/ajx/internal/util"
)

// A server of the person's own that works in the starting files' folder, such as `npm run dev`. A test that finds its port in
// use can ask that one (Playwright's reuseExistingServer, start-server-and-test), and then it tests the person's folder and not
// the worker's copy. ajx tells before the start and beside the verdict; no verdict changes. (Python: own_server.py.)

var (
	// asksNone are programs that ask no server, but for one that the command names.
	asksNone = append(strings.Fields("awk basename break chmod comm continue cksum cp date dirname done du egrep esac expr export fgrep fi file find for git gunzip gzip jq ln local md5sum mkdir mktemp mv paste pwd read readlink realpath return rg rm sed seq sha1sum sha256sum shasum shift sleep stat strings tac tar tee touch tr trap type uname unset unzip which xxd zcat"), sameOnBothSides...)
	// asksMore: one of them asks an address that the command does not show, or starts another program; also a program named by $(...).
	asksMore = regexp.MustCompile(`\b(?:curl|wget)\b[^;|&\n]*(?:\$|\s-K|\s--config)|\bawk\b[^\n]*\bsystem\(|\bgit\b[^;|&\n]*\s(?:bisect|submodule)\s|(?:^|[;&|(\n]|\b(?:then|do|else|if|while)\s|!)\s*["']?(?:\$\([^(]|` + "`" + `)`)
	// What shellParts does not know: what starts no program, and where one starts.
	startsNone  = regexp.MustCompile(`\bcommand\s+-[vV]\s+[^\s;|&)]+|\$?\(\([^()]*\)\)`)
	startsThere = regexp.MustCompile(`\s-(?:exec|ok)(?:dir)?\s|[<>]\(`)
)

func ownServers(sp M) map[int]int {
	fixture := util.S(util.Get(sp, "task", "fixture_dir"))
	if fixture == "" {
		return nil
	}
	return util.OwnServers(Resolve(fixture), FixtureLeavesOut(sp))
}

// canAsk tells which ports of this machine a check can ask: every one, for a program that ajx does not know. nil: none.
func canAsk(sp, check, cell M) func(port int) bool {
	run := util.S(check["run"])
	switch kind := check["type"]; {
	case kind == "http":
		run = plugin.Resolve(check["url"])
	case kind == "file_exists" || util.S(check["location"]) == "environment" && util.S(EnvironmentFor(sp, cell)["backend"]) == "container":
		return nil
	case kind != "shell" || asksMore.MatchString(run) ||
		slices.ContainsFunc(shellParts(strings.ReplaceAll(startsThere.ReplaceAllString(startsNone.ReplaceAllString(run, "true"), " ; "), `$"`, `"`)), func(p shellPart) bool { return len(p.words) > 0 && !slices.Contains(asksNone, p.words[0]) }):
		return func(int) bool { return true }
	}
	if ports := LocalPorts(run); len(ports) > 0 {
		return func(port int) bool { return slices.Contains(ports, port) }
	}
	return nil
}

// meantServer: a [[preflight]] looks for it. A [[setup]] can wait for the server that it started.
func meantServer(sp M, port int) bool {
	return slices.ContainsFunc(util.Maps(sp["preflight"]), func(cmd M) bool { return AsksPort(util.S(cmd["run"]), port) })
}

func sayServers(found map[int]int) (ports, look string) {
	var held, asks []string
	for _, port := range slices.Sorted(maps.Keys(found)) {
		held = append(held, fmt.Sprintf("port %d (pid %s)", port, util.ProcessName(found[port])))
		asks = append(asks, fmt.Sprintf("http://localhost:%d/", port))
	}
	return strings.Join(held, " and "), "`curl -s -m 5 " + strings.Join(asks, " ") + " || true`"
}

// OwnServerWarnings are for validate, doctor and a run before its worker starts.
func OwnServerWarnings(sp M, plan []PlanItem) []string {
	var asks []func(int) bool
	for _, check := range util.Maps(sp["verify"]) {
		for _, item := range plan {
			if can := canAsk(sp, check, item.Cell); can != nil {
				asks = append(asks, can)
			}
		}
	}
	if len(asks) == 0 {
		return nil
	}
	found := ownServers(sp)
	maps.DeleteFunc(found, func(port, _ int) bool {
		return !slices.ContainsFunc(asks, func(can func(int) bool) bool { return can(port) }) || meantServer(sp, port)
	})
	if len(found) == 0 {
		return nil
	}
	ports, look := sayServers(found)
	return []string{"a server of yours works in your starting files' folder and listens on " + ports + ". A check that asks there, also inside a script or a test " +
		"(Playwright's reuseExistingServer), gets its answer from that server and not from the worker's copy: right work can fail, and wrong work can pass. Stop that " +
		"server until the run has ended. If no check asks it, or it is meant to answer, say so with a [[preflight]] command: " + look + ". ajx then does " +
		"not say this again"}
}

// OwnServersBefore are the servers when a check begins; none when it can ask no server here.
func OwnServersBefore(sp, check, cell M) map[int]int {
	if canAsk(sp, check, cell) == nil {
		return nil
	}
	return ownServers(sp)
}

// OwnServerNote is what to say beside the answer of a check that could ask such a server; was is OwnServersBefore when it
// began, and said what is said of it already.
func OwnServerNote(sp, check, cell, res M, was map[int]int, said string) string {
	can, found := canAsk(sp, check, cell), map[int]int{}
	maps.Copy(found, was)
	maps.Copy(found, OwnServersBefore(sp, check, cell))
	server := util.Map(res["server"])
	maps.DeleteFunc(found, func(port, _ int) bool {
		return !can(port) || meantServer(sp, port) || regexp.MustCompile(fmt.Sprintf(`\bport %d\b`, port)).MatchString(said) ||
			check["type"] == "http" && (port != util.Int(server["port"], 0) || !util.Truthy(server["unknown"])) // it knows who answered
	})
	if len(found) == 0 {
		return ""
	}
	ports, look := sayServers(found)
	return "while this check ran, a server of yours that works in your starting files' folder listened on " + ports + ": if the check asked there, also inside a " +
		"script or a test, its answer came from there and not from what the worker made. Stop that server before the next run, or say with a [[preflight]] command that all is well (" + look + ")"
}
