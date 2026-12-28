package console

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/royosherove/ajx/internal/res"
	"github.com/royosherove/ajx/internal/runner"
	"github.com/royosherove/ajx/internal/spec"
	"github.com/royosherove/ajx/internal/util"
)

type M = util.M

// Schema is the snapshot/since schema version.
const Schema = 1

// IdleTimeout stops a console server after this long without a request.
const IdleTimeout = 30 * time.Minute

const maxText = 4000

// AgainModes are the two ways to run a trial again.
var AgainModes = []string{"same-folder", "fresh-folder"}

const stopStages = runner.StopStages // what Stop does for a live attempt

// StageSets are the recovery commands the page offers for one run.
var StageSets = map[string]string{
	"teardown,render":                        "Retry task cleanup",
	"teardown,release,render,archive":        "Retry task cleanup in the kept environment",
	"verify,teardown,render":                 "Make the waiting checks, then clean up",
	"verify,teardown,release,render,archive": "Make the waiting checks, then clean up the kept environment",
	"release,render":                         "Release the environment",
	stopStages:                               "Stop the worker and clean up",
	"extract,measure,render":                 "Re-run the analysis (makes reporter model calls)",
}

// promptLint is advisory only: words that can turn the worker's task into a guided or observed one.
var promptLint = []struct {
	re  *regexp.Regexp
	why string
}{
	{regexp.MustCompile(`(?i)\bAJX\b`), "names AJX"},
	{regexp.MustCompile(`(?i)\b(evaluat\w*|benchmark\w*|usability (?:test|study|review))\b`), "says the task is an evaluation"},
	{regexp.MustCompile(`(?i)\b(this is a test|you are being (?:tested|evaluated|observed|watched))\b`), "tells the worker it is observed"},
	{regexp.MustCompile(`(?i)\b(journey|friction|product asks?)\b`), "uses AJX reporting vocabulary"},
	{regexp.MustCompile(`(?i)\b(?:known|expected) (?:bugs?|issues?|problems?|errors?)\b`), "mentions an expected problem"},
	{regexp.MustCompile(`(?i)\bwork-?arounds?\b`), "suggests a workaround"},
}

var contentTypes = map[string]string{".html": "text/html; charset=utf-8", ".md": "text/plain; charset=utf-8",
	".txt": "text/plain; charset=utf-8", ".log": "text/plain; charset=utf-8",
	".jsonl": "text/plain; charset=utf-8", ".csv": "text/plain; charset=utf-8",
	".json": "application/json; charset=utf-8", ".svg": "image/svg+xml", ".png": "image/png"}

var staticFiles = map[string]string{"console.js": "text/javascript; charset=utf-8", "console.css": "text/css; charset=utf-8"}

// PageCSP and ReportCSP are the Content-Security-Policy headers of the page and of served reports.
const (
	PageCSP = "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self' data:; connect-src 'self'; " +
		"base-uri 'none'; form-action 'none'; frame-ancestors 'none'"
	ReportCSP = "sandbox allow-scripts allow-popups allow-popups-to-escape-sandbox allow-downloads; default-src 'none'; " +
		"style-src 'unsafe-inline'; script-src 'unsafe-inline'; img-src data:; base-uri 'none'; form-action 'none'"
)

// ---------------------------------------------------------------- Python-shaped formatting

// py formats a value the way a Python f-string does (None, True, ints, float repr).
func py(v any) string {
	switch t := v.(type) {
	case nil:
		return "None"
	case string:
		return t
	case bool:
		if t {
			return "True"
		}
		return "False"
	case float64:
		return util.PyFloat(t)
	case float32:
		return util.PyFloat(float64(t))
	case int, int64, int32, uint64:
		return fmt.Sprint(t)
	case M, []any:
		return runner.PyRepr(t)
	}
	return fmt.Sprint(v)
}

// pstr is Python str(x or "") for a JSON-shaped value: nil becomes "".
func pstr(v any) string {
	if v == nil {
		return ""
	}
	return py(v)
}

// pyG is Python's format(f, "g").
func pyG(f float64) string { return strconv.FormatFloat(f, 'g', 6, 64) }

// clip is Python _clip: str(text), cut to limit characters with a trailing ellipsis.
func clip(text any, limit int) string {
	s := pstr(text)
	if util.RuneLen(s) <= limit {
		return s
	}
	return util.Clip(s, limit-1) + "…"
}

// ends is clip for what an agent said: how it ends counts most, so the cut is
// in the middle.
func ends(text any, limit int) string {
	s := pstr(text)
	if util.RuneLen(s) <= limit {
		return s
	}
	head := limit / 3
	return util.Clip(s, head) + " […] " + util.Tail(s, limit-head-5)
}

// clipOrNil is `_clip(x, n) or None`.
func clipOrNil(text any, limit int) any {
	if s := clip(text, limit); s != "" {
		return s
	}
	return nil
}

// eq is Python == for JSON-shaped scalars (numbers by value; None == None).
func eq(a, b any) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	if fa, ok := util.Num(a); ok {
		if fb, ok := util.Num(b); ok {
			return fa == fb
		}
		return false
	}
	if sa, ok := a.(string); ok {
		sb, ok := b.(string)
		return ok && sa == sb
	}
	if ba, ok := a.(bool); ok {
		bb, ok := b.(bool)
		return ok && ba == bb
	}
	return runner.PyEqual(a, b)
}

func intOf(v any) (int, bool) {
	if f, ok := util.Num(v); ok {
		return int(f), true
	}
	if s, ok := v.(string); ok {
		if n, err := strconv.Atoi(strings.TrimSpace(s)); err == nil {
			return n, true
		}
	}
	return 0, false
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// readJSON reads a JSON file with Python number types; missing or malformed -> def.
func readJSON(path string, def any) any {
	v, err := runner.ReadJSON(path, def)
	if err != nil {
		return def
	}
	return v
}

// readMap reads a JSON object file (`read_json(p, {}) or {}`); never nil.
func readMap(path string) M {
	return util.MapOr(readJSON(path, nil))
}

// readMapOrNil reads a JSON object file; nil when missing or not an object.
func readMapOrNil(path string) M {
	return util.Map(readJSON(path, nil))
}

func isFile(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.Mode().IsRegular()
}

func isDir(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.IsDir()
}

func exists(p string) bool {
	_, err := os.Lstat(p)
	return err == nil
}

// resolvePath is Python Path.resolve(): absolute, symlinks resolved for the
// part of the path that exists.
func resolvePath(p string) string {
	abs, err := filepath.Abs(p)
	if err != nil {
		return p
	}
	if r, err := filepath.EvalSymlinks(abs); err == nil {
		return r
	}
	dir, rest := filepath.Dir(abs), filepath.Base(abs)
	if dir == abs {
		return abs
	}
	return filepath.Join(resolvePath(dir), rest)
}

func expandUser(p string) string {
	if p == "~" {
		return util.Home()
	}
	if strings.HasPrefix(p, "~/") {
		return filepath.Join(util.Home(), p[2:])
	}
	return p
}

// pySuffix is Python PurePath.suffix.
func pySuffix(name string) string {
	i := strings.LastIndex(name, ".")
	if 0 < i && i < len(name)-1 {
		return name[i:]
	}
	return ""
}

// ---------------------------------------------------------------- paths and files

// TrialFile resolves a trial.toml path or the directory holding it.
func TrialFile(path string) (string, error) {
	p := expandUser(path)
	if isDir(p) {
		p = filepath.Join(p, "trial.toml")
	}
	p = resolvePath(p)
	if !isFile(p) {
		return p, Errorf("trial file not found: %s", p)
	}
	return p, nil
}

// watchedTrial is TrialFile to look at a run or to stop it: a file that was
// deleted or renamed still has its path when a run of it left its records, or a
// console was opened for it.
func watchedTrial(path string) (string, error) {
	p, err := TrialFile(path)
	if err != nil && (readMap(filepath.Join(filepath.Dir(p), StateDirName, "server.json"))["trial"] == p || len(ownOutputs(p, "matrix-plan.json")) > 0) {
		return p, nil
	}
	return p, err
}

// StateDirName is the console's folder inside the trial directory.
const StateDirName = ".ajx-console"

// StateDir is <trial-dir>/.ajx-console, created (mode 0700) when missing.
func StateDir(trial string) string {
	d := filepath.Join(filepath.Dir(trial), StateDirName)
	if _, known := knownStateDirs.Load(d); !known || !isDir(d) {
		_, _ = util.OwnFolder{Ours: true, Mode: 0o700}.Make(d) // the page's key and what the runs printed lie here
		knownStateDirs.Store(d, true)
	}
	return d
}

// knownStateDirs: where it is settled whether git leaves the folder out. A page
// asks for the folder all the time.
var knownStateDirs sync.Map

// writePrivate writes JSON readable only by the user (the server file carries the page's session key).
func writePrivate(path string, data any) error {
	out, err := util.MarshalIndent(data)
	if err != nil {
		return err
	}
	tmp := filepath.Join(filepath.Dir(path), fmt.Sprintf(".%s.%d.tmp", filepath.Base(path), os.Getpid()))
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(out); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, path)
}

// ShortTrial is how a command names trial: by its folder, which means the
// trial.toml in it, or by the file when it has another name.
func ShortTrial(trial string) string {
	if filepath.Base(trial) == "trial.toml" {
		return Short(filepath.Dir(trial))
	}
	return Short(trial)
}

// Short shows a path with the home directory as ~ (Python _short).
func Short(path string) string {
	home := util.Home()
	if home != "" && (path == home || strings.HasPrefix(path, home+string(os.PathSeparator))) {
		return "~" + path[len(home):]
	}
	return path
}

func alive(pid any) bool {
	n, ok := intOf(pid)
	return ok && n != 0 && util.PidAlive(n)
}

// recordRuns: the process that a record of ajx names (pid, started, at) is
// still that process, and not a later one with its number.
func recordRuns(record M) bool {
	pid, ok := intOf(record["pid"])
	return ok && pid != 0 && util.SameProcess(pid, util.S(record["started"]), util.OrStr(util.S(record["at"]), util.S(record["started_at"])))
}

// psEnv makes `ps` print a path as it is: in the C locale (ssh, cron) it shows
// "?" for each byte of a letter outside ASCII, and the trial's folder is not found.
func psEnv() []string {
	locale := "C.UTF-8"
	if runtime.GOOS == "darwin" {
		locale = "en_US.UTF-8" // older macOS has no C.UTF-8
	}
	return append(os.Environ(), "LC_ALL="+locale)
}

// psCommand is pid's command line from the process table: state 1 with the
// text, 0 when there is no such process, -1 when neither `ps` nor /proc can tell.
func psCommand(pid int) (string, int) {
	text, state := psOne(pid)
	if state != 1 || text == "" {
		if _, self, _ := procRow(os.Getpid()); self != "" {
			command, alive, _ := procRow(pid)
			if alive == "" {
				return "", 0
			}
			return command, 1
		}
	}
	return text, state
}

func psOne(pid int) (string, int) {
	// -ww: without it `ps` cuts the line to $COLUMNS, also when its output is a pipe.
	cmd := exec.Command("ps", "-ww", "-o", "command=", "-p", strconv.Itoa(pid))
	cmd.Env = psEnv()
	done := make(chan struct{})
	var out []byte
	var err error
	go func() { out, err = cmd.Output(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		<-done
		return "", -1
	}
	text := strings.TrimSpace(string(out))
	if err != nil {
		var ee *exec.ExitError
		if !errors.As(err, &ee) {
			return "", -1
		}
		if text == "" {
			return "", 0
		}
	}
	return text, 1
}

// isAjx reports whether pid is still an `ajx <verb>` process, so a reused pid
// is never signalled or shown as running: 1 yes, 0 no, -1 when `ps` cannot tell.
func isAjx(pid any, verb string) int {
	n, ok := intOf(pid)
	if !ok {
		return -1
	}
	text, state := psCommand(n)
	if state != 1 {
		return state
	}
	command := " " + text + " "
	if strings.Contains(command, "ajx") && strings.Contains(command, " "+verb+" ") {
		return 1
	}
	return 0
}

func secondsSince(at any) any {
	s, ok := at.(string)
	if !ok {
		return nil
	}
	t, err := util.ParseTS(s)
	if err != nil {
		return nil
	}
	d := int(time.Since(t).Seconds())
	if d < 0 {
		d = 0
	}
	return d
}

// rawTOML is the trial file as written ({} when it cannot be read or parsed).
func rawTOML(trial string) M {
	data, err := os.ReadFile(trial)
	if err != nil {
		return M{}
	}
	m, err := parseTOML(string(data))
	if err != nil {
		return M{}
	}
	return m
}

func parseTOML(text string) (M, error) {
	var raw map[string]any
	if _, err := util.DecodeTOML(util.TOMLText(text), &raw); err != nil {
		return nil, err
	}
	return util.MapOr(util.Normalize(raw)), nil
}

// load is (spec, error text): the page shows the trial as written, without the caller's secrets.
func load(trial string) (M, string) {
	if !isFile(trial) {
		return nil, "trial file not found: " + trial
	}
	sp, err := specLoad(trial)
	if err != nil {
		var se *spec.Error
		if errors.As(err, &se) {
			return nil, se.Msg
		}
		return nil, err.Error()
	}
	if sp == nil {
		return nil, "the trial could not be loaded"
	}
	return sp, ""
}

// outputDir is where this trial's runs write. The file can be edited, broken or
// deleted after a run started: while the run goes on that is the run's own
// folder, and with a file that cannot be read the last run's.
func outputDir(trial string, sp M) string {
	out := configuredOutput(trial, sp)
	if lock := lockInfo(out, lockNames(trial)...); util.Truthy(lock["alive"]) {
		if at := util.S(lock["output"]); isDir(at) { // a link that led there was changed under the run
			return at
		}
		return out
	}
	if live := liveOutput(trial); live != "" {
		return live
	}
	if sp != nil || isFile(filepath.Join(out, "matrix-plan.json")) {
		return out
	}
	var last time.Time
	for _, d := range ownOutputs(trial, "matrix-plan.json") {
		if st, err := os.Stat(filepath.Join(d, "matrix-plan.json")); err == nil && st.ModTime().After(last) {
			out, last = d, st.ModTime()
		}
	}
	return out
}

// ownOutputs are the output folders with the file holds whose last run was of
// this trial file: those remembered and the default ones
// (ajx-reports/<product>/<id>). The run's own record there names the trial
// file, so another trial's run is never taken for this one's.
func ownOutputs(trial, holds string) []string {
	base := filepath.Join(filepath.Dir(trial), "ajx-reports")
	folders := util.Strings(readMap(outputsPath(trial))[filepath.Base(trial)])
	for _, product := range dirNames(base) {
		for _, id := range dirNames(filepath.Join(base, product)) {
			folders = append(folders, filepath.Join(base, product, id))
		}
	}
	var own []string
	for _, d := range folders {
		if isFile(filepath.Join(d, holds)) && readMap(filepath.Join(d, "matrix-plan.json"))["trial_file"] == trial {
			own = append(own, d)
		}
	}
	return own
}

// liveOutput is the output folder of a run of this trial file that goes on, or "".
func liveOutput(trial string) string {
	for _, d := range ownOutputs(trial, ".lock") {
		if util.Truthy(lockInfo(d)["alive"]) {
			return d
		}
	}
	return ""
}

func outputsPath(trial string) string {
	return filepath.Join(filepath.Dir(trial), StateDirName, "outputs.json")
}

func dirNames(dir string) []string {
	entries, _ := os.ReadDir(dir)
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

// rememberOutput keeps where this trial's runs write, for a trial file that
// breaks later. The default folders (ajx-reports/<product>/<id>) are found
// without it.
func rememberOutput(trial string, sp M) {
	if sp == nil {
		return
	}
	out, name := configuredOutput(trial, sp), filepath.Base(trial)
	if filepath.Dir(filepath.Dir(out)) == filepath.Join(filepath.Dir(trial), "ajx-reports") {
		return
	}
	seen := readMap(outputsPath(trial))
	mine := util.Strings(seen[name])
	if util.Contains(mine, out) {
		return
	}
	mine = append(mine, out)
	seen = util.Copy(seen)
	seen[name] = mine[max(0, len(mine)-10):]
	_ = StateDir(trial)
	_ = writePrivate(outputsPath(trial), seen) // a race with another request, or a read-only folder: the next look tries again
}

func configuredOutput(trial string, sp M) string {
	if sp != nil {
		return util.Str(util.Get(sp, "trial", "output_dir"))
	}
	return resolvePath(outputName(trial))
}

func lockName(trial string) string { return spec.OutputName(trial, outputName(trial)) }

// seenNames holds, by trial, each lockName that its file gave this process.
var seenNames sync.Map

// lockNames are the names under which a run of the trial can hold its second lock. With the trial's file, or its whole
// folder, renamed or deleted, that is each name seen before: the file may have been changed since that run began.
func lockNames(trial string) []string {
	name := lockName(trial)
	last, _ := seenNames.Load(trial)
	seen, _ := last.([]string)
	if len(rawTOML(trial)) == 0 { // asked last: the file can go between two looks
		return append(slices.Clone(seen), name)
	}
	if !slices.Contains(seen, name) {
		seenNames.Store(trial, append(slices.Clone(seen), name))
	}
	return []string{name}
}

// outputName is the path that the trial file names, before its links are followed.
func outputName(trial string) string {
	raw := util.MapOr(rawTOML(trial)["trial"])
	base := filepath.Dir(trial)
	product, id := util.OrStr(pstr(raw["product"]), "product"), util.OrStr(pstr(raw["id"]), "trial")
	if spec.ProductFolderProblem(product+"/"+id) != "" { // the trial is refused; its page must not read a folder elsewhere
		product, id = "product", "trial"
	}
	def := filepath.Join(base, "ajx-reports", product, id)
	od := pstr(raw["output_dir"])
	if od == "" {
		return def
	}
	if filepath.IsAbs(od) {
		return od
	}
	return filepath.Join(base, od)
}

func promptPath(trial string, sp M) string {
	if sp != nil {
		return util.Str(util.Get(sp, "task", "prompt_path"))
	}
	name := pstr(util.Get(rawTOML(trial), "task", "prompt_file"))
	if name == "" {
		return ""
	}
	if filepath.IsAbs(name) {
		return resolvePath(name)
	}
	return resolvePath(filepath.Join(filepath.Dir(trial), name))
}

// ---------------------------------------------------------------- plan fingerprint

type digestEntry struct {
	link   bool
	rel    string
	target string
	size   int64
	mtime  int64
	real   string // the file read: a swapped link can lead to one of the same size and time
}

type digestCache struct {
	stats    []digestEntry
	digest   string
	complete bool
}

var (
	digestsMu sync.Mutex
	digests   = map[string]digestCache{} // root -> stats, digest: polling must not re-read unchanged files
)

func sameStats(a, b []digestEntry) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// treeDigest is (digest, complete) over a directory's files (Python
// _tree_digest, byte for byte). leaveOut names the folders and links that do
// not count. A link is its own text; when that text names something the walk
// does not meet in root, the files it leads to count as well, because a
// workspace gets their content. omit is a file the caller covers itself.
func treeDigest(root string, leaveOut func(path string) bool, omit string) (string, bool) {
	const maxFiles, maxBytes = 2000, 64 << 20
	base := resolvePath(root)
	// met: the walk itself comes past what the text of a link in the folder real names, each link on the
	// way included. Only the text is looked at: a link outside root on the way back in is not met.
	// Asked only for a link the walk came to without a link: below one, the same text can lead elsewhere.
	met := func(real, text string) bool {
		down := false
		for _, part := range strings.Split(text, "/") {
			if part == ".." && down {
				return false // the way up from a folder that may itself be a link
			}
			down = down || (part != ".." && part != "." && part != "")
		}
		dir := filepath.Join(real, text)
		if filepath.IsAbs(text) {
			dir = filepath.Clean(text)
		}
		if rel, err := filepath.Rel(base, dir); err != nil || !filepath.IsLocal(rel) {
			return false
		}
		if info, err := os.Lstat(dir); err == nil && info.Mode().IsRegular() {
			dir = filepath.Dir(dir)
		}
		for ; dir != base; dir = filepath.Dir(dir) {
			if leaveOut(dir) {
				return false
			}
		}
		return true
	}
	var entries []digestEntry
	var total int64
	open := map[string]bool{} // the folders the walk is in: a link back to one of them is not followed
	var walk func(dir, real, rel string) bool
	// add is false when the limit is reached.
	add := func(path, real, rel string, info fs.FileInfo) bool {
		if info.IsDir() {
			return open[real] || walk(path, real, rel+"/")
		}
		if info.Mode().IsRegular() && real != omit {
			total += info.Size()
			entries = append(entries, digestEntry{rel: rel, size: info.Size(), mtime: info.ModTime().UnixNano(), real: real})
		}
		return len(entries) <= maxFiles && total <= maxBytes
	}
	walk = func(dir, real, rel string) bool {
		open[real] = true
		defer delete(open, real)
		names, _ := os.ReadDir(dir) // sorted by name; a folder that cannot be read has no files to copy
		for _, e := range names {
			path, target, name := filepath.Join(dir, e.Name()), filepath.Join(real, e.Name()), rel+e.Name()
			info, err := os.Lstat(path)
			if err != nil {
				continue
			}
			link := info.Mode()&os.ModeSymlink != 0
			if (link || info.IsDir()) && leaveOut(path) {
				continue
			}
			if link {
				text, _ := os.Readlink(path)
				entries = append(entries, digestEntry{link: true, rel: name, target: text})
				if len(entries) > maxFiles {
					return false // links to folders that hold only links
				}
				if info, err = os.Stat(path); err != nil {
					continue // it leads nowhere
				}
				if target, err = filepath.EvalSymlinks(path); err != nil ||
					real == filepath.Join(base, rel) && met(real, text) {
					continue
				}
			}
			if !add(path, target, name, info) {
				return false
			}
		}
		return true
	}
	if !walk(root, base, "") {
		return sha256Hex([]byte("<too large>")), false
	}
	digestsMu.Lock()
	cached, ok := digests[root]
	digestsMu.Unlock()
	if ok && sameStats(cached.stats, entries) {
		return cached.digest, cached.complete
	}
	h := sha256.New()
	for _, e := range entries {
		if e.link {
			h.Write([]byte("link\x00" + e.rel + "\x00" + e.target))
			continue
		}
		data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(e.rel)))
		if err != nil {
			data = nil
		}
		sum := sha256.Sum256(data)
		h.Write([]byte("file\x00" + e.rel + "\x00"))
		h.Write(sum[:])
	}
	digest := hex.EncodeToString(h.Sum(nil))
	digestsMu.Lock()
	digests[root] = digestCache{stats: entries, digest: digest, complete: true}
	digestsMu.Unlock()
	return digest, true
}

// PlanInfo is what an approval covers, byte for byte: trial.toml, the task
// prompt, the starting files and the trial's own plugins. "complete" is false
// when those files are too large to fingerprint. The starting files are those a
// run copies into a workspace: a trial may live inside its own fixture, and the
// reports and workspaces ajx writes there are no part of the plan. Returns M{sha, complete, covers}.
func PlanInfo(trial string, sp M) (M, error) {
	info, _, _, err := planParts(trial, sp)
	return info, err
}

// pluginCache names what in a trial's plugins folder is no plugin.
func pluginCache(path string) bool {
	name := filepath.Base(path)
	return name == StateDirName || name == "__pycache__"
}

// planParts is PlanInfo plus the two halves of the plan id, taken in the same
// read: the trial file's sha256, and a digest of everything else the id covers.
// Run again rewrites the trial file itself, so it proves with these that
// nothing but its own edit changed between the plan the caller named and the
// plan it starts.
func planParts(trial string, sp M) (M, string, string, error) {
	data, err := os.ReadFile(trial)
	if err != nil && isFile(trial) {
		return nil, "", "", err
	}
	plan, rest := sha256.New(), sha256.New()
	h := io.MultiWriter(plan, rest)
	plan.Write([]byte("ajx-console-plan-2\x00trial\x00"))
	plan.Write(data)
	parts := M{"trial": sha256Hex(data), "prompt": sha256Hex(nil), "files": "", "plugins": ""}
	h.Write([]byte("\x00prompt\x00"))
	if pp := promptPath(trial, sp); pp != "" && isFile(pp) {
		if b, err := os.ReadFile(pp); err == nil {
			h.Write(b)
			parts["prompt"] = sha256Hex(b)
		}
	}
	complete, covers := true, []any{"trial.toml", "the task prompt"}
	roots, notCopied := planRoots(trial, sp), pluginCache
	if sp != nil {
		notCopied = spec.FixtureLeavesOut(sp)
	}
	for _, part := range []struct {
		label, key string
		leaveOut   func(path string) bool
	}{
		{"the starting files", "files", notCopied},
		{"the trial's plugins", "plugins", pluginCache},
	} {
		if root := roots[part.key]; root != "" {
			// The trial file is covered above; inside the fixture it must not count twice, or run again's
			// own edit of it would look like a change to the starting files.
			digest, ok := treeDigest(root, part.leaveOut, resolvePath(trial))
			h.Write([]byte("\x00" + part.label + "\x00" + digest))
			parts[part.key] = digest
			complete = complete && ok
			covers = append(covers, part.label)
		}
	}
	return M{"sha": hex.EncodeToString(plan.Sum(nil)), "complete": complete, "covers": covers, "parts": parts},
		sha256Hex(data), hex.EncodeToString(rest.Sum(nil)), nil
}

// planRoots are the folders a plan covers, by the name of their part; one that is not there is left out.
func planRoots(trial string, sp M) map[string]string {
	roots := map[string]string{"plugins": filepath.Join(filepath.Dir(trial), "plugins")}
	if sp != nil {
		roots["files"] = util.S(util.Get(sp, "task", "fixture_dir"))
	}
	for key, root := range roots {
		if root == "" || !isDir(root) {
			delete(roots, key)
		}
	}
	return roots
}

// PlanSha is the plan id as proof of what was looked at: `ajx run
// --expect-plan` compares it. A plan too large to fingerprint has none, because
// PlanInfo's sha stays the same there when a file changes.
func PlanSha(trial string, sp M) (string, error) {
	info, err := PlanInfo(trial, sp)
	if err != nil {
		return "", err
	}
	if info["complete"] != true {
		return "", Errorf("the starting files or the trial's plugins are too large to fingerprint (over 2000 files or 64 MB)")
	}
	return util.S(info["sha"]), nil
}

// planSha is PlanInfo's sha, for callers that read "complete" themselves.
func planSha(trial string, sp M) string {
	info, _ := PlanInfo(trial, sp)
	return util.S(info["sha"])
}

var (
	meaningsMu sync.Mutex
	meanings   map[string]string
)

// labelMeanings is label -> one-line meaning, from references/vocabulary.md.
func labelMeanings() M {
	meaningsMu.Lock()
	defer meaningsMu.Unlock()
	if len(meanings) == 0 {
		data, err := res.ReadFile("references/vocabulary.md")
		if err != nil {
			return M{}
		}
		meanings = map[string]string{}
		for _, line := range strings.Split(string(data), "\n") {
			raw := strings.Split(strings.Trim(strings.TrimSpace(line), "|"), "|")
			if len(raw) != 2 {
				continue
			}
			first, second := strings.TrimSpace(raw[0]), strings.TrimSpace(raw[1])
			if _, name, ok := strings.Cut(first, " "); ok {
				name = strings.TrimSpace(name)
				if _, known := labels[name]; known {
					meanings[name] = second
				}
			}
		}
	}
	out := M{}
	for k, v := range meanings {
		out[k] = v
	}
	return out
}

func lintPrompt(text string) []any {
	found := []any{}
	for _, l := range promptLint {
		if m := l.re.FindString(text); m != "" {
			found = append(found, M{"match": m, "why": l.why})
		}
	}
	return found
}
