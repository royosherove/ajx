package console

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unicode/utf8"

	ajx "github.com/royosherove/ajx"
	"github.com/royosherove/ajx/internal/planedit"
	"github.com/royosherove/ajx/internal/render/pyfmt"
	"github.com/royosherove/ajx/internal/res"
	"github.com/royosherove/ajx/internal/runner"
	"github.com/royosherove/ajx/internal/spec"
	"github.com/royosherove/ajx/internal/util"
)

// ---------------------------------------------------------------- server

type app struct {
	trial string
	token string // the key: everything the page can do, sent in a header by the page itself
	view  string // the cookie's value: opens files, never acts (see viewing)
	idle  time.Duration
	port  int

	ticketMu sync.Mutex
	tickets  map[string]time.Time // one-time tickets that no page has used yet, and when each ends

	childMu  sync.Mutex
	children map[int]*exec.Cmd

	lastRequest atomic.Int64 // unix nanoseconds
	lock        sync.Mutex   // serializes start/again decisions
	checking    atomic.Bool
	ctx         context.Context // ends when the console does, and a readiness check with it
	cancel      context.CancelFunc
	gate        gate                       // closed once the console is: nothing starts after that
	restart     atomic.Pointer[restarting] // the one that can still be taken back
	wg          sync.WaitGroup             // background actions
	shutdown    func()
}

func (a *app) touch() { a.lastRequest.Store(time.Now().UnixNano()) }

func (a *app) idleFor() time.Duration {
	return time.Duration(time.Now().UnixNano() - a.lastRequest.Load())
}

// watch reaps a command the server launched and records its exit code.
func (a *app) watch(cmd *exec.Cmd, entry M) {
	pid := cmd.Process.Pid
	a.childMu.Lock()
	a.children[pid] = cmd
	a.childMu.Unlock()
	go func() {
		_ = cmd.Wait()
		finishJob(a.trial, entryN(entry), pid, util.ExitCode(cmd.ProcessState), entry["job"], entry["log"])
		a.childMu.Lock()
		delete(a.children, pid)
		a.childMu.Unlock()
	}()
}

func (a *app) childPids() map[int]bool {
	a.childMu.Lock()
	defer a.childMu.Unlock()
	out := map[int]bool{}
	for pid := range a.children {
		out[pid] = true
	}
	return out
}

func (a *app) busy() bool {
	a.childMu.Lock()
	n := len(a.children)
	a.childMu.Unlock()
	return n > 0 || a.checking.Load()
}

// background runs an action after the request returned 202; console errors
// are already in the journal for the page, anything else is recorded.
func (a *app) background(fn func() error) {
	a.wg.Add(1)
	go func() {
		defer a.wg.Done()
		defer func() {
			if r := recover(); r != nil && exists(a.trial) {
				record(a.trial, "console", "start_blocked", M{"reason": fmt.Sprintf("%s: %s", typeName(r), clip(fmt.Sprint(r), 200))})
			}
		}()
		err := fn()
		if err == nil || errors.Is(err, errClosing) {
			return
		}
		if _, ok := asConsoleError(err); ok {
			return
		}
		if exists(a.trial) {
			record(a.trial, "console", "start_blocked", M{"reason": fmt.Sprintf("%s: %s", typeName(err), clip(err.Error(), 200))})
		}
	}()
}

const needKey = "this page needs the link printed by `ajx console` (it carries a key)"
const spentTicket = "this link works once, for two minutes; it was used already or is too old. Run `ajx console open <trial>` for a new one"

type response struct {
	status int
	body   []byte
	ctype  string
	extra  map[string]string
}

func jsonResponse(status int, payload any, extra map[string]string) response {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(payload); err != nil {
		buf.Reset()
		status = 500
		_ = json.NewEncoder(&buf).Encode(M{"error": fmt.Sprintf("%s: %s", typeName(err), err.Error())})
	}
	return response{status: status, body: bytes.TrimRight(buf.Bytes(), "\n"), ctype: "application/json; charset=utf-8", extra: extra}
}

func errorResponse(err error) response {
	if ce, ok := asConsoleError(err); ok {
		status := ce.Status
		if status == 0 {
			status = 400
		}
		body := M{"error": ce.Msg}
		maps.Copy(body, ce.Extra)
		return jsonResponse(status, body, nil)
	}
	return jsonResponse(500, M{"error": fmt.Sprintf("%s: %s", typeName(err), err.Error())}, nil)
}

func (a *app) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	a.touch()
	resp := a.dispatch(r)
	h := w.Header()
	h.Set("Server", "AJXConsole/1")
	h.Set("Content-Type", resp.ctype)
	h.Set("Content-Length", strconv.Itoa(len(resp.body)))
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	for k, v := range resp.extra {
		h.Set(k, v)
	}
	w.WriteHeader(resp.status)
	_, _ = w.Write(resp.body)
}

func (a *app) dispatch(r *http.Request) (resp response) {
	defer func() {
		if rec := recover(); rec != nil {
			resp = jsonResponse(500, M{"error": fmt.Sprintf("%s: %v", typeName(rec), rec)}, nil)
		}
	}()
	method := r.Method
	if method != "GET" && method != "POST" {
		return jsonResponse(501, M{"error": "Unsupported method (" + method + ")"}, nil)
	}
	if !a.hostOK(r) {
		return jsonResponse(403, M{"error": "unexpected Host header"}, nil)
	}
	path := r.URL.EscapedPath()
	if method == "GET" && (path == "/" || path == "/index.html") {
		return a.static("console.html", "text/html; charset=utf-8", true)
	}
	if method == "GET" && strings.HasPrefix(path, "/static/") {
		if ctype, ok := staticFiles[path[len("/static/"):]]; ok {
			return a.static(path[len("/static/"):], ctype, false)
		}
	}
	if method == "POST" && path == "/api/session" {
		return a.session(r)
	}
	if !same(r.Header.Get("X-AJX-Token"), a.token) {
		if !a.viewing(r, method, path) {
			return jsonResponse(403, M{"error": needKey}, nil)
		}
		defer func() { resp.body = a.hideKeys(resp.body) }()
	}
	if method == "GET" && strings.HasPrefix(path, "/files/") {
		return a.file(path[len("/files/"):])
	}
	if method == "GET" && strings.HasPrefix(path, "/logs/") {
		return a.log(path[len("/logs/"):])
	}
	if method == "GET" && strings.HasPrefix(path, "/workspace/") {
		return a.workspaceFile(path[len("/workspace/"):])
	}
	body, raw := M{}, []byte("{}")
	if method == "POST" {
		b, data, err := readBody(r)
		if err != nil {
			return errorResponse(err)
		}
		body, raw = b, data
	}
	status, data, err := a.route(method, path, body, raw)
	if err != nil {
		return errorResponse(err)
	}
	if status == 0 {
		return jsonResponse(404, M{"error": "not found"}, nil)
	}
	return jsonResponse(status, data, nil)
}

// planModel is body.get("model") with the page's key order kept.
func planModel(raw []byte) any {
	v, err := planedit.DecodeJSON(raw)
	if err != nil {
		return nil
	}
	if d, ok := v.(*planedit.Dict); ok {
		return d.Get("model")
	}
	return nil
}

func (a *app) route(method, path string, body M, raw []byte) (int, any, error) {
	t := a.trial
	if method == "GET" {
		switch path {
		case "/api/ping":
			return 200, M{"ok": true, "trial": t, "pid": os.Getpid()}, nil
		case "/api/state":
			r := a.restart.Load()
			waits := r != nil && !r.takenBack()
			snap, err := snapshotOf(t, 14, a.childPids(), &waits)
			return 200, snap, err
		case "/api/plan-contents":
			res, err := planContents(t)
			return 200, res, err
		case "/api/trial-text":
			data, err := os.ReadFile(t)
			if err != nil {
				return 0, nil, err
			}
			return 200, M{"text": strings.ToValidUTF8(string(data), "�"), "sha256": sha256Hex(data)}, nil
		}
		return 0, nil, nil
	}
	if (path == "/api/stages" || path == "/api/report") && a.checking.Load() {
		return 0, nil, Conflict("a readiness check or start is already in progress")
	}
	switch path {
	case "/api/ticket":
		return 200, M{"ok": true, "ticket": a.newTicket()}, nil
	case "/api/check":
		if a.checking.Load() {
			return 0, nil, Conflict("a readiness check is already running")
		}
		if _, err := ensureIdle(t, nil); err != nil {
			return 0, nil, err
		}
		if err := otherCheck(t); err != nil {
			return 0, nil, err
		}
		a.checking.Store(true)
		a.background(func() error {
			defer a.checking.Store(false)
			_, err := check(a.ctx, t, "user")
			return err
		})
		return 202, M{"ok": true}, nil
	case "/api/start":
		plan := planArg(body)
		a.lock.Lock()
		err := func() error {
			if a.busy() {
				return Conflict("a readiness check or command is already running")
			}
			if _, _, err := preflightStart(t, plan); err != nil {
				return err
			}
			if err := toldOther(body["starts"], wouldStart(t, "", false), "Nothing was started: "); err != nil {
				return err
			}
			record(t, "user", "start_requested", M{"plan": util.Clip(pstr(body["plan"]), 12), "pid": os.Getpid()})
			a.checking.Store(true)
			return nil
		}()
		a.lock.Unlock()
		if err != nil {
			return 0, nil, err
		}
		accept := util.Truthy(body["accept_warnings"])
		a.background(func() error {
			defer a.checking.Store(false)
			_, err := start(t, StartOpts{Ctx: a.ctx, Actor: "user", Via: "console", AcceptWarnings: accept, seen: ownSeen(body), gate: &a.gate}, plan, "", a.watch)
			return err
		})
		return 202, M{"ok": true}, nil
	case "/api/stop":
		// One at a time: of two Stops at once the second is refused, for its signal could cut the cleanup short.
		a.lock.Lock()
		defer a.lock.Unlock()
		waits := a.restart.Load() != nil
		res, err := stopRun(t, "user", a.watch, body["unplaced_ok"])
		if ce, ok := asConsoleError(err); err != nil && (!ok || ce.Extra["unplaced"] != nil) || !waits || util.Truthy(body["keep_restart"]) {
			return 200, res, err
		}
		// Whoever asks for a stop wants no new attempt. The run stops already, or it was paused and goes on stopping now.
		if a.takeBack() {
			return 200, M{"restart_taken_back": true}, nil
		}
		if err != nil { // the new attempt began just now
			res, err = stopRun(t, "user", a.watch, body["unplaced_ok"])
		}
		return 200, res, err
	case "/api/restart-back":
		taken := a.takeBack()
		if entries, _ := readEntries(t, 0); taken || restartTakenBack(entries) { // pressed twice, or on two pages
			return 200, M{"ok": true}, nil
		}
		return 0, nil, Conflict("too late to take the restart back: its new attempt has begun, or did not start. The Live tab " +
			"shows which. Stop ends a run that goes on")
	case "/api/again", "/api/restart":
		return a.again(t, path, body)
	case "/api/shutdown":
		// Closing ends a start that still checks. The page says so before it asks; one that did not know is told first.
		entries, _ := readEntries(t, 0)
		if waits := ownStart(entries); waits != util.Truthy(body["drops_start"]) {
			if waits {
				return 0, nil, Conflict("a start is still being prepared, and closing the console now would drop it")
			}
			return 0, nil, Conflict("the start is no longer being prepared: look whether it runs, then close the console")
		}
		a.gate.close() // what has not started by now does not start
		entries, _ = readEntries(t, 0)
		record(t, "user", "shutdown_requested", nil)
		time.AfterFunc(300*time.Millisecond, a.shutdown)
		return 200, M{"ok": true, "reopen": "ajx console open " + ShortTrial(t), "dropped": ownStart(entries)}, nil
	case "/api/stages":
		entry, err := runStages(t, "user", body["run"], body["stages"], a.watch, body["unplaced_ok"])
		return 200, M{"ok": true, "entry": entry}, err
	case "/api/report":
		entry, err := rebuildReports(t, "user", a.watch)
		return 200, M{"ok": true, "entry": entry}, err
	case "/api/export":
		res, err := exportRun(t, "user", body["run"], util.MapOr(body["replace"]))
		return 200, res, err
	case "/api/plan/preview":
		res, err := savePlan(t, planModel(raw), nil, nil, "user", true)
		return 200, res, err
	case "/api/plan/save":
		res, err := savePlan(t, planModel(raw), body["base"], body["prompt_base"], "user", false)
		return 200, res, err
	case "/api/prompt":
		res, err := savePrompt(t, getOr(body, "text", ""), body["base"], "user")
		return 200, res, err
	case "/api/settings":
		res, err := saveSettings(t, util.MapOr(body["changes"]), body["base"], "user")
		return 200, res, err
	case "/api/trial-text":
		res, err := saveTrialText(t, getOr(body, "text", ""), body["base"], "user")
		return 200, res, err
	case "/api/fresh-output":
		res, err := freshOutput(t, pstr(body["base"]), "user")
		return 200, res, err
	case "/api/add-attempt":
		res, err := addAttempt(t, pstr(body["base"]), "user")
		return 200, res, err
	case "/api/message":
		entry, err := message(t, body["text"], body["about"])
		return 200, M{"entry": entry}, err
	}
	return 0, nil, nil
}

func getOr(m M, key string, def any) any {
	if v, ok := m[key]; ok {
		return v
	}
	return def
}

// ownSeen is what the page showed under the box that was ticked; nil when the caller does not say.
func ownSeen(body M) []string {
	if body["own_things"] == nil {
		return nil
	}
	return append([]string{}, util.Strings(body["own_things"])...)
}

// planArg is body.get("plan"): nil when absent or null.
func planArg(body M) *string {
	v, ok := body["plan"]
	if !ok || v == nil {
		return nil
	}
	s := ""
	if util.Truthy(v) { // Python: str(plan or "")
		s = pstr(v)
	}
	return &s
}

func (a *app) again(t, path string, body M) (int, any, error) {
	mode := util.S(body["mode"])
	if !util.Contains(AgainModes, mode) {
		return 0, nil, Errorf("choose where to run again: %s", strings.Join(AgainModes, " or "))
	}
	restart := path == "/api/restart"
	// The plan the caller saw. It is checked here, before anything is stopped
	// or changed, and again when the new attempt starts.
	plan := planArg(body)
	var waits *restarting
	a.lock.Lock()
	err := func() error {
		if a.checking.Load() {
			return Conflict("a readiness check or start is already in progress")
		}
		if restart {
			sp, _ := load(t)
			entries, _ := readEntries(t, 0)
			job := activeJob(t, entries, outputDir(t, sp))
			if job == nil {
				return Errorf("nothing is running; use Run again")
			}
			if err := restartPreflight(t, sp, mode, plan); err != nil {
				return err
			}
			if err := toldOther(body["starts"], wouldStart(t, mode, true), "Not restarted, and the run goes on: "); err != nil {
				return err
			}
			from := leftFolder(t, outputDir(t, sp)) // asked before the stop: then the trial file can name another one
			if _, err := stopRun(t, "user", nil, body["unplaced_ok"]); err != nil {
				return err
			}
			record(t, "user", "restart_requested", M{"mode": mode, "from": from, "job_n": job["n"], "plan": util.Clip(pstr(body["plan"]), 12), "pid": os.Getpid()})
		} else {
			if _, err := ensureIdle(t, nil); err != nil {
				return err
			}
			if err := otherCheck(t); err != nil {
				return err
			}
			if _, _, _, err := againPreflight(t, mode, plan); err != nil {
				return err
			}
			if err := toldOther(body["starts"], wouldStart(t, mode, false), "Nothing was started: "); err != nil {
				return err
			}
		}
		a.checking.Store(true)
		if restart {
			waits = newRestart(a)
			a.restart.Store(waits)
		}
		return nil
	}()
	a.lock.Unlock()
	if err != nil {
		return 0, nil, err
	}
	accept := util.Truthy(body["accept_warnings"])
	opts := AgainOpts{Ctx: a.ctx, Actor: "user", Via: "console", Mode: mode, AcceptWarnings: accept, seen: ownSeen(body), left: restart, gate: &a.gate}
	if body["starts"] != nil {
		opts.told = util.Strings(body["starts"])
	}
	if restart {
		opts.Ctx, opts.gate = waits.ctx, &waits.gate
	}
	a.background(func() error {
		defer a.restartOver(waits)
		defer a.checking.Store(false)
		deadline := time.Now().Add(15 * time.Minute)
		for restart && time.Now().Before(deadline) && waits.ctx.Err() == nil {
			sp, _ := load(t)
			entries, _ := readEntries(t, 0)
			if activeJob(t, entries, outputDir(t, sp)) == nil {
				break
			}
			select {
			case <-waits.ctx.Done():
			case <-time.After(time.Second):
			}
		}
		if restart && waits.ctx.Err() != nil {
			return errClosing
		}
		_, err := runAgain(t, opts, plan, a.watch)
		return err
	})
	return 202, M{"ok": true}, nil
}

// restartOver: the restart r started its new attempt, was refused, or was taken back, which the journal then says.
func (a *app) restartOver(r *restarting) {
	if r == nil {
		return
	}
	a.restart.Store(nil)
	if r.takenBack() && exists(a.trial) {
		record(a.trial, "user", "start_blocked", M{"taken_back": true, "reason": "you took the restart back before the new attempt began"})
	}
	r.end()
	close(r.over)
}

// restartPreflight refuses a restart before the run is stopped, in words for
// the person at the page: why, that the run goes on, and what to do next.
func restartPreflight(t string, sp M, mode string, plan *string) error {
	const goesOn = "Not restarted, and the run goes on: "
	if plan == nil {
		return Conflict(goesOn + "the request names no plan. Send the id of the plan you looked at.")
	}
	if shown, bad := planMismatch(plan, planSha(t, sp)); bad {
		return Conflict(goesOn+"the plan changed since you last looked at it (you saw %s, it is now %s). "+
			"Look at the Plan tab, then restart.", shown, util.Clip(planSha(t, sp), 12))
	}
	if mode == "same-folder" && outputDir(t, sp) != configuredOutput(t, sp) {
		return Errorf(goesOn + "the trial file names another output folder now, or a link on the way there was changed, so a restart here would start " +
			"the whole trial there. Put the old output_dir or link back, or restart in a fresh folder.")
	}
	if _, _, _, err := againPreflight(t, mode, plan); err != nil {
		if ce, ok := asConsoleError(err); ok {
			return &Error{Msg: goesOn + ce.Msg, Status: ce.Status}
		}
		return err
	}
	return nil
}

func (a *app) hostOK(r *http.Request) bool {
	host := strings.ToLower(r.Host)
	p := strconv.Itoa(a.port)
	return host == "127.0.0.1:"+p || host == "localhost:"+p
}

func (a *app) cookie(r *http.Request) string {
	for _, header := range r.Header.Values("Cookie") {
		for _, part := range strings.Split(header, ";") {
			name, value, _ := strings.Cut(strings.TrimSpace(part), "=")
			if name == fmt.Sprintf("ajx_console_%d", a.port) {
				return value
			}
		}
	}
	return ""
}

func same(a, b string) bool { return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1 }

// viewing: a link opened from the page (a report, a log, a worker's file), in a
// tab that has only the cookie. A browser sends the cookie to every other server
// on 127.0.0.1 too, so its value opens these files and nothing else.
func (a *app) viewing(r *http.Request, method, path string) bool {
	file := strings.HasPrefix(path, "/files/") || strings.HasPrefix(path, "/logs/") || strings.HasPrefix(path, "/workspace/")
	return method == "GET" && file && same(a.cookie(r), a.view)
}

// A console's key in a file: in its link, in its header, or in server.json and
// copies of it (quoted again inside JSON or HTML, or printed by Python).
var fileKey = regexp.MustCompile(`(#token=|X-AJX-Token: ?|token\\*(?:"|'|&quot;|&#34;|&#39;|&#x27;)[ \t\r\n]*:[ \t\r\n]*\\*(?:"|'|&quot;|&#34;|&#39;|&#x27;))[A-Za-z0-9_-]{32}(_?(?:[^A-Za-z0-9_-]|$))`)

// hideKeys: a file can hold this console's key or another one's (a trial made
// inside a workspace has its own), and the cookie must not lead to either.
func (a *app) hideKeys(data []byte) []byte {
	data = bytes.ReplaceAll(data, []byte(a.token), []byte("(key hidden)"))
	return fileKey.ReplaceAll(data, []byte("${1}(key hidden)${2}"))
}

// newTicket is what the browser gets on its command line, where other users of
// the machine can read it: worth the key once, for two minutes.
func (a *app) newTicket() string {
	ticket := newToken()
	a.ticketMu.Lock()
	defer a.ticketMu.Unlock()
	a.tickets[ticket] = time.Now().Add(2 * time.Minute)
	return ticket
}

func (a *app) useTicket(ticket string) bool {
	a.ticketMu.Lock()
	defer a.ticketMu.Unlock()
	ends, ok := a.tickets[ticket]
	delete(a.tickets, ticket)
	return ok && time.Now().Before(ends)
}

// session lets a page in that has the key or a ticket. A ticket's page gets the
// key in the answer.
func (a *app) session(r *http.Request) response {
	body, _, err := readBody(r)
	if err != nil {
		return errorResponse(err)
	}
	answer := M{"ok": true}
	ticket, _ := body["ticket"].(string)
	if a.useTicket(ticket) {
		answer["token"] = a.token
	} else if !same(r.Header.Get("X-AJX-Token"), a.token) {
		if ticket != "" {
			return jsonResponse(410, M{"error": spentTicket}, nil)
		}
		return jsonResponse(403, M{"error": needKey}, nil)
	}
	cookie := fmt.Sprintf("ajx_console_%d=%s; HttpOnly; SameSite=Lax; Path=/", a.port, a.view)
	return jsonResponse(200, answer, map[string]string{"Set-Cookie": cookie})
}

func readBody(r *http.Request) (M, []byte, error) {
	if !strings.Contains(r.Header.Get("Content-Type"), "application/json") {
		return nil, nil, Errorf("expected a JSON body")
	}
	length := 0
	if raw := strings.TrimSpace(r.Header.Get("Content-Length")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil {
			return nil, nil, Errorf("malformed Content-Length")
		}
		length = n
	}
	if length < 0 || length > 2_000_000 {
		return nil, nil, Errorf("request too large or malformed")
	}
	data := make([]byte, length)
	n, _ := io.ReadFull(r.Body, data)
	data = data[:n]
	if len(data) == 0 {
		data = []byte("{}")
	}
	v, err := runner.DecodeJSON(data)
	if err != nil {
		return nil, nil, Errorf("the request body is not valid JSON")
	}
	m, ok := v.(M)
	if !ok {
		return nil, nil, Errorf("expected a JSON object")
	}
	return m, data, nil
}

func (a *app) static(name, ctype string, csp bool) response {
	data, err := res.ReadFile("assets/" + name)
	if err != nil {
		return errorResponse(err)
	}
	var extra map[string]string
	if csp {
		extra = map[string]string{"Content-Security-Policy": PageCSP}
	}
	return response{status: 200, body: data, ctype: ctype, extra: extra}
}

func notFound() response { return jsonResponse(404, M{"error": "not found"}, nil) }

func (a *app) file(rel string) response {
	sp, _ := load(a.trial)
	root := resolvePath(outputDir(a.trial, sp))
	name, err := url.PathUnescape(rel)
	if err != nil {
		return notFound()
	}
	var target string
	if strings.HasPrefix(name, "/") {
		target = resolvePath(name)
	} else {
		target = resolvePath(filepath.Join(root, name))
	}
	inside := target == root || strings.HasPrefix(target, root+string(os.PathSeparator))
	ctype, known := contentTypes[pySuffix(filepath.Base(target))]
	if !inside || !isFile(target) || !known {
		return notFound()
	}
	data, err := os.ReadFile(target)
	if err != nil {
		return notFound()
	}
	var extra map[string]string
	if s := pySuffix(filepath.Base(target)); s == ".html" || s == ".svg" {
		// Reports quote worker output: run them as an opaque origin, without the console's cookie.
		extra = map[string]string{"Content-Security-Policy": ReportCSP}
	}
	return response{status: 200, body: data, ctype: ctype, extra: extra}
}

// workspaceFile is a file the worker wrote, as plain text (or a download),
// from inside its workspace only.
func (a *app) workspaceFile(rel string) response {
	runID, inner, _ := strings.Cut(pyUnquote(rel), "/")
	sp, _ := load(a.trial)
	d := filepath.Join(outputDir(a.trial, sp), "runs", pyfmt.Name(runID))
	root := workspaceDir(d, readMap(filepath.Join(d, "state.json")))
	if root == "" || inner == "" {
		return notFound()
	}
	target := filepath.Join(root, inner)
	if strings.HasPrefix(inner, "/") {
		target = inner // pathlib: an absolute part replaces the root
	}
	target, base := resolvePath(target), resolvePath(root)
	if !(target == base || strings.HasPrefix(target, base+string(os.PathSeparator))) || !isFile(target) {
		return notFound()
	}
	f, err := os.Open(target)
	if err != nil {
		return notFound()
	}
	defer f.Close()
	data, _ := io.ReadAll(io.LimitReader(f, 2_000_000))
	if text, ok := utf8Text(data); ok {
		return response{status: 200, body: text, ctype: "text/plain; charset=utf-8",
			extra: map[string]string{"Content-Security-Policy": "sandbox"}}
	}
	// The worker chose this name: percent-encode it.
	disposition := "attachment; filename*=UTF-8''" + pyfmt.Quote(filepath.Base(target), "")
	return response{status: 200, body: data, ctype: "application/octet-stream",
		extra: map[string]string{"Content-Disposition": disposition}}
}

func (a *app) log(name string) response {
	unq, err := url.PathUnescape(name)
	if err != nil {
		return notFound()
	}
	target := filepath.Join(StateDir(a.trial), "logs", filepath.Base(unq))
	if !isFile(target) {
		return notFound()
	}
	data, err := os.ReadFile(target)
	if err != nil {
		return notFound()
	}
	return response{status: 200, body: data, ctype: "text/plain; charset=utf-8"}
}

func ping(info M, timeout time.Duration) bool {
	return pingIdentity(info, timeout) != nil
}

// pingIdentity asks the server on info's port, with info's session key, who it
// is: its answer ({ok, pid, trial}), or nil when no console accepts that key.
func pingIdentity(info M, timeout time.Duration) M {
	return askServer(info, "GET", "/api/ping", nil, timeout)
}

// askServer sends one request with info's session key to the server on info's
// port: its answer, or nil when it did not say ok.
func askServer(info M, method, path string, body io.Reader, timeout time.Duration) M {
	port, ok := intOf(info["port"])
	if !ok || port == 0 {
		return nil
	}
	req, err := http.NewRequest(method, fmt.Sprintf("http://127.0.0.1:%d%s", port, path), body)
	if err != nil {
		return nil
	}
	req.Header.Set("X-AJX-Token", pstr(info["token"]))
	req.Header.Set("Content-Type", "application/json")
	client := &http.Client{Timeout: timeout, Transport: &http.Transport{Proxy: nil, DisableKeepAlives: true}}
	res, err := client.Do(req)
	if err != nil {
		return nil
	}
	defer res.Body.Close()
	data, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil {
		return nil
	}
	var out map[string]any
	if json.Unmarshal(data, &out) != nil || out["ok"] != true {
		return nil
	}
	return out
}

func normalizeInfo(info M) M {
	out := util.Copy(info)
	for _, k := range []string{"pid", "port"} {
		if n, ok := intOf(out[k]); ok {
			out[k] = n
		}
	}
	return out
}

// ServerInfo is this trial's running console (server.json: pid, port, token,
// url, started_at, trial, ajx), or nil when none of this ajx's version answers.
func ServerInfo(trial string) M {
	trial, err := watchedTrial(trial)
	if err != nil {
		return nil
	}
	var info M // a console of another ajx is not today's: see otherAjx
	for _, record := range records(filepath.Dir(trial)) {
		if record["ajx"] == ajx.Version && alive(record["pid"]) && util.Truthy(record["port"]) {
			info = record
			break
		}
	}
	if info == nil {
		return nil
	}
	answer := pingIdentity(info, 2*time.Second)
	if answer == nil {
		return nil
	}
	// It may serve another trial file of the folder (renamed or not there right now, too: its page would
	// show and start that one), or the folder that this one is a copy of.
	if at := util.S(answer["trial"]); filepath.IsAbs(at) && !(isFile(at) && sameTrial(at, trial)) {
		return nil
	}
	return normalizeInfo(info)
}

func newToken() string {
	b := make([]byte, 24)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

// server is a bound console (Python make_server's httpd, app and info).
type server struct {
	app  *app
	http *http.Server
	ln   net.Listener
	info M
	once sync.Once
}

// foreground: it holds a terminal (`console open --foreground`); server.json says so.
func newServer(trial string, port int, idle time.Duration, foreground bool) (*server, error) {
	trial, err := TrialFile(trial)
	if err != nil {
		return nil, err
	}
	if idle <= 0 {
		idle = IdleTimeout
	}
	ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		return nil, err
	}
	a := &app{trial: trial, token: newToken(), view: newToken(), idle: idle, tickets: map[string]time.Time{}, children: map[int]*exec.Cmd{}}
	a.ctx, a.cancel = context.WithCancel(context.Background())
	a.touch()
	a.port = ln.Addr().(*net.TCPAddr).Port
	srv := &http.Server{Handler: a, ReadHeaderTimeout: 30 * time.Second}
	srv.SetKeepAlivesEnabled(false) // one request per connection, like the Python console
	s := &server{app: a, http: srv, ln: ln}
	a.shutdown = s.shutdown
	link := fmt.Sprintf("http://127.0.0.1:%d/#token=%s", a.port, a.token)
	s.info = M{"pid": os.Getpid(), "port": a.port, "token": a.token, "url": link, "started_at": util.Now(), "trial": trial, "ajx": ajx.Version}
	if foreground {
		s.info["foreground"] = true
	}
	if others := chain(otherAjx(trial)); others != nil {
		s.info["other"] = others
	}
	if err := writePrivate(serverPath(trial), s.info); err != nil {
		ln.Close()
		return nil, err
	}
	sp, _ := load(trial)
	rememberOutput(trial, sp)
	record(trial, "console", "console_started", M{"port": a.port})
	return s, nil
}

func (s *server) serve() error {
	err := s.http.Serve(s.ln)
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

func (s *server) shutdown() {
	s.once.Do(func() {
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			if err := s.http.Shutdown(ctx); err != nil {
				_ = s.http.Close()
			}
		}()
	})
}

// finish ends the readiness check that still runs, removes server.json when it is still this server's and journals the stop.
// A start that still waits or checks ends here: the journal says so.
func (s *server) finish() {
	s.app.gate.close()
	s.app.cancel()
	for end := time.Now().Add(checkEnds + time.Second); checksRunning.Load() > 0 && time.Now().Before(end); {
		time.Sleep(20 * time.Millisecond)
	}
	if exists(s.app.trial) {
		entries, _ := readEntries(s.app.trial, 0)
		if ownStart(entries) {
			recordDropped(s.app.trial, "the console was closed", os.Getpid())
		}
	}
	info := readMap(serverPath(s.app.trial))
	if pid, _ := intOf(info["pid"]); pid == os.Getpid() {
		if others := chain(otherAjx(s.app.trial)); others == nil || writePrivate(serverPath(s.app.trial), others) != nil {
			os.Remove(serverPath(s.app.trial))
		}
	}
	record(s.app.trial, "console", "console_stopped", nil)
}

func ticketLink(port any, ticket string) string {
	return fmt.Sprintf("http://127.0.0.1:%v/#ticket=%s", port, ticket)
}

// browserLink is a link for the browser's command line, with a one-time ticket
// in place of the key; "" when the console on info's port gives none (an older ajx, or one that is ending).
func browserLink(info M) string {
	ticket := util.S(askServer(info, "POST", "/api/ticket", strings.NewReader("{}"), 5*time.Second)["ticket"])
	if ticket == "" {
		return ""
	}
	return ticketLink(info["port"], ticket)
}

// openBrowser is a variable for the tests.
var openBrowser = func(link string) {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", link)
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", link)
	default:
		cmd = exec.Command("xdg-open", link)
	}
	if cmd.Start() == nil {
		go func() { _ = cmd.Wait() }()
	}
}

// Serve runs this trial's console in this process until shutdown, a signal
// (SIGINT, SIGTERM, SIGHUP) or the idle timeout (30 minutes without a request
// while nothing the console started is running). Runs keep going.
func Serve(trial string, o ServeOpts) error {
	// Listened for before server.json says that this console is there: whoever reads that may stop it at once. And not
	// given back: a stop sends its signal twice, and the second one must not kill what has cleaned up and only exits.
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, util.StopSignals...) // no HUP under nohup
	var lock *os.File
	if tf, err := TrialFile(trial); err == nil {
		lock = inheritedLock(tf)
	}
	s, err := newServer(trial, o.Port, o.Idle, o.Foreground)
	if lock != nil {
		lock.Close() // server.json is there now: the next open finds this console
	}
	if err != nil {
		return err
	}
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-sigs:
			s.shutdown()
		case <-done:
		}
	}()
	tick := 15 * time.Second
	if s.app.idle/2 < tick {
		tick = max(s.app.idle/2, 50*time.Millisecond)
	}
	go func() {
		t := time.NewTicker(tick)
		defer t.Stop()
		for {
			select {
			case <-done:
				return
			case <-t.C:
				if s.app.idleFor() > s.app.idle && !s.app.busy() {
					s.shutdown()
					return
				}
			}
		}
	}()
	link := util.S(s.info["url"])
	if o.Announce != nil {
		o.Announce(link)
	} else {
		fmt.Fprintln(util.Stdout, link)
	}
	if o.OpenBrowser {
		openBrowser(ticketLink(s.app.port, s.app.newTicket()))
	}
	err = s.serve()
	s.finish()
	return err
}

// spawned are servers this process started, so it can reap them when it stops one.
var (
	spawnedMu sync.Mutex
	spawned   = map[int]chan struct{}{}
)

func waitSpawned(pid int, timeout time.Duration) bool {
	spawnedMu.Lock()
	done, ok := spawned[pid]
	delete(spawned, pid)
	spawnedMu.Unlock()
	if !ok {
		return false
	}
	select {
	case <-done:
	case <-time.After(timeout):
	}
	return true
}

func tailLines(path string, n int) []string {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	lines := splitLines(strings.ToValidUTF8(string(data), "�"))
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return lines
}

// ForegroundArgv is the command that serves trial (an absolute trial file) in
// the terminal: the `console serve` line of a background console plus
// --foreground. `console open --foreground` becomes this command, so the
// process table shows a foreground console as it shows any other, with an
// absolute trial path, and list, stop and stop --all need no second rule.
func ForegroundArgv(trial string, port int, openBrowser bool) []string {
	argv := append(ajxCommand(), "console", "serve", trial, "--port", strconv.Itoa(port), "--foreground")
	if openBrowser {
		argv = append(argv, "--open")
	}
	return argv
}

// OpenConsole reuses this trial's console or starts one in the background
// (`ajx console serve <trial> --port N`, detached); returns its server info,
// with "started": true when it was started now and "not_opened": true when it
// gave no link that is safe on the browser's command line. A console that serves the trial
// but cannot be reached (server.json is gone or it does not answer) is stopped
// first, so a trial never gets a second one. One that another version of ajx started goes on beside it (otherAjx).
func OpenConsole(trial string, o OpenOpts) (M, error) {
	trial, err := TrialFile(trial)
	if err != nil {
		return nil, err
	}
	timeout := o.Timeout
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	info := ServerInfo(trial)
	if info == nil {
		if lock := openLock(trial); lock != nil {
			defer lock.Close()
		}
		info = ServerInfo(trial) // another open may have started one meanwhile
	}
	if info == nil {
		if err := clearUnreachable(trial); err != nil {
			return nil, err
		}
		if len(otherAjx(trial)) == 0 { // else the new one takes its record over
			os.Remove(serverPath(trial))
		}
		logPath := filepath.Join(StateDir(trial), "server.log")
		fh, err := os.OpenFile(logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
		if err != nil {
			return nil, err
		}
		argv := append(ajxCommand(), "console", "serve", trial, "--port", strconv.Itoa(o.Port))
		cmd := exec.Command(argv[0], argv[1:]...)
		cmd.Dir = filepath.Dir(trial)
		cmd.Stdout, cmd.Stderr = fh, fh
		cmd.Env = util.EnvList(jobEnv())
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		err = cmd.Start()
		fh.Close()
		if err != nil {
			return nil, Errorf("the console did not start: %s", err.Error())
		}
		pid := cmd.Process.Pid
		done := make(chan struct{})
		go func() { _ = cmd.Wait(); close(done) }()
		spawnedMu.Lock()
		spawned[pid] = done
		spawnedMu.Unlock()
		deadline := time.Now().Add(timeout)
		for {
			got := readMapOrNil(serverPath(trial))
			if p, _ := intOf(got["pid"]); got != nil && p == pid && ping(got, 2*time.Second) {
				info = normalizeInfo(got)
				info["started"] = true
				break
			}
			exited := false
			select {
			case <-done:
				exited = true
			default:
			}
			if exited || time.Now().After(deadline) {
				if !exited {
					_ = terminate(pid) // it would serve on, though this open says that it did not start
				}
				tail := tailLines(logPath, 8)
				msg := "the console did not start"
				if len(tail) > 0 {
					msg += ":\n" + strings.Join(tail, "\n")
				}
				return nil, &Error{Msg: msg, Status: 400}
			}
			time.Sleep(100 * time.Millisecond)
		}
	}
	if o.OpenBrowser {
		if link := browserLink(info); link != "" {
			openBrowser(link)
		} else {
			info["not_opened"] = true
		}
	}
	return info, nil
}

// consoleKind reads a command line from the process table: 1 when it is an
// `ajx console ...` process, 0 when it is not, -1 when that cannot be told
// (`ps` failed, or a console command under another program name).
func consoleKind(text string, state int) int {
	if state != 1 {
		return state
	}
	if !strings.Contains(" "+text+" ", " console ") {
		return 0
	}
	if !strings.Contains(text, "ajx") {
		return -1
	}
	return 1
}

// servedPath is the trial named after `console serve` on a command line, or "".
func servedPath(text string) string {
	_, after, ok := strings.Cut(" "+text+" ", " console serve ")
	if !ok {
		return ""
	}
	if i := strings.LastIndex(after, " --port"); i >= 0 {
		after = after[:i]
	}
	for { // typed by hand, without --port
		cut := strings.TrimSuffix(strings.TrimSuffix(strings.TrimSpace(after), " --foreground"), " --open")
		if cut == after {
			return cut
		}
		after = cut
	}
}

// servedBy is servedPath and consoleKind for pid, a process known to be
// alive: a `ps` that says nothing about it cannot tell (-1).
func servedBy(pid int) (string, int) {
	text, state := psCommand(pid)
	if state == 0 || text == "" {
		state = -1
	}
	return servedPath(text), consoleKind(text, state)
}

// servesTrial reports whether the process table shows pid running
// `ajx console serve` for a trial file in this trial's folder.
func servesTrial(pid int, trial string) bool {
	served, kind := servedBy(pid)
	return kind == 1 && inFolder(served, trial)
}

// inFolder reports whether served, the absolute trial path or folder on a
// console's command line, lies in trial's folder (one folder has one console).
func inFolder(served, trial string) bool {
	if !filepath.IsAbs(served) {
		return false
	}
	return sameFolder(folderOf(served), filepath.Dir(trial))
}

// sameTrial reports whether served, as in inFolder, is this very trial file and
// not another one in its folder. A served file that is gone was renamed: the
// console counts as that of any trial in the folder.
func sameTrial(served, trial string) bool {
	if !inFolder(served, trial) {
		return false
	}
	if isDir(served) {
		served = filepath.Join(served, "trial.toml")
	}
	a, errA := os.Stat(served)
	b, errB := os.Stat(trial)
	return errA != nil || errB == nil && os.SameFile(a, b)
}

// servesOther is the trial file that pid, a console of trial's folder,
// serves when it is another one than trial, or "".
func servesOther(pid int, info M, trial string) string {
	served, _ := servedBy(pid)
	if !filepath.IsAbs(served) { // a foreground console of an older ajx
		served = util.S(info["trial"])
	}
	if inFolder(served, trial) && !sameTrial(served, trial) {
		return served
	}
	return ""
}

// OtherConsole is the console that serves another trial file of trial's
// folder: its pid and that file, or 0. The folder has room for one console
// (.ajx-console), and its page shows, starts and edits only its own file.
func OtherConsole(trial string) (int, string) {
	trial, err := TrialFile(trial)
	if err != nil {
		return 0, ""
	}
	info := readMapOrNil(serverPath(trial))
	if pid := livePid(info); pid != 0 {
		if other := servesOther(pid, info, trial); other != "" {
			if proven, _ := isThisConsole(pid, info, trial); proven {
				return pid, other
			}
		}
	}
	consoles, _ := scanConsoles(0)
	for _, c := range consoles {
		if inFolder(c.trial, trial) && !sameTrial(c.trial, trial) {
			return c.pid, c.trial
		}
	}
	return 0, ""
}

// sameFolder also holds for two spellings of one folder (letter case on a
// file system that ignores it).
func sameFolder(a, b string) bool {
	if a == b {
		return true
	}
	ia, errA := os.Stat(a)
	ib, errB := os.Stat(b)
	return errA == nil && errB == nil && os.SameFile(ia, ib)
}

// folderOf is the resolved folder of a trial path, or of a trial folder.
func folderOf(path string) string {
	if !isDir(path) {
		path = filepath.Dir(path)
	}
	return resolvePath(path)
}

// claims reports whether folder still has a server.json naming pid.
func claims(folder string, pid int) bool {
	return recordOf(folder, pid) != nil
}

// isThisConsole proves, before any signal, that pid is the console server of
// this trial's folder and not a process that took over a dead console's pid.
// The process table must show pid as an `ajx console` process, so a process
// of any other kind is never signalled, whatever server.json or a listener
// says. Then one of two must hold.
// It answers: the server on the recorded port accepts the recorded session
// key (random, kept in this user-only file) and answers as pid, serving a
// trial in this folder. A reused pid does not answer so. When it serves a
// trial elsewhere, the folder was copied or moved: it is this folder's
// console only when the trial it serves is no longer there and no folder it
// names (in its answer, on its command line) still has a server.json for pid;
// a copied folder's original still has one of the two.
// It is silent (busy or hung): its command line is `ajx console serve` with
// an absolute trial path in this folder.
// The second result is 0 when pid is no console at all, 1 when it is, -1
// when that cannot be told.
// shortcut: the pid can still change hands between this proof and the signal
// (milliseconds); hold a pidfd instead once every supported platform has one.
func isThisConsole(pid int, info M, trial string) (bool, int) {
	served, kind := servedBy(pid)
	if kind != 1 {
		return false, kind
	}
	folder := filepath.Dir(trial)
	if answer := pingIdentity(info, 2*time.Second); answer != nil {
		at := util.S(answer["trial"])
		if p, _ := intOf(answer["pid"]); p == pid && filepath.IsAbs(at) {
			there := folderOf(at)
			if sameFolder(there, folder) {
				return true, 1
			}
			if !isFile(at) && !claims(there, pid) && !(filepath.IsAbs(served) && claims(folderOf(served), pid)) {
				return true, 1
			}
		}
	}
	return inFolder(served, trial), 1
}

// terminate asks a process to stop; a test hook. A frozen one (Ctrl-Z) cannot
// end, so it is woken, with the signal waiting for it: it should not take up
// work first. The signal is sent again after that, because on macOS a Go program
// never sees one that came while it was frozen, and would serve on.
var terminate = func(pid int) error {
	if err := syscall.Kill(pid, syscall.SIGTERM); err != nil {
		return err
	}
	_ = syscall.Kill(pid, syscall.SIGCONT)
	_ = syscall.Kill(pid, syscall.SIGTERM)
	return nil
}

// StopConsole stops every console server of this trial (never a run); false
// when none was running. A trial folder means every trial file in it; a trial
// file leaves a console that serves another file of the folder alone. It looks in server.json and in the process table
// (server.json may be gone, or name only the newest one), and looks again after
// the wait, so true and false both mean that none is left. It signals only a
// process proven to be such a server: when server.json names a live process
// that is not, it returns an Error saying so (and removes the file when that
// process is no console). A console that could not be stopped is an Error too.
func StopConsole(trial string) (bool, error) {
	ours := sameTrial
	if isDir(expandUser(trial)) {
		ours = inFolder
	}
	trial, err := TrialFile(trial)
	if err != nil {
		return false, err
	}
	info := readMapOrNil(serverPath(trial))
	pid := livePid(info)
	unproven := func(pid int) error {
		return Errorf("%s names process %d, which could not be proven to be this trial's console: "+
			"it may be another trial's, or one that does not answer. No signal was sent and the file was kept. "+
			"See what is running with: ajx console list", serverPath(trial), pid)
	}
	var first []int
	for _, info := range otherAjx(trial) { // the process table does not tell of a foreground one up to 1.2.3
		if other := livePid(info); other != pid {
			if proven, _ := isThisConsole(other, info, trial); !proven {
				return false, unproven(other)
			}
			first = append(first, other)
		}
	}
	var stale error
	if pid == 0 {
		os.Remove(serverPath(trial))
	} else if proven, kind := isThisConsole(pid, info, trial); !proven {
		if kind != 0 {
			return false, unproven(pid)
		}
		os.Remove(serverPath(trial))
		stale = Errorf("%s named process %d, which is not this trial's console. No signal was sent and the stale file was removed. "+
			"See what is running with: ajx console list", serverPath(trial), pid)
		pid = 0
	} else if other := servesOther(pid, info, trial); other != "" && !ours(other, trial) {
		pid = 0
	}
	stopped, err := stopServing(trial, append(first, pid), ours)
	if err != nil {
		return false, err
	}
	if stopped == 0 {
		return false, stale
	}
	return true, nil
}

// livePid is the process that info (server.json) names, or 0 when it names none that runs.
func livePid(info M) int {
	pid, _ := intOf(info["pid"])
	// No system gives a process an id above 2^31-1; a larger number would be cut short.
	if info == nil || pid <= 1 || pid > 1<<31-1 || !util.PidAlive(pid) {
		return 0
	}
	return pid
}

// errNoTable: nobody can say which consoles run.
var errNoTable = &Error{Msg: "the process table could not be read (`ps` failed, and there is no /proc), so it is not known which consoles run", Status: 400}

// stopServing stops first (pids proven to be consoles of the trial; 0 for
// none) and every console in the process table whose path is ours, until a
// look after the wait finds no other (at most stopRounds times). It returns how many it stopped, and an
// Error that names each process that is left. The consoles of spare get no signal.
func stopServing(trial string, first []int, ours func(served, trial string) bool, spare ...M) (int, error) {
	const stopRounds = 5 // something that starts a new console each time must not hold the command forever
	var sent []int
	var left []string
	seen := map[int]bool{os.Getpid(): true}
	for _, info := range spare {
		seen[livePid(info)] = true
	}
	term := func(pid int) {
		seen[pid] = true
		if err := terminate(pid); err == nil {
			sent = append(sent, pid)
		} else if !errors.Is(err, syscall.ESRCH) {
			left = append(left, fmt.Sprintf("process %d is a console of this trial, and the signal was refused", pid))
		}
	}
	waited := 0
	for _, pid := range first { // in turn: today's console puts the record of one that still runs back
		if pid != 0 {
			term(pid)
		}
		for ; waited < len(sent); waited++ {
			awaitEnd(sent[waited])
		}
	}
	for round := 1; ; round++ {
		for ; waited < len(sent); waited++ {
			awaitEnd(sent[waited])
		}
		consoles, ok := scanTable(0)
		if !ok {
			return 0, errNoTable
		}
		var unsure []string
		for _, c := range consoles {
			if seen[c.pid] || !ours(c.trial, trial) {
				continue
			}
			if c.unsure {
				unsure = append(unsure, fmt.Sprintf("process %d names this trial as a console does, but could not be proven to be one, so it got no signal", c.pid))
				continue
			}
			still, known := stillConsole(c.pid, c.trial, false)
			if !known {
				return 0, errNoTable
			}
			if still && round > stopRounds {
				left = append(left, fmt.Sprintf("process %d is a console of this trial that started while others were being stopped", c.pid))
			} else if still {
				term(c.pid)
			}
		}
		if waited == len(sent) {
			left = append(left, unsure...)
			break
		}
	}
	stopped := len(sent)
	for _, pid := range sent {
		if stillRuns(pid) {
			stopped--
			left = append(left, fmt.Sprintf("process %d is a console of this trial and still runs after the signal", pid))
		}
	}
	if len(left) == 0 {
		return stopped, nil
	}
	others := ""
	if stopped > 0 {
		others = fmt.Sprintf(" %d other console(s) of this trial stopped.", stopped)
	}
	return stopped, Errorf("not stopped: %s.%s See what is running with: ajx console list", strings.Join(left, "; "), others)
}

// awaitEnd waits for a console that got its signal.
func awaitEnd(pid int) {
	if waitSpawned(pid, stopWait) {
		return
	}
	for deadline := time.Now().Add(stopWait); time.Now().Before(deadline) && util.PidAlive(pid); {
		time.Sleep(100 * time.Millisecond)
	}
}

// stillRuns reports whether pid, a console that got its signal, is still
// there. A zombie, or a process that took over the pid, is not; when `ps`
// cannot tell, it is.
func stillRuns(pid int) bool {
	if !util.PidAlive(pid) {
		return false
	}
	_, kind := servedBy(pid)
	return kind != 0 && util.PidAlive(pid)
}

// clearUnreachable stops the consoles that serve trial though none answers
// for it, before a new one starts, and refuses while another trial file of the
// folder has a console. When the process table cannot be read, or
// server.json names a process that is not provably this trial's, that says
// nothing and the new one starts.
func clearUnreachable(trial string) error {
	if pid, other := OtherConsole(trial); pid != 0 {
		return Errorf("the console of another trial file runs in this folder: process %d serves %s. A folder has one console at a time, "+
			"so none was started for %s. Stop that one first: ajx console stop %s", pid, other, trial, other)
	}
	info := readMapOrNil(serverPath(trial))
	pid, others := livePid(info), otherAjx(trial)
	if len(others) > 0 && livePid(others[0]) == pid {
		pid = 0
	}
	if pid != 0 {
		if proven, _ := isThisConsole(pid, info, trial); !proven {
			pid = 0
		}
	}
	if _, err := stopServing(trial, []int{pid}, sameTrial, others...); err != nil && err != error(errNoTable) {
		return Errorf("no new console was started, because one may still serve this trial: %s", err.Error())
	}
	return nil
}

// listPS is the process table, one `pid uid stat etime command` row per process; a
// test hook. -ww: without it `ps` cuts each row to $COLUMNS (and BSD `ps` to
// the terminal width), also when its output is a pipe, and a cut row hides a console.
// A table without this very process is not the whole table.
var listPS = func() (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "ps", "-axww", "-o", "pid=,uid=,stat=,etime=,command=")
	cmd.Env = psEnv()
	out, err := cmd.Output()
	if err == nil && regexp.MustCompile(`(?m)^ *`+strconv.Itoa(os.Getpid())+` `).Match(out) {
		return string(out), nil
	}
	if table, whole := procTable(); whole {
		return table, nil
	}
	return "", errNoTable
}

// psConsole is one console server found in the process table.
type psConsole struct {
	pid            int
	elapsed, trial string
	unsure         bool // it names a trial as a console does, but is not proven to be one
}

// consoleArgv reports whether command is, word for word, how a console server
// is started: a program named ajx, alone or as the script file of a Python
// (ajx-python in a release package), and then `console serve`. A shell
// wrapper, an editor or a search that only shows those words is not, and
// neither is a Python module (`-m ajx`).
func consoleArgv(command string) bool {
	head, _, ok := strings.Cut(" "+command+" ", " console serve ")
	words := strings.Fields(head)
	n := len(words)
	if !ok || n == 0 || strings.HasSuffix(words[n-1], "/") {
		return false
	}
	name := filepath.Base(words[n-1])
	if n == 1 || name != "ajx-python" && name != "ajx" {
		return n == 1 && name == "ajx"
	}
	if !strings.Contains(words[n-1], "/") || !strings.HasPrefix(strings.ToLower(filepath.Base(words[0])), "python") {
		return false
	}
	for _, flag := range words[1 : n-1] {
		if !strings.HasPrefix(flag, "-") || flag == "-c" || flag == "-m" {
			return false
		}
	}
	return true
}

// provenConsole reports whether the row (pid, command) of the process table
// is a real console server and not a process whose line only looks like one.
// Either the command is a console's word for word (consoleArgv), or it starts
// with this very program, whatever its name, or the
// folder it names has a server.json for pid and pid passes the proof that
// `console stop <trial>` asks for (isThisConsole).
// shortcut: a program under another name, or a program or Python path with a
// space in it, fails the first test, so to other programs such a console is seen only while its
// folder has its server.json; read the argv itself (/proc, sysctl) when that
// matters.
func provenConsole(pid int, command, trial string) bool {
	if consoleArgv(command) || strings.HasPrefix(command, strings.Join(ajxCommand(), " ")+" console serve ") {
		return true
	}
	info := recordOf(filepath.Dir(trial), pid)
	if info == nil {
		return false
	}
	proven, _ := isThisConsole(pid, info, trial)
	return proven
}

var shells = map[string]bool{"sh": true, "bash": true, "dash": true, "ash": true, "zsh": true, "ksh": true, "fish": true}

// scanConsoles reads the process table for the console servers of the
// current user: rows of other users, zombies and look-alikes are left out.
// The second result is false when the process table could not be read.
// known, when not 0, is a pid that was proven a console before: its row needs
// no second proof (a console removes its server.json while it shuts down).
func scanConsoles(known int) ([]psConsole, bool) {
	rows, ok := scanTable(known)
	return slices.DeleteFunc(rows, func(c psConsole) bool { return c.unsure }), ok
}

// scanTable is scanConsoles with the unproven rows left in, marked unsure.
func scanTable(known int) ([]psConsole, bool) {
	text, err := listPS()
	if err != nil {
		return nil, false
	}
	me := os.Geteuid()
	var found []psConsole
	for _, line := range strings.Split(text, "\n") {
		parts := strings.Fields(line)
		if len(parts) < 5 {
			continue
		}
		pid, err := strconv.Atoi(parts[0])
		uid, uidErr := strconv.Atoi(parts[1])
		if err != nil || uidErr != nil || pid <= 1 || pid > 1<<31-1 || uid != me || strings.HasPrefix(parts[2], "Z") {
			continue
		}
		command := strings.TrimSpace(line)
		for _, field := range parts[:4] {
			command = strings.TrimSpace(strings.TrimPrefix(command, field))
		}
		trial := servedPath(command)
		if trial == "" {
			continue
		}
		proven := pid == known || provenConsole(pid, command, trial)
		if !proven && shells[strings.TrimPrefix(filepath.Base(parts[4]), "-")] {
			continue // a script that shows a console's command line: surely no console
		}
		found = append(found, psConsole{pid: pid, elapsed: parts[3], trial: trial, unsure: !proven})
	}
	return found, true
}

// ListConsoles lists console servers running for this user, from either CLI:
// [{pid, elapsed, trial, short, url, started_at, other_ajx}]. short is the folder, or the
// trial file when it is not trial.toml; other_ajx says who started it when that was another version. An Error says that nobody can tell.
func ListConsoles() ([]M, error) {
	found := []M{}
	consoles, ok := scanConsoles(0)
	if !ok {
		return nil, errNoTable
	}
	for _, c := range consoles {
		info := recordOf(filepath.Dir(c.trial), c.pid)
		var link, other any
		if info != nil {
			link = info["url"]
			if info["ajx"] != ajx.Version {
				other = ajxOf(info)
			}
		} else {
			info = readMap(filepath.Join(filepath.Dir(c.trial), StateDirName, "server.json"))
		}
		found = append(found, M{"pid": c.pid, "elapsed": c.elapsed, "trial": c.trial, "short": ShortTrial(c.trial),
			"url": link, "started_at": info["started_at"], "other_ajx": other})
	}
	return found, nil
}

// listConsoles is ListConsoles, replaceable in tests so they never touch other consoles.
var listConsoles = ListConsoles

// StopOutcome is what StopAll did with one console. Outcome is "stopped",
// "ended" (it was gone before a signal could be sent) or "failed", with Why.
type StopOutcome struct {
	Console      M
	Outcome, Why string
}

// stopWait is how long StopConsole and StopAll wait for the consoles it signalled; tests shorten it.
var stopWait = 5 * time.Second

// stillConsole reports whether a fresh look at the process table shows pid
// as this user's console server for trial: not ended, not a zombie, and not
// a pid that another process took over. The second result is false when the
// process table could not be read, so nothing is known. signalled says that
// pid was proven and signalled already, so its row is enough.
func stillConsole(pid int, trial string, signalled bool) (bool, bool) {
	known := 0
	if signalled {
		known = pid
	}
	consoles, ok := scanConsoles(known)
	for _, c := range consoles {
		if c.pid == pid && c.trial == trial {
			return true, ok
		}
	}
	return false, ok
}

// StopAll stops every console server of the current user (never a run) and
// says what became of each. before, when not nil, gets the list before any is
// signalled. Each console is looked up again just before its signal, so only
// a process that is a console at that moment is signalled; one that cannot be
// stopped does not keep the rest from being stopped. An Error says that nobody
// can tell which consoles run.
func StopAll(before func(consoles []M)) ([]StopOutcome, error) {
	consoles, err := listConsoles()
	if err != nil {
		return nil, err
	}
	if before != nil {
		before(consoles)
	}
	results := make([]StopOutcome, len(consoles))
	for i, c := range consoles {
		results[i] = StopOutcome{Console: c, Outcome: "ended"}
		pid := util.Int(c["pid"], 0)
		if pid <= 1 {
			continue
		}
		if still, known := stillConsole(pid, util.S(c["trial"]), false); !known {
			results[i].Outcome, results[i].Why = "failed", "the process table could not be read, so no signal was sent"
			continue
		} else if !still {
			continue
		}
		if err := terminate(pid); err != nil {
			if !errors.Is(err, syscall.ESRCH) {
				results[i].Outcome, results[i].Why = "failed", "the signal was refused"
			}
			continue
		}
		results[i].Outcome = "stopped"
		waitSpawned(pid, stopWait)
	}
	running := func(r StopOutcome) bool {
		return r.Outcome == "stopped" && util.PidAlive(util.Int(r.Console["pid"], 0))
	}
	deadline := time.Now().Add(stopWait)
	for time.Now().Before(deadline) {
		any := false
		for _, r := range results {
			any = any || running(r)
		}
		if !any {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	for i, r := range results {
		if !running(r) {
			continue
		}
		// A zombie still has its pid but is no console any more.
		if still, known := stillConsole(util.Int(r.Console["pid"], 0), util.S(r.Console["trial"]), true); still || !known {
			results[i].Outcome, results[i].Why = "failed", "it was still running after the signal"
		}
	}
	return results, nil
}

// demoWorkspaces is the folder in a demo copy that holds its attempts' workspaces.
const demoWorkspaces = ".ajx-workspaces"

// CopyDemo copies the simulated console demo trial into dest and returns its trial.toml.
func CopyDemo(dest string, force bool) (string, error) {
	dest = resolvePath(expandUser(dest))
	if entries, err := os.ReadDir(dest); err == nil && len(entries) > 0 && !force {
		return "", Errorf("%s is not empty; choose a new folder or pass --force", dest)
	}
	skip := func(rel string, isDir bool) bool {
		name := filepath.Base(rel)
		return name == "__pycache__" || strings.HasSuffix(name, ".pyc") || name == "ajx-reports" || name == StateDirName
	}
	if err := os.MkdirAll(dest, 0o755); err != nil {
		return "", err
	}
	if err := res.CopyDir("examples/console-demo", dest, skip); err != nil {
		return "", err
	}
	// The copy keeps its attempts' workspaces inside itself, so a run killed
	// halfway leaves no folder in the system's temporary folder. Where no new
	// attempt may start (spec.RootInside), it takes a place that will do.
	trial := filepath.Join(dest, "trial.toml")
	data, err := os.ReadFile(trial)
	if err != nil {
		return "", err
	}
	workspaces := filepath.Join(dest, demoWorkspaces)
	if sp, problem := load(trial); problem == "" {
		util.MapOr(sp["trial"])["workspace_root"] = workspaces
		if spec.RootInside(sp, util.Maps(sp["cells"])...) != "" {
			workspaces = util.OrStr(spec.FreeRoot(sp), "/tmp")
		}
	}
	text, err := SetValue(string(data), "trial", "workspace_root", workspaces, 0)
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(trial, []byte(text), 0o644); err != nil {
		return "", err
	}
	return trial, nil
}

// utf8Text is data as UTF-8 text, dropping an incomplete character at the end
// (the 2 MB cut can split one), as Python's incremental decoder does.
func utf8Text(data []byte) ([]byte, bool) {
	if utf8.Valid(data) {
		return data, true
	}
	for i := 1; i <= 3 && i <= len(data); i++ {
		head, tail := data[:len(data)-i], data[len(data)-i:]
		if utf8.Valid(head) && utf8.RuneStart(tail[0]) && !utf8.FullRune(tail) {
			return head, true
		}
	}
	return nil, false
}
