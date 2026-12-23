// Package advice is the "Best result" checklist for a trial: what makes its
// result trustworthy, and what is still to do. It is the rule set behind
// `ajx validate`'s advice, with the same items as the console page's coach
// (skills/ajx/assets/console.js, function items); a test fails when the two
// lists drift apart.
package advice

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	"github.com/royosherove/ajx/internal/envcheck"
	"github.com/royosherove/ajx/internal/modelcatalog"
	"github.com/royosherove/ajx/internal/spec"
	"github.com/royosherove/ajx/internal/util"
)

// States of an item.
const (
	Done = "done"
	Todo = "todo"
)

// Fix is where to make an item done: the file to edit and what to change in
// it. No ajx command edits a trial, so a fix is never a command line. Change
// is fixed wording: cell ids and prompt text stay in the item's Text.
type Fix struct {
	File   string
	Change string
}

// Item is one line of the checklist.
type Item struct {
	ID    string // stable; the page's coach uses the same ids
	State string // Done or Todo
	Title string
	Text  string
	Fix   *Fix // nil when done
}

// IDs are the item ids in the order For returns them.
var IDs = []string{"valid", "checks", "neutral", "clean", "att", "rep", "one", "acct", "box", "par"}

// PromptLint are the words that tell a worker it is observed, as the console
// page lists them (internal/console promptLint; a test compares the two).
var PromptLint = []struct {
	Re  *regexp.Regexp
	Why string
}{
	{regexp.MustCompile(`(?i)\bAJX\b`), "names AJX"},
	{regexp.MustCompile(`(?i)\b(evaluat\w*|benchmark\w*|usability (?:test|study|review))\b`), "says the task is an evaluation"},
	{regexp.MustCompile(`(?i)\b(this is a test|you are being (?:tested|evaluated|observed|watched))\b`), "tells the worker it is observed"},
	{regexp.MustCompile(`(?i)\b(journey|friction|product asks?)\b`), "uses AJX reporting vocabulary"},
	{regexp.MustCompile(`(?i)\b(?:known|expected) (?:bugs?|issues?|problems?|errors?)\b`), "mentions an expected problem"},
	{regexp.MustCompile(`(?i)\bwork-?arounds?\b`), "suggests a workaround"},
}

// Line is a todo item for plain `ajx validate`: the goal and what to change.
// It leaves out Text, which can quote the task prompt or a cell id: the
// console reads validate's lines for words such as "problems" or "failed".
func (i Item) Line() string {
	if i.Fix == nil {
		return fmt.Sprintf("  DONE %s: %s", i.ID, i.Title)
	}
	// The first clause is the action; what follows a semicolon is detail for --json.
	action, _, _ := strings.Cut(i.Fix.Change, "; ")
	return fmt.Sprintf("  TODO %s: %s: %s", i.ID, i.Title, action)
}

// JSON is the item as `validate --json` carries it.
func (i Item) JSON() util.M {
	var fix any
	if i.Fix != nil {
		fix = util.M{"file": i.Fix.File, "change": i.Fix.Change}
	}
	return util.M{"id": i.ID, "state": i.State, "title": i.Title, "text": i.Text, "fix": fix}
}

func plural(n int, word string) string {
	if n == 1 {
		return fmt.Sprintf("%d %s", n, word)
	}
	return fmt.Sprintf("%d %ss", n, word)
}

// listed names up to three things, so one line stays short for any trial.
func listed(names []string) string {
	more := ""
	if len(names) > 3 {
		more, names = fmt.Sprintf(" and %d more", len(names)-3), names[:3]
	}
	return strings.Join(names, ", ") + more
}

// quoted is listed for cell ids.
func quoted(ids []string) string {
	names := make([]string, len(ids))
	for i, id := range ids {
		names[i] = "“" + id + "”"
	}
	return listed(names)
}

// worker is one [[cells]] entry as written: a `models = [...]` cell is one
// worker, though it loads as one cell per model.
type worker struct {
	id        string
	cells     []util.M
	container bool
	folder    bool
}

func workers(sp util.M) []*worker {
	var out []*worker
	byID := map[string]*worker{}
	for _, c := range util.Maps(sp["cells"]) {
		id := util.OrStr(util.S(c["group"]), util.Str(c["id"]))
		w := byID[id]
		if w == nil {
			env := util.S(c["environment"])
			profile := util.MapOr(util.MapOr(sp["environments"])[env])
			w = &worker{id: id, folder: env == "", container: env != "" && util.S(profile["backend"]) == "container"}
			byID[id] = w
			out = append(out, w)
		}
		w.cells = append(w.cells, c)
	}
	return out
}

// aspects are what two workers can differ in, with the page's names.
var aspects = []struct {
	key, name string
	get       func(sp util.M, w *worker) string
}{
	{"cli", "agent", func(_ util.M, w *worker) string { return util.S(w.cells[0]["harness"]) }},
	{"model", "model", func(_ util.M, w *worker) string {
		var models []string
		for _, c := range w.cells {
			models = append(models, util.S(c["model"]))
		}
		return strings.Join(models, "+")
	}},
	{"effort", "effort", func(_ util.M, w *worker) string { return util.S(w.cells[0]["effort"]) }},
	{"config", "starting setup", func(_ util.M, w *worker) string { return util.S(w.cells[0]["config"]) }},
	{"skills", "skills", func(sp util.M, w *worker) string {
		profile := util.MapOr(util.MapOr(sp["agent_configurations"])[util.S(w.cells[0]["agent_configuration"])])
		var skills []string
		for _, e := range util.Maps(util.Get(profile, "skills", "entries")) {
			skills = append(skills, util.Str(e["name"])+"@"+util.Str(e["sha256"]))
		}
		return strings.Join(skills, "|")
	}},
	{"env", "environment", func(_ util.M, w *worker) string { return util.S(w.cells[0]["environment"]) }},
	{"auth", "sign-in", func(_ util.M, w *worker) string { return util.S(w.cells[0]["auth"]) }},
	{"extra", "other settings", func(_ util.M, w *worker) string {
		c := w.cells[0]
		mode := util.S(c["permission_mode"])
		if mode == "bypassPermissions" { // what a cell without the key gets
			mode = ""
		}
		b, _ := json.Marshal([]any{c["args"], c["env"], c["runner"], c["shell_startup"], mode, c["permission_args"]})
		return string(b)
	}},
}

// absorbs: another environment brings its own sign-in and starting setup, and
// another agent its own models, sign-in and effort.
var absorbs = map[string][]string{"env": {"auth", "config"}, "cli": {"model", "auth", "effort"}}

// ignored: this aspect is set for the worker and its agent does not take it, so
// it is no difference between two workers.
func ignored(sp util.M, w *worker, key string) bool {
	c := w.cells[0]
	switch key {
	case "model", "effort":
		return !spec.Takes(sp, c, key)
	case "config":
		h, err := spec.HarnessFor(sp, util.S(c["harness"]))
		return err == nil && !h.Base().CleanSupported && spec.EnvironmentFor(sp, c) == nil
	}
	return false
}

// differences names what the workers differ in, and what is only written
// differently and changes nothing.
func differences(sp util.M, ws []*worker) (out, unused []string) {
	differs, written := map[string]bool{}, map[string]bool{}
	for _, w := range ws[1:] {
		for _, a := range aspects {
			first, other := a.get(sp, ws[0]), a.get(sp, w)
			written[a.key] = written[a.key] || first != other
			if ignored(sp, ws[0], a.key) {
				first = ""
			}
			if ignored(sp, w, a.key) {
				other = ""
			}
			if first != other {
				differs[a.key] = true
			}
		}
	}
	for key, gone := range absorbs {
		if differs[key] {
			for _, g := range gone {
				delete(differs, g)
			}
		}
	}
	for _, a := range aspects {
		if differs[a.key] {
			out = append(out, a.name)
		} else if written[a.key] {
			unused = append(unused, a.name)
		}
	}
	return out, unused
}

// For returns the checklist of a loaded trial (spec.Load), one item per id
// in IDs. It reads the trial only; it runs nothing.
func For(sp util.M) []Item {
	trial, task := util.MapOr(sp["trial"]), util.MapOr(sp["task"])
	trialFile, promptFile := util.S(sp["path"]), util.S(task["prompt_path"])
	edit := func(change string) *Fix { return &Fix{File: trialFile, Change: change} }
	ws := workers(sp)
	effective := len(util.Maps(sp["cells"]))
	var items []Item
	add := func(id, title string, fix *Fix, text string) {
		state := Done
		if fix != nil {
			state = Todo
		}
		items = append(items, Item{ID: id, State: state, Title: title, Text: text, Fix: fix})
	}

	add("valid", "The setup can run", nil, "The trial file loads with no errors.")

	checks := util.Maps(sp["verify"])
	inside := len(checks) > 0
	for _, c := range checks {
		if util.S(c["type"]) != "shell" || util.S(c["location"]) != "environment" {
			inside = false
		}
	}
	const checksTitle = "Check the actual outcome"
	switch {
	case len(checks) == 0:
		add("checks", checksTitle, edit("add a [[verify]] check of the requested outcome"),
			"No success check: AJX can only report what the worker said it did.")
	case inside:
		add("checks", checksTitle, edit(`set location = "host" on a [[verify]] check`),
			"Every check runs inside the worker's environment, where the worker could change what the check sees.")
	default:
		add("checks", checksTitle, nil, plural(len(checks), "check")+", run after the worker stops. The worker never sees them.")
	}

	var lint []string
	for _, l := range PromptLint {
		if m := l.Re.FindString(util.S(task["prompt_text"])); m != "" {
			lint = append(lint, "“"+m+"” "+l.Why)
		}
	}
	const neutralTitle = "The task prompt is neutral"
	if len(lint) > 0 {
		add("neutral", neutralTitle, &Fix{File: promptFile, Change: "reword the task so it does not say it is observed"},
			strings.Join(lint, "; ")+". A worker that knows it is observed may act differently.")
	} else {
		add("neutral", neutralTitle, nil, "No AJX vocabulary or hints found.")
	}

	// own: on the machine with config = "user". cannot: on the machine with a
	// harness that has no clean configuration, whatever config says. An
	// environment (also the implicit one of an agent profile) gives each
	// attempt a fresh home, so a worker in one is in neither list. The
	// harness's own CleanSupported decides, as in doctor and run.json.
	var own, cannot, mine []string
	for _, w := range ws {
		c := w.cells[0]
		if spec.EnvironmentFor(sp, c) == nil {
			h, err := spec.HarnessFor(sp, util.S(c["harness"]))
			switch {
			case err != nil || !h.Base().CleanSupported:
				cannot = append(cannot, "“"+w.id+"” ("+util.S(c["harness"])+")")
			case util.S(c["config"]) == "user":
				own = append(own, w.id)
			}
		}
		if !w.container {
			mine = append(mine, w.id)
		}
	}
	const cleanTitle = "A baseline worker starts clean"
	const setClean = `set config = "clean" on each cell that has config = "user" and no environment`
	switch {
	case len(cannot) > 0:
		// No config value makes these clean, so the fix does not name one.
		change := "run each cell whose harness cannot start clean in an environment (ajx docs environments), or change its harness; " +
			"an [environments.<name>] profile gives each attempt a fresh home, ajx plugins shows clean=True for a harness that can start clean, " +
			"and an [adapters.*] harness can when it sets clean_args or clean_env"
		text := listed(cannot) + " cannot start clean on your machine: AJX cannot keep such an agent from " +
			"loading your own skills, settings and MCP servers, so its result is not a first-time user's. " +
			"A worker in an environment profile or a container gets a fresh home; it needs a sign-in that works there."
		if len(own) > 0 {
			change += "; " + setClean
			text += " " + quoted(own) + " uses your normal setup."
		}
		add("clean", cleanTitle, edit(change), text)
	case len(own) > 0:
		add("clean", cleanTitle, edit(setClean),
			quoted(own)+" uses your normal setup: it tests your own skills and settings, not a first-time user's.")
	default:
		add("clean", cleanTitle, nil, "No worker loads your personal skills, settings or MCP servers.")
	}

	attempts := util.Int(trial["repetitions"], 1)
	const attTitle = "Enough attempts to see variance"
	switch {
	case effective > 1 && attempts < 3:
		add("att", attTitle, edit("set repetitions = 3 under [trial]"), fmt.Sprintf(
			"Comparing %d workers with %s each: one run can be luck; 3 shows variance.", effective, plural(attempts, "attempt")))
	case effective > 1:
		add("att", attTitle, nil, plural(attempts, "attempt")+" per worker.")
	default:
		add("att", attTitle, nil, plural(attempts, "attempt")+" per worker. One is fine for a single walkthrough; 3 shows variance.")
	}

	reporter := util.MapOr(sp["reporter"])
	repHarness, repModel := util.S(reporter["harness"]), util.S(reporter["model"])
	suggested := modelcatalog.Models(repHarness)
	for _, c := range util.Maps(sp["cells"]) {
		if m := util.S(c["model"]); m != "" && util.S(c["harness"]) == repHarness {
			suggested = append(suggested, m)
		}
	}
	const repTitle = "The reporter is strong and fixed"
	if weak := strings.Contains(strings.ToLower(repModel), "haiku"); weak || (repModel == "" && len(suggested) > 0) {
		change := "set a strong model under [reporter]"
		if util.Contains(suggested, "sonnet") {
			change = `set model = "sonnet" under [reporter]`
		}
		add("rep", repTitle, edit(change), fmt.Sprintf("The reporter model is %s: a stronger model writes a better analysis.",
			util.OrStr(repModel, "the agent's default")))
	} else {
		add("rep", repTitle, nil, fmt.Sprintf("One reporter (%s · %s) for every worker. Keep it the same between runs you compare.",
			repHarness, util.OrStr(repModel, "agent default")))
	}

	const oneTitle = "Comparisons change one thing at a time"
	if len(ws) == 1 && effective > 1 && ignored(sp, ws[0], "model") {
		add("one", oneTitle, edit("change one thing on the second [[cells]] entry"),
			"The attempts start the same command: they differ only in model, which their agent does not take. Change one thing.")
	} else if len(ws) < 2 {
		text := "One worker: nothing to compare. Add a worker to compare."
		if effective > 1 {
			text = "One worker compared across models: only the model differs."
		}
		add("one", oneTitle, nil, text)
	} else {
		switch d, unused := differences(sp, ws); len(d) {
		case 1:
			add("one", oneTitle, nil, "The workers differ only in "+d[0]+".")
		case 0:
			text := "The workers are identical, so there is nothing to compare. Change one thing."
			if len(unused) > 0 {
				text = "The workers start the same command: they differ only in " + strings.Join(unused, " and ") +
					", which their agent does not take. Change one thing."
			}
			add("one", oneTitle, edit("change one thing on the second [[cells]] entry"), text)
		default:
			add("one", oneTitle, edit("make the [[cells]] differ in one thing only"), fmt.Sprintf(
				"%s and the others differ in %s: you could not tell which one made the difference.",
				quoted([]string{ws[0].id}), strings.Join(d, ", ")))
		}
	}

	preflight, teardown := len(util.Maps(sp["preflight"])), len(util.Maps(sp["teardown"]))
	account := util.Truthy(task["identity_cmd"]) || preflight > 0
	const acctTitle = "Account, preflight and cleanup"
	switch syntax := envcheck.ShellSyntaxWarnings(sp); {
	case len(syntax) > 0:
		add("acct", acctTitle, edit("use POSIX shell syntax in the commands that validate warns about"), plural(len(syntax), "setup, preflight, cleanup or check command")+
			" may not run: AJX runs them with /bin/sh -c, which may not support bash-only syntax.")
	case !account:
		add("acct", acctTitle, nil, "No task account. Set identity_cmd under [task] if the task acts in a cloud or SaaS account.")
	case preflight == 0:
		add("acct", acctTitle, edit("add a [[preflight]] check that runs the account check"),
			"No preflight check: the worker could start in the wrong account.")
	case teardown == 0:
		add("acct", acctTitle, edit("add a [[teardown]] command that deletes what the task creates"),
			"No cleanup: what the task creates stays in the account. Have the task text ask for the tag $AJX_RUN_TOKEN (the worker sees it too) and delete by that tag.")
	default:
		add("acct", acctTitle, nil, fmt.Sprintf("Preflight ×%d, cleanup ×%d, POSIX shell syntax.", preflight, teardown))
	}

	const boxTitle = "“On your machine” is not a sandbox"
	switch {
	case len(mine) > 0 && account:
		add("box", boxTitle, edit(`add an [environments.<name>] profile with backend = "container" and a pinned image, and set `+
			`environment = "<name>" on each cell outside a container; such a cell has more conditions (an [auth.*] `+
			`profile with its own credentials, config = "clean", no runner, among others): ajx docs environments `+
			`lists them, and ajx validate names any that is still unmet`),
			quoted(mine)+" runs as you while the task acts in an account: it can read your files and use the accounts "+
				"you are signed in to. Run it in a container instead.")
	case len(mine) > 0:
		add("box", boxTitle, nil, "Workers on your machine run as you. Fine for a task that works only in its folder; "+
			"use a container if it could touch your files or accounts.")
	default:
		add("box", boxTitle, nil, "Every worker runs in a container. It still has the credentials you give it, and the "+
			"network unless that is set to none.")
	}

	const parTitle = "Attempts run one at a time"
	if parallel := util.Int(trial["parallel"], 1); parallel > 1 {
		add("par", parTitle, edit("set parallel = 1 under [trial]"), fmt.Sprintf(
			"%d attempts run at once: their timings are not comparable, and they share this machine's ports, "+
				"so a check can be answered by another attempt's server.", parallel))
	} else {
		add("par", parTitle, nil, "One at a time, so timings are comparable.")
	}
	return items
}
