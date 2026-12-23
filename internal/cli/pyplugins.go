package cli

import (
	"strings"

	"github.com/royosherove/ajx/internal/plugin"
	"github.com/royosherove/ajx/internal/spec"
	"github.com/royosherove/ajx/internal/util"
)

// pythonPluginProblems names the Python plugins a trial needs: the Go CLI
// registers them as placeholders that cannot run (see plugin.Load).
func pythonPluginProblems(sp util.M, cell util.M) []string {
	var out []string
	add := func(kind, name string) {
		if _, declared := util.MapOr(sp["adapters"])[name]; kind == "harness" && declared {
			return // the trial's own adapter goes first
		}
		if problem := plugin.PythonProblem(kind, name); problem != nil {
			msg := problem.Error()
			if !util.Contains(out, msg) {
				out = append(out, msg)
			}
		}
	}
	cells := util.Maps(sp["cells"])
	if cell != nil {
		cells = []util.M{cell}
	} else {
		add("harness", util.S(util.Get(sp, "reporter", "harness")))
		add("runner", "local") // the reporter's
		// Doctor asks the auth plugin itself about its cell.
		for _, c := range append(util.Maps(sp["cells"]), util.MapOr(sp["reporter"])) {
			name := util.S(c["auth"])
			if name == "" {
				if h, err := spec.HarnessFor(sp, util.S(c["harness"])); err == nil {
					name = h.Base().DefaultAuthName()
				}
			}
			if profile := util.Map(util.MapOr(sp["auth"])[name]); len(profile) > 0 {
				name = util.S(profile["type"])
			}
			add("auth", name)
		}
	}
	for _, c := range cells {
		add("harness", util.S(c["harness"]))
		if spec.EnvironmentFor(sp, c) == nil {
			if rn, err := spec.RunnerFor(sp, c); err == nil {
				add("runner", rn.Name())
			}
		}
	}
	if cell == nil {
		for _, v := range util.Maps(sp["verify"]) {
			add("check", util.S(v["type"]))
		}
	}
	return out
}

// otherPluginProblems are those that belong to no cell: a check's, the reporter's.
func otherPluginProblems(sp util.M) []string {
	var cells, out []string
	for _, c := range util.Maps(sp["cells"]) {
		cells = append(cells, pythonPluginProblems(sp, c)...)
	}
	for _, problem := range pythonPluginProblems(sp, nil) {
		if !util.Contains(cells, problem) && !strings.HasPrefix(problem, "auth ") { // doctor asks each sign-in itself
			out = append(out, problem)
		}
	}
	return out
}
