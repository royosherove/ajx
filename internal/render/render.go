// Package render ports lib/ajx/render.py: deterministic rendering of
// run.json, asks.md, report.html and matrix.json/md/index.html.
//
// Records are read with exact JSON numbers (an int stays 3, a float stays
// 3.0) and written with Python's number spelling, so the text a Python run
// renders and the text this package renders from the same files match.
// Dictionaries iterate in sorted key order, except state.json stages, which
// follow the runner's stage order.
package render

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	ajx "github.com/royosherove/ajx"
	"github.com/royosherove/ajx/internal/envcheck"
	"github.com/royosherove/ajx/internal/evidence"
	"github.com/royosherove/ajx/internal/plugin"
	"github.com/royosherove/ajx/internal/render/pyfmt"
	"github.com/royosherove/ajx/internal/reporter"
	"github.com/royosherove/ajx/internal/reportui"
	"github.com/royosherove/ajx/internal/res"
	"github.com/royosherove/ajx/internal/spec"
	"github.com/royosherove/ajx/internal/util"
)

type M = util.M

// Stages is the runner's stage order (Python runner.STAGES); stage records
// are listed in this order.
var Stages = []string{"prepare", "execute", "verify", "teardown", "normalize", "narrate", "release", "extract",
	"measure", "render", "archive"}

// LeftContainer names the container a run could not confirm removed, or keeps
// for its cleanup, and the one command that ends it. "" when there is none.
func LeftContainer(state M, runID string) string {
	environment, cleanup := rec(state["environment"]), rec(state["environment_cleanup"])
	name := util.S(environment["name"])
	if name == "" || len(cleanup) == 0 || cleanup["confirmed"] == true {
		return ""
	}
	if cleanup["status"] == "deferred_teardown" {
		return keptContainer(name, environment, runID, state)
	}
	if strings.Contains(util.S(cleanup["error"]), "ownership labels do not match") {
		return "container " + name + " does not carry this run's labels, so ajx did not touch it; look at it before you remove it"
	}
	again := " --stages release,archive`"
	if util.Get(state, "stages", "teardown", "status") == "error" { // it never ran: it comes first
		again = " --stages teardown,release,render,archive`"
	}
	return "container " + name + " is not confirmed removed and may still run: remove it with `" + RemoveContainer(environment) +
		"`, or let ajx try again: `ajx run <trial> --runs " + runID + again
}

// RemoveContainer is the command that removes the container of a run's environment.
func RemoveContainer(environment M) string {
	docker := "docker"
	if host := util.S(environment["docker_host"]); host != "" && host != "unix:///var/run/docker.sock" {
		docker += " --host " + util.ShellQuote(host)
	}
	return docker + " rm -f " + util.S(environment["name"])
}

// keptContainer: its [[teardown]] is not done, and only that container can run
// it again. "" once its lifetime is over.
func keptContainer(name string, environment M, runID string, state M) string {
	expires, timed := util.Num(environment["expires_at"])
	if util.S(environment["backend"]) != "container" || timed && float64(time.Now().Unix()) >= expires {
		return ""
	}
	until := ""
	if timed {
		until = " It ends by itself at " + time.Unix(int64(expires), 0).UTC().Format("2006-01-02 15:04") + " UTC."
	}
	why := "its [[teardown]] did not succeed, and only this container can run it again. " +
		"After fixing the cause: `ajx run <trial> --runs " + runID + " --stages teardown,release,render,archive`"
	if ClientCut(state) { // the line about the cleanup has the way on
		why = "its cleanup is not confirmed yet"
	}
	return "container " + name + " was left running on purpose: " + why + ". To end the container " +
		"without that cleanup: `ajx run <trial> --runs " + runID + " --stages release,render,archive`." + until
}

// RepairCommand makes again what is missing of one attempt's report, and starts nothing for another
// attempt: the named stages when what they are made from is there, else what is left of a report that
// was stopped. "" when the attempt's task never ran. stages maps each stage to its status.
func RepairCommand(stages M, runID, named string) string {
	from := "measure"
	if strings.HasPrefix(named, "extract") {
		from = "narrate"
	}
	switch {
	case stages[from] == "done":
		return "`ajx run <trial> --runs " + runID + " --stages " + named + "`"
	case stages["execute"] == "done" || stages["execute"] == "error" || stages["execute"] == "interrupted":
		return "`ajx run <trial> --runs " + runID + "`"
	}
	return ""
}

const containerGone = "its container is removed, so the commands that ran in it cannot be repeated; remove what is left yourself, then type `ajx run <trial> --runs <attempt> --stages teardown,release,render,archive --cleaned-by-hand`"

// TeardownGone: the container was removed before its teardown was ok. The
// record is in state.json and in environment.json.
func TeardownGone(record M) bool {
	return rec(rec(record)["environment_cleanup"])["teardown_repeatable"] == false
}

// ClientCut: no repeated cleanup confirms this attempt by itself, only the person does. A docker client was cut,
// and ajx cannot tell whether its container, or the command in it, still runs (runner.strays).
func ClientCut(state M) bool {
	return slices.ContainsFunc(util.Maps(state["still_running"]), func(s M) bool {
		return util.Int(s["pid"], 0) == 0 && (util.S(s["of"]) == "" || strings.HasPrefix(util.S(s["of"]), "exec"))
	})
}

// Held is why ajx started no [[teardown]] command, and the step that comes first (runner.protect); empty when it did.
func Held(state M) (why, step string) {
	held := rec(rec(state["teardown"])["held_back"])
	return util.S(held["why"]), util.S(held["step"])
}

// NotBegun is Held's why when no [[teardown]] command was started at all: the script before docker holds one docker command only (runner.guardDocker).
func NotBegun(state M) string {
	if why, _ := Held(state); !util.Truthy(rec(rec(state["teardown"])["held_back"])["part"]) {
		return why
	}
	return ""
}

// AfterStep stands behind a line whose command cleans up, when a step comes before it.
func AfterStep(state M) string {
	if why, _ := Held(state); why != "" {
		return ", after the first step that the line about its cleanup names"
	}
	return ""
}

// Steps: the way on for this cleanup is more than its command.
func Steps(state M) bool {
	why, _ := Held(state)
	return why != "" || ClientCut(state)
}

// ByHand is " --cleaned-by-hand" when only the person's word is missing after ClientCut. Not while the teardown
// itself failed, was cut or never ran: with the flag it would not run again. (One that had ended well before can fail
// when it is repeated: what it removes is gone.) Else "".
func ByHand(state M) string {
	td := rec(state["teardown"])
	open := td["status"] != "failed" && td["status"] != "ok"
	open = open || util.Truthy(td["failed"]) || util.Truthy(td["auth_errors"])
	open = open && td["each_ended_well"] != true || util.Truthy(td["owed"]) || util.Truthy(td["left_behind"])
	if open || !ClientCut(state) {
		return ""
	}
	return " --cleaned-by-hand"
}

// OtherConsole says that a page of another ajx would run a cleanup that is held back; the CLI sets it for its trial.
var OtherConsole = func() string { return "" }

// CleanupWay is the way on for a cleanup that is not confirmed, in the order that works: command repeats it.
func CleanupWay(state M, command string) string {
	why, step := Held(state)
	switch hand := "`" + byHandOnly(command) + " --cleaned-by-hand`"; {
	case TeardownGone(state):
		return "Remove what is left yourself, then type " + hand + ": no teardown runs then"
	case why != "":
		first, others := HeldSteps(state, command)
		if _, known := rec(rec(state["teardown"])["held_back"])["own"]; known {
			first[2] += ", then `" + command + "`. When a command fails there because it is gone, add --cleaned-by-hand"
			return strings.Join(first, ". ")
		}
		return step + ", then `" + command + "`. " + strings.Join(append(others, first[1:]...), ". ")
	case ByHand(state) != "":
		if td := rec(state["teardown"]); util.Truthy(td["failed"]) || util.Truthy(td["auth_errors"]) {
			return "A teardown command had ended well before and failed when it was repeated: look whether what it removes is gone. When all of it is: " + hand
		}
		return "When that is gone, and nothing that it used is left: " + hand
	case ClientCut(state):
		return "First end what may still run (a container that only stopped still holds its network and volumes: remove it). Then `" + command + "` runs the teardown again and names the last step. Only if it cannot end well, remove what is left " +
			"yourself and type " + hand + ": no teardown runs then, and what you did not remove stays"
	}
	return "`" + command + "`"
}

// HeldSteps are what a person does before a held cleanup is repeated, in this order, and the other ways out of it.
func HeldSteps(state M, command string) (first, others []string) {
	why, step := Held(state)
	if why == "" || TeardownGone(state) {
		return nil, nil
	}
	first = append(first, step)
	if says := strings.TrimPrefix(OtherConsole(), ". "); says != "" {
		first = append(first, says)
	}
	or := util.S(rec(rec(state["teardown"])["held_back"])["or"])
	if own, known := rec(rec(state["teardown"])["held_back"])["own"]; known { // the way that leaves the person's own there comes first
		mine := ""
		if own != "" {
			mine = " (" + util.S(own) + " removes what has the attempt's own name)"
		}
		return slices.Insert(first, 1, "If it is yours, leave it there: remove only what the attempt made"+mine+", and type `"+byHandOnly(command)+" --cleaned-by-hand`: no teardown runs then",
			"Only if nothing in it is yours, "+or), nil
	}
	if or != "" {
		others = append(others, or)
	}
	return first, append(others, "Or remove yourself what the attempt made, and type `"+byHandOnly(command)+" --cleaned-by-hand`: no teardown runs then")
}

// byHandOnly: after a cleanup by hand no check is asked any more.
func byHandOnly(command string) string {
	return strings.Replace(command, "--stages verify,", "--stages ", 1)
}

// Follows puts a CleanupWay behind a sentence: the bare command after words, else a sentence of its own.
func Follows(words, way string) string {
	if strings.HasPrefix(way, "`") {
		return words + way
	}
	return ". " + way
}

func teardownWords(status string, teardown M) string {
	var more []string
	if left := util.Strings(teardown["still_running"]); len(left) > 0 {
		more = append(more, "a command that ajx stopped may still run and can still make things: "+strings.Join(left, ", "))
		if slices.ContainsFunc(left, func(name string) bool { return !strings.Contains(name, "cannot tell whether") }) { // else it says so itself
			more[0] += "; end it, then run the teardown again"
		}
	}
	if left := util.S(teardown["left_behind"]); left != "" {
		more = append(more, left)
	}
	if len(more) > 0 && status == "failed" && len(util.List(teardown["failed"])) == 0 {
		return strings.Join(more, "; ")
	}
	problem := TeardownProblems[status]
	if why, _ := Held(M{"teardown": teardown}); why != "" {
		if problem = why; NotBegun(M{"teardown": teardown}) != "" {
			problem = "ajx started no [[teardown]] command: " + why
		}
	}
	return strings.Join(append([]string{problem}, more...), "; ")
}

// TeardownOwed names the cleanup commands that an unconfirmed cleanup still
// waits for and that the trial file no longer has; "" when there is none.
func TeardownOwed(state M) string {
	owed := strs(rec(state["teardown"])["owed"])
	if len(owed) == 0 {
		return ""
	}
	return "; still owed, as it was when the attempt ran, and no longer in the trial file: `" + strings.Join(owed, "`, `") +
		"`. Put it back into [[teardown]] and retry, or clean up by hand and then retry with --cleaned-by-hand"
}

// TeardownProblem is the text of TeardownProblems for one attempt.
func TeardownProblem(status string, state M) string {
	problem := teardownWords(status, rec(state["teardown"]))
	if ClientCut(state) { // also a text of an older ajx, and one beside it
		problem = strings.Replace(problem, "; end it, then run the teardown again", "; end it", 1)
	}
	if TeardownGone(state) {
		return problem + "; " + containerGone
	}
	return problem + TeardownOwed(state)
}

// TeardownProblems maps a teardown status to the problem it reports.
var TeardownProblems = map[string]string{
	"auth_errors": "teardown printed credential or permission errors",
	"failed":      "a teardown command failed or timed out, or a command that ajx stopped still runs",
	"skipped":     "teardown did not run (the workspace was missing, or the worker was not confirmed stopped)",
	"unfinished":  "teardown was interrupted before it finished",
}

// ---------------------------------------------------------------- helpers

func rec(v any) M {
	if m, ok := v.(M); ok && m != nil {
		return m
	}
	return M{}
}

func getd(m M, key string, def any) any {
	if v, ok := m[key]; ok {
		return v
	}
	return def
}

// fmtv is render._fmt: "n/a" for None, floats rounded to one decimal.
func fmtv(v any, unit string) string {
	if v == nil {
		return "n/a"
	}
	if f, ok := v.(float64); ok {
		v = pyfmt.Round(f, 1)
	}
	return pyfmt.Str(v) + unit
}

// cell is a Markdown table cell: no pipes or newlines, optional truncation.
func cell(v any, limit int) string {
	s := ""
	if v != nil {
		s = pyfmt.Str(v)
	}
	text := pyfmt.Strip(strings.ReplaceAll(pyfmt.CollapseSpace(s), "|", "\\|"))
	if limit <= 0 {
		return text
	}
	return shortText(text, limit)
}

func shortText(text string, limit int) string {
	if util.RuneLen(text) <= limit {
		return text
	}
	return util.Clip(text, limit-1) + "…"
}

func runSortKey(name string) (string, int) {
	i := strings.LastIndex(name, "-r")
	c, rep := "", name
	if i >= 0 {
		c, rep = name[:i], name[i+2:]
	}
	n := 0
	if rep != "" {
		ok := true
		for _, r := range rep {
			if !pyfmt.IsDigit(r) {
				ok = false
				break
			}
		}
		if ok {
			n, _ = strconv.Atoi(rep)
		}
	}
	return c, n
}

func stripPrefix(version, name any) any {
	v, vok := version.(string)
	n, nok := name.(string)
	if vok && nok && v != "" && n != "" && strings.HasPrefix(strings.ToLower(v), strings.ToLower(n)) {
		r := []rune(v)
		k := util.RuneLen(n)
		if k > len(r) {
			k = len(r)
		}
		return pyfmt.Strip(string(r[k:]))
	}
	return version
}

func mm(v any) string {
	f, ok := pyfmt.Number(v)
	if v == nil || !ok {
		return "n/a"
	}
	return fmt.Sprintf("%sm %02ds", pyfmt.IntStr(pyfmt.FloorDiv(f, 60)), int64(pyfmt.Mod(f, 60)))
}

func readMap(sc *pyfmt.Scope, path string, def M) (M, error) {
	v, err := sc.ReadJSON(path, nil)
	if err != nil {
		return nil, pyfmt.Errorf("JSONDecodeError", "%s: %v", path, err)
	}
	if v == nil {
		if _, statErr := os.Stat(path); statErr != nil {
			return def, nil
		}
	}
	return util.MapOr(v), nil
}

func isFile(path string) bool {
	st, err := os.Stat(path)
	return err == nil && st.Mode().IsRegular()
}

func strs(v any) []string {
	var out []string
	for _, x := range util.List(v) {
		out = append(out, pyfmt.Str(x))
	}
	return out
}

func join(v any, sep string) string { return strings.Join(strs(v), sep) }

// stageKeys lists a stages record in the runner's order, then any others sorted.
func stageKeys(stages M) []string {
	var out []string
	for _, s := range Stages {
		if _, ok := stages[s]; ok {
			out = append(out, s)
		}
	}
	for _, k := range util.SortedKeys(stages) {
		if !util.Contains(Stages, k) {
			out = append(out, k)
		}
	}
	return out
}

// ---------------------------------------------------------------- run.json

// These are report records, not launch contexts. Reports still require review
// before sharing: dropping private fields does not sanitize arbitrary output.
var privateProfileFields = map[string]bool{
	"env": true, "environment_variables": true, "environment_values": true, "settings": true, "settings_json": true,
	"config_values": true, "launch": true, "launch_details": true, "launch_controls": true, "runtime": true, "private": true,
	"credentials": true, "credential": true, "secret": true, "secrets": true, "password": true, "token": true, "api_key": true,
	"authorization": true, "headers": true, "argv": true, "args": true,
}

func publicProfile(sc *pyfmt.Scope, v any) any {
	switch t := v.(type) {
	case M:
		out := M{}
		var keys []string
		for _, k := range pyfmt.Keys(t) {
			x := t[k]
			low := strings.ReplaceAll(strings.ToLower(k), "-", "_")
			lower := strings.ToLower(k)
			if strings.HasPrefix(k, "_") || privateProfileFields[low] {
				continue
			}
			private := false
			for _, suffix := range []string{"_env", "_token", "_secret", "_password", "_api_key"} {
				if strings.HasSuffix(lower, suffix) {
					private = true
				}
			}
			if !private {
				out[k] = publicProfile(sc, x)
				keys = append(keys, k)
			}
		}
		sc.Register(out, keys)
		return out
	case []any:
		out := make([]any, len(t))
		for i, x := range t {
			out[i] = publicProfile(sc, x)
		}
		return out
	}
	return v
}

func profileID(v any) any {
	if m, ok := v.(M); ok {
		return util.Or(m["profile_id"], m["id"], m["name"])
	}
	return v
}

var planKeys = []string{"id", "profile_id", "name", "backend", "ownership", "owner", "status", "resource_id",
	"environment_id", "container_id", "profile_sha256", "created_at", "expires_at", "limitations"}

func profileRecords(sc *pyfmt.Scope, runDir string, state, cellM, existing M) (M, error) {
	cellM, existing = rec(cellM), rec(existing)
	snapshot, err := readMap(sc, filepath.Join(runDir, "environment.json"), M{})
	if err != nil {
		return nil, err
	}
	actual := snapshot["execution_environment"]
	source := "environment.json"
	if _, ok := actual.(M); !ok {
		actual, source = state["environment_report"], "state.environment_report"
	}
	recorded := actual
	if _, ok := actual.(M); !ok {
		recorded = existing["execution_environment"]
	}
	environment := M{}
	if r, ok := recorded.(M); ok {
		environment = publicProfile(sc, r).(M)
	}
	if plan, ok := state["environment"].(M); ok {
		picked := M{}
		var keys []string
		for _, k := range planKeys {
			if v, present := plan[k]; present {
				picked[k] = v
				keys = append(keys, k)
			}
		}
		sc.Register(picked, keys)
		environment["plan"] = publicProfile(sc, picked)
	}
	previousEnvironment := rec(existing["execution_environment"])
	if declared := profileID(getd(cellM, "environment", previousEnvironment["declared_profile_id"])); declared != nil {
		environment["declared_profile_id"] = declared
	}
	if _, ok := actual.(M); ok {
		environment["report_source"] = source
	}
	manifest, ok := state["agent_configuration"].(M)
	if !ok {
		v, err := sc.ReadJSON(filepath.Join(runDir, "agent-configuration.json"), nil)
		if err != nil {
			return nil, pyfmt.Errorf("JSONDecodeError", "%v", err)
		}
		manifest, ok = v.(M)
	}
	if !ok {
		manifest, ok = existing["agent_configuration"].(M)
	}
	configuration := M{}
	if ok {
		configuration = publicProfile(sc, manifest).(M)
	}
	previousConfiguration := rec(existing["agent_configuration"])
	if declared := profileID(getd(cellM, "agent_configuration", previousConfiguration["declared_profile_id"])); declared != nil {
		configuration["declared_profile_id"] = declared
	}
	cleanup := getd(state, "environment_cleanup", getd(snapshot, "environment_cleanup", existing["environment_cleanup"]))
	out := M{"execution_environment": nil, "agent_configuration": nil, "environment_cleanup": publicProfile(sc, cleanup)}
	if len(environment) > 0 {
		out["execution_environment"] = environment
	}
	if len(configuration) > 0 {
		out["agent_configuration"] = configuration
	}
	return out, nil
}

// ProfileRecords keeps actual reports separate from durable intent; old runs need neither.
//
// execution_environment retains the capability report, with a separate plan
// and declared_profile_id. agent_configuration retains the sanitized
// manifest. Absent records and usage states are never converted to negative
// observations. Unreadable records are treated as absent.
func ProfileRecords(runDir string, state, cell, existing M) M {
	sc := pyfmt.NewScope()
	defer sc.Close()
	out, err := profileRecords(sc, runDir, rec(state), cell, existing)
	if err != nil {
		out, _ = profileRecords(sc, filepath.Join(runDir, "\x00unreadable"), rec(state), cell, existing)
	}
	return out
}

// ProfileArtifacts names the profile evidence files present in the run directory.
func ProfileArtifacts(runDir string) M {
	out := M{}
	for _, a := range [][2]string{{"environment", "environment.json"}, {"agent_configuration", "agent-configuration.json"}} {
		if isFile(filepath.Join(runDir, a[1])) {
			out[a[0]] = a[1]
		}
	}
	return out
}

func harnessFacts(h plugin.Harness) (string, bool) {
	if h == nil {
		return "None", false
	}
	return h.Name(), h.Base().CleanSupported
}

// fullApproval is what each built-in agent is started with when the cell limits nothing.
var fullApproval = []string{"bypassPermissions", "--dangerously-bypass-approvals-and-sandbox", "--trust-all-tools", "--yolo",
	"--force", "--allow-all-tools"}

// authorizedOperations is what the worker was allowed to do, as the cell says
// it. The recorded command decides: an older ajx could leave the cell's keys out.
func authorizedOperations(cell M, auth plugin.Auth, argv []string) string {
	given := util.Strings(cell["permission_args"])
	for _, a := range argv {
		if util.Contains(fullApproval, a) && !util.Contains(given, a) {
			return "all tool calls auto-approved in an unnamed workspace"
		}
	}
	if cell["permission_args"] != nil {
		redact, args := plugin.AuthRedactor(auth), []any{}
		for _, a := range util.Strings(cell["permission_args"]) {
			args = append(args, redact(a))
		}
		return "tool permissions set by the cell's permission_args: " + pyfmt.Dumps(args, pyfmt.DumpOpts{})
	}
	if mode := util.S(cell["permission_mode"]); mode != "" && mode != "bypassPermissions" {
		return "tool permissions set by the cell's permission_mode: " + mode
	}
	return "all tool calls auto-approved in an unnamed workspace"
}

// declare puts the agent's last words on the run's record, and the whole of
// them in a file of their own.
func declare(run M, runDir string, tel M) error {
	shown, whole, before := evidence.FinalMessage(tel)
	if _, ok := tel["final_text"]; !ok { // no telemetry any more: the record stays
		return nil
	}
	run["task_outcome_declared"] = nil
	if whole != "" {
		run["task_outcome_declared"] = shown
	}
	delete(run, "final_message")
	var file any
	if shown != whole {
		file = evidence.FinalMessageFile
	}
	text := whole
	if text != "" {
		text += "\n"
	}
	if err := spec.WritePlain(filepath.Join(runDir, evidence.FinalMessageFile), text, nil); err != nil {
		return err
	}
	run["final_message_sha256"] = util.Sha256Bytes([]byte(text))
	if file != nil || before > 0 {
		run["final_message"] = M{"characters": int64(util.RuneLen(whole)), "file": file, "earlier_lines": int64(before)}
	}
	return nil
}

// WriteRunJSON assembles and writes run.json for a run.
func WriteRunJSON(sp, cellM M, rep int, runDir string, state M, h plugin.Harness, auth plugin.Auth, rn plugin.Runner) (run M, err error) {
	defer pyfmt.Recover(&err)
	sc := pyfmt.NewScope()
	defer sc.Close()
	state = rec(state)
	env, err := readMap(sc, filepath.Join(runDir, "environment.json"), M{})
	if err != nil {
		return nil, err
	}
	verify, err := readMap(sc, filepath.Join(runDir, "verify.json"), M{})
	if err != nil {
		return nil, err
	}
	if envcheck.NoVerdict(state) != "" {
		verify = M{}
	}
	tel, err := readMap(sc, filepath.Join(runDir, "telemetry.execute.json"), M{})
	if err != nil {
		return nil, err
	}
	meas, err := readMap(sc, filepath.Join(runDir, "measurements.json"), M{})
	if err != nil {
		return nil, err
	}
	setupV, err := sc.ReadJSON(filepath.Join(runDir, "setup.json"), []any{})
	if err != nil {
		return nil, pyfmt.Errorf("JSONDecodeError", "%v", err)
	}
	ex := rec(getd(state, "execute", M{}))
	harnessName, cleanSupported := harnessFacts(h)
	envAuth := rec(getd(env, "auth", M{}))
	limitations := append([]any{}, util.List(tel["limitations"])...)
	for _, p := range util.List(envAuth["problems"]) {
		limitations = append(limitations, "auth: "+pyfmt.Str(p))
	}
	if !cleanSupported && pyfmt.Equal(pyfmt.Index(cellM, "config"), "clean") && !util.Truthy(state["agent_configuration"]) {
		limitations = append(limitations, harnessName+" cannot disable user config; 'clean' here means only no AJX material was supplied")
	}
	for _, key := range []string{"model", "effort"} {
		if util.Truthy(cellM[key]) && !spec.Takes(sp, cellM, key) {
			limitations = append(limitations, fmt.Sprintf("%s was set for this cell, and %s does not take it: the worker ran without it", key, harnessName))
		}
	}
	if util.Truthy(rec(state["extract"])["journey_cut"]) {
		limitations = append(limitations, "the journey is very long: the asks were extracted from its beginning and its end only")
	}
	if flags := util.List(tel["isolation_flags"]); len(flags) > 0 {
		limitations = append(limitations, fmt.Sprintf("isolation flags on %d tool call(s); see telemetry.execute.json", len(flags)))
	}
	hr := rec(tel["harness_reported"])
	ajxVisible := util.Truthy(hr["ajx_skills_visible"]) || util.Truthy(hr["ajx_slash_commands_visible"])
	if ajxVisible {
		limitations = append(limitations, "AJX extensions were listed in the harness session inventory; "+
			"listing does not establish their origin, activation, or exposure to evaluation instructions")
	}
	inventory := M{}
	for _, key := range []string{"skills_visible", "skills_inventory", "slash_commands_visible", "ajx_skills_visible", "ajx_slash_commands_visible"} {
		if value, ok := hr[key]; ok {
			inventory[key] = value
		}
	}
	if note := util.S(ex["docker_note"]); note != "" {
		limitations = append(limitations, note)
	}
	cleanup := "teardown,render"
	if util.Truthy(state["environment"]) {
		cleanup = "teardown,release,render,archive"
	}
	redo := ""
	if note := filepath.Join(runDir, "SIGN-IN-MOVED.txt"); isFile(note) { // runner.HeldNote
		redo = "first do what " + note + " says, then "
	}
	redo += spec.NameOutput(sp, fmt.Sprintf("redo with ajx run trial.toml --runs %s-r%d --stages %s", util.Str(cellM["id"]), rep, cleanup+ByHand(state)))
	counted := verify
	if envcheck.WasCut(state) {
		counted = nil // see authErrorChecks
	}
	for _, l := range CredentialLimitations(env, counted, rec(state["teardown"]), redo) {
		limitations = append(limitations, spec.NameOutput(sp, l))
	}
	profiles, err := profileRecords(sc, runDir, state, cellM, nil)
	if err != nil {
		return nil, err
	}
	for _, l := range reportui.ProfileLimitations(profiles) {
		limitations = append(limitations, l)
	}
	if reportui.CleanupProblem(profiles["environment_cleanup"]) {
		limitations = append(limitations, "environment cleanup not confirmed; owned resources may still exist (see run.json)")
	}
	// A worker behind ssh or sudo loads what its own side has.
	unknownConfig := util.Get(env, "env_checks", "configuration", "known_where_worker_runs") == false
	if unknownConfig {
		limitations = append(limitations, "the worker ran behind runner.prefix: ajx cannot know which harness configuration it "+
			"loaded there, nor whether that was clean")
	}
	var prior string
	switch {
	case profiles["agent_configuration"] != nil:
		prior = "fresh session; pinned agent profile in isolated directories; " +
			"managed/built-in discovery and observed use are recorded separately"
	case profiles["execution_environment"] != nil:
		prior = "fresh session and per-attempt environment; harness discovery controls depend on its " +
			"adapter; no explicit agent configuration profile selected"
	default:
		prior = "fresh session; no AJX material; unnamed workspace; "
		if unknownConfig {
			prior += "harness config of the worker's own side, not known to ajx"
		} else if util.Truthy(ex["config_isolated"]) {
			prior += "isolated harness config"
		} else {
			prior += "harness user config loaded"
		}
	}
	task := rec(pyfmt.Index(sp, "task"))
	trial := rec(pyfmt.Index(sp, "trial"))
	mode := "human"
	if pyfmt.Equal(task["human"], "unavailable") {
		mode = "ci"
	}
	settings := M{}
	modelRequested := getd(rec(ex["requested"]), "model", cellM["model"])
	if !spec.Takes(sp, cellM, "model") {
		modelRequested = nil
	}
	effort := cellM["effort"]
	if !spec.Takes(sp, cellM, "effort") {
		effort = nil
	}
	candidates := M{"effort": effort, "config": pyfmt.Index(cellM, "config"),
		"permission_mode": hr["permission_mode"], "args": cellM["args"]}
	for k, v := range candidates {
		if util.Truthy(v) {
			settings[k] = v
		}
	}
	if unknownConfig && settings["config"] == "clean" {
		settings["config"] = "clean asked for, not known"
	}
	var modelID any
	if ids := strs(tel["model_ids"]); len(ids) > 0 && strings.Join(ids, ",") != "" {
		modelID = strings.Join(ids, ",")
	}
	authRec := M{}
	for k, v := range envAuth {
		if k != "identity" {
			authRec[k] = v
		}
	}
	authRec["identity_recorded"] = util.Truthy(envAuth["identity"])
	identity := env["task_identity"]
	probes := rec(getd(env, "probes", M{}))
	var tools []any
	for _, k := range pyfmt.Keys(probes) {
		if k != "os" && util.Truthy(probes[k]) {
			tools = append(tools, k+": "+pyfmt.Str(probes[k]))
		}
	}
	if tools == nil {
		tools = []any{}
	}
	capabilities := []any{"shell", "file edits"}
	if harnessName != "copilot-cli" {
		capabilities = append(capabilities, "web")
	}
	setup := []any{}
	for _, s := range util.List(setupV) {
		setup = append(setup, pyfmt.Index(s, "cmd"))
	}
	reporterRec := M{}
	rp := rec(pyfmt.Index(sp, "reporter"))
	for _, k := range []string{"harness", "model", "effort"} {
		reporterRec[k] = rp[k]
	}
	timestamp := any("process window only")
	if util.Truthy(tel["events"]) {
		timestamp = tel["timestamp_source"]
	}
	stages := M{}
	for k, v := range rec(getd(state, "stages", M{})) {
		stages[k] = rec(v)["status"]
	}
	var measurements, verifyArt any
	if len(meas) > 0 {
		measurements = "measurements.json"
	}
	if len(verify) > 0 {
		verifyArt = "verify.json"
	}
	artifacts := M{"journey": "journey.md", "pretty_journey": "pretty-journey.html", "asks": "asks.md", "report": "report.html",
		"measurements": measurements, "digest": "digest.md", "events": "events.jsonl", "verify": verifyArt}
	for k, v := range ProfileArtifacts(runDir) {
		artifacts[k] = v
	}
	review, err := reviewStatus(sc, runDir, state)
	if err != nil {
		return nil, err
	}
	transcript := util.Or(tel["transcript_path"], pyfmt.CleanPath(runDir)+"/execute.raw.jsonl")
	run = M{
		"schema_version":            int64(1),
		"ajx_version":               ajx.Version,
		"run_id":                    fmt.Sprintf("%s-r%d", pyfmt.Str(pyfmt.Index(cellM, "id")), rep),
		"mode":                      mode,
		"task_prompt":               M{"path": pyfmt.Index(task, "prompt_path"), "sha256": pyfmt.Index(task, "prompt_sha256")},
		"task_amendments":           []any{},
		"evaluation_wrapper_sha256": pyfmt.Index(sp, "sha256"),
		"ajx_skill_revision":        res.Fingerprint(),
		"invocation_timing":         "before_task",
		"report_instructions_visible_during_task": nil,
		"reported_extension_inventory":            inventory,
		"product": M{"name": pyfmt.Index(trial, "product"), "version": env["product_version_before"],
			"version_after": env["product_version_after"]},
		"agent": M{
			"model_id": modelID, "model_requested": modelRequested, "model_version": nil,
			"harness_name": harnessName, "harness_version": rec(getd(env, "harness", M{}))["version_before"],
			"harness_version_after": env["harness_version_after"], "settings": settings,
		},
		"auth":          authRec,
		"task_identity": M{"checked": util.Truthy(identity), "ok": rec(identity)["ok"]},
		"teardown":      TeardownRecord(state, sp),
		"runner":        env["runner"],
		"starting_conditions": M{
			"workspace_revision": nil, "os": probes["os"], "tools_and_versions": tools,
			"capabilities": capabilities, "prior_context": prior, "preinstalled_setup": setup,
			"cache_state": env["cache_state"],
			"credential_scope_description": fmt.Sprintf("auth profile %s (%s); env var names only recorded",
				pyfmt.Str(envAuth["profile"]), pyfmt.Str(envAuth["type"])),
			"customer_materials": task["materials"],
		},
		"constraints": M{"human_available": !pyfmt.Equal(task["human"], "unavailable"),
			"time_limit_seconds":    pyfmt.Index(trial, "timeout_seconds"),
			"spending_limit":        trial["max_budget_usd"],
			"authorized_operations": []any{authorizedOperations(cellM, auth, util.Strings(ex["argv"]))}},
		"task_started_at": ex["started_at"], "task_stopped_at": ex["stopped_at"],
		"task_stop_reason":      ex["stop_reason"],
		"task_outcome_declared": nil,
		"task_outcome_verified": envcheck.TaskOutcome(verify["outcome"], state),
		"verification_scope":    util.OrStr(checksGone(sp, verify, state), verificationScope(verify, state)),
		"journey_provenance":    state["journey_provenance"],
		"narration_failure":     state["narration_failure"],
		"reporter":              reporterRec,
		"review_status":         review,
		"evidence": M{
			"transcript_path":    transcript,
			"timestamp_coverage": timestamp,
			"usage_coverage":     getd(tel, "usage_status", "unavailable"),
			"tool_call_coverage": getd(tel, "tool_status", "unavailable"),
		},
		"stages":      stages,
		"artifacts":   artifacts,
		"limitations": limitations,
	}
	for k, v := range profiles {
		run[k] = v
	}
	if state["project_folder"] != nil {
		run["project_folder"] = state["project_folder"]
	}
	if names := authErrorChecks(verify, state); len(names) > 0 {
		run["checks_with_auth_errors"] = names
	}
	if names := checksWithoutProgram(verify, state); len(names) > 0 {
		run["checks_without_program"] = names
	}
	if notes := util.List(verify["check_notes"]); len(notes) > 0 && !envcheck.WasCut(state) {
		run["check_notes"] = notes
	}
	if err := declare(run, runDir, tel); err != nil {
		return nil, err
	}
	if err := pyfmt.WriteJSON(filepath.Join(runDir, "run.json"), run); err != nil {
		return nil, err
	}
	return run, nil
}

// notRunCount is not_run without the text of the commands, which can hold a secret: reports are shared.
func notRunCount(teardown M) any {
	if list := util.List(teardown["not_run"]); len(list) > 0 {
		return int64(len(list))
	}
	return teardown["not_run"] // a count already, or nil
}

// TeardownRecord summarizes the task teardown for run.json.
func TeardownRecord(state, sp M) M {
	summary := rec(state["teardown"])
	// A cleanup that is not confirmed stays so when its command has left the trial file.
	if _, problem := TeardownProblems[util.S(summary["status"])]; !util.Truthy(sp["teardown"]) && !problem && !util.Truthy(summary["not_run"]) {
		return M{"status": "none defined"}
	}
	if !util.Truthy(state["teardown"]) {
		stage := rec(rec(getd(state, "stages", M{}))["teardown"])["status"]
		if pyfmt.Equal(stage, "done") {
			return M{"status": "unchecked"}
		}
		if pyfmt.Equal(stage, "interrupted") { // cut by an ajx that did not record "unfinished" yet
			return M{"status": "unfinished"}
		}
		return M{"status": "not run"}
	}
	record := M{"status": summary["status"], "commands": summary["commands"], "failed": summary["failed"],
		"auth_error_lines": int64(len(util.List(summary["auth_errors"])))}
	for _, k := range []string{"owed", "by_hand", "still_running", "left_behind"} {
		if util.Truthy(summary[k]) {
			record[k] = summary[k]
		}
	}
	if why, _ := Held(state); why != "" { // without the step: it can have a command
		record["held_back"] = M{"why": why}
	}
	if n := notRunCount(summary); n != nil {
		record["not_run"] = n
	}
	return record
}

// CredentialLimitations are limitations for anything that makes the recorded
// environment, verification or cleanup untrustworthy.
func CredentialLimitations(env, verify, teardown M, redo string) []string {
	var out []string
	if status := util.S(rec(teardown)["status"]); TeardownProblems[status] != "" {
		problem := teardownWords(status, rec(teardown))
		redo += TeardownOwed(M{"teardown": teardown})
		if TeardownGone(env) {
			redo = containerGone
		}
		out = append(out, "cleanup: "+problem+"; resources the task created outside the workspace may still exist "+
			"(see teardown.json; "+redo+")")
	} else if note := envcheck.NotRun(M{"not_run": notRunCount(rec(teardown))}); note != "" {
		out = append(out, "cleanup: "+note)
	}
	if text := verifyLimitation(rec(verify), nil); text != "" {
		out = append(out, text)
	}
	for _, note := range strs(rec(verify)["check_notes"]) {
		out = append(out, "verify: "+note)
	}
	for _, note := range envcheck.RecordedNotes(rec(env)) {
		out = append(out, "env: "+note)
	}
	if ident := rec(env)["task_identity"]; util.Truthy(ident) && !util.Truthy(rec(ident)["ok"]) {
		out = append(out, "task identity check ("+pyfmt.Str(rec(ident)["cmd"])+") failed in the worker's tool shell before the task started")
	}
	return out
}

const verifyLimitationEnd = "their pass/fail reflects ajx's verification credentials, not only the agent's work"

func verifyLimitation(verify, state M) string {
	names := strs(authErrorChecks(verify, state))
	if len(names) == 0 {
		return ""
	}
	return fmt.Sprintf("verify: %d check(s) printed credential or permission errors (%s); ", len(names), strings.Join(names, "; ")) + verifyLimitationEnd
}

// authErrorChecks are the checks whose result measured ajx's access. When a
// later check was cut, no earlier result counts, nor what it met.
func authErrorChecks(verify, state M) []any {
	if envcheck.WasCut(state) {
		return nil
	}
	return util.List(verify["checks_with_auth_errors"])
}

// checksWithoutProgram are the checks that did not find a program they need.
func checksWithoutProgram(verify, state M) []any {
	if envcheck.WasCut(state) {
		return nil
	}
	return util.List(verify["checks_without_program"])
}

// checksGone: the trial has checks and there is no verify.json, so nothing here knows how they ended.
func checksGone(sp, verify, state M) string {
	if len(verify) > 0 || len(util.List(sp["verify"])) == 0 || envcheck.NoVerdict(state) != "" {
		return ""
	} else if util.Get(state, "stages", "verify", "status") == "done" {
		return "the results of its checks are gone: something deleted them"
	}
	return "its checks were not asked yet"
}

// verificationScope is what the outcome of a run rests on, with every doubt
// first: the report, asks.md and run.json show it beside the outcome.
func verificationScope(verify, state M) string {
	if why := envcheck.NoVerdict(state); why != "" {
		return why
	}
	if !util.Truthy(verify["checks"]) {
		if util.Truthy(state["no_verdict"]) {
			return "its checks were not asked yet"
		}
		return "no checks defined"
	}
	var names []string
	if side := envcheck.CheckSide(verify, state); side != "" {
		names = append(names, side)
	}
	for _, c := range util.List(verify["checks"]) {
		names = append(names, pyfmt.Str(pyfmt.Index(c, "name")))
	}
	left := ""
	if n := len(util.List(verify["checks_not_made"])); n > 0 && !envcheck.WasCut(state) {
		left = fmt.Sprintf(", %d could not be made", n)
	}
	scope := fmt.Sprintf("%s/%s ajx checks passed%s; ", pyfmt.Str(getd(verify, "passed", int64(0))),
		pyfmt.Str(getd(verify, "total", int64(0))), left) + strings.Join(names, "; ")
	if envcheck.WasCut(state) {
		return envcheck.CheckCut + "; " + scope
	}
	if doubt := envcheck.VerdictDoubt(nil, len(authErrorChecks(verify, state)), verify, state); doubt != "" {
		scope = doubt + "; " + scope
	}
	if closed := pyfmt.Str(state["image_user_problem"]); util.Truthy(state["image_user_problem"]) && (verify["outcome"] == "failed" || verify["outcome"] == "partial") {
		scope = closed + "; " + scope
	}
	if problem := envcheck.WorkerProblem(state); problem != "" {
		scope = problem + "; " + scope
	}
	return scope
}

func reviewStatus(sc *pyfmt.Scope, runDir string, state M) (string, error) {
	asks, err := readMap(sc, filepath.Join(runDir, "asks.json"), M{})
	if err != nil {
		return "", err
	}
	_, statErr := os.Stat(filepath.Join(runDir, "journey.md"))
	jp := state["journey_provenance"]
	journeyOK := statErr == nil && jp != nil && !pyfmt.Equal(jp, "unavailable")
	// later_extraction: a later try brought nothing, so these asks are those of before
	if journeyOK && pyfmt.Equal(asks["extraction_status"], "ok") && !util.Truthy(asks["later_extraction"]) {
		return "ready", nil
	}
	return "incomplete", nil
}

// ReviewStatus is "ready" when both primary artifacts are usable; a stub
// journey or a failed extraction is not.
func ReviewStatus(runDir string, state M) string {
	s, err := reviewStatus(nil, runDir, rec(state))
	if err != nil {
		return "incomplete"
	}
	return s
}

// ---------------------------------------------------------------- asks.md

func rank(asks []M, key, label string) string {
	type val struct {
		id string
		v  any
	}
	var ranked []val
	var missing []string
	for _, a := range asks {
		id := pyfmt.Str(pyfmt.Index(a, "id"))
		v := rec(pyfmt.Index(a, "measured"))[key]
		if v == nil {
			missing = append(missing, id)
		} else {
			ranked = append(ranked, val{id, v})
		}
	}
	sort.SliceStable(ranked, func(i, j int) bool {
		a, _ := pyfmt.Number(ranked[i].v)
		b, _ := pyfmt.Number(ranked[j].v)
		return a > b
	})
	var parts []string
	for _, r := range ranked {
		parts = append(parts, r.id+" ("+pyfmt.Str(r.v)+")")
	}
	line := strings.Join(parts, ", ")
	if line == "" {
		line = "none measurable"
	}
	if len(missing) > 0 {
		line += "; unranked (no data): " + strings.Join(missing, ", ")
	}
	return "- **" + label + "** (measured, incurred): " + line
}

// ProfileMD is literal profile evidence in Markdown, including inside pipe tables.
func ProfileMD(v any) string {
	s := "unknown"
	if v != nil {
		s = pyfmt.Str(v)
	}
	text := pyfmt.Strip(pyfmt.CollapseSpace(s))
	var b strings.Builder
	for _, r := range text {
		if strings.ContainsRune("\\`*[]_|", r) {
			fmt.Fprintf(&b, "&#%d;", r)
		} else {
			b.WriteString(pyfmt.Escape(string(r), true))
		}
	}
	return b.String()
}

// comparabilityMD formats inventories as values, not escaped Python list
// representations. Markdown metacharacters and HTML remain literal evidence.
func comparabilityMD(v any) string {
	if items, ok := v.([]any); ok {
		if len(items) == 0 {
			return "none"
		}
		values := make([]string, len(items))
		for i, item := range items {
			values[i] = comparabilityMD(item)
		}
		return strings.Join(values, ", ")
	}
	if items, ok := v.([]string); ok {
		values := make([]any, len(items))
		for i, item := range items {
			values[i] = item
		}
		return comparabilityMD(values)
	}
	s := "unknown"
	if b, ok := v.(bool); ok {
		s = map[bool]string{true: "yes", false: "no"}[b]
	} else if v != nil {
		s = pyfmt.Str(v)
	}
	text := pyfmt.Escape(pyfmt.Strip(pyfmt.CollapseSpace(s)), false)
	var b strings.Builder
	for _, r := range text {
		if strings.ContainsRune("\\`*[]_|", r) {
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	return b.String()
}

// ConfigurationMarkdown is the asks.md configuration section.
func ConfigurationMarkdown(run M) []string {
	lines := []string{"## Execution environment and agent configuration", ""}
	for _, v := range reportui.ConfigurationValues(run) {
		lines = append(lines, "- **"+v[0]+":** "+ProfileMD(v[1]))
	}
	lines = append(lines, "", "Declared settings express intent; enforced controls and observed checks or activity are separate evidence. "+
		"A private HOME or isolated harness configuration is not a filesystem sandbox. "+
		"Enabled skills do not prove use; missing loaded/invoked telemetry remains unknown, not false.", "",
		"Capability coverage: "+ProfileMD(reportui.ProfileCoverage(run))+".", "")
	if states := reportui.ExtensionStateRows(rec(util.Or(run["agent_configuration"], M{}))); len(states) > 0 {
		lines = append(lines, "| "+strings.Join(reportui.ExtensionHeadings, " | ")+" |",
			"|"+strings.Repeat("---|", len(reportui.ExtensionHeadings)))
		for _, row := range states {
			cells := make([]string, len(row))
			for i, v := range row {
				cells[i] = ProfileMD(v)
			}
			lines = append(lines, "| "+strings.Join(cells, " | ")+" |")
		}
		lines = append(lines, "")
	} else {
		lines = append(lines, "No extension entries recorded. Loaded / invoked telemetry is unknown.", "")
	}
	for _, note := range reportui.ProfileLimitations(run) {
		lines = append(lines, "- "+ProfileMD(note))
	}
	if run["environment_cleanup"] != nil {
		lines = append(lines, "", "Environment cleanup record: "+ProfileMD(pyfmt.Dumps(run["environment_cleanup"], pyfmt.DumpOpts{Ordered: true}))+".",
			"Environment release is separate from task teardown and task verification.", "")
	}
	if reportui.CleanupProblem(run["environment_cleanup"]) {
		lines = append(lines, "**Environment cleanup not confirmed.** Owned resources may still exist; inspect `run.json`.", "")
	}
	artifacts := rec(run["artifacts"])
	for _, a := range [][3]string{{"environment", "environment.json", "Environment evidence"},
		{"agent_configuration", "agent-configuration.json", "Agent configuration manifest"}} {
		if pyfmt.Equal(artifacts[a[0]], a[1]) {
			lines = append(lines, "- ["+a[2]+"]("+a[1]+")")
		}
	}
	return append(lines, "")
}

// AsksMarkdown renders asks.md. Missing required fields fail like Python's
// KeyError.
func AsksMarkdown(run, asksData, tel M) (md string, err error) {
	defer pyfmt.Recover(&err)
	ix := pyfmt.Index
	agent, product := ix(run, "agent"), ix(run, "product")
	asks := util.Maps(asksData["asks"])
	lines := []string{"# Asks: " + pyfmt.Str(ix(product, "name")) + " (" + pyfmt.Str(ix(run, "run_id")) + ")", "",
		"Harness " + pyfmt.Str(ix(agent, "harness_name")) + " " + pyfmt.Str(util.Or(ix(agent, "harness_version"), "")) +
			", model " + pyfmt.Str(util.Or(ix(agent, "model_id"), ix(agent, "model_requested"), "default")) + ", " +
			"product version " + pyfmt.Str(util.Or(ix(product, "version"), "unknown")) + ". Task outcome declared by the agent is recorded in run.json; " +
			"verified outcome: **" + pyfmt.Str(ix(run, "task_outcome_verified")) + "** (" + pyfmt.Str(ix(run, "verification_scope")) + ").", "",
		"Every ask below was extracted from `journey.md` and checked against `events.jsonl`. Measured costs are " +
			"sums over the referenced events, computed by ajx, per ask; events shared between asks are listed so the " +
			"overlap is visible (run-level totals in measurements.json count each event once). Priorities are " +
			"rationales, not scores.", ""}
	status := pyfmt.Str(getd(asksData, "extraction_status", "unknown"))
	stages := rec(run["stages"])
	again := "Extract them again with `ajx run <trial> --runs " + pyfmt.Str(ix(run, "run_id")) + " --stages extract,measure,render`: " +
		"one reporter model call for this attempt, and one more to group the asks when two or more attempts have some."
	switch {
	case stages["narrate"] != nil && stages["narrate"] != "done" && !(status == "ok" && !util.Truthy(asksData["later_extraction"])):
		again = "Try the journey and the asks again with `ajx run <trial> --runs " + pyfmt.Str(ix(run, "run_id")) + "`: up to three model " +
			"calls for this attempt, and one more to group the asks when two or more attempts have some."
	case strings.HasPrefix(status, "skipped"):
		again = "There is no journey to extract them from, so a rerun makes none."
	}
	switch {
	case status == "ok" && util.Truthy(asksData["later_extraction"]):
		lines = append(lines, "## The last extraction did not end well", "", "The asks below are those of an earlier extraction. "+again, "")
	case !pyfmt.Equal(getd(asksData, "extraction_status", "unknown"), "ok"):
		lines = append(lines, "## Extraction did not complete", "", "Status: **"+status+"**. No asks were extracted; this is a reporting "+
			"failure, not evidence of a clean run. "+again, "")
	case util.Truthy(asksData["no_obstacles_observed"]) && len(asks) == 0:
		lines = append(lines, "## No obstacles observed", "", "The journey and telemetry show no supported ask. This is a legitimate result.", "")
	case len(asks) == 0:
		lines = append(lines, "## No asks extracted", "", "The extraction pass returned an empty register without declaring "+
			"`no_obstacles_observed`; treat as needs review.", "")
	}
	if len(asks) > 0 {
		lines = append(lines, "## Prioritized register", "",
			"| ID | Ask | Status | Labels | Events | Tool calls (failed) | Span | Tokens | Priority rationale |",
			"|---|---|---|---|---|---|---|---|---|")
		for _, a := range asks {
			m := ix(a, "measured")
			refs := join(a["event_refs"], ", ")
			if refs == "" {
				refs = join(a["journey_anchors"], ", ")
				if refs == "" {
					refs = "none"
				}
			}
			lines = append(lines, "| "+pyfmt.Str(ix(a, "id"))+" | "+cell(ix(a, "title"), 0)+" | "+pyfmt.Str(ix(a, "evidence_status"))+" | "+
				cell(join(a["labels"], ", "), 0)+" | "+cell(refs, 0)+" | "+
				pyfmt.Str(ix(m, "tool_calls"))+" ("+pyfmt.Str(ix(m, "failed_tool_calls"))+") | "+fmtv(ix(m, "span_seconds"), " s")+" | "+
				fmtv(ix(m, "output_tokens"), "")+" | "+cell(ix(a, "priority_rationale"), 0)+" |")
		}
		lines = append(lines, "", "Default order: as prioritized by the extraction pass using task impact and supported cost. Alternative rankings:", "",
			rank(asks, "span_seconds", "Time span"), rank(asks, "output_tokens", "Output tokens"),
			rank(asks, "tool_calls", "Tool calls"), rank(asks, "failed_tool_calls", "Failed calls"), "")
		gates := util.List(asksData["gates"])
		gateLine := fmt.Sprintf("- **Human intervention**: %d gate(s) recorded", len(gates))
		if len(gates) > 0 {
			var triggers []string
			for _, g := range gates {
				triggers = append(triggers, pyfmt.Str(ix(g, "trigger")))
			}
			gateLine += ": " + strings.Join(triggers, "; ")
		}
		lines = append(lines, gateLine, "", "## Detail", "")
		for _, a := range asks {
			m := ix(a, "measured")
			version := pyfmt.Str(util.Or(ix(product, "version"), "unknown"))
			evidenceLine := "- **Evidence:** events " + orStr(join(a["event_refs"], ", "), "none") + "; journey anchors " + orStr(join(a["journey_anchors"], ", "), "none")
			if util.Truthy(a["invalid_refs"]) {
				evidenceLine += "; invalid refs dropped: " + join(ix(a, "invalid_refs"), ", ")
			}
			cost := "- **Measured cost:** " + pyfmt.Str(ix(m, "tool_calls")) + " tool call(s), " + pyfmt.Str(ix(m, "failed_tool_calls")) + " failed, tool time " +
				fmtv(ix(m, "tool_seconds"), " s") + ", span " + fmtv(ix(m, "span_seconds"), " s") + ", output tokens " + fmtv(ix(m, "output_tokens"), "")
			if util.Truthy(rec(m)["shared_events"]) {
				cost += "; shared events: " + join(ix(m, "shared_events"), ", ")
			}
			cost += ". Basis: " + pyfmt.Str(ix(m, "basis")) + "."
			modeled := "not modeled"
			if util.Truthy(a["modeled_saving"]) {
				s := ix(a, "modeled_saving")
				modeled = pyfmt.Str(ix(s, "claim")) + " (comparator: " + pyfmt.Str(ix(s, "comparator")) + "; assumption: " +
					pyfmt.Str(ix(s, "assumption")) + "; uncertainty: " + pyfmt.Str(ix(s, "uncertainty")) + ")"
			}
			lines = append(lines, "### "+pyfmt.Str(ix(a, "id"))+": "+pyfmt.Str(ix(a, "title")), "",
				"- **Requested behavior:** "+pyfmt.Str(ix(a, "requested_behavior")),
				"- **Status:** "+pyfmt.Str(ix(a, "evidence_status"))+"; product version "+version,
				"- **How observed:** "+pyfmt.Str(ix(a, "how_observed")),
				"- **Consequence:** "+pyfmt.Str(ix(a, "consequence")),
				evidenceLine, cost,
				"- **Modeled value:** "+modeled,
				"- **Workaround:** "+pyfmt.Str(util.Or(a["workaround"], "none recorded")),
				"- **Priority:** "+pyfmt.Str(ix(a, "priority_rationale")),
				"- **Verification:** "+pyfmt.Str(ix(a, "verification")), "")
		}
	}
	if strengths := util.List(asksData["strengths"]); len(strengths) > 0 {
		lines = append(lines, "## Strengths observed", "")
		for _, s := range strengths {
			lines = append(lines, "- **"+pyfmt.Str(ix(s, "title"))+"**: "+pyfmt.Str(ix(s, "how_observed"))+" ("+orStr(join(util.Get(s, "event_refs"), ", "), "no anchor")+")")
		}
		lines = append(lines, "")
	}
	if gates := util.List(asksData["gates"]); len(gates) > 0 {
		lines = append(lines, "## Gates", "")
		for _, g := range gates {
			lines = append(lines, "- "+pyfmt.Str(ix(g, "trigger"))+" ; agent: "+pyfmt.Str(ix(g, "agent_action"))+" ; resolved: "+
				pyfmt.Str(ix(g, "resolved"))+" ("+join(util.Get(g, "event_refs"), ", ")+")")
		}
		lines = append(lines, "")
	}
	if errata := util.List(asksData["journey_errata"]); len(errata) > 0 {
		lines = append(lines, "## Journey corrections from the evidence check", "")
		for _, e := range errata {
			lines = append(lines, "- Journey said: "+pyfmt.Str(ix(e, "journey_claim"))+" ; evidence: "+pyfmt.Str(ix(e, "evidence"))+
				" ("+join(util.Get(e, "event_refs"), ", ")+")")
		}
		lines = append(lines, "")
	}
	lines = append(lines, ConfigurationMarkdown(run)...)
	evidence := ix(run, "evidence")
	lines = append(lines, "## Method and limits", "",
		"- Journey provenance: "+pyfmt.Str(run["journey_provenance"]),
		"- Extraction: "+status+"; fresh reporter session ("+pyfmt.Str(rec(getd(asksData, "extractor", M{}))["model_ids"])+
			"), structured output validated against schema; event references validated against the run's events.",
		"- Telemetry coverage: usage "+pyfmt.Str(ix(evidence, "usage_coverage"))+", tool calls "+pyfmt.Str(ix(evidence, "tool_call_coverage"))+
			", timestamps "+pyfmt.Str(ix(evidence, "timestamp_coverage"))+".",
		"- Limitations:")
	for _, l := range util.List(run["limitations"]) {
		lines = append(lines, "  - "+ProfileMD(l))
	}
	return strings.Join(lines, "\n") + "\n", nil
}

func orStr(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

// ---------------------------------------------------------------- run report

func readText(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return "", nil
		}
		return "", err
	}
	return string(data), nil
}

// refreshVerdict gives a saved run the verdict that verify.json and the
// worker's end have now; it reports whether the run said something else. The
// checks can run again without the pages (`--stages verify`), and an older ajx
// saved "succeeded" for a worker that did not end well.
func refreshVerdict(runDir string, run, verify, state M) bool {
	before := []any{run["task_outcome_verified"], run["verification_scope"], util.List(run["checks_with_auth_errors"])}
	if len(verify) == 0 || util.Truthy(run["example"]) { // the example report counts "fictional checks"
		run["task_outcome_verified"] = envcheck.TaskOutcome(before[0], state)
		if run["task_outcome_verified"] == before[0] {
			return false
		}
		why := envcheck.WorkerProblem(state)
		if envcheck.WasCut(state) {
			why = spec.NameOutputOf(filepath.Dir(filepath.Dir(runDir)), envcheck.CheckCut)
		}
		run["verification_scope"] = why + "; " + pyfmt.Str(run["verification_scope"])
		return true
	}
	run["task_outcome_verified"] = envcheck.TaskOutcome(verify["outcome"], state)
	run["verification_scope"] = spec.NameOutputOf(filepath.Dir(filepath.Dir(runDir)), verificationScope(verify, state))
	delete(run, "checks_with_auth_errors")
	delete(run, "checks_without_program")
	delete(run, "check_notes")
	if names := checksWithoutProgram(verify, state); len(names) > 0 {
		run["checks_without_program"] = names
	}
	if notes := util.List(verify["check_notes"]); len(notes) > 0 && !envcheck.WasCut(state) {
		run["check_notes"] = notes
	}
	names := authErrorChecks(verify, state)
	if len(names) > 0 {
		run["checks_with_auth_errors"] = names
	}
	limitations, now := []any{}, verifyLimitation(verify, state)
	for _, l := range util.List(run["limitations"]) {
		if text := util.S(l); !strings.HasPrefix(text, "verify: ") || !strings.HasSuffix(text, verifyLimitationEnd) {
			limitations = append(limitations, l)
		} else if now != "" { // in its old place
			limitations, now = append(limitations, now), ""
		}
	}
	if now != "" {
		limitations = append(limitations, now)
	}
	run["limitations"] = limitations
	return !pyfmt.Equal(before, []any{run["task_outcome_verified"], run["verification_scope"], names})
}

// noteOlderWorker: a report does not call an attempt clean beside a worker of
// an older ajx that may still run, and takes that back once a person said
// that it has ended.
func noteOlderWorker(run, state M, runDir string) {
	if util.NoteOlderWorker(state, runDir, false) != "" {
		run["teardown"] = M{"status": rec(state["teardown"])["status"], "older_worker": true}
	} else if util.Get(run, "teardown", "older_worker") == true {
		run["teardown"] = TeardownRecord(state, M{"teardown": true})
	}
}

// RefreshOutcome renders the pages of a run again when they show another
// verdict than verify.json: the matrix links to them and an export copies
// them. Any other run is left as it is.
func RefreshOutcome(runDir string) (err error) {
	defer pyfmt.Recover(&err)
	run, readErr := util.ReadMapStrict(filepath.Join(runDir, "run.json"))
	if readErr != nil || len(run) == 0 ||
		!refreshVerdict(runDir, run, util.ReadMap(filepath.Join(runDir, "verify.json")), util.ReadMap(filepath.Join(runDir, "state.json"))) {
		return nil // a file that cannot be read is named by its own reader
	}
	if err := RunReport(runDir, util.S(run["changed_since_this_run"])); err != nil {
		return fmt.Errorf("the pages of this run show another verdict than its checks, and could not be rendered again: %w", err)
	}
	return nil
}

// AsOnDisk names the pages of a run that are not as ajx wrote them, and what they do not say for that reason: an export copies them all as
// they are. "": none. With another verdict on them than the checks have now they cannot be handed on: that is the error.
func AsOnDisk(runDir, changed string) (string, error) {
	var names []string
	missing := false // then the export says so itself
	for _, name := range []string{"report.html", "pretty-journey.html", "asks.md"} {
		_, err := os.Lstat(filepath.Join(runDir, name))
		missing = missing || err != nil
		if edited, _ := util.EditedPage(filepath.Join(runDir, name)); edited || !util.PageMarked(filepath.Join(runDir, name)) {
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		return "", nil
	}
	why := strings.Join(names, ", ") + ": changed after ajx wrote it, or written by an older ajx"
	said := why + ". So the pages were copied as they are in " + runDir + ", and not made anew"
	run := util.ReadMap(filepath.Join(runDir, "run.json"))
	if util.S(run["changed_since_this_run"]) != changed {
		said += ". They do not say what changed in the trial since"
	}
	shown := run["task_outcome_verified"]
	if missing || !refreshVerdict(runDir, run, util.ReadMap(filepath.Join(runDir, "verify.json")), util.ReadMap(filepath.Join(runDir, "state.json"))) && shown != nil || run["task_outcome_verified"] == nil {
		return said, nil
	} else if pyfmt.Equal(run["task_outcome_verified"], shown) {
		return said + ". The checks have other results now than these pages can show", nil
	}
	verdict := "an older verdict (" + pyfmt.Str(shown) + ")"
	if shown == nil {
		verdict = "a verdict that is not on record in run.json"
	}
	return "", fmt.Errorf("the pages in %s show %s, and the checks say %s now. Nothing was written. ajx did not make them anew by itself, for they are not as it wrote them (%s), and "+
		"what you took out could be in them again. %s makes those of this attempt anew, without a model call, and keeps yours beside them. Look at the new ones, then export", runDir, verdict, pyfmt.Str(run["task_outcome_verified"]), why,
		spec.NameOutputOf(filepath.Dir(filepath.Dir(runDir)), "`ajx run <trial> --runs "+filepath.Base(runDir)+" --stages render --no-synthesis`"))
}

// RunReport renders asks.md, report.html and pretty-journey.html for a run
// and refreshes run.json's profile records, artifacts and review status.
// changedSince names files that changed after the run (spec.InputList).
func RunReport(runDir string, changedSince ...string) (err error) {
	defer pyfmt.Recover(&err)
	sc := pyfmt.NewScope()
	defer sc.Close()
	run, err := readMap(sc, filepath.Join(runDir, "run.json"), M{})
	if err != nil {
		return err
	}
	asksData, err := readMap(sc, filepath.Join(runDir, "asks.json"), M{"asks": []any{}})
	if err != nil {
		return err
	}
	tel, err := readMap(sc, filepath.Join(runDir, "telemetry.execute.json"), M{"events": []any{}})
	if err != nil {
		return err
	}
	meas, err := readMap(sc, filepath.Join(runDir, "measurements.json"), M{})
	if err != nil {
		return err
	}
	state, err := readMap(sc, filepath.Join(runDir, "state.json"), M{})
	if err != nil {
		return err
	}
	verify, err := readMap(sc, filepath.Join(runDir, "verify.json"), M{})
	if err != nil {
		return err
	}
	refreshVerdict(runDir, run, verify, state)
	noteOlderWorker(run, state, runDir)
	profiles, err := profileRecords(sc, runDir, state, nil, run)
	if err != nil {
		return err
	}
	for k, v := range profiles {
		run[k] = v
	}
	if err := declare(run, runDir, tel); err != nil {
		return err
	}
	delete(run, "changed_since_this_run")
	if text := strings.Join(changedSince, ""); text != "" {
		run["changed_since_this_run"] = text
	}
	artifacts, ok := run["artifacts"].(M)
	if !ok {
		if _, present := run["artifacts"]; present {
			return pyfmt.Errorf("AttributeError", "'%s' object has no attribute 'pop'", pyfmt.TypeOf(run["artifacts"]))
		}
		artifacts = M{}
		run["artifacts"] = artifacts
	}
	delete(artifacts, "environment")
	delete(artifacts, "agent_configuration")
	for k, v := range ProfileArtifacts(runDir) {
		artifacts[k] = v
	}
	md, err := AsksMarkdown(run, asksData, tel)
	if err != nil {
		return err
	}
	if err := util.WritePage(filepath.Join(runDir, "asks.md"), spec.NameOutputOf(filepath.Dir(filepath.Dir(runDir)), md)); err != nil {
		return err
	}
	review, err := reviewStatus(sc, runDir, M{"journey_provenance": run["journey_provenance"]})
	if err != nil {
		return err
	}
	run["review_status"] = review
	artifacts["pretty_journey"] = "pretty-journey.html"
	journey, err := readText(filepath.Join(runDir, "journey.md"))
	if err != nil {
		return err
	}
	digest, err := readText(filepath.Join(runDir, "digest.md"))
	if err != nil {
		return err
	}
	if fresh := evidence.WithVerification(digest, verify, state); fresh != digest && !util.Truthy(run["example"]) {
		digest = fresh
		path := filepath.Join(runDir, "digest.md")
		if sums := util.List(util.MapOr(state["pages"])["digest.md"]); !spec.VerdictKnown(path, sums) { // words elsewhere in it stay where they are
			if err := util.KeepPage(path, util.OrStr(spec.WhyKept(path, state["pages"]), "was changed after ajx wrote it")); err != nil {
				return err
			}
		}
		if err := util.WriteFile(path, []byte(digest), 0o644); err != nil {
			return err
		}
	}
	digestAt := filepath.Join(runDir, "digest.md")
	if sums := spec.PageSums(digestAt); len(sums) > 2 && !util.Truthy(run["example"]) && spec.VerdictKnown(digestAt, util.List(util.MapOr(state["pages"])["digest.md"])) {
		run["digest_checks"] = sums[2]
	}
	summary := rec(meas["task_summary"])
	agent, product := rec(run["agent"]), rec(run["product"])
	subtitle := pyfmt.Str(util.Or(product["version"], "Unknown product version")) + " / " + pyfmt.Str(agent["harness_name"]) + " / " +
		pyfmt.Str(util.Or(agent["model_id"], agent["model_requested"], "default model")) + " / " + pyfmt.Str(run["run_id"])
	example := util.Truthy(run["example"])
	body := reportui.RunBody(run, asksData, summary, digest, journey != "")
	page := reportui.Page(pyfmt.Str(product["name"])+": product asks", body, subtitle, "report", example)
	if err := util.WritePage(filepath.Join(runDir, "report.html"), page); err != nil {
		return err
	}
	body = reportui.JourneyBody(run, asksData, tel, summary, journey)
	page = reportui.Page(pyfmt.Str(product["name"])+": agent journey", body, subtitle, "journey", example)
	if err := util.WritePage(filepath.Join(runDir, "pretty-journey.html"), page); err != nil {
		return err
	}
	// last: RefreshOutcome reads here whether the pages still need it
	return pyfmt.WriteJSON(filepath.Join(runDir, "run.json"), run)
}

// ---------------------------------------------------------------- matrix

// CleanupLeft is what an attempt that did not get to its end still owes
// (package runner sets it: it knows who is at work); "" for nothing.
var CleanupLeft = func(runDir string, state M) string { return "" }

func cellRow(sc *pyfmt.Scope, runDir string) (M, error) {
	run, err := readMap(sc, filepath.Join(runDir, "run.json"), M{})
	if err != nil {
		return nil, err
	}
	meas, err := readMap(sc, filepath.Join(runDir, "measurements.json"), M{})
	if err != nil {
		return nil, err
	}
	asks, err := readMap(sc, filepath.Join(runDir, "asks.json"), M{"asks": []any{}})
	if err != nil {
		return nil, err
	}
	state, err := readMap(sc, filepath.Join(runDir, "state.json"), M{"stages": M{}})
	if err != nil {
		return nil, err
	}
	noteOlderWorker(run, state, runDir)
	verify, err := readMap(sc, filepath.Join(runDir, "verify.json"), M{})
	if err != nil {
		return nil, err
	}
	s := rec(getd(meas, "task_summary", M{}))
	hr := rec(s["harness_reported"])
	agent := rec(getd(run, "agent", M{}))
	register := util.List(asks["asks"])
	defects := 0
	for _, a := range register {
		if pyfmt.Equal(util.Get(a, "evidence_status"), "verified_defect") {
			defects++
		}
	}
	var provenance any
	jp := run["journey_provenance"]
	switch {
	case strings.HasPrefix(util.S(jp), "self"):
		provenance = "self"
	case pyfmt.Equal(jp, "unavailable"):
		provenance = "unavailable"
	case util.Truthy(jp):
		provenance = "reconstruction"
	}
	stagesRec := rec(getd(state, "stages", M{}))
	stages := M{}
	errs := []any{}
	keys, known := pyfmt.KnownKeys(stagesRec)
	if !known {
		keys = stageKeys(stagesRec)
	}
	for _, k := range keys {
		v := rec(stagesRec[k])
		stages[k] = v["status"]
		if pyfmt.Equal(v["status"], "error") {
			errs = append(errs, k+": "+pyfmt.Str(v["error"]))
		}
	}
	profiles, err := profileRecords(sc, runDir, state, nil, run)
	if err != nil {
		return nil, err
	}
	if register == nil {
		register = []any{}
	}
	// Without a register nobody knows what the run asked for: that is not 0 asks.
	counts := []any{int64(len(register)), int64(len(util.List(asks["gates"]))), int64(defects)}
	if len(register) == 0 && !pyfmt.Equal(asks["extraction_status"], "ok") {
		counts = []any{nil, nil, nil}
	}
	verified, workerProblem := envcheck.TaskOutcome(run["task_outcome_verified"], state), any(nil)
	if problem := envcheck.WorkerProblem(state); problem != "" && (verified == "worker_failed" || verified == "failed" || verified == "partial") {
		workerProblem = problem
	}
	authErrors := len(authErrorChecks(verify, state))
	var doubt any
	if text := envcheck.VerdictDoubt(verified, authErrors, verify, state); text != "" {
		doubt = text
	}
	cleanup := rec(util.Or(run["teardown"], M{}))
	teardown := cleanup["status"]
	if ended := rec(stagesRec["teardown"])["status"]; teardown == nil && (ended == "done" || ended == "interrupted") { // stopped before its run.json: its state has it
		cleanup = rec(state["teardown"])
		teardown = cleanup["status"]
	}
	var notConfirmed any
	if status := util.S(teardown); TeardownProblems[status] != "" {
		notConfirmed = teardownWords(status, cleanup)
	} else if text := CleanupLeft(runDir, state); text != "" {
		notConfirmed = text
	}
	noted := []any{}
	for _, note := range envcheck.CheckNotes(verify, state) {
		noted = append(noted, note)
	}
	row := M{
		"run_id": util.Or(run["run_id"], filepath.Base(runDir)), "dir": filepath.Base(runDir),
		"harness":         agent["harness_name"],
		"harness_version": stripPrefix(agent["harness_version"], agent["harness_name"]),
		"model_requested": agent["model_requested"], "model_id": agent["model_id"],
		"config": rec(getd(agent, "settings", M{}))["config"], "auth": rec(getd(run, "auth", M{}))["type"],
		"runner":          run["runner"],
		"product_version": rec(getd(run, "product", M{}))["version"],
		"declared":        shortText(pyfmt.Str(util.Or(run["task_outcome_declared"], "")), 160), "verified": verified, "verified_doubt": doubt, "worker_problem": workerProblem,
		"check_side":  envcheck.CheckSide(verify, state),
		"stop_reason": util.Or(run["task_stop_reason"], rec(state["execute"])["stop_reason"]), "elapsed_seconds": s["elapsed_seconds"],
		"tool_calls": s["tool_calls"], "tool_status": s["tool_status"], "failed_tool_calls": s["failed_tool_calls"],
		"retries": s["retries_after_error"], "output_tokens": s["output_tokens"], "usage_status": s["usage_status"],
		"cost_estimate_usd": hr["cost_estimate_usd"], "credits": hr["credits"],
		"asks": counts[0], "gates": counts[1],
		"ask_register":          register,
		"no_obstacles_observed": getd(asks, "no_obstacles_observed", false),
		"defects":               counts[2],
		"journey_provenance":    provenance,
		"extraction_status":     asks["extraction_status"],
		"review_status":         run["review_status"], "stages": stages,
		"errors":   errs,
		"teardown": teardown, "cleanup_not_confirmed": notConfirmed, "teardown_not_run": notRunCount(cleanup),
		"artifacts":          ProfileArtifacts(runDir),
		"attempts_at_once":   rec(state["execute"])["attempts_at_once"],
		"verify_auth_errors": int64(authErrors), "verify_without_program": int64(len(checksWithoutProgram(verify, state))),
		"check_notes": noted,
		"limitations": int64(len(util.List(run["limitations"]))),
	}
	for k, v := range profiles {
		row[k] = v
	}
	return row, nil
}

// asksMD is the "Asks (defects)" and "Gates" cells of a run in matrix.md.
func asksMD(r M) string {
	if r["asks"] == nil {
		return "no register | not known"
	}
	return pyfmt.Str(r["asks"]) + " (" + pyfmt.Str(r["defects"]) + ") | " + pyfmt.Str(r["gates"])
}

func variance(rows []M, key string) any {
	var vals []any
	for _, r := range rows {
		if key == "output_tokens" && !pyfmt.Equal(r["usage_status"], "complete") {
			continue // partial subtotals are not totals; only reconciled counts aggregate
		}
		if r[key] != nil {
			vals = append(vals, r[key])
		}
	}
	if len(vals) == 0 {
		return nil
	}
	sorted := append([]any{}, vals...)
	sort.SliceStable(sorted, func(i, j int) bool {
		a, _ := pyfmt.Number(sorted[i])
		b, _ := pyfmt.Number(sorted[j])
		return a < b
	})
	n := len(sorted)
	var median any
	if n%2 == 1 {
		median = sorted[n/2]
	} else {
		a, _ := pyfmt.Number(sorted[n/2-1])
		b, _ := pyfmt.Number(sorted[n/2])
		median = (a + b) / 2
	}
	lo, hi := vals[0], vals[0]
	for _, x := range vals[1:] {
		f, _ := pyfmt.Number(x)
		l, _ := pyfmt.Number(lo)
		h, _ := pyfmt.Number(hi)
		if f < l {
			lo = x
		}
		if f > h {
			hi = x
		}
	}
	return M{"n": int64(n), "min": lo, "median": median, "max": hi}
}

// profileVariants retains differing manifests within repetitions, including missing evidence.
func profileVariants(rows []M, key string) []any {
	seen := map[string]bool{}
	out := []any{}
	for _, r := range rows {
		k := pyfmt.Dumps(r[key], pyfmt.DumpOpts{ASCII: true})
		if !seen[k] {
			seen[k] = true
			out = append(out, r[key])
		}
	}
	return out
}

func sortedSet(items []string) []any {
	out := []any{}
	for _, s := range util.Uniq(items) {
		out = append(out, s)
	}
	return out
}

func listRuns(sp M, out string) ([]string, error) {
	ids, err := spec.AttemptsIn(out, sp)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var dirs []string
	for _, id := range ids {
		p := filepath.Join(out, "runs", id)
		if _, err := os.Stat(filepath.Join(p, "state.json")); err == nil {
			dirs = append(dirs, p)
		}
	}
	sort.SliceStable(dirs, func(i, j int) bool {
		ci, ri := runSortKey(filepath.Base(dirs[i]))
		cj, rj := runSortKey(filepath.Base(dirs[j]))
		if ci != cj {
			return ci < cj
		}
		return ri < rj
	})
	return dirs, nil
}

// MatrixOpts are MatrixReport's optional arguments.
type MatrixOpts struct {
	Synthesize   bool
	Fresh        bool            // make a new synthesis even when the kept one is current
	KeptOnly     bool            // show the kept synthesis when it is current; never call the model
	Log          func(string)    // nil = print to stdout
	Ctx          context.Context // cancels the synthesis reporter call
	ChangedSince string          // files that changed after the attempts were made (spec.InputList)
}

// NotReported says which run a failed report is about: the error itself may be no more than the name of a key.
func NotReported(runDir string, err error) error {
	return fmt.Errorf("run %s could not be reported: %w (its saved files are in %s)", filepath.Base(runDir), err, runDir)
}

// MatrixReport writes matrix.json, matrix.md and index.html for the trial.
func MatrixReport(sp M, o MatrixOpts) error {
	_, err := MatrixData(sp, o)
	return err
}

// MatrixData is MatrixReport returning the matrix record it wrote.
func MatrixData(sp M, o MatrixOpts) (matrix M, err error) {
	defer pyfmt.Recover(&err)
	sc := pyfmt.NewScope()
	defer sc.Close()
	log := o.Log
	if log == nil {
		log = func(s string) { fmt.Println(s) }
	}
	goCtx := o.Ctx
	if goCtx == nil {
		goCtx = context.Background()
	}
	ix := pyfmt.Index
	trial := ix(sp, "trial")
	out := pyfmt.Str(ix(trial, "output_dir"))
	unlock, err := LockReport(goCtx, out, log)
	if err != nil {
		return nil, err
	}
	defer unlock()
	if found := foreignReports(out); len(found) > 0 {
		return nil, &ForeignError{found}
	}
	runsDir := filepath.Join(out, "runs")
	dirs, err := listRuns(sp, out)
	if err != nil {
		return nil, err
	}
	var rows []M
	for _, d := range dirs {
		if err := RefreshOutcome(d); err != nil {
			log(filepath.Base(d) + ": " + err.Error())
		}
		row, err := cellRow(sc, d)
		if err != nil {
			return nil, NotReported(d, err)
		}
		rows = append(rows, row)
	}
	plan, err := readMap(sc, filepath.Join(out, "matrix-plan.json"), M{})
	if err != nil {
		return nil, err
	}
	var cellOrder []string
	byCell := map[string][]M{}
	for _, r := range rows {
		id := pyfmt.Str(r["run_id"])
		if i := strings.LastIndex(id, "-r"); i >= 0 {
			id = id[:i]
		}
		if _, ok := byCell[id]; !ok {
			cellOrder = append(cellOrder, id)
		}
		byCell[id] = append(byCell[id], r)
	}
	var cells []M
	for _, cid := range cellOrder {
		cr := byCell[cid]
		var models, verified, doubts []any
		var ids []string
		for _, r := range cr {
			if util.Truthy(r["model_id"]) {
				ids = append(ids, pyfmt.Str(r["model_id"]))
			}
			verified, doubts = append(verified, r["verified"]), append(doubts, r["verified_doubt"])
		}
		models = sortedSet(ids)
		cells = append(cells, M{"cell": cid, "runs": int64(len(cr)), "harness": cr[0]["harness"], "model_requested": cr[0]["model_requested"],
			"model_ids": models, "config": cr[0]["config"],
			"execution_environments": profileVariants(cr, "execution_environment"),
			"agent_configurations":   profileVariants(cr, "agent_configuration"),
			"verified":               verified,
			"verified_doubts":        doubts,
			"elapsed_seconds":        variance(cr, "elapsed_seconds"), "tool_calls": variance(cr, "tool_calls"),
			"failed_tool_calls": variance(cr, "failed_tool_calls"), "output_tokens": variance(cr, "output_tokens"),
			"asks": variance(cr, "asks")})
	}
	var productVersions, harnessVersions, envProfiles, envBackends, agentProfiles []string
	for _, r := range rows {
		productVersions = append(productVersions, reportui.Plain(r["product_version"]))
		harnessVersions = append(harnessVersions, reportui.Plain(r["harness"])+" "+reportui.Plain(r["harness_version"]))
		values := reportui.ConfigurationValues(r)
		envProfiles = append(envProfiles, values[0][1])
		envBackends = append(envBackends, values[1][1])
		agentProfiles = append(agentProfiles, values[2][1])
	}
	atOnce, comparable := reportui.AtOnce(rows)
	consistency := M{
		"prompt_sha256":                ix(ix(sp, "task"), "prompt_sha256"),
		"product_versions":             sortedSet(productVersions),
		"harness_versions":             sortedSet(harnessVersions),
		"environment_profiles":         sortedSet(envProfiles),
		"environment_backends":         sortedSet(envBackends),
		"agent_configuration_profiles": sortedSet(agentProfiles),
		"wall_clock_comparable":        comparable,
		"attempts_at_once":             atOnce,
		"configuration_note": "Compare resolved environments, capabilities, extension modes, content hashes, and states. " +
			"A shared profile name does not establish identical configuration. Enabled extensions do not prove use; " +
			"missing telemetry remains unknown. Configuration differences do not establish a measured improvement.",
		"token_note": "output tokens use each model's tokenizer; compare across models as resource usage, not reasoning; " +
			"per-cell token variance includes only runs with complete (reconciled) usage",
		"cost_note": "cost_estimate_usd (Claude Code) and credits (Kiro) are harness estimates in different units; never summed or sorted across harnesses",
	}
	if o.ChangedSince != "" {
		consistency["changed_since_these_runs"] = o.ChangedSince
	}
	agents := map[string]int{}
	for _, r := range rows {
		agents[pyfmt.Str(r["harness"])]++
	}
	if slices.ContainsFunc(rows, func(r M) bool {
		return util.VersionInPart(util.S(r["harness_version"])) && agents[pyfmt.Str(r["harness"])] > 1
	}) {
		consistency["harness_versions_note"] = "For some run only a part of the harness version is on record, as ajx holds back what could be a key or password. " +
			"ajx cannot tell whether runs with the same number, or one without a number, had the same version."
	}
	sharing := 0
	for _, c := range util.Maps(sp["cells"]) {
		if spec.SharesHome(sp, c) {
			sharing += len(byCell[pyfmt.Str(c["id"])])
		}
	}
	if sharing > 1 {
		consistency["shared_home"] = spec.SharedHomeResult
	}
	var clusters []M
	clustersSet := false
	if o.Synthesize && (len(rows) > 1 || o.Fresh) {
		c, err := synthesize(goCtx, sp, out, rows, o, log)
		if err != nil {
			if util.Interrupted(err) {
				return nil, err
			}
			log("synthesis skipped: " + util.Hide(err.Error()))
		} else if c != nil {
			clusters, clustersSet = c, true
		}
	}
	trialRec := M{}
	for _, k := range []string{"id", "product", "repetitions", "parallel", "order_seed"} {
		trialRec[k] = ix(trial, k)
	}
	var clustersVal any
	if clustersSet {
		cl := make([]any, len(clusters))
		for i, c := range clusters {
			cl[i] = c
		}
		clustersVal = cl
	}
	rowsAny := make([]any, len(rows))
	for i, r := range rows {
		rowsAny[i] = r
	}
	cellsAny := make([]any, len(cells))
	for i, c := range cells {
		cellsAny[i] = c
	}
	matrix = M{"schema_version": int64(1), "trial": trialRec, "plan": plan, "consistency": consistency,
		"runs": rowsAny, "cells": cellsAny, "clusters": clustersVal, "generated_at": util.Now()}
	// Asked again: the reporter call takes a while, and another step may have written here meanwhile.
	if found := foreignPages(out); len(found) > 0 {
		return nil, &ForeignError{found}
	}
	if note, err := util.OwnOutput(out); err != nil { // `ajx report` before the first run makes the folder
		return nil, err
	} else if note != "" {
		log(note)
	}
	if err := pyfmt.WriteJSON(filepath.Join(out, "matrix.json"), matrix); err != nil {
		return nil, err
	}

	wall := "; attempts at once: " + ProfileMD(atOnce)
	if comparable == false {
		wall += " (**concurrent runs: wall clock not comparable**)"
	} else if comparable == nil && reportui.Timed(rows) > 1 {
		wall += " (**wall clock may not be comparable**)"
	}
	md := []string{"# AJX matrix: " + pyfmt.Str(ix(trial, "product")) + " / " + pyfmt.Str(ix(trial, "id")), "",
		"Task prompt sha256 `" + util.Clip(pyfmt.Str(consistency["prompt_sha256"]), 16) + "…`; " +
			fmt.Sprintf("%d run(s) across %d cell(s); ", len(rows), len(cells)) +
			"order seed " + pyfmt.Str(ix(trial, "order_seed")) + wall + ".", "",
	}
	if strings.HasPrefix(o.ChangedSince, spec.NotKnown) {
		md = append(md, "**"+ProfileMD(o.ChangedSince)+"**", "")
	} else if o.ChangedSince != "" {
		md = append(md, "**"+reportui.ChangedSince+"** "+ProfileMD(o.ChangedSince)+". "+reportui.ChangedSinceHelp, "")
	}
	if note := consistency["shared_home"]; note != nil {
		md = append(md, "**Same home folder.** "+util.S(note), "")
	}
	md = append(md,
		"## Runs", "",
		"| Run | Harness | Model (observed) | Config | Environment / backend | Agent profile / skills / plugins / hooks (declared) | Environment cleanup | Verified | Declared (excerpt) | Stop | Wall clock | Tool calls | Failed | Retries | Output tokens | Asks (defects) | Gates | Journey | Report |",
		"|"+strings.Repeat("---|", 19))
	for _, r := range rows {
		var profiles []string
		for _, v := range reportui.ConfigurationValues(r) {
			profiles = append(profiles, v[1])
		}
		md = append(md, "| "+cell(r["run_id"], 0)+" | "+cell(r["harness"], 0)+" "+cell(r["harness_version"], 0)+" | "+
			cell(util.Or(r["model_id"], r["model_requested"], "default"), 0)+" | "+pyfmt.Str(r["config"])+" | "+
			ProfileMD(strings.Join(profiles[:2], " / "))+" | "+ProfileMD(strings.Join(profiles[2:6], " / "))+" | "+ProfileMD(profiles[6])+" | "+
			"**"+pyfmt.Str(r["verified"])+"**"+besideVerdict(r["verified_doubt"])+besideVerdict(r["check_side"])+" | "+cell(r["declared"], 90)+" | "+pyfmt.Str(r["stop_reason"])+" | "+mm(r["elapsed_seconds"])+" | "+
			fmtv(r["tool_calls"], "")+" ("+pyfmt.Str(r["tool_status"])+") | "+fmtv(r["failed_tool_calls"], "")+" | "+fmtv(r["retries"], "")+" | "+
			fmtv(r["output_tokens"], "")+" ("+pyfmt.Str(r["usage_status"])+") | "+
			asksMD(r)+" | "+pyfmt.Str(util.Or(r["journey_provenance"], "missing"))+
			" | [report](runs/"+pyfmt.Quote(util.S(r["dir"]), "")+"/report.html) |")
	}
	anyErrors := false
	for _, r := range rows {
		if util.Truthy(r["errors"]) {
			anyErrors = true
		}
	}
	if anyErrors {
		md = append(md, "", "Stage errors:", "")
		for _, r := range rows {
			if util.Truthy(r["errors"]) {
				md = append(md, "- "+pyfmt.Str(r["run_id"])+": "+join(r["errors"], "; "))
			}
		}
	}
	var unread []string
	for _, r := range rows {
		if r["asks"] == nil {
			unread = append(unread, pyfmt.Str(r["run_id"]))
		}
	}
	if len(unread) > 0 {
		md = append(md, "", "No register of asks (what these runs asked for is not known; that is not the same as no asks):", "")
		for _, r := range rows {
			if r["asks"] == nil {
				md = append(md, "- "+ProfileMD(r["run_id"])+": "+ProfileMD(util.Or(r["extraction_status"], "asks.json is missing or does not say that the reporter wrote it")))
			}
		}
	}
	var cleanupRows []M
	for _, r := range rows {
		if r["cleanup_not_confirmed"] != nil {
			cleanupRows = append(cleanupRows, r)
		}
	}
	if len(cleanupRows) > 0 {
		md = append(md, "", "Cleanup not confirmed (resources the task created may still exist; see each run's teardown.json, and `ajx status` for what is left now):", "")
		for _, r := range cleanupRows {
			md = append(md, "- "+pyfmt.Str(r["run_id"])+": "+ProfileMD(r["cleanup_not_confirmed"]))
		}
	}
	var envCleanup []M
	for _, r := range rows {
		if reportui.CleanupProblem(r["environment_cleanup"]) {
			envCleanup = append(envCleanup, r)
		}
	}
	if len(envCleanup) > 0 {
		md = append(md, "", "Environment cleanup not confirmed (owned resources may still exist; see each run's run.json):", "")
		for _, r := range envCleanup {
			md = append(md, "- "+ProfileMD(r["run_id"])+": "+ProfileMD(reportui.CleanupStatus(r["environment_cleanup"])))
		}
	}
	var creds []M
	for _, r := range rows {
		if util.Truthy(r["verify_auth_errors"]) {
			creds = append(creds, r)
		}
	}
	if len(creds) > 0 {
		md = append(md, "", "Verify checks that hit credential errors (their result reflects ajx's credentials, not the agent's work):", "")
		for _, r := range creds {
			md = append(md, "- "+pyfmt.Str(r["run_id"])+": "+pyfmt.Str(r["verify_auth_errors"])+" check(s); see verify.json")
		}
	}
	var dead, late []M
	for _, r := range rows {
		if util.Truthy(r["worker_problem"]) && r["verified"] == "worker_failed" {
			dead = append(dead, r)
		} else if util.Truthy(r["worker_problem"]) {
			late = append(late, r)
		}
	}
	if len(dead) > 0 {
		md = append(md, "", "Not verified (the checks passed, but they do not show that the worker did the task):", "")
		for _, r := range dead {
			md = append(md, "- "+pyfmt.Str(r["run_id"])+": "+pyfmt.Str(r["worker_problem"]))
		}
	}
	if len(late) > 0 {
		md = append(md, "", "Failed checks after a worker that did not end well (they judged only what it left behind):", "")
		for _, r := range late {
			md = append(md, "- "+pyfmt.Str(r["run_id"])+": "+pyfmt.Str(r["worker_problem"]))
		}
	}
	if repetitions(ix(trial, "repetitions")) > 1 {
		md = append(md, "", "## Per-cell variance (min / median / max)", "",
			"| Cell | Runs | Verified outcomes | Wall clock s | Tool calls | Failed | Output tokens | Asks |", "|---|---|---|---|---|---|---|---|")
		v := func(x, runs any) string {
			m, ok := x.(M)
			if !ok || len(m) == 0 {
				return "n/a"
			}
			text := fmtv(m["min"], "") + " / " + fmtv(m["median"], "") + " / " + fmtv(m["max"], "")
			if m["n"] != runs {
				text += " (" + pyfmt.Str(m["n"]) + " of " + pyfmt.Str(runs) + " runs)"
			}
			return text
		}
		for _, c := range cells {
			var outcomes []any
			for i, outcome := range util.List(c["verified"]) {
				outcomes = append(outcomes, pyfmt.Str(outcome)+besideVerdict(util.List(c["verified_doubts"])[i]))
			}
			md = append(md, "| "+pyfmt.Str(c["cell"])+" | "+pyfmt.Str(c["runs"])+" | "+join(outcomes, ", ")+" | "+v(c["elapsed_seconds"], c["runs"])+" | "+
				v(c["tool_calls"], c["runs"])+" | "+v(c["failed_tool_calls"], c["runs"])+" | "+v(c["output_tokens"], c["runs"])+" | "+v(c["asks"], c["runs"])+" |")
		}
	}
	md = append(md, "", "## Configuration evidence", "")
	for _, r := range rows {
		prefix := "runs/" + pyfmt.Quote(util.S(r["dir"]), "") + "/"
		md = append(md, "### "+ProfileMD(r["run_id"]), "",
			"Capability coverage: "+ProfileMD(reportui.ProfileCoverage(r))+".",
			"Enabled extensions do not prove use; missing loaded/invoked telemetry remains unknown.", "")
		for _, note := range reportui.ProfileLimitations(r) {
			md = append(md, "- "+ProfileMD(note))
		}
		if states := reportui.ExtensionStateRows(rec(util.Or(r["agent_configuration"], M{}))); len(states) > 0 {
			md = append(md, "", "| "+strings.Join(reportui.ExtensionHeadings, " | ")+" |",
				"|"+strings.Repeat("---|", len(reportui.ExtensionHeadings)))
			for _, row := range states {
				c := make([]string, len(row))
				for i, x := range row {
					c[i] = ProfileMD(x)
				}
				md = append(md, "| "+strings.Join(c, " | ")+" |")
			}
		}
		md = append(md, "", "[Complete run evidence]("+prefix+"run.json)")
		artifacts := rec(r["artifacts"])
		for _, k := range []string{"environment", "agent_configuration"} {
			if f, ok := artifacts[k]; ok {
				md = append(md, "["+pyfmt.Str(f)+"]("+prefix+pyfmt.Str(f)+")")
			}
		}
		md = append(md, "")
	}
	md = append(md, "", "## Comparability", "")
	for _, k := range reportui.ConsistencyOrder(consistency) {
		md = append(md, "- "+k+": "+comparabilityMD(consistency[k]))
	}
	if len(clusters) > 0 {
		md = append(md, "", "## Asks across runs (clustered; clustering is inferred by the reporter model)", "")
		if len(unread) > 0 {
			md = append(md, "Counted over the runs that have a register of asks. No register: "+ProfileMD(strings.Join(unread, ", "))+".", "")
		}
		md = append(md, "| Cluster | Ask | Status | Observed in | Members |", "|---|---|---|---|---|")
		for _, c := range clusters {
			var members []string
			for _, m := range util.List(ix(c, "members")) {
				members = append(members, "["+pyfmt.Str(ix(m, "run_id"))+"/"+pyfmt.Str(ix(m, "ask_id"))+"](runs/"+pyfmt.Str(ix(m, "run_id"))+"/asks.md)")
			}
			md = append(md, "| "+pyfmt.Str(ix(c, "id"))+" | "+pyfmt.Str(ix(c, "title"))+" | "+pyfmt.Str(ix(c, "evidence_status"))+" | "+
				pyfmt.Str(ix(c, "observed_in"))+fmt.Sprintf("/%d runs | ", len(rows)-len(unread))+strings.Join(members, ", ")+" |")
		}
		md = append(md, "", "Representative observations:", "")
		for _, c := range clusters {
			obs := ix(c, "representative_observation")
			md = append(md, "- **"+pyfmt.Str(ix(c, "id"))+" "+pyfmt.Str(ix(c, "title"))+"** ("+pyfmt.Str(ix(obs, "run_id"))+"): "+pyfmt.Str(ix(obs, "text")))
		}
	} else {
		md = append(md, "", "## Asks per run", "")
		for _, r := range rows {
			a, err := readMap(sc, filepath.Join(runsDir, util.S(r["dir"]), "asks.json"), M{"asks": []any{}})
			if err != nil {
				return nil, err
			}
			var listing []string
			for _, x := range util.List(a["asks"]) {
				listing = append(listing, pyfmt.Str(ix(x, "id"))+" "+pyfmt.Str(ix(x, "title")))
			}
			tag := ""
			if !pyfmt.Equal(a["extraction_status"], "ok") {
				tag = " [extraction " + pyfmt.Str(getd(a, "extraction_status", "missing")) + "]"
			}
			if r["asks"] == nil {
				md = append(md, "- **"+pyfmt.Str(r["run_id"])+"**"+tag+": not known")
				continue
			}
			md = append(md, fmt.Sprintf("- **%s** (%d)%s: %s", pyfmt.Str(r["run_id"]), len(util.List(a["asks"])), tag, orStr(strings.Join(listing, "; "), "none")))
		}
	}
	mdText := strings.Join(md, "\n")
	if err := util.WritePage(filepath.Join(out, "matrix.md"), mdText+"\n"); err != nil {
		return nil, err
	}
	registers := map[string]M{}
	for _, r := range rows {
		a, err := readMap(sc, filepath.Join(runsDir, util.S(r["dir"]), "asks.json"), M{"asks": []any{}})
		if err != nil {
			return nil, err
		}
		registers[util.S(r["dir"])] = a
	}
	body := reportui.MatrixBody(sp, rows, cells, consistency, registers, mdText, clusters)
	page := reportui.Page(reportui.OverviewTitle(ix(trial, "product"), len(rows)), body,
		reportui.OverviewSubtitle(ix(trial, "id"), len(rows), len(cells)),
		"matrix", util.Truthy(rec(trial)["example"]))
	if err := util.WritePage(filepath.Join(out, "index.html"), page); err != nil {
		return nil, err
	}
	return matrix, nil
}

func besideVerdict(doubt any) string {
	if !util.Truthy(doubt) {
		return ""
	}
	return " (" + pyfmt.Str(doubt) + ")"
}

func repetitions(v any) int {
	if f, ok := util.Num(v); ok {
		return int(f)
	}
	n, _ := strconv.Atoi(strings.TrimSpace(util.S(v)))
	return n
}

// synthesize is the matrix's clustering step; tests replace it.
var synthesize = SynthesizeClusters

// SynthesizeClusters groups related asks across runs. It returns the synthesis
// an earlier report kept when nothing it was made from has changed; otherwise,
// or with Fresh, it asks the reporter (one model call) and keeps a good answer.
// With KeptOnly it never asks.
// It returns nil when fewer than two runs have asks to compare.
func SynthesizeClusters(goCtx context.Context, sp M, out string, rows []M, o MatrixOpts, log func(string)) (clusters []M, err error) {
	defer pyfmt.Recover(&err)
	fresh := o.Fresh
	var sc *pyfmt.Scope
	ix := pyfmt.Index
	var registers []string
	known := map[string]bool{}
	for _, r := range rows {
		a, err := readMap(sc, filepath.Join(out, "runs", util.S(r["dir"]), "asks.json"), M{"asks": []any{}})
		if err != nil {
			return nil, err
		}
		if !util.Truthy(a["asks"]) {
			continue
		}
		var lines []string
		for _, x := range util.List(ix(a, "asks")) {
			known[pyfmt.Repr(r["run_id"])+"\x00"+pyfmt.Repr(ix(x, "id"))] = true
			lines = append(lines, "- "+pyfmt.Str(ix(x, "id"))+": "+pyfmt.Str(ix(x, "title"))+" ["+pyfmt.Str(ix(x, "evidence_status"))+"] requested: "+
				pyfmt.Str(ix(x, "requested_behavior"))+" observed: "+util.Clip(pyfmt.Str(ix(x, "how_observed")), 400))
		}
		registers = append(registers, "## Run "+pyfmt.Str(r["run_id"])+" ("+pyfmt.Str(r["harness"])+" / "+
			pyfmt.Str(util.Or(r["model_id"], r["model_requested"]))+")\n\n"+strings.Join(lines, "\n"))
	}
	if len(registers) < 2 {
		if fresh {
			log("synthesis: fewer than two runs have asks, so there is nothing to group; no model call")
		}
		return nil, nil // clustering needs at least two registers to compare
	}
	schema, err := reporter.LoadSchema("clusters.schema.json")
	if err != nil {
		return nil, err
	}
	prompt, err := reporter.Prompt("synthesize.md", "product", pyfmt.Str(util.Get(sp, "trial", "product")),
		"registers", strings.Join(registers, "\n\n"))
	if err != nil {
		return nil, err
	}
	synDir := filepath.Join(out, "synthesis")
	path, inputs := filepath.Join(synDir, "clusters.json"), synthesisInputs(sp, prompt, schema)
	kept, isKept := keptClusters(path, inputs, schema, known)
	if isKept && !fresh {
		log("synthesis: nothing it was made from has changed; the kept one is used, no model call")
		return kept, nil
	}
	if o.KeptOnly {
		log("synthesis: not made, the named stages make no model call for it; `ajx report <trial>` makes it with one")
		return nil, nil
	}
	log("synthesis: one reporter model call to group the asks across runs")
	clusters, err = newClusters(goCtx, sp, synDir, path, inputs, prompt, schema, known, log)
	if err != nil && isKept && !util.Interrupted(err) {
		log("synthesis: the new call failed (" + util.Hide(err.Error()) + "); the kept one is used")
		return kept, nil
	}
	return clusters, err
}

// newClusters makes the reporter call and keeps its answer with the hash of its inputs.
func newClusters(goCtx context.Context, sp M, synDir, path, inputs, prompt string, schema M, known map[string]bool, log func(string)) ([]M, error) {
	st, err := os.Stat(path)
	own := util.OwnFolder{Ours: err == nil && st.Mode().IsRegular(), Top: filepath.Dir(synDir), Mode: 0o777, Siblings: true}
	if _, err := own.Make(synDir); err != nil {
		return nil, err
	}
	res, err := reporter.Call(goCtx, sp, synDir, "synthesize", prompt, schema)
	if err != nil {
		return nil, err
	}
	proc := rec(res["proc"])
	if util.Truthy(proc["is_error"]) {
		return nil, pyfmt.Errorf("ValueError", "reporter returned an invalid clustering response")
	}
	clusters, err := numberClusters(rec(res["structured"]), known)
	if err != nil {
		return nil, err
	}
	cl := make([]any, len(clusters))
	for i, c := range clusters {
		cl[i] = c
	}
	if Foreign(path, ownClusters) { // written there during the call
		log("synthesis: the new answer is shown but could not be kept: ajx did not write " + path)
	} else if err := pyfmt.WriteJSON(path, M{"clusters": cl, "reporter": proc, "inputs_sha256": inputs}); err != nil {
		log("synthesis: the new answer is shown but could not be kept: " + err.Error())
	}
	return clusters, nil
}

// numberClusters checks the reporter's answer against the known asks and adds ids and counts.
func numberClusters(data M, known map[string]bool) (clusters []M, err error) {
	defer pyfmt.Recover(&err)
	ix := pyfmt.Index
	clusters = []M{}
	for i, c := range util.List(data["clusters"]) {
		cm := rec(c)
		runsSeen := map[string]bool{}
		for _, m := range util.List(ix(c, "members")) {
			if !known[pyfmt.Repr(ix(m, "run_id"))+"\x00"+pyfmt.Repr(ix(m, "ask_id"))] {
				return nil, pyfmt.Errorf("ValueError", "cluster references an unknown run or ask")
			}
			runsSeen[pyfmt.Repr(ix(m, "run_id"))] = true
		}
		if !runsSeen[pyfmt.Repr(ix(ix(c, "representative_observation"), "run_id"))] {
			return nil, pyfmt.Errorf("ValueError", "cluster observation is not from a member run")
		}
		entry := M{"id": fmt.Sprintf("AJX-%03d", i+1)}
		for k, v := range cm {
			entry[k] = v
		}
		entry["observed_in"] = int64(len(runsSeen))
		clusters = append(clusters, entry)
	}
	return clusters, nil
}
