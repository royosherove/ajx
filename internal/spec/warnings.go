package spec

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/royosherove/ajx/internal/builtin"
	"github.com/royosherove/ajx/internal/plugin"
	"github.com/royosherove/ajx/internal/util"
)

// checkSpace is what may surround a check command: the shell skips these too.
// It is spelled out so the Python CLI trims the same characters.
const checkSpace = " \t\n"

// NeverFails reports a shell command that exits 0 whatever the worker did
// (true, :, exit 0, /bin/true, echo ...), so it cannot show whether the task
// succeeded. It is the one rule for `init --check`, `validate` and the dry
// run; the Python CLI's never_fails is the same.
// shortcut: only plain commands are read. Anything with shell syntax (pipes,
// lists, expansions, redirections, globs), a backslash, both kinds of quote,
// or a character outside printable ASCII counts as a real check: it may be a
// real test, or a syntax error that always fails. printf is left out: an
// option, a directive or a bare call fails. Read the shell grammar when
// constant tests such as `test 1 = 1` must be caught too.
func NeverFails(cmd string) bool {
	c := strings.Trim(cmd, checkSpace)
	for _, r := range c {
		if r != '\t' && (r < ' ' || r > '~') {
			return false
		}
	}
	double, single := strings.Count(c, `"`), strings.Count(c, "'")
	if strings.ContainsAny(c, "|&;><$`(){}\\*?[") || double%2 != 0 || single%2 != 0 || double > 0 && single > 0 {
		return false
	}
	words := strings.FieldsFunc(c, func(r rune) bool { return r == ' ' || r == '\t' })
	if len(words) == 0 {
		return false
	}
	switch words[0] {
	case "true", ":", "/bin/true", "/usr/bin/true", "echo":
		return true
	case "exit":
		return len(words) == 1 || len(words) == 2 && words[1] == "0"
	}
	return false
}

// NeverFailsWarning is the warning for a check command NeverFails reports.
func NeverFailsWarning(cmd string) string {
	c, where := strings.Trim(cmd, checkSpace), ""
	if strings.HasPrefix(c, "/") { // a path exists only on some systems: /bin/true does not on macOS
		where = " where that command exists"
	}
	return fmt.Sprintf("the check %s always passes%s, so it cannot show whether the task succeeded; check the outcome "+
		"instead (for example a file the task creates, or a command that tests it)", Repr(c), where)
}

// BudgetWarnings reports a spend cap that the harness of a planned cell does
// not enforce: the cap is read and then ignored there. One warning for each
// such harness, naming its cells. Whether a harness enforces the cap is its
// own word (BaseHarness.EnforcesBudget). For a harness ajx does not ship (one
// declared in the trial, or a plugin) that word may be missing though the
// harness has a cap of its own, so the warning only says ajx cannot tell.
// The bundled demo gets no warning: it calls no model and spends nothing.
func BudgetWarnings(sp util.M, plan []PlanItem) []string {
	if !util.Truthy(util.Get(sp, "trial", "max_budget_usd")) {
		return nil
	}
	planned := map[string]bool{}
	for _, it := range plan {
		planned[util.Str(it.Cell["id"])] = true
	}
	var order []string
	cells := map[string][]string{}
	for _, c := range util.Maps(sp["cells"]) {
		id, name := util.Str(c["id"]), util.S(c["harness"])
		if !planned[id] {
			continue
		}
		if h, err := HarnessFor(sp, name); err != nil || h.Base().EnforcesBudget {
			continue
		}
		if _, declared := util.MapOr(sp["adapters"])[name]; name == "console-demo" && !declared {
			continue
		}
		if cells[name] == nil {
			order = append(order, name)
		}
		cells[name] = append(cells[name], id)
	}
	var out []string
	for _, name := range order {
		word := "cell"
		if len(cells[name]) > 1 {
			word = "cells"
		}
		_, declared := util.MapOr(sp["adapters"])[name]
		format := "ajx cannot tell whether %s enforces max_budget_usd, so the worker spend of %s %s may have no cap: " +
			"count on timeout_seconds to limit a run there"
		if !declared && plugin.Source("harness", name) == "builtin" {
			format = "max_budget_usd is not enforced by %s, so the worker spend of %s %s has no cap: " +
				"timeout_seconds is what limits a run there"
		}
		out = append(out, fmt.Sprintf(format, name, word, strings.Join(cells[name], ", ")))
	}
	return out
}

// CheckWarnings reports success checks that cannot judge a run. The trial
// loads and runs, but its result says nothing about the task. `validate` and
// the dry run print these; the Python CLI's check_warnings says the same.
func CheckWarnings(sp util.M) []string {
	checks := util.Maps(sp["verify"])
	if len(checks) == 0 {
		return []string{fmt.Sprintf("the trial has no success check, so no run can be verified and ajx ci can never end "+
			"passed: add a [[verify]] check of the requested outcome to %s", util.Str(sp["path"]))}
	}
	var out []string
	for _, c := range checks {
		// A check that expects another exit code or reads the output can fail.
		if c["type"] == "shell" && !util.Truthy(c["expect_exit"]) && !util.Truthy(c["expect_stdout"]) && NeverFails(util.S(c["run"])) {
			out = append(out, NeverFailsWarning(util.S(c["run"])))
		}
	}
	return append(out, HiddenErrorChecks(sp)...)
}

// HiddenErrorChecks warns of each check that throws away the error output of
// a command that may need a sign-in.
func HiddenErrorChecks(sp util.M) []string {
	var out []string
	for _, c := range util.Maps(sp["verify"]) {
		if c["type"] != "shell" || util.Truthy(c["allow_auth_errors"]) {
			continue
		}
		if _, hidden := ErrorOutput(util.S(c["run"]), util.Truthy(c["expect_exit"])); hidden != "" {
			out = append(out, HiddenErrorsWarning(util.S(c["name"]), hidden))
		}
	}
	return out
}

// LifetimeWarnings names each container environment of the plan that can end
// before its attempt does: the worker's time limit and the narration after it
// need the container, and checks inside it do too. The Python CLI's
// lifetime_warnings says the same.
func LifetimeWarnings(sp util.M, plan []PlanItem) []string {
	worker := util.Int(util.Get(sp, "trial", "timeout_seconds"), 0)
	need := worker + util.Int(util.Get(sp, "trial", "narrate_timeout_seconds"), 0)
	var out []string
	for _, it := range plan {
		profile := EnvironmentFor(sp, it.Cell)
		life := util.Int(util.Get(profile, "limits", "lifetime_seconds"), 0)
		if util.S(profile["backend"]) != "container" || life >= min(need, 86400) {
			continue
		}
		text := fmt.Sprintf("the container of environment %s ends after %d seconds (lifetime_seconds), and the worker may take %d of them "+
			"(timeout_seconds): a check inside it, the cleanup or the narration can come too late. Set lifetime_seconds to %d or more",
			Repr(util.Str(profile["id"])), life, worker, min(need+600, 86400))
		if !util.Contains(out, text) {
			out = append(out, text)
		}
	}
	return out
}

var hereURL = regexp.MustCompile(`(?i)^[^:/]+://(?:[^/@]*@)?(?:localhost|127(?:\.\d+){3}|0\.0\.0\.0|\[::1?\])(?::([^/?#]*))?(?:[/?#]|$)`)

func containerCells(sp util.M, plan []PlanItem) (cells []string) {
	for _, it := range plan {
		if id := util.Str(it.Cell["id"]); util.S(EnvironmentFor(sp, it.Cell)["backend"]) == "container" && !util.Contains(cells, id) {
			cells = append(cells, id)
		}
	}
	sort.Strings(cells)
	return cells
}

// HTTPCheckWarnings names each http check that asks this machine by a local
// address for a planned worker that lives in a container: no port of such a
// container is open here. It is silent when a setup command on this machine
// names the port, for the server can then be here. The Python CLI's
// http_check_warnings says the same.
func HTTPCheckWarnings(sp util.M, plan []PlanItem) []string {
	cells := containerCells(sp, plan)
	if len(cells) == 0 {
		return nil
	}
	var out []string
	for _, c := range util.Maps(sp["verify"]) {
		found := hereURL.FindStringSubmatch(util.S(c["url"]))
		if c["type"] != "http" || found == nil {
			continue
		}
		here := false
		for _, cmd := range util.Maps(sp["setup"]) {
			here = here || cmd["location"] == "host" && strings.Contains(util.S(cmd["run"]), found[1])
		}
		if here {
			continue
		}
		word := "cell"
		if len(cells) > 1 {
			word = "cells"
		}
		out = append(out, fmt.Sprintf("the http check %s asks %s on this machine, but the worker of %s %s is in a container, and no port of it "+
			"is open here: a server inside it is never reached, so right work counts as wrong. Ask from inside: type = \"shell\", "+
			"location = \"environment\", run = \"curl -fsS %s\" (with a program that the image has)",
			Repr(util.Str(c["name"])), util.S(c["url"]), word, strings.Join(cells, ", "), util.S(c["url"])))
	}
	return out
}

// workspaceInRepository warns of a workspace root inside a git repository when
// the workspace gets none of its own. OwnEnv keeps git out of it with a
// variable, and a wrapper's program may drop that.
func workspaceInRepository(sp util.M) string {
	fixture := util.S(util.Get(sp, "task", "fixture_dir"))
	if fixture != "" {
		if _, err := os.Lstat(filepath.Join(fixture, ".git")); err == nil {
			return ""
		}
	}
	root := Resolve(util.S(util.Get(sp, "trial", "workspace_root")))
	for dir := root; ; dir = filepath.Dir(dir) {
		if _, err := os.Lstat(filepath.Join(dir, ".git")); err == nil {
			return util.AsksFirst(fmt.Sprintf("trial.workspace_root (%s) is inside the git repository %s. If the runner's prefix does not pass "+
				"variables on (sudo and ssh do not), git commands of the worker change that repository: set "+
				"trial.workspace_root to a folder outside it", root, dir))
		}
		if dir == filepath.Dir(dir) {
			return ""
		}
	}
}

// tokenWarning: the trial tags or cleans up with the run token, and nothing in
// the wrapper prefix carries it to where the worker runs.
func tokenWarning(sp, cell util.M) string {
	const name = "AJX_RUN_TOKEN"
	used := strings.Contains(util.S(util.Get(sp, "task", "prompt_text")), name)
	for _, key := range []string{"setup", "preflight", "verify", "teardown"} {
		for _, cmd := range util.Maps(sp[key]) {
			used = used || strings.Contains(util.S(cmd["run"]), name)
		}
	}
	conf := util.Or(cell["runner"], sp["runner"])
	if prefix := strings.Join(util.Strings(util.Get(conf, "prefix")), " "); !used || strings.Contains(prefix, "{run_token}") || strings.Contains(prefix, name) {
		return ""
	}
	return "the trial uses $" + name + ", and a wrapper passes it to the worker only if its program passes variables on, which ssh " +
		"and sudo do not. What the worker tags would have an empty tag, and the cleanup would not find it: put {run_token} into " +
		`the prefix, as in ["ssh", "me@host", "cd {workspace} && env ` + name + `={run_token}"] or ["sudo", "-u", "agent", "env", "` + name + `={run_token}"]`
}

func dockerWorker(where string, words any) string {
	if said := util.DockerWorker(util.Strings(words)); said != "" {
		return where + " " + said
	}
	return ""
}

// RunnerWarnings names the planned cells whose wrapper prefix passes the
// worker's command on in a way ajx cannot tell, or may let git leave the workspace,
// those with an adapter in which a shell may read the task text,
// and those whose workspace stays open to other users.
func RunnerWarnings(sp util.M, plan []PlanItem) []string {
	planned := map[string]bool{}
	for _, it := range plan {
		planned[util.Str(it.Cell["id"])] = true
	}
	var order []string
	cells := map[string][]string{}
	beside := sync.OnceValue(func() string { return rootSays(sp, false) })
	var names, volumes, users []string
	var there string
	var texts [][2]string
	look := sync.OnceFunc(func() {
		var code [][2]string
		names, volumes, texts, users, code = fixedNames(sp, nil)
		found, silent := askDockerFor(sp, code, nil, 2*time.Second, time.Time{})
		var stacks []string
		if silent { // that is no "none"; the name itself can be a password (literalNames)
			for _, name := range code {
				stacks = append(stacks, name[1])
			}
		}
		for _, f := range found {
			stacks = append(stacks, strings.TrimPrefix(f.What, "compose project ")+" ("+f.File+")")
		}
		stacks = firstOnce(stacks)
		if there = strings.Join(stacks[:min(3, len(stacks))], ", "); silent {
			there = dockerSilent + there
		}
	})
	fixed := func() ([]string, []string, [][2]string, []string, string) {
		look()
		return names, volumes, texts, users, there
	}
	for _, c := range util.Maps(sp["cells"]) {
		prefix, err := wrapperPrefix(sp, c)
		if err != nil || !planned[util.Str(c["id"])] {
			continue
		}
		texts := []string{openWorkspace(sp, c)}
		if h, err := HarnessFor(sp, util.S(c["harness"])); err == nil {
			if asked, ok := h.(interface{ PromptLine([]string) string }); ok { // [adapters.*]
				texts = append(texts, asked.PromptLine(util.Strings(c["args"])))
			}
		}
		if StartsHere(sp, c) {
			texts = append(append(texts, beside()), composeWarnings(sp, c, fixed)...)
		}
		if EnvironmentFor(sp, c) == nil {
			texts = append(texts, deeperWorkspace(sp))
		}
		if prefix != nil {
			conf := util.Or(c["runner"], sp["runner"])
			texts = append([]string{prefix.Warning(), tokenWarning(sp, c), workspaceInRepository(sp), dockerWorker("runner.prefix", util.Get(conf, "prefix"))}, texts...)
		}
		if profile := EnvironmentFor(sp, c); profile == nil || util.S(profile["backend"]) == "local" {
			key := util.S(c["harness"])
			texts = append(texts, dockerWorker("[adapters."+key+"] execute", util.Get(sp, "adapters", key, "execute")))
		}
		for _, text := range texts {
			if text == "" {
				continue
			}
			if cells[text] == nil {
				order = append(order, text)
			}
			cells[text] = append(cells[text], util.Str(c["id"]))
		}
	}
	var out []string
	for _, text := range order {
		word := "cell"
		if len(cells[text]) > 1 {
			word = "cells"
		}
		out = append(out, fmt.Sprintf("%s %s: %s", word, strings.Join(cells[text], ", "), text))
	}
	return slices.Concat(out, RealThings(sp, plan), ownSettings(sp, plan))
}

// localPort finds the addresses of this machine in a shell command, with the
// port: localhost:3000, 127.0.0.1 3000, /dev/tcp/localhost/3000, and
// https://localhost without one.
var localPort = regexp.MustCompile(`(?i)(?:\blocalhost|\b127\.\d+\.\d+\.\d+|\b0\.0\.0\.0|\[::1?\])(?::|\s+)(\d{1,5})\b` +
	`|/dev/tcp/(?:localhost|127\.\d+\.\d+\.\d+|::1)/(\d{1,5})\b` +
	`|(https?)://(?:[^\s/@'"]*@)?(?:localhost|127\.\d+\.\d+\.\d+|\[::1\])(?:$|[^\w.:-])`)

// LocalPorts are the ports of this machine that a shell command or an address names.
// shortcut: only an address in the text itself is read. A port in a script,
// a variable or an option (--port 3000) is not seen; the advice on
// parallel says that for all of them.
func LocalPorts(command string) []int {
	var out []int
	for _, m := range localPort.FindAllStringSubmatch(command, -1) {
		text := m[1] + m[2]
		if text == "" {
			text = map[string]string{"http": "80", "https": "443"}[strings.ToLower(m[3])]
		}
		if port, err := strconv.Atoi(text); err == nil && port > 0 && port < 65536 && !containsInt(out, port) {
			out = append(out, port)
		}
	}
	return out
}

var (
	plainAsk  = regexp.MustCompile(`^\s*(?:curl|wget)(?:\s+-[\w-]+(?:[= ](?:'[^']*'|[\w./][\w./-]*))?)*\s+['"]?((?:https?://)?[^\s'"|;&<>()$` + "`" + `]+)['"]?\s*(?:\|[^|;&\n]+)*\s*$`)
	elsewhere = regexp.MustCompile(`\s-x|proxy|--resolve|--connect-to|--unix-socket`)
)

// OnlyAsks reports whether the command is one plain `curl ADDRESS` or wget, with
// what reads its answer (`| grep x`), and the address has this port of this
// machine. Anything more can ask another server, or none.
func OnlyAsks(command string, port int) bool {
	m := plainAsk.FindStringSubmatch(command)
	return m != nil && !elsewhere.MatchString(command) && containsInt(LocalPorts(m[1]), port)
}

var (
	commandParts = regexp.MustCompile(`&&|\|\||[;|\n]`)
	partStart    = regexp.MustCompile(`^\s*(?:(?:(?:then|else|do|time|exec)\s|[({]|(?:if|elif|while|until)\s+!?)\s*|\w+=(?:'[^']*'|"[^"]*"|[^\s'"])*(?:\s+|$))*`)
	onlyWrites   = regexp.MustCompile(`^(?:!|(?:echo|printf|export|set|cat|tee|sed)(?:\s|$))`)
	oneAddress   = regexp.MustCompile(`127\.\d+\.\d+\.\d+|::1`)
)

// AsksPort reports whether a command looks for what answers on this port of
// this machine (`nc -z`, `curl`, `if ! curl ...`). One that only writes
// the address down (`echo URL=http://localhost:3000 > .env`, `cat > .env <<E`),
// or wants nobody there (`! curl ...`), does not.
func AsksPort(command string, port int) bool {
	if head, _, here := strings.Cut(command, "<<"); here { // `cat > .env <<E` writes, `python3 - <<E` can ask
		parts := commandParts.Split(head, -1)
		last := parts[len(parts)-1]
		return !onlyWrites.MatchString(last[len(partStart.FindString(last)):]) && containsInt(LocalPorts(command), port)
	}
	for _, part := range commandParts.Split(command, -1) {
		rest := part[len(partStart.FindString(part)):]
		if containsInt(LocalPorts(rest), port) && (!onlyWrites.MatchString(rest) || strings.Contains(rest, "/dev/tcp/")) {
			return true
		}
	}
	return false
}

// PortAddress is the one address, 127.0.0.1 or ::1, at which a command names
// this port; "" when it says localhost, or more than one.
func PortAddress(command string, port int) string {
	found := ""
	for _, text := range localPort.FindAllString(command, -1) {
		if !containsInt(LocalPorts(text), port) {
			continue
		}
		address := oneAddress.FindString(text)
		if address == "" || found != "" && found != address || strings.Contains(strings.ToLower(text), "localhost") {
			return ""
		}
		found = address
	}
	return found
}

func containsInt(list []int, n int) bool {
	for _, v := range list {
		if v == n {
			return true
		}
	}
	return false
}

// PortWarnings names the checks that another attempt's server can answer when
// attempts run at once.
func PortWarnings(sp util.M, plan []PlanItem) []string {
	parallel := util.Int(util.Get(sp, "trial", "parallel"), 1)
	if parallel < 2 || len(plan) < 2 {
		return nil
	}
	var names []string
	for _, c := range util.Maps(sp["verify"]) {
		url := util.S(c["url"])
		if c["type"] == "http" && (len(LocalPorts(url)) > 0 || strings.HasPrefix(url, "${")) || c["type"] == "shell" && c["location"] != "environment" && len(LocalPorts(util.S(c["run"]))) > 0 {
			names = append(names, Repr(util.Str(c["name"])))
		}
	}
	if len(names) == 0 {
		return nil
	}
	word, asks, verdict := "check", "asks", "its verdict"
	if len(names) > 1 {
		word, asks, verdict = "checks", "ask", "their verdict"
	}
	return []string{fmt.Sprintf("parallel = %d, and the %s %s %s the same address in every attempt: the server of another attempt "+
		"can answer, and %s is then wrong. Set parallel = 1 under [trial], unless [[setup]] starts one server for all of them", parallel, word, strings.Join(names, ", "), asks, verdict)}
}

// SharesHome reports a cell whose attempts all use the same home folder: the
// caller's, or on the far side of a wrapper that of the account there. The
// docker runner's worker has the container's.
func SharesHome(sp, cell util.M) bool {
	if EnvironmentFor(sp, cell) != nil {
		return false
	}
	rn, err := RunnerFor(sp, cell)
	return err != nil || rn.Name() != "docker"
}

// SharedHomeResult says the same beside results.
const SharedHomeResult = "These attempts are not independent of each other: they used the same home folder, so one can have found a tool or " +
	"a setting that an earlier one installed there. An environment profile gives each attempt a home of its own."

// SharedHomeNotes tells that attempts can find what an earlier one installed.
func SharedHomeNotes(sp util.M, plan []PlanItem) []string {
	shared := 0
	for _, item := range plan {
		if SharesHome(sp, item.Cell) {
			shared++
		}
	}
	if shared < 2 {
		return nil
	}
	return []string{fmt.Sprintf("%d attempts use the same home folder: what one installs there (a tool in ~/.local/bin, a setting) "+
		"the next one finds, so it can pass or be faster for that reason. For a home per attempt, give the cells an "+
		"[environments.<name>] profile (ajx docs environments)", shared)}
}

// sameOnBothSides are programs that say the same about the workspace, or about
// an address elsewhere, on this machine as in the container.
var sameOnBothSides = strings.Fields("test [ [[ grep cat ls head tail wc sort uniq cut diff cmp cd echo printf true curl wget : false exit set")

// ownToASide is what each side has for itself, whatever program asks for it.
var ownToASide = regexp.MustCompile(`(?:\blocalhost|\b127\.[0-9.]+|\b0\.0\.0\.0|::1\]?)[:/]|\$\{?HOME\b|~/`)

// CheckPlaceNotes names in one line the shell checks that run on this machine
// because the trial file does not say where, while a [[setup]] prepares the
// project in a container: what it makes there (a .venv, a build folder) may
// not work here. The Python CLI's check_place_notes says the same.
// shortcut: programs are known by name only; a check whose every program is in sameOnBothSides is not named.
func CheckPlaceNotes(sp util.M, plan []PlanItem) []string {
	cells, written := containerCells(sp, plan), util.List(sp["_verify_as_written"])
	differs := func(p shellPart) bool { return len(p.words) > 0 && !slices.Contains(sameOnBothSides, p.words[0]) }
	var checks []string
	for i, c := range util.Maps(sp["verify"]) {
		run := util.S(c["run"])
		if c["type"] == "shell" && util.Map(written[i])["location"] == nil && (ownToASide.MatchString(run) || slices.ContainsFunc(shellParts(run), differs)) {
			checks = append(checks, Repr(util.Str(c["name"])))
		}
	}
	prepared := slices.ContainsFunc(util.Maps(sp["setup"]), func(cmd util.M) bool { return cmd["location"] == "environment" })
	if !prepared || len(cells) == 0 || len(checks) == 0 {
		return nil
	}
	return []string{fmt.Sprintf("on this machine, not in the container, run these checks: %s. But [[setup]] prepares the project in the container (%s), and what it "+
		"makes there, such as a .venv or a build folder, may not work here: right work can fail, and wrong work can pass. To check in the "+
		"container, write location = \"environment\" in the [[verify]]. If this machine is right, write location = \"host\", and this line is gone",
		strings.Join(checks, ", "), strings.Join(cells, ", "))}
}

// FileCheckNotes names each file check on a [name] that the starting files pass already by another file.
func FileCheckNotes(sp util.M) (notes []string) {
	for _, check := range util.Maps(sp["verify"]) {
		if note := builtin.ReadAsSet(sp, check); note != "" {
			notes = append(notes, note)
		}
	}
	return notes
}

// RunAsYou is the setting that makes a container's worker use the caller's ids.
func RunAsYou() string { return fmt.Sprintf(`"--user", "%d:%d" in args`, os.Getuid(), os.Getgid()) }

// DockerUser is the user that the runner's own arguments choose, "" when they
// leave it to the image.
func DockerUser(args []string) string {
	user := ""
	for i, arg := range args {
		switch {
		case (arg == "--user" || arg == "-u") && i+1 < len(args):
			user = args[i+1]
		case strings.HasPrefix(arg, "--user="):
			user = arg[len("--user="):]
		case strings.HasPrefix(arg, "-u") && len(arg) > 2 && !strings.HasPrefix(arg, "--"):
			user = strings.TrimPrefix(arg[2:], "=")
		}
	}
	return user
}
