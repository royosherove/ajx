package builtin

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/royosherove/ajx/internal/plugin"
	"github.com/royosherove/ajx/internal/util"
)

type checkFunc struct {
	name string
	fn   func(check M, ctx *plugin.Ctx) (M, error)
}

func (c *checkFunc) Name() string                            { return c.name }
func (c *checkFunc) Run(check M, ctx *plugin.Ctx) (M, error) { return c.fn(check, ctx) }

func registerChecks() {
	plugin.RegisterCheck("shell", "builtin", func() plugin.Check { return &checkFunc{"shell", ShellCheck} })
	plugin.RegisterCheck("file_exists", "builtin", func() plugin.Check { return &checkFunc{"file_exists", FileExistsCheck} })
	plugin.RegisterCheck("http", "builtin", func() plugin.Check { return &checkFunc{"http", HTTPCheck} })
}

func checkTimeout(check M) int {
	if f, ok := util.Num(check["timeout"]); ok && f > 0 {
		if f < 1 {
			return 1
		}
		return int(f)
	}
	return 600
}

func checkInt(check M, key string, def int) int {
	v, ok := check[key]
	if !ok {
		return def
	}
	if s, isStr := v.(string); isStr {
		var n int
		if _, err := fmt.Sscan(strings.TrimSpace(s), &n); err == nil {
			return n
		}
		return def
	}
	return util.Int(v, def)
}

// FileCount accepts integer strings and integral JSON numbers for compatibility,
// but never coerces a boolean, fraction, zero or negative count into success.
func FileCount(check M) (int, error) {
	v, present := check["min_count"]
	if !present {
		return 1, nil
	}
	var text string
	switch n := v.(type) {
	case int:
		text = strconv.Itoa(n)
	case int64:
		text = strconv.FormatInt(n, 10)
	case float64:
		if !math.IsNaN(n) && !math.IsInf(n, 0) && math.Trunc(n) == n {
			text = strconv.FormatFloat(n, 'f', -1, 64)
		}
	case string:
		text = strings.TrimSpace(n)
	}
	n, err := strconv.ParseInt(text, 10, strconv.IntSize)
	if err != nil || n <= 0 {
		return 0, fmt.Errorf("min_count must be a positive integer")
	}
	return int(n), nil
}

var checkEnvRef = regexp.MustCompile(`\$\{[A-Za-z_][A-Za-z0-9_]*\}`)

// ValidateHTTPURL checks syntax without resolving credentials or making a
// request. A complete ${VAR} URL remains deferred until runtime.
func ValidateHTTPURL(raw string) error {
	if raw == "" || strings.TrimSpace(raw) != raw || strings.ContainsAny(raw, "\x00\r\n\t ") {
		return fmt.Errorf("url must be a non-empty http:// or https:// URL with a host")
	}
	if checkEnvRef.FindString(raw) == raw {
		return nil
	}
	candidate := checkEnvRef.ReplaceAllString(raw, "1")
	if strings.HasPrefix(raw, "${") && strings.Contains(candidate, "://") {
		candidate = "http" + candidate[strings.Index(candidate, "://"):]
	}
	u, err := url.Parse(candidate)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return fmt.Errorf("url must be a non-empty http:// or https:// URL with a host")
	}
	return nil
}

// ShellCheck: run = "<shell command>"; expect_exit (default 0);
// expect_stdout = "<regex>" (optional).
func ShellCheck(check M, ctx *plugin.Ctx) (M, error) {
	location := util.S(check["location"])
	if location == "" {
		location = "host"
	}
	pattern := util.Str(check["expect_stdout"])
	var search *outputSearch
	if pattern != "" {
		re, err := regexp.Compile("(?m)" + pattern)
		if err != nil {
			return nil, fmt.Errorf("expect_stdout is not a valid regular expression: %v", err)
		}
		search = newOutputSearch(re, time.Duration(min(max(checkTimeout(check), 10), 60))*time.Second)
		defer search.end()
		ctx = ctx.Clone()
		ctx.WatchStdout = search
	}
	res := plugin.ContextShell(util.Str(check["run"]), ctx, checkTimeout(check), location)
	timedOut := util.Truthy(res["timed_out"])
	code, hasCode := res["exit_code"]
	passed := !timedOut && hasCode && code != nil && util.Int(code, -1<<31) == checkInt(check, "expect_exit", 0)
	detail := "exit=" + newScope().pyStr(code)
	if timedOut {
		detail += " timeout"
	}
	if why := util.S(res["error"]); why != "" { // it was not run
		detail += "; " + why
	}
	if passed && search != nil {
		var problem string
		if passed, problem = search.found(util.S(res["stdout"])); !passed && res["docker_note"] != nil {
			res["error"] = "expect_stdout was not found, but " + util.S(res["docker_note"])
		} else if !passed {
			detail += "; expect_stdout not found" + problem
			if util.Truthy(res["output_held_open"]) {
				detail += "; a background process still held the output 5 seconds after the command ended, " +
					"and what it wrote later was not looked at"
			}
		}
	}
	out := util.Copy(res)
	out["passed"] = passed
	out["detail"] = detail
	return out, nil
}

// fileLimit is how much of a file, in bytes, contains is looked for in. The
// Python CLI has the same limit; docs/ARCHITECTURE.md names it.
var fileLimit = int64(1_000_000_000)

// stoppable ends at a stop: a long file must not hold ajx.
type stoppable struct {
	ctx context.Context
	r   io.Reader
}

func (s stoppable) Read(p []byte) (int, error) {
	if s.ctx.Err() != nil {
		return 0, io.EOF
	}
	return s.r.Read(p)
}

// FileExistsCheck: path = "<glob relative to workspace>"; min_count
// (default 1); contains = "<regex>" (optional). A [part] of path stands for its own name too. Every component beneath the
// workspace is opened without following worker-created links; a link that the
// starting files have counts as what it leads to in the workspace.
func FileExistsCheck(check M, ctx *plugin.Ctx) (M, error) {
	started := util.Now()
	minCount, err := FileCount(check)
	if err != nil {
		return nil, err
	}
	workspace := ctx.Workspace
	pattern, isStr := check["path"].(string)
	if !isStr || pattern == "" || strings.Contains(pattern, "\x00") || strings.HasPrefix(pattern, "/") ||
		util.Contains(strings.Split(pattern, "/"), "..") {
		return M{"passed": false, "detail": "file_exists requires a glob beneath the workspace",
			"started_at": started, "stopped_at": util.Now()}, nil
	}
	var regex *regexp.Regexp
	if c := util.Str(check["contains"]); c != "" {
		re, err := regexp.Compile("(?m)" + c)
		if err != nil {
			return nil, fmt.Errorf("file_exists contains is not a valid regular expression: %v", err)
		}
		regex = re
	}
	var hits, long []string
	if info, err := os.Lstat(workspace); err == nil && info.IsDir() {
		if root, err := os.OpenRoot(workspace); err == nil {
			for _, rel := range globRelative(ctx, pattern) {
				hit, cut := fileMatches(ctx, root, throughLinks(ctx, rel), regex)
				if hit {
					hits = append(hits, rel)
				} else if cut {
					long = append(long, rel)
				}
			}
			root.Close()
		}
	}
	shown := hits
	if len(shown) > 20 {
		shown = shown[:20]
	}
	detail := fmt.Sprintf("%d match(es): %s", len(hits), newScope().repr(anyList(shown)))
	if len(long) > 0 && len(hits) < minCount {
		detail += fmt.Sprintf("; only the first %d MB were looked at of %s", fileLimit/1_000_000, newScope().repr(anyList(long[:min(len(long), 5)])))
	}
	if len(nameParts(pattern)) > 0 {
		detail += LookedFor + pattern + " by this name, and with each [ ] as one character of those in it"
	}
	return M{"passed": len(hits) >= minCount, "detail": detail,
		"started_at": started, "stopped_at": util.Now()}, nil
}

// LookedFor begins what a file check says of a path with a [name] in it.
const LookedFor = "; looked for "

var namePart = regexp.MustCompile(`\[\[?(?:\.\.\.)?(?:[A-Za-z_]|[A-Za-z_]{2}[\w.=+-]*)\]\]?`)

// nameParts are where pattern has a [slug], as Next.js, SvelteKit, Nuxt and Astro name the files of a route. Not [0-9], and not [Mm]akefile.
func nameParts(pattern string) (out [][]int) {
	letter := func(c byte) bool { return 'a' <= c|0x20 && c|0x20 <= 'z' }
	for _, at := range namePart.FindAllStringIndex(pattern, -1) {
		if (at[0] == 0 || !letter(pattern[at[0]-1]) && pattern[at[0]-1] != ']') && (at[1] == len(pattern) || !letter(pattern[at[1]]) && pattern[at[1]] != '[') {
			out = append(out, at)
		}
	}
	return out
}

// ReadAsSet is what to know before the start of a file check on a [name]: the starting files pass it already, by a file that has one of the
// letters there and not the name. "" when they do not.
func ReadAsSet(sp, check M) string {
	pattern, fixture := util.S(check["path"]), util.S(util.Get(sp, "task", "fixture_dir"))
	parts := nameParts(pattern)
	if check["type"] != "file_exists" || fixture == "" || len(parts) == 0 {
		return ""
	}
	name, end := "", 0
	for _, at := range parts {
		name, end = name+pattern[end:at[0]]+strings.ReplaceAll(pattern[at[0]:at[1]], "[", "[[]"), at[1]
	}
	name += pattern[end:]
	ctx, alone := &plugin.Ctx{Workspace: fixture, Spec: sp}, maps.Clone(check)
	alone["path"] = name
	now, err := FileExistsCheck(check, ctx)
	byName, err2 := FileExistsCheck(alone, ctx)
	if err != nil || err2 != nil || now["passed"] != true || byName["passed"] == true {
		return ""
	}
	found, _, _ := strings.Cut(util.S(now["detail"]), LookedFor)
	return fmt.Sprintf("the check %s passes on the starting files as they are, whatever the worker does: %s. It takes %s by this name, and also with each [ ] as one character of those in it. "+
		"For the name alone write path = '%s'", newScope().repr(util.S(check["name"])), found, pattern, name)
}

// throughLinks is the place in the workspace that rel leads to, "" when a link
// on the way was not among the starting files (the worker made it) or leads out of the workspace.
func throughLinks(ctx *plugin.Ctx, rel string) string {
	root, err := filepath.EvalSymlinks(ctx.Workspace)
	if err != nil {
		return ""
	}
	fixture, at := util.S(util.Get(ctx.Spec, "task", "fixture_dir")), ""
	for _, part := range strings.Split(rel, "/") {
		at = filepath.Join(at, part)
		if st, err := os.Lstat(filepath.Join(root, at)); err != nil {
			return ""
		} else if st.Mode()&os.ModeSymlink == 0 {
			continue
		}
		if st, err := os.Lstat(filepath.Join(fixture, at)); fixture == "" || err != nil || st.Mode()&os.ModeSymlink == 0 {
			return ""
		}
		real, err := filepath.EvalSymlinks(filepath.Join(root, at))
		if err != nil || !strings.HasPrefix(real, root+"/") {
			return ""
		}
		at = strings.TrimPrefix(real, root+"/")
	}
	return at
}

// fileMatches opens rel beneath root refusing symlinks at every component and
// anything but a regular file, then searches its text. cut: no match, and the
// file is longer than what was looked at.
func fileMatches(ctx *plugin.Ctx, root *os.Root, rel string, regex *regexp.Regexp) (hit, cut bool) {
	parts := strings.Split(rel, "/")
	if len(parts) == 0 {
		return false, false
	}
	for i := range parts {
		if parts[i] == "" || parts[i] == "." || parts[i] == ".." {
			return false, false
		}
		info, err := root.Lstat(strings.Join(parts[:i+1], "/"))
		if err != nil || info.Mode()&os.ModeSymlink != 0 {
			return false, false
		}
		if i < len(parts)-1 && !info.IsDir() {
			return false, false
		}
		if i == len(parts)-1 && !info.Mode().IsRegular() {
			return false, false
		}
	}
	before, _ := root.Lstat(rel)
	f, err := root.OpenFile(rel, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return false, false
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || before == nil || !os.SameFile(before, info) {
		return false, false
	}
	if regex == nil {
		return true, false
	}
	text := &io.LimitedReader{R: stoppable{ctx.Context(), f}, N: fileLimit}
	too, only := namesCR(regex)
	if !only && matchText(regex, text) {
		return true, false
	}
	if too { // it may ask for the line ends themselves
		if _, err := f.Seek(0, io.SeekStart); err == nil &&
			regex.MatchReader(&outputRunes{r: bufio.NewReaderSize(io.LimitReader(stoppable{ctx.Context(), f}, fileLimit), 1<<16), begun: asksForMark(regex)}) {
			return true, false
		}
	}
	return false, info.Size() > fileLimit
}

// globRelative expands a pathlib-style glob beneath the workspace without
// following symlinks but those of the starting files (`**` follows none), returning slash-separated relative paths (deduplicated, sorted
// per directory).
func globRelative(ctx *plugin.Ctx, pattern string) []string {
	dir := ctx.Workspace
	if strings.HasSuffix(pattern, "/") {
		return nil // a trailing separator selects directories only
	}
	var segs []string
	for _, s := range strings.Split(pattern, "/") {
		if s != "" && s != "." {
			segs = append(segs, s)
		}
	}
	if len(segs) == 0 {
		return nil
	}
	seen := map[string]bool{}
	var out []string
	add := func(rel string) {
		if rel != "" && !seen[rel] {
			seen[rel] = true
			out = append(out, rel)
		}
	}
	var walk func(rel string, segs []string)
	join := func(a, b string) string {
		if a == "" {
			return b
		}
		return a + "/" + b
	}
	abs := func(rel string) string { return filepath.Join(dir, filepath.FromSlash(rel)) }
	isDir := func(rel string) bool {
		info, err := os.Lstat(abs(rel))
		if err == nil && info.Mode()&os.ModeSymlink != 0 && throughLinks(ctx, rel) != "" {
			info, err = os.Stat(abs(rel))
		}
		return err == nil && info.IsDir()
	}
	entries := func(rel string) []os.DirEntry {
		list, _ := os.ReadDir(abs(rel))
		return list
	}
	var descendants func(rel string, fn func(string, bool))
	descendants = func(rel string, fn func(string, bool)) {
		for _, e := range entries(rel) {
			child := join(rel, e.Name())
			realDir := e.IsDir() && e.Type()&os.ModeSymlink == 0
			fn(child, realDir)
			if realDir {
				descendants(child, fn)
			}
		}
	}
	walk = func(rel string, segs []string) {
		if len(segs) == 0 {
			add(rel)
			return
		}
		seg, rest := segs[0], segs[1:]
		switch {
		case seg == "**":
			for len(rest) > 0 && rest[0] == "**" {
				rest = rest[1:]
			}
			if len(rest) == 0 {
				descendants(rel, func(child string, _ bool) { add(child) })
				return
			}
			walk(rel, rest)
			descendants(rel, func(child string, realDir bool) {
				if realDir {
					walk(child, rest)
				}
			})
		case strings.ContainsAny(seg, "*?["):
			re := fnmatchRegexp(seg)
			for _, e := range entries(rel) {
				if re == nil || !re.MatchString(e.Name()) {
					continue
				}
				child := join(rel, e.Name())
				if len(rest) == 0 {
					add(child)
				} else if isDir(child) {
					walk(child, rest)
				}
			}
		default:
			child := join(rel, seg)
			if len(rest) == 0 {
				if _, err := os.Lstat(abs(child)); err == nil {
					add(child)
				}
			} else if isDir(child) {
				walk(child, rest)
			}
		}
	}
	walk("", segs)
	return out
}

// fnmatchRegexp translates one glob path segment like Python's fnmatch, but a [part] also stands for itself: [slug] is the name of a folder too.
func fnmatchRegexp(pat string) *regexp.Regexp {
	var b strings.Builder
	b.WriteString(`^(?s:`)
	r := []rune(pat)
	n := len(r)
	for i := 0; i < n; {
		c := r[i]
		i++
		switch c {
		case '*':
			for i < n && r[i] == '*' {
				i++
			}
			b.WriteString(`.*`)
		case '?':
			b.WriteString(`.`)
		case '[':
			j := i
			if j < n && r[j] == '!' {
				j++
			}
			if j < n && r[j] == ']' {
				j++
			}
			for j < n && r[j] != ']' {
				j++
			}
			if j >= n {
				b.WriteString(`\[`)
				continue
			}
			stuff, itself := r[i:j], regexp.QuoteMeta(string(r[i-1:j+1]))
			i = j + 1
			neg := false
			if len(stuff) > 0 && stuff[0] == '!' {
				neg = true
				stuff = stuff[1:]
			}
			if len(stuff) == 0 {
				if neg {
					b.WriteString(`.`)
				} else {
					b.WriteString(`[^\x00-\x{10FFFF}]`)
				}
				continue
			}
			set := "["
			if neg {
				set += "^"
			}
			for k, ch := range stuff {
				switch {
				case ch == '-' && k > 0 && k < len(stuff)-1:
					set += "-"
				case ch < 0x80 && !('a' <= ch && ch <= 'z' || 'A' <= ch && ch <= 'Z' || '0' <= ch && ch <= '9'):
					set += `\` + string(ch)
				default:
					set += string(ch)
				}
			}
			if _, err := regexp.Compile(set + "]"); err != nil { // [...sign-in] is no set: n comes after i
				b.WriteString(itself)
				continue
			}
			b.WriteString("(?:" + itself + "|" + set + "])")
		default:
			b.WriteString(regexp.QuoteMeta(string(c)))
		}
	}
	b.WriteString(`)$`)
	re, err := regexp.Compile(b.String())
	if err != nil {
		return nil
	}
	return re
}

// bodyLimit is how much of an answer, in bytes, expect_body is looked for in.
// The Python CLI has the same limit; docs/ARCHITECTURE.md names it.
const bodyLimit = 10_000_000

// HTTPCheck: url = "..."; expect_status (default 200); expect_body =
// "<regex>" (optional), looked for in the answer whatever its status is.
// Explicit environments never use ambient proxies.
func HTTPCheck(check M, ctx *plugin.Ctx) (M, error) {
	started := util.Now()
	isolated := ctx.EnvironmentProfile != nil
	proxyPolicy := "urllib_default"
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = urllibProxy
	if isolated {
		proxyPolicy = "disabled"
		transport.Proxy = nil
	}
	timeout := time.Duration(checkTimeout(check)) * time.Second
	if f, ok := util.Num(check["timeout"]); ok && f > 0 {
		timeout = time.Duration(f * float64(time.Second))
	}
	client := &http.Client{Transport: transport, Timeout: timeout, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return errors.New("stopped after 10 redirects")
		}
		req.Header.Del("Referer") // it repeats the whole url, a value in it too
		// A redirect to the same scheme, host and port keeps the url's sign-in; another one does not get it.
		if from := via[len(via)-1].URL; req.URL.User == nil && req.URL.Scheme == from.Scheme && req.URL.Host == from.Host {
			req.URL.User = from.User
		}
		return nil
	}}
	written := util.S(check["url"])
	NoteURL(written)
	target := plugin.Resolve(written)
	failed := func(err error) (M, error) {
		return M{"passed": false, "detail": "request failed: " + whyFailed(written, err),
			"proxy_policy": proxyPolicy, "started_at": started, "stopped_at": util.Now()}, nil
	}
	var asked chan any // whose server, of the last connection: a redirect can lead to another one. Not on the request's time
	seen := httptrace.WithClientTrace(ctx.Context(), &httptrace.ClientTrace{GotConn: func(got httptrace.GotConnInfo) {
		answer := make(chan any, 1)
		asked = answer
		go func() { answer <- serverOf(ctx, got.Conn) }()
	}})
	req, err := http.NewRequestWithContext(seen, http.MethodGet, target, nil)
	if err != nil {
		return failed(err)
	}
	resp, err := client.Do(req)
	if err != nil {
		return failed(err)
	}
	defer resp.Body.Close()
	status := resp.StatusCode
	pattern, most := util.Str(check["expect_body"]), int64(65536)
	if pattern != "" {
		most = bodyLimit + 1
	}
	body, broke := io.ReadAll(io.LimitReader(resp.Body, most))
	head := body[:min(len(body), 65536)]
	passed, detail := status == checkInt(check, "expect_status", 200), fmt.Sprintf("status=%d", status)
	if passed && pattern != "" {
		re, err := regexp.Compile(pattern)
		if err != nil {
			return nil, fmt.Errorf("expect_body is not a valid regular expression: %v", err)
		}
		text := body[:min(len(body), bodyLimit)]
		found := func(text []byte) bool {
			return re.MatchReader(&outputRunes{r: bufio.NewReader(stoppable{ctx.Context(), bytes.NewReader(text)}), begun: asksForMark(re)})
		}
		// As in Python, "$" also stands before a last line end: many servers send one.
		passed = found(text) || bytes.HasSuffix(text, []byte("\n")) && found(text[:len(text)-1])
		switch {
		case passed:
		case len(body) > bodyLimit:
			detail += fmt.Sprintf("; expect_body not found in the first %d MB; the answer is longer, and the rest was not looked at", bodyLimit/1_000_000)
		case os.IsTimeout(broke):
			detail += "; expect_body not found; the answer broke off: timed out"
		case broke != nil && len(plugin.EnvRefs(written)) > 0: // its text can name the host (whyFailed)
			detail += "; expect_body not found; the answer broke off"
		case broke != nil:
			detail += "; expect_body not found; the answer broke off: " + broke.Error()
		default:
			detail += "; expect_body not found"
		}
	}
	var server any
	if asked != nil {
		server = <-asked
	}
	return M{"passed": passed, "detail": detail, "stdout": util.Clip(util.HideCut(validUTF8(string(head))), 2000),
		"server": server, "proxy_policy": proxyPolicy, "started_at": started, "stopped_at": util.Now()}, nil
}

// serverOf says whose server the check reached, while the connection is open:
// {"address": "127.0.0.1", "port": 3000, "owner": "attempt a-r1" or nil, "mine", "sure", "unknown"}.
// unknown: it is a server of this machine and ajx cannot tell whose.
func serverOf(ctx *plugin.Ctx, conn net.Conn) M {
	there, ok := conn.RemoteAddr().(*net.TCPAddr)
	here, okHere := conn.LocalAddr().(*net.TCPAddr)
	if !ok || !okHere {
		return nil
	}
	out := M{"address": there.AddrPort().Addr().Unmap().WithZone("").String(), "port": int64(there.Port), "owner": nil, "mine": false, "sure": false, "unknown": false}
	if there.IP.IsLoopback() || there.IP.Equal(here.IP) { // this machine
		is := util.ServerOwner(ctx.RunDir, there.AddrPort().Addr(), there.Port)
		out["owner"], out["mine"], out["sure"] = util.Or(is.Owner, nil), is.Mine, is.Sure
		out["unknown"] = is.Owner == "" && is.Listening
	}
	return out
}

// urllibProxies is urllib.request.getproxies_environment: <scheme>_proxy
// variables, lowercase names winning (an empty lowercase one removes it).
func urllibProxies() map[string]string {
	env := util.Environ()
	proxies := map[string]string{}
	for name, value := range env {
		lower := strings.ToLower(name)
		if value != "" && strings.HasSuffix(lower, "_proxy") {
			proxies[strings.TrimSuffix(lower, "_proxy")] = value
		}
	}
	if _, cgi := env["REQUEST_METHOD"]; cgi {
		delete(proxies, "http")
	}
	for name, value := range env {
		if strings.HasSuffix(name, "_proxy") {
			key := strings.TrimSuffix(strings.ToLower(name), "_proxy")
			if value != "" {
				proxies[key] = value
			} else {
				delete(proxies, key)
			}
		}
	}
	return proxies
}

// urllibBypass is urllib.request.proxy_bypass_environment.
func urllibBypass(host string, proxies map[string]string) bool {
	noProxy, ok := proxies["no"]
	if !ok {
		return false
	}
	if noProxy == "*" {
		return true
	}
	host = strings.ToLower(host)
	hostOnly := host
	if h, _, err := net.SplitHostPort(host); err == nil {
		hostOnly = h
	}
	for _, name := range strings.Split(noProxy, ",") {
		name = strings.ToLower(strings.TrimLeft(strings.TrimSpace(name), "."))
		if name == "" {
			continue
		}
		if hostOnly == name || host == name || strings.HasSuffix(hostOnly, "."+name) || strings.HasSuffix(host, "."+name) {
			return true
		}
	}
	return false
}

// urllibProxy selects a proxy the way urllib's default opener does from the
// environment (unlike net/http, loopback hosts are proxied too).
func urllibProxy(req *http.Request) (*url.URL, error) {
	proxies := urllibProxies()
	proxy := proxies[req.URL.Scheme]
	if proxy == "" || urllibBypass(req.URL.Host, proxies) {
		return nil, nil
	}
	written := proxy
	if !strings.Contains(proxy, "://") {
		proxy = "http://" + proxy
	}
	name := ""
	for variable, value := range util.Environ() {
		if value == written && strings.EqualFold(variable, req.URL.Scheme+"_proxy") {
			name = max(name, variable) // the lowercase one, which wins
		}
	}
	parsed, err := url.Parse(proxy)
	return util.ReadProxy(name, parsed, err)
}

// NoteURL notes the values that a url's ${VAR} references bring.
func NoteURL(written string) {
	for _, name := range plugin.EnvRefs(written) {
		util.GiveURL(name, os.Getenv(name))
	}
}

// whyFailed says what went wrong. The error's own text can repeat any piece of
// the url, cut at any place, so for a url with a variable it is not used.
func whyFailed(written string, err error) string {
	var proxy util.ProxyUnread
	if errors.As(err, &proxy) {
		return proxy.Error()
	}
	if len(plugin.EnvRefs(written)) == 0 {
		return pyErrorText(err)
	}
	var failed *url.Error
	var dns *net.DNSError
	var tlsRecord tls.RecordHeaderError
	var tlsCert *tls.CertificateVerificationError
	why := "the connection failed"
	switch {
	case !errors.As(err, &failed) || failed.Op == "parse":
		why = badURL
	case failed.Timeout():
		why = "timed out"
	case errors.As(err, &dns):
		why = "the host name was not found"
	case errors.Is(err, syscall.ECONNREFUSED):
		why = "connection refused"
	case errors.As(err, &tlsRecord) || errors.As(err, &tlsCert):
		why = "the TLS connection failed"
	case strings.Contains(failed.Err.Error(), "unsupported protocol scheme"), strings.Contains(failed.Err.Error(), "no Host in request URL"):
		why = badURL
	}
	return why + " (url as written: " + written + ")"
}

const badURL = "the url is not valid once its variables are filled in; percent-encode a value that holds a space, " +
	"%, or one of / ? # @ : [ ]"

// pyErrorText approximates "<ExceptionType>: <message>" of urllib failures.
func pyErrorText(err error) string {
	var ue *url.Error
	if errors.As(err, &ue) {
		if ue.Timeout() {
			return "TimeoutError: timed out"
		}
		var op *net.OpError
		if errors.As(ue.Err, &op) {
			return fmt.Sprintf("URLError: <urlopen error %v>", op.Err)
		}
		return fmt.Sprintf("URLError: <urlopen error %v>", ue.Err)
	}
	return fmt.Sprintf("ValueError: %v", err)
}
