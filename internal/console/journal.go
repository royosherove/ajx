package console

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/royosherove/ajx/internal/runner"
	"github.com/royosherove/ajx/internal/util"
)

// ---------------------------------------------------------------- journal and presence

func journalPath(trial string) string { return filepath.Join(StateDir(trial), "actions.jsonl") }

// record appends one action and returns it with its line number "n". A single
// O_APPEND write keeps lines whole across processes. The line is what Python
// writes: json.dumps(entry, ensure_ascii=False, sort_keys=True).
func record(trial, actor, kind string, fields M) M {
	entry := M{"at": util.Now(), "actor": actor, "kind": kind}
	for k, v := range fields {
		if v != nil {
			entry[k] = v
		}
	}
	raw := []byte(util.PyJSON(entry))
	path := journalPath(trial)
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err == nil {
		_, _ = f.Write(append(append([]byte{}, raw...), '\n'))
		f.Close()
	}
	data, _ := os.ReadFile(path)
	lines := bytes.Split(data, []byte("\n"))
	lines = lines[:len(lines)-1]
	n := len(lines)
	for i := len(lines); i > 0; i-- {
		if bytes.Equal(lines[i-1], raw) {
			n = i
			break
		}
	}
	entry["n"] = n
	return entry
}

// readEntries is (entries after cursor, new cursor). The cursor counts complete
// lines; each entry carries its 1-based line number "n". A line still being
// written is left for the next read.
func readEntries(trial string, cursor int) ([]M, int) {
	data, _ := os.ReadFile(journalPath(trial))
	complete := bytes.Split(data, []byte("\n"))
	complete = complete[:len(complete)-1]
	var out []M
	for i, raw := range complete {
		n := i + 1
		if n <= cursor {
			continue
		}
		v, err := runner.DecodeJSON(raw)
		entry, ok := v.(M)
		if err != nil || !ok {
			entry = M{"kind": "unreadable"}
		}
		entry["n"] = n
		out = append(out, entry)
	}
	return out, len(complete)
}

func touchAgent(trial, mode string, until any) {
	_ = writePrivate(filepath.Join(StateDir(trial), "agent.json"), M{"last_seen": util.Now(), "mode": mode, "until": until})
}

func presence(trial string) M {
	info := readMap(filepath.Join(StateDir(trial), "agent.json"))
	if !util.Truthy(info["last_seen"]) {
		return M{"state": "never", "last_seen": nil}
	}
	until, _ := util.Num(info["until"])
	if info["mode"] == "watching" && until > float64(time.Now().UnixNano())/1e9 {
		return M{"state": "watching", "last_seen": info["last_seen"]}
	}
	return M{"state": "seen", "last_seen": info["last_seen"]}
}

func last(entries []M, kinds ...string) M {
	for i := len(entries) - 1; i >= 0; i-- {
		if util.Contains(kinds, util.S(entries[i]["kind"])) {
			return entries[i]
		}
	}
	return nil
}

func entryN(e M) int { return util.Int(e["n"], 0) }

// ---------------------------------------------------------------- jobs

// ajxCommand is the argv prefix that runs this CLI: AJX_BIN when set (tests, or
// running the Python CLI side by side), else this executable.
func ajxCommand() []string {
	if bin := os.Getenv("AJX_BIN"); bin != "" {
		return []string{bin}
	}
	exe, err := os.Executable()
	if err != nil {
		return []string{"ajx"}
	}
	return []string{exe}
}

func jobEnv() map[string]string {
	return util.ChildEnv(map[string]string{"PYTHONUNBUFFERED": "1"}, nil)
}

var (
	planIDRe   = regexp.MustCompile(`^[0-9a-f]{40,}$`)
	plainArgRe = regexp.MustCompile(`^[\p{L}\p{N}_@%+=:,./~-]+$`)
)

func shQuote(s string) string {
	if s == "" {
		return "''"
	}
	return "'" + strings.ReplaceAll(s, "'", `'"'"'`) + "'"
}

// display is the equivalent command line for people: the home directory as ~
// (unquoted, to stay readable) and plan ids shortened.
func display(args []string) string {
	parts := make([]string, len(args))
	for i, a := range args {
		a = Short(a)
		switch {
		case planIDRe.MatchString(a):
			parts[i] = a[:12] + "…"
		case plainArgRe.MatchString(a):
			parts[i] = a
		default:
			parts[i] = shQuote(a)
		}
	}
	return "ajx " + strings.Join(parts, " ")
}

// jobs are launched commands keyed by their job_started line number (pids can be reused).
func jobs(entries []M) ([]M, map[int]bool) {
	var started []M
	finished := map[int]bool{}
	for _, e := range entries {
		switch util.S(e["kind"]) {
		case "job_started":
			if util.Truthy(e["pid"]) {
				started = append(started, e)
			}
		case "job_finished":
			if n, ok := intOf(e["job_n"]); ok {
				finished[n] = true
			}
		}
	}
	return started, finished
}

func hostname() string {
	h, _ := os.Hostname()
	return h
}

// ownJob: false for a command that the journal of another folder recorded: this
// folder is a copy of that one. (A renamed folder keeps its inode.) And for one of another trial file that is
// in this folder: they share the journal. One that is not there was renamed, maybe to this one, but not when this one
// was there too as the command began ("beside").
func ownJob(trial string, e M) bool {
	_, ino := util.FileID(StateDir(trial))
	file := util.S(e["trial_file"])
	return (e["journal_ino"] == nil || pstr(e["journal_ino"]) == ino) &&
		(file == "" || file == filepath.Base(trial) || !slices.Contains(util.Strings(e["beside"]), filepath.Base(trial)) &&
			!isFile(filepath.Join(filepath.Dir(trial), filepath.Base(file))))
}

// besideFiles are the other files that can be a trial in its folder.
func besideFiles(trial string) []any {
	names := []any{}
	for _, name := range globAll(filepath.Dir(trial)) {
		if strings.HasSuffix(name, ".toml") && name != filepath.Base(trial) {
			names = append(names, name)
		}
	}
	return names
}

func jobAlive(e M) bool {
	verb := "run"
	if e["job"] == "report" {
		verb = "report"
	}
	return util.S(e["host"]) == hostname() && recordRuns(e) && isAjx(e["pid"], verb) != 0
}

var (
	attemptLine = regexp.MustCompile(`(?m)^(\[[0-9:]+\] )?\[[^\]\s]+-r[0-9]+\] `)
	refusalLine = regexp.MustCompile(`^(trial file error|console|locked|stage refused|cleanup unconfirmed|ajx: error): (.+)$`)
)

// refusal reads a command's log: the reason ajx gave at its end when it
// refused or failed ("" when it did not), and whether an attempt was touched
// before that. A run that refuses at once and one that ends well can both be
// left without an exit code, so the code alone does not tell them apart.
func refusal(trial string, log any) (reason string, touched bool) {
	if !util.Truthy(log) {
		return "", false
	}
	lines := logTail(trial, log, 40)
	if f, err := os.Open(filepath.Join(StateDir(trial), "logs", filepath.Base(pstr(log)))); err == nil {
		head, _ := io.ReadAll(io.LimitReader(f, 16<<20))
		f.Close()
		touched = attemptLine.Match(head)
	}
	for i := len(lines) - 1; i >= 0 && !attemptLine.MatchString(pstr(lines[i])); i-- {
		if m := refusalLine.FindStringSubmatch(strings.TrimSpace(pstr(lines[i]))); m != nil {
			for _, line := range lines[i+1:] { // a command to type stands on a line of its own
				m[2] += "\n" + pstr(line)
			}
			return strings.TrimSpace(m[2]), touched
		}
	}
	return "", touched
}

// verifiedWords is an attempt's verified outcome for a sentence.
func verifiedWords(run M) string {
	outcome, doubt := pstr(util.Get(run, "verify", "outcome")), pstr(util.Get(run, "verify", "doubt"))
	if outcome == "worker_failed" {
		if doubt != "" {
			doubt = "; " + doubt
		}
		return "not verified (the worker failed" + doubt + ")"
	}
	if outcome == "check_cut" {
		return "not verified (the last check has not finished)"
	}
	if doubt != "" {
		doubt = " (" + doubt + ")"
	}
	return util.OrStr(outcome, "not verified") + doubt
}

// notStarted begins the summary of a command that ajx refused.
const notStarted = "did not start: "

// jobSummary is what a finished command left behind, in words, rather than its exit code.
func jobSummary(trial string, job, code, log any) string {
	reason, touched := refusal(trial, log)
	if c, ok := intOf(code); ok && code != nil && c == 0 {
		reason = "" // it ended well, whatever its last line looks like
	}
	if reason != "" && !touched {
		return notStarted + reason // whole: a command that is cut does something else
	}
	if c, ok := intOf(code); ok && code != nil && reason == "" {
		switch c {
		case 130, -2:
			return "was stopped; the evidence so far is kept"
		case 2:
			return notStarted + "ajx refused it (see the log)"
		case 3:
			return "did not start: another ajx run holds this output folder"
		}
	}
	var parts []string
	killed := false
	func() {
		defer func() { _ = recover() }() // a summary is a courtesy; never fail the record
		sp, _ := load(trial)
		for _, r := range runViews(sp, outputDir(trial, sp), -1) {
			if !util.Truthy(r["started"]) {
				continue
			}
			result := util.MapOr(r["result"])
			var worker string
			switch {
			case r["abandoned"] != nil:
				killed = true
				worker = "abandoned (" + util.S(util.Get(r, "abandoned", "short")) + ")"
			case util.Truthy(result["could_not_start"]):
				worker = "could not start"
			case util.Truthy(result["interrupted"]):
				worker = "stopped"
			default:
				worker = verifiedWords(r)
			}
			report := "no report yet"
			switch r["review_status"] {
			case "ready":
				report = "report ready"
			case "incomplete":
				report = "report incomplete"
			}
			parts = append(parts, fmt.Sprintf("%s %s, %s", py(r["id"]), worker, report))
		}
	}()
	c, _ := intOf(code)
	lead := "finished with problems"
	if reason != "" {
		lead = "ended with an error: " + clip(reason, 1000)
	} else if killed && job != "report" {
		lead = "ended without cleaning up"
	} else if code == nil || c == 0 || job == "report" {
		lead = "finished"
	}
	if len(parts) > 0 {
		sep := ": "
		if reason != "" {
			sep = ". "
		}
		return lead + sep + strings.Join(parts, "; ")
	}
	return lead
}

// lastTries puts beside each button of an attempt why its last try did not start, until another
// command for the attempt begins or its cleanup ran since.
func lastTries(runs []M, entries []M) {
	tries, asked := map[string]M{}, map[int]M{}
	for _, e := range entries {
		if e["job"] != "stages" {
			continue
		}
		if e["kind"] == "job_started" {
			asked[entryN(e)] = e
			delete(tries, util.S(e["run"]))
		} else if n, _ := intOf(e["job_n"]); e["kind"] == "job_finished" && asked[n] != nil && strings.HasPrefix(util.S(e["summary"]), notStarted) {
			tries[util.S(asked[n]["run"])] = M{"stages": asked[n]["stages"], "at": e["at"], "text": e["summary"]}
		}
	}
	for _, r := range runs {
		try := tries[util.S(r["id"])]
		for _, x := range util.Maps(r["recovery"]) {
			if try != nil && x["stages"] == try["stages"] && !slices.ContainsFunc(util.Maps(r["stages"]), func(s M) bool { return util.S(s["at"]) > util.S(try["at"]) }) {
				x["last_try"] = M{"at": try["at"], "text": try["text"]}
			}
		}
	}
}

// finishJob records a launched command's end once, whichever process notices first.
func finishJob(trial string, jobN, pid int, exitCode, job, log any) bool {
	marker := filepath.Join(StateDir(trial), fmt.Sprintf("finished-%d", jobN))
	f, err := os.OpenFile(marker, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return false
	}
	f.Close()
	record(trial, "console", "job_finished", M{"job_n": jobN, "pid": pid, "job": job, "exit_code": exitCode,
		"summary": jobSummary(trial, job, exitCode, log)})
	return true
}

// reconcile records the end of commands whose process is gone. The server
// records its own children with their exit codes; others wait a few quiet
// seconds so a reaper can record the code first.
func reconcile(trial string, entries []M, skip map[int]bool) bool {
	started, finished := jobs(entries)
	changed := false
	// shortcut: a pid that another process has taken since hides a dropped start; keep the start time too if that is ever seen.
	if req := droppedStart(entries, nil); req != nil && !alive(req["pid"]) {
		// Read again now that the process is gone: its last line may be the run it started.
		if now, _ := readEntries(trial, 0); droppedStart(now, req["pid"]) != nil && activeJob(trial, now, outputDir(trial, nil)) == nil {
			how := "the console ended"
			if req["actor"] != "user" {
				how = "the command that asked for it ended"
			}
			recordDropped(trial, how, req["pid"])
			changed = true
		}
	}
	for _, e := range started {
		pid, _ := intOf(e["pid"])
		if finished[entryN(e)] || skip[pid] || !ownJob(trial, e) || jobAlive(e) {
			continue
		}
		name := filepath.Base(util.OrStr(pstr(e["log"]), "none"))
		log := filepath.Join(StateDir(trial), "logs", name)
		if st, err := os.Stat(log); err == nil && time.Since(st.ModTime()) < 3*time.Second {
			continue
		}
		if finishJob(trial, entryN(e), pid, nil, e["job"], e["log"]) {
			changed = true
		}
	}
	return changed
}

// lockInfo is the lock of the run that holds out, or else, with named, that of a run of the same trial file at work in
// another folder, so that no start is made beside it and no page says that nothing runs. That one goes first when out is held
// by another trial file, as after `cp trial.toml trial-2.toml`: a Stop on this page is meant for this trial's run.
func lockInfo(out string, named ...string) M {
	info, err := runner.LockRecord(out, named...)
	if err != nil {
		info = nil
	}
	res := liveInfo(info)
	if util.Truthy(res["alive"]) && (len(named) == 0 || runner.TrialHolds(out, named...)) {
		return res
	}
	for _, other := range runner.TrialRuns(out, named...) {
		if live := liveInfo(other); util.Truthy(live["alive"]) {
			return live
		}
	}
	return res
}

func liveInfo(info M) M {
	if info == nil {
		return nil
	}
	same := util.S(info["host"]) == hostname()
	isAlive := same && recordRuns(info) && (isAjx(info["pid"], "run") != 0 || isAjx(info["pid"], "ci") != 0)
	res := util.Copy(info)
	res["alive"] = isAlive
	res["same_host"] = same
	return res
}

// activeJob is the command still running for this trial: one the console or an
// agent launched, or an `ajx run` started elsewhere that holds the output lock.
func activeJob(trial string, entries []M, out string) M {
	started, finished := jobs(entries)
	for _, renamed := range []bool{false, true} { // first a command that names this file
		for i := len(started) - 1; i >= 0; i-- {
			e := started[i]
			if other := e["trial_file"] != nil && e["trial_file"] != filepath.Base(trial); other == renamed &&
				!finished[entryN(e)] && ownJob(trial, e) && jobAlive(e) {
				return e
			}
		}
	}
	if lock := lockInfo(out, lockName(trial)); lock != nil && util.Truthy(lock["alive"]) {
		job := M{"job": "run", "pid": lock["pid"], "at": lock["at"], "actor": "outside",
			"command": "ajx run (started outside the console)", "outside": true}
		job["elsewhere"] = runner.FromAnotherFolder(lock, trial)
		at := util.OrStr(util.S(lock["output"]), resolvePath(out))
		if isFile(trial) && at != configuredOutput(trial, nil) { // the file names another folder, so a second run can be meant
			job["ways"] = fmt.Sprintf(" since %s, in %s. %s", py(lock["at"]), at, runner.TrialRunWays(lock, trial))
		}
		return job
	}
	return nil
}

// besideJob refuses a restart of job while another run of the same trial file works in another folder: the new attempt
// would be refused beside it, after the stop.
func besideJob(trial string, job M) error {
	for _, run := range runner.TrialRuns("/", lockName(trial)) {
		if util.Truthy(liveInfo(run)["alive"]) && !eq(run["pid"], job["pid"]) {
			return Conflict("Not restarted, and the run goes on: %s. %s", runner.TrialRunText(run), runner.TrialRunWays(run, trial))
		}
	}
	return nil
}

// launch starts `ajx <args>` in its own session with output to a log under
// .ajx-console/logs, and journals job_started.
func launch(trial, job string, args []string, actor string, fields M) (*exec.Cmd, M, error) {
	logs := filepath.Join(StateDir(trial), "logs")
	_ = os.Mkdir(logs, 0o755)
	log := filepath.Join(logs, time.Now().Format("20060102-150405")+"-"+job+".log")
	fh, err := os.OpenFile(log, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return nil, nil, err
	}
	defer fh.Close()
	argv := append(ajxCommand(), args...)
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir = filepath.Dir(trial)
	cmd.Stdout = fh
	cmd.Stderr = fh
	cmd.Env = util.EnvList(jobEnv())
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return nil, nil, err
	}
	since, _ := util.ProcessStart(cmd.Process.Pid)
	_, ino := util.FileID(StateDir(trial))
	all := M{"journal_ino": ino, "trial_file": filepath.Base(trial), "beside": besideFiles(trial), "job": job, "pid": cmd.Process.Pid, "started": since, "host": hostname(), "command": display(args),
		"log": filepath.Base(log)}
	for k, v := range fields {
		all[k] = v
	}
	entry := record(trial, actor, "job_started", all)
	return cmd, entry, nil
}

// checkEnds is how long a command of runCLI gets to end what it runs itself
// (doctor: the person's [[preflight]]). `ajx console stop` waits for 5 seconds.
const checkEnds = 3 * time.Second

// runCLI runs `ajx <args>` to completion, or until ctx ends, and returns
// M{command, exit_code, timed_out, output, asks}, asks being the lines that it marked. started (or nil) is given its pid.
func runCLI(ctx context.Context, args []string, timeout time.Duration, cwd string, started func(pid int), env ...string) M {
	argv := append(ajxCommand(), args...)
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Cancel = func() error { // KILL would leave its commands running
		err := cmd.Process.Signal(syscall.SIGTERM)
		// Ctrl-Z of a foreground console freezes it too: wake it, as terminate does.
		_ = cmd.Process.Signal(syscall.SIGCONT)
		_ = cmd.Process.Signal(syscall.SIGTERM)
		return err
	}
	cmd.Dir = cwd
	cmd.Env = append(util.EnvList(jobEnv()), env...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	cmd.WaitDelay = checkEnds
	err := cmd.Start()
	if err == nil {
		if started != nil {
			started(cmd.Process.Pid)
		}
		err = cmd.Wait()
	}
	rest, asks := util.TakeAsks(strings.ToValidUTF8(stderr.String(), "�"))
	output := strings.ToValidUTF8(stdout.String(), "�") + rest
	var code any
	timedOut := false
	switch {
	case ctx.Err() == context.DeadlineExceeded:
		timedOut = true
		output += fmt.Sprintf("\n(timed out after %ds)", int(timeout.Seconds()))
	case err != nil && cmd.ProcessState == nil:
		output += fmt.Sprintf("%v", err)
		code = nil
		var pe *os.PathError
		if errors.As(err, &pe) || errors.Is(err, exec.ErrNotFound) {
			code = 127
		}
	default:
		code = util.ExitCode(cmd.ProcessState)
	}
	return M{"command": display(args), "exit_code": code, "timed_out": timedOut, "output": clip(output, 40000), "asks": asks}
}

// ---------------------------------------------------------------- readiness

func readinessPath(trial string) string { return filepath.Join(StateDir(trial), "readiness.json") }

func readiness(trial, currentPlan string) M {
	r := util.Copy(readMap(readinessPath(trial)))
	if len(r) == 0 {
		return M{"status": "unknown", "current": false}
	}
	if r["status"] == "checking" && !recordRuns(r) && !recordRuns(util.MapOr(r["step"])) {
		r["status"], currentPlan = "unknown", "" // it never said anything about this plan
	}
	r["current"] = currentPlan != "" && util.S(r["plan"]) == currentPlan
	if r["current"] == true {
		return withOwn(trial, r)
	}
	return r
}

// shellID stands for the variables of this process. Some warnings come from them, and a plan does not hold them:
// a start from another shell checks again.
func shellID() string {
	vars := slices.DeleteFunc(os.Environ(), func(v string) bool {
		name, _, _ := strings.Cut(v, "=")
		return name == "PWD" || name == "OLDPWD" || name == "SHLVL" || name == "_" || name == "PYTHONUNBUFFERED" // jobEnv sets it for a console
	})
	slices.Sort(vars)
	return sha256Hex([]byte(strings.Join(vars, "\x00")))
}

// ownLines are the warnings of a check that an attempt can change or stop things of the person's (util.AsksFirst): no
// attempt starts here past one that nobody accepted. The Python console has the same.
func ownLines(ready M) (own []string) {
	for _, w := range util.Strings(ready["warnings"]) {
		if slices.Contains(util.Strings(ready["asks"]), w) {
			own = append(own, w)
		}
	}
	return own
}

// withOwn is the check as it counts now: own_things are those of its own lines that nobody accepted for its plan yet.
func withOwn(trial string, ready M) M {
	own := ownLines(ready)
	if len(own) == 0 {
		return ready
	}
	entries, _ := readEntries(trial, 0)
	for _, e := range entries {
		if e["kind"] == "approved" && e["plan"] == ready["plan"] {
			accepted := util.Strings(e["accepted_warnings"])
			own = slices.DeleteFunc(own, func(w string) bool { return slices.Contains(accepted, w) })
		}
	}
	ready = util.Copy(ready)
	ready["own_things"] = util.List(own)
	ready["needs_ack"] = util.Truthy(ready["needs_ack"]) || len(own) > 0
	return ready
}

var problemRe = regexp.MustCompile(`(?i)NOT READY|FAILED|PROBLEMS|WARNING|trial file error|error:`)

// doctorUnchecked is the exit code of `ajx doctor` when nothing
// failed for good and it could not settle every check.
const doctorUnchecked = 4

// checksRunning counts the checks of this process: a console waits for their end.
var checksRunning atomic.Int32

// otherCheck refuses a check while one of another process runs: the person's
// [[preflight]] would run twice at once.
// shortcut: two processes that start one in the same instant both go on; a lock
// that the console and doctor share if that is ever seen.
func otherCheck(trial string) error {
	r := readMap(readinessPath(trial))
	if r["status"] != "checking" {
		return nil
	}
	if recordRuns(r) {
		if pid, _ := intOf(r["pid"]); pid == os.Getpid() {
			return nil
		}
		return Conflict("a readiness check is already running (pid %s); try again when it has ended", py(r["pid"]))
	}
	step := util.MapOr(r["step"])
	if !recordRuns(step) {
		return nil
	}
	return Conflict("the readiness check of a console that is gone still runs (ajx %s, pid %s). It ends by itself: "+
		"check again then, or end it now with: kill %s", py(step["name"]), py(step["pid"]), py(step["pid"]))
}

// check runs `ajx validate` then `ajx doctor`, recorded for the plan they
// checked. The end of ctx (nil: none) ends it, and what it runs.
func check(ctx context.Context, trial, actor string) (M, error) {
	trial, err := TrialFile(trial)
	if err != nil {
		return nil, err
	}
	sp, _ := load(trial)
	return checkPlan(ctx, trial, actor, planSha(trial, sp), nil)
}

// checkPlan is check for the plan with this id; env is added to what the two commands get. kept (or nil) is the last
// check, passed for this plan and shell. A plan does not hold what docker, git or the PATH have now, so validate
// always runs anew: when it warns of the same things, kept still counts and doctor is not repeated.
func checkPlan(ctx context.Context, trial, actor, plan string, kept M, env ...string) (M, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	checksRunning.Add(1)
	defer checksRunning.Add(-1)
	if err := otherCheck(trial); err != nil {
		return nil, err
	}
	sp, _ := load(trial)
	since, _ := util.ProcessStart(os.Getpid())
	checking := M{"status": "checking", "plan": plan, "started_at": util.Now(), "pid": os.Getpid(), "started": since}
	_ = writePrivate(readinessPath(trial), checking)
	if kept == nil {
		record(trial, actor, "check_started", M{"plan": util.Clip(plan, 12)})
	}
	var steps []any
	var asks []string
	ok, unchecked := true, false
	for _, step := range []struct {
		name    string
		timeout time.Duration
	}{{"validate", 120 * time.Second}, {"doctor", 300 * time.Second}} {
		res := runCLI(ctx, []string{step.name, trial}, step.timeout, filepath.Dir(trial), func(pid int) {
			// It outlives a console that is killed: the next one finds it by this.
			since, _ := util.ProcessStart(pid)
			checking["step"] = M{"name": step.name, "pid": pid, "started": since, "at": util.Now()}
			_ = writePrivate(readinessPath(trial), checking)
		}, append(env, util.AsksEnv+"=1")...)
		if ctx.Err() != nil {
			_ = os.Remove(readinessPath(trial))
			record(trial, "console", "check_stopped", M{"plan": util.Clip(plan, 12)})
			return nil, errClosing
		}
		if kept != nil {
			if before := util.Maps(kept["steps"]); len(before) > 0 && res["exit_code"] == 0 && slices.Equal(warned(before[0]), warned(res)) {
				_ = writePrivate(readinessPath(trial), kept)
				return withOwn(trial, kept), nil
			}
			kept = nil
			record(trial, actor, "check_started", M{"plan": util.Clip(plan, 12)})
		}
		asks = append(asks, util.Strings(res["asks"])...)
		entry := M{"name": step.name}
		for k, v := range res {
			entry[k] = v
		}
		steps = append(steps, entry)
		c, isNum := intOf(res["exit_code"])
		if step.name == "doctor" && isNum && c == doctorUnchecked {
			unchecked = true
		} else if res["exit_code"] == nil || !isNum || c != 0 {
			ok = false
			break
		}
	}
	var lines []string
	for _, s := range steps {
		for _, line := range splitLines(util.S(util.Get(s, "output"))) {
			lines = append(lines, strings.TrimSpace(line))
		}
	}
	warnings, problems, open, notes, note := []any{}, []any{}, []any{}, []any{}, ""
	said := map[string]bool{} // validate and doctor say some things both
	for _, line := range lines {
		if said[line] {
			continue
		}
		said[line] = strings.HasPrefix(line, "WARNING ") || strings.HasPrefix(line, "NOTE ")
		if _, left, found := strings.Cut(line, " Not checked: "); found && strings.HasPrefix(line, "READY: ") {
			note = "Not checked: " + left // what READY did not prove
		}
		if strings.HasPrefix(line, "WARNING NOT CHECKED ") { // these come first: a start hangs on them
			open = append(open, line[len("WARNING "):])
		} else if strings.HasPrefix(line, "WARNING ") && !slices.Contains(warnings, any(line[len("WARNING "):])) { // validate and doctor can say the same
			warnings = append(warnings, line[len("WARNING "):])
		} else if strings.HasPrefix(line, "NOTE ") { // to know, nothing to accept
			notes = append(notes, line[len("NOTE "):])
		} else if !strings.HasPrefix(line, "WARNING ") && problemRe.MatchString(line) && len(problems) < 12 {
			problems = append(problems, line)
		}
	}
	accept := len(open)+len(warnings) > 0
	own := []any{} // then these: none is left out
	for _, w := range warnings {
		if slices.ContainsFunc(asks, func(line string) bool { return strings.Contains(util.S(w), line) }) {
			own = append(own, w)
		}
	}
	for _, line := range util.Uniq(asks) { // marked, and cut from a long output, or by a line end in a name
		if !slices.ContainsFunc(own, func(w any) bool { return strings.Contains(util.S(w), line) }) {
			own = append(own, line)
		}
	}
	warnings = slices.DeleteFunc(warnings, func(w any) bool { return slices.Contains(own, w) })
	open = append(open[:min(len(open), 12)], own...)
	warnings = append(open, warnings[:min(len(warnings), max(12-len(open), 0))]...)
	warnings = append(warnings, notes...)
	account := sp != nil && (util.Truthy(util.Get(sp, "task", "identity_cmd")) || util.Truthy(sp["preflight"]))
	status := "not_ready"
	if ok {
		status = "ready"
	}
	if steps == nil {
		steps = []any{}
	}
	result := M{"status": status, "plan": plan, "checked_at": util.Now(), "steps": steps, "problems": problems,
		"warnings": warnings, "asks": own, "notes": notes, "needs_ack": accept && (account || unchecked), "unchecked": unchecked, "note": note, "shell": shellID()}
	_ = writePrivate(readinessPath(trial), result)
	entry := M{"plan": util.Clip(plan, 12), "status": status}
	if unchecked {
		entry["unchecked"] = true
	}
	record(trial, actor, "checked", entry)
	return withOwn(trial, result), nil
}

// warned is what a step of a check warned of: the lines it marked (a long output is cut) and its warnings.
func warned(step M) []string {
	lines := util.Strings(step["asks"])
	for _, line := range splitLines(util.S(step["output"])) {
		if strings.HasPrefix(line, "WARNING ") {
			lines = append(lines, line)
		}
	}
	return lines
}

// splitLines is Python str.splitlines() for \n, \r\n and \r.
func splitLines(s string) []string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	if s == "" {
		return nil
	}
	return strings.Split(strings.TrimSuffix(s, "\n"), "\n")
}
