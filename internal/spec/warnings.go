package spec

import (
	"fmt"
	"strings"

	"github.com/royosherove/ajx/internal/util"
)

// checkSpace is what may surround a check command. It is spelled out so the
// Python CLI trims the same characters.
const checkSpace = " \t\r\n\f\v"

// NeverFails reports a shell command that exits 0 whatever the worker did
// (true, :, exit 0, /bin/true, echo ...), so it cannot show whether the task
// succeeded. It is the one rule for `init --check`, `validate` and the dry
// run; the Python CLI's never_fails is the same.
// shortcut: only plain commands are read; anything with shell syntax
// (pipes, lists, expansions, redirections) counts as a real check. Read the
// shell grammar when constant tests such as `test 1 = 1` must be caught too.
func NeverFails(cmd string) bool {
	c := strings.Trim(cmd, checkSpace)
	if strings.ContainsAny(c, "|&;><$`(){}\r\n\f\v") || strings.Count(c, `"`)%2 != 0 || strings.Count(c, "'")%2 != 0 {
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
	case "printf": // a bad format or escape can fail
		return len(words) > 1 && !strings.ContainsAny(c, `%\`)
	}
	return false
}

// NeverFailsWarning is the warning for a check command NeverFails reports.
func NeverFailsWarning(cmd string) string {
	return fmt.Sprintf("the check %s always passes, so it cannot show whether the task succeeded; check the outcome "+
		"instead (for example a file the task creates, or a command that tests it)", Repr(strings.Trim(cmd, checkSpace)))
}

// BudgetWarnings reports a spend cap that the harness of a planned cell does
// not enforce: the cap is read and then ignored there. One warning for each
// such harness, naming its cells. Whether a harness enforces the cap is its
// own word (BaseHarness.EnforcesBudget).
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
		out = append(out, fmt.Sprintf("max_budget_usd is not enforced by %s, so the worker spend of %s %s has no cap: "+
			"timeout_seconds is what limits a run there", name, word, strings.Join(cells[name], ", ")))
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
	return out
}
