package spec

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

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

// HTTPCheckWarnings names each http check that asks this machine by a local
// address for a planned worker that lives in a container: no port of such a
// container is open here. It is silent when a setup command on this machine
// names the port, for the server can then be here. The Python CLI's
// http_check_warnings says the same.
func HTTPCheckWarnings(sp util.M, plan []PlanItem) []string {
	var cells []string
	for _, it := range plan {
		if id := util.Str(it.Cell["id"]); util.S(EnvironmentFor(sp, it.Cell)["backend"]) == "container" && !util.Contains(cells, id) {
			cells = append(cells, id)
		}
	}
	if len(cells) == 0 {
		return nil
	}
	sort.Strings(cells)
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
			return fmt.Sprintf("trial.workspace_root (%s) is inside the git repository %s. If the runner's prefix does not pass "+
				"variables on (sudo and ssh do not), git commands of the worker change that repository: set "+
				"trial.workspace_root to a folder outside it", root, dir)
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

// RunnerWarnings names the planned cells whose wrapper prefix passes the
// worker's command on in a way ajx cannot tell, or may let git leave the workspace.
func RunnerWarnings(sp util.M, plan []PlanItem) []string {
	planned := map[string]bool{}
	for _, it := range plan {
		planned[util.Str(it.Cell["id"])] = true
	}
	var order []string
	cells := map[string][]string{}
	for _, c := range util.Maps(sp["cells"]) {
		prefix, err := wrapperPrefix(sp, c)
		if err != nil || prefix == nil || !planned[util.Str(c["id"])] {
			continue
		}
		for _, text := range []string{prefix.Warning(), tokenWarning(sp, c), workspaceInRepository(sp)} {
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
	return out
}
