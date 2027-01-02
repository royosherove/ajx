// Package spec ports lib/ajx/spec.py: trial file (trial.toml) loading,
// validation, plugin resolution and the seeded run plan.
package spec

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"unicode"
	"unicode/utf8"

	"github.com/BurntSushi/toml"

	"github.com/royosherove/ajx/internal/agentconfig"
	"github.com/royosherove/ajx/internal/builtin"
	"github.com/royosherove/ajx/internal/cloudauth"
	"github.com/royosherove/ajx/internal/environments"
	"github.com/royosherove/ajx/internal/plugin"
	"github.com/royosherove/ajx/internal/util"
)

type M = util.M

// Configs are the harness config modes a cell may use.
var Configs = []string{"clean", "user"}

// ShellStartup are the accepted shell_startup values.
var ShellStartup = []string{"inherit", "skip"}

// ShellStartupSkipEnv is applied (with an empty ZDOTDIR) when shell_startup =
// "skip": the agent's `zsh -c` tool shell reads $ZDOTDIR/.zshenv, so an empty
// ZDOTDIR keeps ~/.zshenv (for example an exported AWS_PROFILE) out of it;
// bash and sh read BASH_ENV / ENV (ShellStartupDrop).
var ShellStartupSkipEnv = map[string]string{}

// ShellStartupDrop are variables unset when shell_startup = "skip".
var ShellStartupDrop = []string{"BASH_ENV", "ENV"}

var (
	idPattern    = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,47}$`)
	notIDPattern = regexp.MustCompile(`[^a-z0-9._-]+`)
)

// idMatch is Python _ID.match: `$` also matches before one trailing newline.
func idMatch(s string) bool { return idPattern.MatchString(strings.TrimSuffix(s, "\n")) }

// idFullMatch is Python _ID.fullmatch.
func idFullMatch(s string) bool { return idPattern.MatchString(s) }

// Error is a trial-file problem (Python SpecError); the CLI exits 2 on it
// and prints "trial file error: <message>".
type Error struct{ Msg string }

func (e *Error) Error() string { return e.Msg }

// Errorf builds a spec.Error.
func Errorf(format string, a ...any) error { return &Error{Msg: fmt.Sprintf(format, a...)} }

// IsError reports whether err is (or wraps) a spec.Error.
func IsError(err error) bool {
	var e *Error
	return errors.As(err, &e)
}

// DecodeError is a trial.toml syntax error (Python tomllib.TOMLDecodeError,
// which spec.load does not convert to SpecError). Msg ends with
// "(at line L, column C)" like tomllib; the parser's wording differs.
type DecodeError struct {
	Msg       string
	Line, Col int
}

func (e *DecodeError) Error() string { return e.Msg }

// Preserve the concrete compatibility error and its parser location, while
// exposing all malformed input to callers as a trial-file error (exit 2).
func (e *DecodeError) Unwrap() error { return &Error{Msg: e.Msg} }

// TypeName is the Python exception class name.
func (e *DecodeError) TypeName() string { return "TOMLDecodeError" }

// PyError is a Python exception other than SpecError that spec.load lets
// propagate (TypeError, ValueError from malformed TOML values); the console
// shows it as "<TypeName>: <message>".
type PyError struct{ Type, Msg string }

func (e *PyError) Error() string { return e.Msg }

func (e *PyError) Unwrap() error { return &Error{Msg: e.Msg} }

// TypeName is the Python exception class name.
func (e *PyError) TypeName() string { return e.Type }

// pyTypeName is type(v).__name__ for TOML/JSON values.
func pyTypeName(v any) string {
	switch v.(type) {
	case nil:
		return "NoneType"
	case string:
		return "str"
	case bool:
		return "bool"
	case int64, int, int32:
		return "int"
	case float64, float32:
		return "float"
	case M:
		return "dict"
	case []any:
		return "list"
	}
	if util.List(v) != nil {
		return "list"
	}
	return fmt.Sprintf("%T", v)
}

// pathPart is a value used as a path component (Path / value): strings only.
func pathPart(v any) (string, error) {
	if s, ok := v.(string); ok {
		return s, nil
	}
	return "", &PyError{"TypeError", fmt.Sprintf("unsupported operand type(s) for /: 'PosixPath' and '%s'", pyTypeName(v))}
}

func need(cond bool, format string, a ...any) error {
	if cond {
		return nil
	}
	return &Error{Msg: fmt.Sprintf(format, a...)}
}

// LoadOpts are spec.Load's optional arguments.
type LoadOpts struct {
	CleanupOnly bool
	// SkipReadiness skips only the checks that resolve the caller's
	// credentials (Python readiness=False: `ajx console` validates edits
	// without the trial's secrets exported).
	SkipReadiness bool
	// Reads: the command starts no worker (`ajx report`), so a cell a run would
	// refuse (cellProblem) does not keep finished results from being read.
	Reads bool
	// Output takes the place of trial.output_dir, as in `ajx ci --output`.
	Output string
}

// PlanItem is one (cell, repetition) of the run plan.
type PlanItem struct {
	Cell M
	Rep  int
}

// DecodeTOML parses TOML text into the canonical JSON shape (util.Normalize).
func DecodeTOML(text string) (M, error) { return decodeTOML(util.TOMLText(text)) }

var lineKeyRe = regexp.MustCompile(`^[ \t]*([A-Za-z0-9_][A-Za-z0-9_.-]*)[ \t]*=[ \t]*[^= \t\r]`)

// keyOfLine is "NAME: " for the key that a line of the file sets, or "": also
// where the lines above it are not whole, as the line is then a part of a value.
func keyOfLine(text string, number int) string {
	lines := strings.Split(text, "\n")
	if number < 1 || number > len(lines) {
		return ""
	}
	key := lineKeyRe.FindStringSubmatch(lines[number-1])
	if key == nil {
		return ""
	}
	if _, err := util.DecodeTOML(strings.Join(lines[:number-1], "\n")+"\n", &map[string]any{}); err != nil {
		return ""
	}
	return key[1] + ": "
}

func decodeTOML(text string) (M, error) {
	raw := map[string]any{}
	if _, err := util.DecodeTOML(text, &raw); err != nil {
		var pe toml.ParseError
		if errors.As(err, &pe) {
			msg := pe.Message
			if r, size := utf8.DecodeRuneInString(msg); size > 0 {
				msg = string(unicode.ToUpper(r)) + msg[size:]
			}
			return nil, &DecodeError{Msg: fmt.Sprintf("%s%s (at line %d, column %d)", keyOfLine(text, pe.Position.Line), msg, pe.Position.Line, pe.Position.Col),
				Line: pe.Position.Line, Col: pe.Position.Col}
		}
		return nil, &DecodeError{Msg: err.Error()}
	}
	return util.MapOr(util.Normalize(raw)), nil
}

// Resolve is pathlib's Path(p).resolve(): absolute, symlinks resolved for the
// part of the path that exists.
func Resolve(p string) string {
	abs, err := filepath.Abs(p)
	if err != nil {
		return p
	}
	if r, err := filepath.EvalSymlinks(abs); err == nil {
		return r
	}
	dir, rest := abs, ""
	for {
		parent := filepath.Dir(dir)
		rest = filepath.Join(filepath.Base(dir), rest)
		if parent == dir {
			return abs
		}
		dir = parent
		if r, err := filepath.EvalSymlinks(dir); err == nil {
			return filepath.Join(r, rest)
		}
	}
}

// sameFile reports whether two paths name one file or folder: by name, or by
// identity when both exist (a link, a hard link, a disk that ignores case).
func sameFile(a, b string) bool {
	if a == b {
		return true
	}
	sa, errA := os.Stat(a)
	sb, errB := os.Stat(b)
	return errA == nil && errB == nil && os.SameFile(sa, sb)
}

// ProductFolderProblem says why the default report folder,
// ajx-reports/<product>/<id>/, cannot be made from this product, or "". The
// words follow the name of the setting.
func ProductFolderProblem(product string) string {
	first, _, _ := strings.Cut(filepath.Clean(strings.TrimLeft(product, "/")), "/")
	if first != ".." && !strings.Contains(product, "\x00") {
		return ""
	}
	return Repr(product) + " cannot name the report folder (ajx-reports/<product>/<id>): it leads out of ajx-reports or holds a NUL"
}

// OutputDirProblem says why a run must not write into outputDir, or "". A run
// saves the plan, the reports and a copy of the prompt (task-prompt.md) there,
// so the folder must be neither the trial's own nor one where that copy would
// be the prompt itself. The words follow the name of the setting.
func OutputDirProblem(trialFile, promptPath, outputDir string) string {
	if sameFile(outputDir, filepath.Dir(Resolve(trialFile))) {
		return fmt.Sprintf("must not be the trial's own folder (%s): a run would write its reports over the trial's files; name another folder", outputDir)
	}
	if saved := filepath.Join(outputDir, "task-prompt.md"); sameFile(saved, promptPath) {
		return fmt.Sprintf("must not hold the task prompt as %s: a run saves its copy of the prompt under that name; "+
			"name another folder or move task.prompt_file", saved)
	}
	return ""
}

// OutputName is the name under which a run of the trial file at path is found by
// the output path as written, also when a link in it leads elsewhere now. With
// the trial file in it: another trial may write by the same link.
func OutputName(path, written string) string {
	return filepath.Clean(written) + "\x00" + path
}

// DeadOutput is DeadLink for the output folder of a trial.
func DeadOutput(sp M) string {
	written, _, _ := strings.Cut(util.S(sp["_output_name"]), "\x00")
	return DeadLink(written)
}

// DeadLink says that out, or a folder above it, is a link to a folder that is not there; "" when it is not. ajx makes no such folder:
// its disk can be away, and the reports with it.
func DeadLink(out string) string {
	if out == "" {
		return ""
	}
	out, _ = filepath.Abs(out)
	for at := out; at != filepath.Dir(at); at = filepath.Dir(at) {
		if _, err := os.Readlink(at); err != nil {
			if lexistsThere(at) {
				return ""
			}
			continue
		}
		if _, err := os.Stat(at); !os.IsNotExist(err) {
			return ""
		}
		to := "/"
		for parts, links := strings.Split(at, "/"), 0; len(parts) > 0; { // as realpath does: each link is followed, also behind one that leads nowhere
			part := parts[0]
			if parts = parts[1:]; part == "" || part == "." {
				continue
			} else if part == ".." {
				to = filepath.Dir(to)
				continue
			}
			next := filepath.Join(to, part)
			if target, err := os.Readlink(next); err != nil || links > 40 {
				to = next
			} else {
				if links++; filepath.IsAbs(target) {
					to = "/"
				}
				parts = append(strings.Split(target, "/"), parts...)
			}
		}
		return fmt.Sprintf("the output folder %s cannot be used: %s is a link to %s, and that folder is not there. Nothing was started. Put it back, or make an empty one with `mkdir -p %s`, "+
			"or name another output_dir", out, at, to, util.ShellQuote(to))
	}
	return ""
}

var namesAttempts = regexp.MustCompile("(ajx run (?:<trial>|trial\\.toml))( --runs |`)")

// NameOutput adds --output to the commands in a text of ajx's own when the
// attempts are not in the folder that the trial file names (`ajx ci --output`):
// without it `ajx run` looks for them in the trial's own folder.
func NameOutput(sp M, text string) string {
	out, own := util.S(util.Get(sp, "trial", "output_dir")), util.S(util.Get(sp, "_own_output_dir"))
	if own == "" || out == own {
		return text
	}
	return namesAttempts.ReplaceAllStringFunc(text, func(command string) string {
		if plain, all := strings.CutSuffix(command, "`"); all { // ajx run takes --output with --runs only
			return plain + " --output " + util.ShellQuote(out) + " --runs <attempt>`"
		}
		return strings.TrimSuffix(command, "--runs ") + "--output " + util.ShellQuote(out) + " --runs "
	})
}

// NameOutputOf is NameOutput for the attempts in the output folder out, by what
// is recorded there. --output is left out only when the trial file is known to
// name that folder: named without need it is right too, and without it `ajx run`
// would start a new attempt.
func NameOutputOf(out, text string) string {
	if !namesAttempts.MatchString(text) {
		return text
	}
	plan := util.ReadMap(filepath.Join(out, "matrix-plan.json"))
	sp, err := Load(util.S(plan["trial_file"]), LoadOpts{CleanupOnly: true})
	if err != nil {
		sp = M{"_own_output_dir": "?"}
	}
	return NameOutput(M{"trial": M{"output_dir": Resolve(out)}, "_own_output_dir": sp["_own_output_dir"]}, text)
}

func joinBase(base, p string) string {
	if filepath.IsAbs(p) {
		return p
	}
	return filepath.Join(base, p)
}

func expandUser(p string) string {
	if p == "~" || strings.HasPrefix(p, "~/") {
		home := os.Getenv("HOME")
		if home == "" {
			home = util.Home()
		}
		return home + p[1:]
	}
	return p
}

// pyInt is Python int(v) for TOML/JSON values.
func pyInt(v any) (int64, bool) {
	switch t := v.(type) {
	case bool:
		if t {
			return 1, true
		}
		return 0, true
	case int64:
		return t, true
	case int:
		return int64(t), true
	case float64:
		if math.IsNaN(t) || math.IsInf(t, 0) {
			return 0, false
		}
		return int64(t), true
	case string:
		s := strings.TrimFunc(t, unicode.IsSpace)
		s = strings.ReplaceAll(s, "_", "")
		if s == "" || strings.HasPrefix(t, "_") || strings.HasSuffix(t, "_") || strings.Contains(t, "__") {
			return 0, false
		}
		n, err := strconv.ParseInt(s, 10, 64)
		return n, err == nil
	}
	return 0, false
}

func setDefault(m M, key string, v any) {
	if _, ok := m[key]; !ok {
		m[key] = v
	}
}

// pyDict is dict(v) for a TOML table value (nil/falsy -> empty).
func pyDict(v any) (M, error) {
	if !util.Truthy(v) {
		return M{}, nil
	}
	switch t := v.(type) {
	case M:
		return util.Copy(t), nil
	case string:
		return nil, &PyError{"ValueError", fmt.Sprintf("dictionary update sequence element #0 has length %d; 2 is required",
			util.RuneLen(string([]rune(t)[:1])))}
	case []any:
		first := t[0]
		if s, ok := first.(string); ok {
			return nil, &PyError{"ValueError", fmt.Sprintf("dictionary update sequence element #0 has length %d; 2 is required", util.RuneLen(s))}
		}
		if l := util.List(first); l != nil {
			return nil, &PyError{"ValueError", fmt.Sprintf("dictionary update sequence element #0 has length %d; 2 is required", len(l))}
		}
		return nil, &PyError{"TypeError", fmt.Sprintf("cannot convert dictionary update sequence element #0 to a sequence")}
	}
	return nil, &PyError{"TypeError", fmt.Sprintf("'%s' object is not iterable", pyTypeName(v))}
}

// iterItems is `for item in (raw.get(key) or [])`: a table iterates its keys.
func iterItems(v any) []any {
	if !util.Truthy(v) {
		return nil
	}
	if l := util.List(v); l != nil {
		return l
	}
	switch t := v.(type) {
	case M:
		out := []any{}
		for _, k := range util.SortedKeys(t) {
			out = append(out, k)
		}
		return out
	case string:
		out := []any{}
		for _, r := range t {
			out = append(out, string(r))
		}
		return out
	}
	return []any{v}
}

func stripBytes(b []byte) []byte { return bytes.Trim(b, " \t\n\r\x0b\x0c") }

func pyStrip(s string) string {
	return strings.TrimFunc(s, func(r rune) bool { return unicode.IsSpace(r) || (r >= 0x1c && r <= 0x1f) })
}

func pathParts(p string) []string {
	var out []string
	for _, s := range strings.Split(p, "/") {
		if s != "" && s != "." {
			out = append(out, s)
		}
	}
	return out
}

// tupleRepr is repr() of a Python tuple of strings: ('a',) or ('a', 'b').
func tupleRepr(items []string) string {
	if len(items) == 1 {
		return "(" + Repr(items[0]) + ",)"
	}
	parts := make([]string, len(items))
	for i, s := range items {
		parts[i] = Repr(s)
	}
	return "(" + strings.Join(parts, ", ") + ")"
}

// profileError converts a profile normalization/validation error into a
// spec.Error the way Python converts TypeError/ValueError into SpecError.
// Other failures (EnvironmentError, OSError, interruption) propagate.
func profileError(err error, prefix string) error {
	if err == nil {
		return nil
	}
	var v interface{ IsValue() bool }
	if errors.As(err, &v) && !v.IsValue() {
		return err
	}
	var t interface{ TypeName() string }
	if errors.As(err, &t) && v == nil {
		switch t.TypeName() {
		case "ValueError", "TypeError", "_InspectionChanged", "SpecError":
		default:
			return err
		}
	}
	var pe *fs.PathError
	if errors.As(err, &pe) || util.Interrupted(err) {
		return err
	}
	return &Error{Msg: prefix + err.Error()}
}

// CandidateEnv names a file with the text a trial file would have: the console checks a new attempt with
// it before it edits the trial. It holds only for the trial beside whose .ajx-console folder it lies.
const CandidateEnv = "AJX_TRIAL_CANDIDATE"

func candidate(path string) string {
	c := os.Getenv(CandidateEnv)
	if c != "" && filepath.Dir(c) == filepath.Join(filepath.Dir(path), ".ajx-console") && strings.HasSuffix(c, "-"+filepath.Base(path)) {
		return c
	}
	return path
}

func load(path string, o LoadOpts, read func(string) string) (M, error) {
	readiness := !o.SkipReadiness
	cleanupOnly := o.CleanupOnly
	path = Resolve(path)
	if _, err := os.Stat(path); err != nil {
		return nil, Errorf("trial file not found: %s%s", path, WayBack(path))
	}
	data, err := os.ReadFile(candidate(path))
	if err != nil {
		return nil, Errorf("cannot read trial file %s: %v", path, err)
	}
	if !utf8.Valid(data) {
		return nil, Errorf("trial file %s is not valid UTF-8", path)
	}
	raw, err := decodeTOML(read(string(data)))
	if err != nil {
		return nil, err
	}
	base := filepath.Dir(path)
	plugin.Load(base)

	trial, err := pyDict(raw["trial"])
	if err != nil {
		return nil, err
	}
	idv, hasID := trial["id"]
	if !hasID {
		idv = ""
	}
	if err := need(idMatch(PyStr(idv)), "trial.id must be a short lowercase slug"); err != nil {
		return nil, err
	}
	if err := need(util.Truthy(trial["product"]), "trial.product is required"); err != nil {
		return nil, err
	}
	if s, ok := trial["product"].(string); ok && strings.TrimSpace(s) == "" {
		return nil, Errorf("trial.product is required")
	}
	for _, d := range []struct {
		k string
		v any
	}{{"product_version_cmd", nil}, {"workspace_root", "/tmp"}, {"repetitions", int64(1)}, {"parallel", int64(1)},
		{"timeout_seconds", int64(1800)}, {"max_budget_usd", nil}, {"order_seed", int64(0)}, {"cache", "isolated"},
		{"narrate_timeout_seconds", int64(900)}, {"environment", nil}, {"agent_configuration", nil},
		{"shell_startup", "inherit"}} {
		setDefault(trial, d.k, d.v)
	}
	product, err := pathPart(trial["product"])
	if err != nil {
		return nil, err
	}
	tid, err := pathPart(trial["id"])
	if err != nil {
		return nil, err
	}
	if _, set := trial["output_dir"]; !set {
		if problem := ProductFolderProblem(product); problem != "" {
			return nil, Errorf("trial.product %s; name the folder in trial.output_dir", problem)
		}
		trial["output_dir"] = filepath.Join(base, "ajx-reports", product, tid)
	}
	if err := need(trial["cache"] == "isolated" || trial["cache"] == "shared", "trial.cache must be isolated|shared"); err != nil {
		return nil, err
	}
	if err := need(trial["shell_startup"] == "inherit" || trial["shell_startup"] == "skip", "trial.shell_startup must be inherit|skip"); err != nil {
		return nil, err
	}
	for _, key := range []string{"repetitions", "parallel", "timeout_seconds", "narrate_timeout_seconds", "order_seed"} {
		n, ok := pyInt(trial[key])
		if !ok {
			return nil, Errorf("trial.%s must be an integer", key)
		}
		trial[key] = n
	}
	if err := need(trial["repetitions"].(int64) >= 1, "trial.repetitions must be >= 1"); err != nil {
		return nil, err
	}
	if err := need(trial["parallel"].(int64) >= 1, "trial.parallel must be >= 1"); err != nil {
		return nil, err
	}
	if err := need(trial["timeout_seconds"].(int64) >= 1 && trial["narrate_timeout_seconds"].(int64) >= 1,
		"timeouts must be >= 1 second"); err != nil {
		return nil, err
	}
	if budget := trial["max_budget_usd"]; budget != nil && !cleanupOnly && !o.Reads {
		if usd, ok := util.Num(budget); !ok || !(usd > 0) || math.IsInf(usd, 0) { // !(usd > 0): NaN too
			return nil, Errorf("trial.max_budget_usd must be a finite positive number; remove the line for no cap")
		}
	}
	od, err := pathPart(trial["output_dir"])
	if err != nil {
		return nil, err
	}
	written := joinBase(base, od)
	own := Resolve(written)
	if o.Output != "" {
		if written, err = filepath.Abs(o.Output); err != nil {
			return nil, err
		}
	}
	outputDir := Resolve(written)
	trial["output_dir"] = outputDir
	if _, err := os.Stat(filepath.Join(outputDir, InputsFile)); err == nil { // a run compares the trial's files: what is printed from now on is noted
		util.KeepPrinted(filepath.Join(base, consoleState))
	}
	wr, ok := trial["workspace_root"].(string)
	if !ok {
		return nil, &PyError{"TypeError", fmt.Sprintf("argument should be a str or an os.PathLike object where __fspath__ returns a str, not '%s'", pyTypeName(trial["workspace_root"]))}
	}
	trial["workspace_root"] = Resolve(expandUser(wr))

	savedPlan := M{}
	if cleanupOnly {
		v, err := util.ReadJSON(filepath.Join(outputDir, "matrix-plan.json"), M{})
		if err != nil && !errors.Is(err, syscall.ELOOP) { // a link that leads to itself: nothing is saved there
			return nil, err
		}
		if util.Truthy(v) {
			m, ok := v.(M)
			if !ok {
				return nil, Errorf("saved matrix plan must be an object")
			}
			savedPlan = m
		}
	}
	savedProfiles, hasSaved := savedPlan["normalized_profiles"], false
	if savedProfiles != nil {
		hasSaved = true
		sp, ok := savedProfiles.(M)
		valid := ok && util.Int(sp["schema_version"], -1) == 1 && sp["schema_version"] != true
		if valid {
			for _, key := range []string{"environments", "agent_configurations"} {
				if _, isMap := sp[key].(M); !isMap {
					valid = false
				}
			}
		}
		if err := need(valid, "saved profile contract is invalid; cleanup requires the original matrix plan"); err != nil {
			return nil, err
		}
		here := Resolve(util.S(savedPlan["trial_file"])) == path // also by a link that was left at its old name
		wayBack := "Use that folder; when this one was only renamed, move it back"
		if here {
			wayBack = "Put trial.id and trial.product back as they were, and repeat this command"
		}
		if err := need(here && savedPlan["trial_id"] == trial["id"] &&
			valuesEqual(savedPlan["product"], trial["product"]),
			"saved profile contract belongs to a different trial: its attempts were made with %s (id %s, product %s). %s",
			PyStr(savedPlan["trial_file"]), Repr(savedPlan["trial_id"]), Repr(savedPlan["product"]), wayBack); err != nil {
			return nil, err
		}
	}

	task, err := pyDict(raw["task"])
	if err != nil {
		return nil, err
	}
	if err := need(util.Truthy(task["prompt_file"]), "task.prompt_file is required"); err != nil {
		return nil, err
	}
	var promptPath string
	if hasSaved {
		promptPath = filepath.Join(outputDir, "task-prompt.md")
	} else {
		pf, err := pathPart(task["prompt_file"])
		if err != nil {
			return nil, err
		}
		promptPath = Resolve(joinBase(base, pf))
		if problem := OutputDirProblem(path, promptPath, outputDir); problem != "" {
			return nil, Errorf("trial.output_dir %s", problem)
		}
	}
	if _, err := os.Stat(promptPath); err != nil {
		return nil, Errorf("task prompt not found: %s%s", promptPath, WayBack(promptPath))
	}
	promptBytes, err := os.ReadFile(promptPath)
	if err != nil {
		return nil, Errorf("cannot read task prompt %s: %v", promptPath, err)
	}
	if err := need(len(stripBytes(promptBytes)) > 0, "task prompt is empty"); err != nil {
		return nil, err
	}
	promptSha := util.Sha256Bytes(promptBytes)
	if hasSaved && promptSha != savedPlan["task_prompt_sha256"] { // an editor or a formatter changed the copy: the prompt itself will do
		if pf, err := pathPart(task["prompt_file"]); err == nil {
			if own, err := os.ReadFile(Resolve(joinBase(base, pf))); err == nil && util.Sha256Bytes(own) == savedPlan["task_prompt_sha256"] {
				promptBytes, promptSha = own, util.Sha256Bytes(own)
			}
		}
	}
	if hasSaved {
		if err := need(promptSha == savedPlan["task_prompt_sha256"], "saved task prompt does not match the original matrix plan. Put the old prompt back in %s, and repeat this command", Resolve(joinBase(base, util.S(task["prompt_file"])))); err != nil {
			return nil, err
		}
	}
	if !utf8.Valid(promptBytes) {
		return nil, Errorf("task prompt %s is not valid UTF-8", promptPath)
	}
	task["prompt_path"] = promptPath
	task["prompt_sha256"] = promptSha
	task["prompt_text"] = string(promptBytes)
	setDefault(task, "materials", []any{})
	setDefault(task, "human", "unavailable")
	// The account the worker acts in, checked by doctor in the worker's own tool shell.
	ident := task["identity_cmd"]
	if l, isList := ident.([]any); isList {
		ok := len(l) > 0
		var argv []string
		for _, a := range l {
			s, isStr := a.(string)
			ok = ok && isStr
			argv = append(argv, s)
		}
		if err := need(ok, "task.identity_cmd list must hold strings"); err != nil {
			return nil, err
		}
		ident = util.ShellJoin(argv)
	}
	identStr, isStr := ident.(string)
	if err := need(ident == nil || (isStr && pyStrip(identStr) != ""),
		"task.identity_cmd must be a shell command string or an argv list"); err != nil {
		return nil, err
	}
	task["identity_cmd"] = ident
	if util.Truthy(task["fixture_dir"]) {
		fd, err := pathPart(task["fixture_dir"])
		if err != nil {
			return nil, err
		}
		fixture := Resolve(joinBase(base, fd))
		if !cleanupOnly {
			st, err := os.Stat(fixture)
			own := ""
			if err != nil && len(util.GlobIn(outputDir, "runs/*/state.json")) > 0 {
				own = ". An attempt that began and is not finished has its own copy of it: put the folder back, or make an empty one there, and the same command finishes that attempt"
			}
			if err := need(err == nil && st.IsDir(), "fixture_dir not found: %s%s", fixture, own); err != nil {
				return nil, err
			}
		}
		task["fixture_dir"] = fixture
	} else {
		task["fixture_dir"] = nil
	}

	adapters := M{}
	if util.Truthy(raw["adapters"]) {
		table, ok := raw["adapters"].(M)
		if !ok {
			return nil, &PyError{"AttributeError", fmt.Sprintf("'%s' object has no attribute 'items'", pyTypeName(raw["adapters"]))}
		}
		for _, name := range util.SortedKeys(table) {
			conf, err := pyDict(table[name])
			if err != nil {
				return nil, err
			}
			adapters[name] = conf
		}
	}
	for _, name := range util.SortedKeys(adapters) {
		conf := adapters[name].(M)
		_, isList := conf["execute"].([]any)
		if err := need(isList && util.Truthy(conf["execute"]), "adapters.%s.execute must be a non-empty argv list", name); err != nil {
			return nil, err
		}
		if err := validateAdapterFields(conf, "adapters."+name); err != nil {
			return nil, err
		}
	}
	authProfiles := M{}
	if util.Truthy(raw["auth"]) {
		table, ok := raw["auth"].(M)
		if !ok {
			return nil, &PyError{"AttributeError", fmt.Sprintf("'%s' object has no attribute 'items'", pyTypeName(raw["auth"]))}
		}
		for _, name := range util.SortedKeys(table) {
			conf, err := pyDict(table[name])
			if err != nil {
				return nil, err
			}
			authProfiles[name] = conf
		}
	}
	authNames := plugin.Names("auth")
	for _, name := range util.SortedKeys(authProfiles) {
		t, _ := authProfiles[name].(M)["type"].(string)
		if err := need(util.Contains(authNames, t), "auth.%s.type must be one of %s", name, ReprList(authNames)); err != nil {
			return nil, err
		}
		if err := validateAuthFields(authProfiles[name].(M), "auth."+name); err != nil {
			return nil, err
		}
	}
	runner := M{"type": "local"}
	if util.Truthy(raw["runner"]) {
		if runner, err = pyDict(raw["runner"]); err != nil {
			return nil, err
		}
	}
	profiles := M{}
	for _, key := range []string{"environments", "agent_configurations"} {
		var table any
		if hasSaved {
			table = savedProfiles.(M)[key]
		} else if v, ok := raw[key]; ok {
			table = v
		} else {
			table = M{}
		}
		tm, ok := table.(M)
		if err := need(ok, "%s must contain named profile tables", key); err != nil {
			return nil, err
		}
		allIDs := true
		for name := range tm {
			if !idFullMatch(name) {
				allIDs = false
			}
		}
		if err := need(allIDs, "%s names must be short lowercase slugs", key); err != nil {
			return nil, err
		}
		if hasSaved {
			profiles[key] = tm
			continue
		}
		var norm M
		if key == "environments" {
			norm, err = environments.NormalizeProfiles(tm, base)
		} else {
			norm, err = agentconfig.NormalizeProfiles(tm, base)
		}
		if err != nil {
			return nil, profileError(err, "")
		}
		if norm == nil {
			norm = M{}
		}
		profiles[key] = norm
	}

	reporter, err := pyDict(raw["reporter"])
	if err != nil {
		return nil, err
	}
	for _, k := range []string{"harness", "model", "effort", "auth"} {
		setDefault(reporter, k, nil)
	}
	if err := validateStrings(reporter, "reporter", "model", "effort"); err != nil {
		return nil, err
	}
	if err := validateStringList(task, "materials", "task"); err != nil {
		return nil, err
	}

	commands := map[string][]any{}
	for _, key := range []string{"setup", "verify", "teardown", "preflight"} {
		out, err := loadCommands(raw, key)
		if err != nil {
			return nil, err
		}
		commands[key] = out
	}
	env := M{}
	if util.Truthy(raw["env"]) {
		table, ok := raw["env"].(M)
		if !ok {
			return nil, &PyError{"AttributeError", fmt.Sprintf("'%s' object has no attribute 'items'", pyTypeName(raw["env"]))}
		}
		for k, v := range table {
			env[k] = PyStr(v)
		}
	}
	local, err := environments.NormalizeProfiles(M{"ajx-local": M{"backend": "local"}}, base)
	if err != nil {
		return nil, err
	}
	spec := M{
		"path": path, "sha256": util.Sha256Bytes(data), "trial": trial, "task": task,
		"setup": commands["setup"], "verify": commands["verify"], "teardown": commands["teardown"],
		"preflight": commands["preflight"], "reporter": reporter, "env": env, "adapters": adapters,
		"auth": authProfiles, "runner": runner, "cells": []any{},
		"environments": profiles["environments"], "agent_configurations": profiles["agent_configurations"],
		"_configuration_environment": util.Map(local["ajx-local"]),
		"_cleanup_only":              cleanupOnly,
		"_own_output_dir":            own,
		"_output_name":               OutputName(path, written),
		"_misspelt_tables":           misspeltTables(raw),
		"_verify_as_written":         iterItems(raw["verify"]), // without the defaults
	}

	if hasSaved { // the cleanup works with what is saved; what the trial says today is only compared (Today)
		spec["_today"] = M{"prompt_file": task["prompt_file"], "environments": raw["environments"], "agent_configurations": raw["agent_configurations"]}
	}

	_, rawHasRunner := raw["runner"]
	seen := map[string]bool{}
	var cells []any
	for i, item := range iterItems(raw["cells"]) {
		cell, err := pyDict(item)
		if err != nil {
			return nil, err
		}
		cid, hasCID := cell["id"]
		if !hasCID {
			cid = ""
		}
		if err := need(idMatch(PyStr(cid)), "cells[%d].id must be a short lowercase slug", i); err != nil {
			return nil, err
		}
		names := HarnessNames(spec)
		h, _ := cell["harness"].(string)
		if err := need(util.Contains(names, h) && cell["harness"] != nil, "cells[%d].harness %s unknown; available %s",
			i, Repr(cell["harness"]), ReprList(names)); err != nil {
			return nil, err
		}
		for _, d := range []struct {
			k string
			v any
		}{{"model", nil}, {"effort", nil}, {"config", "clean"}, {"args", []any{}}, {"env", M{}}, {"auth", nil},
			{"runner", nil}, {"environment", trial["environment"]}, {"agent_configuration", trial["agent_configuration"]},
			{"shell_startup", trial["shell_startup"]}} {
			setDefault(cell, d.k, d.v)
		}
		field := fmt.Sprintf("cells[%d]", i)
		if err := validateStrings(cell, field, "model", "effort"); err != nil {
			return nil, err
		}
		if err := validateEnv(cell, "env", field); err != nil {
			return nil, err
		}
		if err := need(cell["config"] == "clean" || cell["config"] == "user", "cells[%d].config must be clean|user", i); err != nil {
			return nil, err
		}
		if err := need(cell["shell_startup"] == "inherit" || cell["shell_startup"] == "skip",
			"cells[%d].shell_startup must be inherit|skip", i); err != nil {
			return nil, err
		}
		args, isList := cell["args"].([]any)
		allStr := isList
		for _, a := range args {
			if _, ok := a.(string); !ok {
				allStr = false
			}
		}
		if err := need(allStr, "cells[%d].args must be a list of strings", i); err != nil {
			return nil, err
		}
		for _, kt := range [][2]string{{"environment", "environments"}, {"agent_configuration", "agent_configurations"}} {
			ref := cell[kt[0]]
			s, isStr := ref.(string)
			_, known := util.MapOr(spec[kt[1]])[s]
			if hasSaved { // an attempt is cleaned up with the cell it ran with; today's is only compared
				_, today := util.MapOr(raw[kt[1]])[s]
				known = known || today
			}
			if err := need(ref == nil || (isStr && known), "cells[%d].%s must name a [%s.NAME] profile", i, kt[0], kt[1]); err != nil {
				return nil, err
			}
		}
		if util.Truthy(cell["environment"]) || util.Truthy(cell["agent_configuration"]) {
			if err := need(!util.Truthy(cell["runner"]) && !rawHasRunner,
				"cells[%d]: environment/agent profiles and legacy runner settings cannot be combined", i); err != nil {
				return nil, err
			}
			if err := need(trial["cache"] == "isolated", "cells[%d]: environments require trial.cache='isolated'", i); err != nil {
				return nil, err
			}
			if err := need(cell["config"] == "clean", "cells[%d]: environments require config='clean'", i); err != nil {
				return nil, err
			}
		}
		expanded, err := expandModels(cell, i)
		if err != nil {
			return nil, err
		}
		for _, one := range expanded {
			id := PyStr(one["id"])
			if err := need(!seen[id], "duplicate cell id %s", id); err != nil {
				return nil, err
			}
			seen[id] = true
			cells = append(cells, one)
			spec["cells"] = cells
		}
	}
	if err := need(len(cells) > 0, "at least one [[cells]] entry is required"); err != nil {
		return nil, err
	}
	if !util.Truthy(reporter["harness"]) {
		var candidate M
		for _, c := range util.Maps(cells) {
			h, err := HarnessFor(spec, util.Str(c["harness"]))
			if err != nil {
				return nil, err
			}
			if h.Base().CanReport {
				candidate = c
				break
			}
		}
		if candidate != nil {
			reporter["harness"] = candidate["harness"]
			if !util.Truthy(reporter["auth"]) {
				reporter["auth"] = candidate["auth"]
			}
		} else {
			reporter["harness"] = "claude-code"
		}
	}
	rh, _ := reporter["harness"].(string)
	if err := need(util.Contains(HarnessNames(spec), rh), "unknown reporter.harness %s", Repr(reporter["harness"])); err != nil {
		return nil, err
	}
	rhh, err := HarnessFor(spec, rh)
	if err != nil {
		return nil, err
	}
	if err := need(rhh.Base().CanReport, "reporter.harness %s has no restricted reporter adapter; "+
		"choose claude-code, codex, kiro-cli, or a plugin implementing report()", Repr(rh)); err != nil {
		return nil, err
	}
	for _, cell := range util.Maps(cells) {
		auth, err := AuthFor(spec, cell, "")
		if err != nil {
			return nil, err
		}
		environment := EnvironmentFor(spec, cell)
		configuration := AgentConfigurationFor(spec, cell)
		if hasSaved { // the saved profiles belong to the cells that ran, and were asked then
			continue
		}
		if environment == nil && !cleanupOnly {
			if problem := locationProblem(raw, spec, cell); problem != "" {
				return nil, Errorf("cell %s: %s", PyStr(cell["id"]), problem)
			}
		}
		if err := validateCell(spec, cell, auth, environment, configuration, cleanupOnly, readiness); err != nil {
			return nil, profileError(err, fmt.Sprintf("cell %s: ", PyStr(cell["id"])))
		}
	}
	if _, err := AuthFor(spec, M{"id": "reporter", "harness": reporter["harness"], "auth": reporter["auth"]}, ""); err != nil {
		return nil, err
	}
	if !cleanupOnly {
		if problem := FixtureProblem(spec); problem != "" {
			return nil, Errorf("%s", problem)
		}
		for _, cell := range util.Maps(cells) {
			if !o.Reads {
				if err := cellProblem(spec, cell); err != nil {
					return nil, err
				}
			}
			prefix, err := wrapperPrefix(spec, cell)
			if err != nil {
				return nil, err
			}
			if prefix != nil { // the workspace is a new folder under workspace_root
				values := map[string]string{"workspace": util.S(trial["workspace_root"]) + "/run", "run_token": "token"}
				if _, err := prefix.Command([]string{"worker"}, values); err != nil {
					return nil, Errorf("cell %s: %s", PyStr(cell["id"]), err)
				}
			}
		}
	}
	return spec, nil
}

// locationProblem names a command whose written location = "environment" a cell
// without an environment profile cannot give: a docker or wrapper runner starts
// the worker elsewhere and trial commands on the host. With the local runner
// both run in the same place. A location that is not written is no request.
func locationProblem(raw, spec, cell M) string {
	kind := "local"
	switch runner := util.Or(cell["runner"], spec["runner"]).(type) {
	case string:
		if runner != "" {
			kind = runner
		}
	case M:
		if t, ok := runner["type"]; ok {
			kind = util.Str(t)
		}
	}
	if kind == "local" {
		return ""
	}
	for _, key := range []string{"setup", "preflight", "verify", "teardown"} {
		for i, item := range iterItems(raw[key]) {
			if m, ok := item.(M); ok && m["location"] == "environment" {
				return fmt.Sprintf("%s[%d].location = \"environment\" needs an environment profile; with the %s runner "+
					"ajx runs this command on the host. Write location = \"host\" to run it there, or give the "+
					"cell an [environments.NAME] profile in place of the runner", key, i, kind)
			}
		}
	}
	return ""
}

func validateCell(spec, cell M, auth plugin.Auth, environment, configuration M, cleanupOnly, readiness bool) error {
	if environment != nil {
		b := auth.Base()
		if err := need(b.IsolatesConfig, "auth %s cannot use fresh HOME/config directories; "+
			"environments require an auth profile that supplies credentials to isolated configuration", Repr(b.Profile)); err != nil {
			return err
		}
		env := WorkerEnv(spec, cell, auth)
		withEnv := util.Copy(cell)
		withEnv["env"] = util.AnyMap(env)
		withEnv["unset_env"] = util.List(append([]string{}, auth.Unset()...))
		if err := environments.ValidateForCell(environment, withEnv); err != nil {
			return err
		}
		if !cleanupOnly && readiness {
			// Readiness resolves ${VAR} references against the caller's shell. `ajx status` and the
			// cleanup stages never start a worker, so they must not need the trial's secrets exported.
			problems := auth.EnvironmentProblems(env, environment)
			if err := need(len(problems) == 0, "auth %s is not ready for the selected environment: %s",
				Repr(b.Profile), strings.Join(problems, "; ")); err != nil {
				return err
			}
		}
	}
	if configuration != nil {
		h, err := HarnessFor(spec, util.Str(cell["harness"]))
		if err != nil {
			return err
		}
		if err := agentconfig.ValidateForCell(configuration, cell, h, auth, environment); err != nil {
			return err
		}
	}
	return nil
}

func valuesEqual(a, b any) bool {
	if fa, ok := util.Num(a); ok {
		fb, ok2 := util.Num(b)
		return ok2 && fa == fb
	}
	return a == b
}

// SignInsOf are the sign-ins that a [[setup]] or [[preflight]] step says it makes:
// "task" for the account of [task] identity_cmd, else the name of an auth profile.
func SignInsOf(cmd M) (names []string) {
	list, isList := cmd["signs_in"].([]any)
	if !isList {
		list = []any{cmd["signs_in"]}
	}
	for _, v := range list {
		if name, _ := v.(string); name != "" {
			names = append(names, name)
		}
	}
	return names
}

func loadCommands(raw M, key string) ([]any, error) {
	out := []any{}
	checks := plugin.Names("check")
	for i, item := range iterItems(raw[key]) {
		m, ok := item.(M)
		if err := need(ok, "%s[%d] must be a table", key, i); err != nil {
			return nil, err
		}
		entry := util.Copy(m)
		setDefault(entry, "type", "shell")
		tv, has := m["timeout"]
		if !has {
			tv = int64(600)
		}
		t, ok := pyInt(tv)
		if !ok {
			return nil, Errorf("%s[%d].timeout must be an integer", key, i)
		}
		entry["timeout"] = t
		if t < 1 {
			return nil, Errorf("%s[%d].timeout must be >= 1 second", key, i)
		}
		if key != "verify" {
			if err := need(entry["type"] == "shell", "%s[%d].type must be shell (only [[verify]] has other check types)", key, i); err != nil {
				return nil, err
			}
		}
		if entry["type"] == "shell" {
			if err := need(util.Truthy(m["run"]), "%s[%d].run is required for type=shell", key, i); err != nil {
				return nil, err
			}
			run, isString := m["run"].(string)
			if err := need(isString && strings.TrimSpace(run) != "" && !strings.ContainsRune(run, '\x00'),
				"%s[%d].run must be a non-empty command string", key, i); err != nil {
				return nil, err
			}
		}
		// credential-error scanning opt-out, for a command that expects access to be denied
		entry["allow_auth_errors"] = util.Truthy(m["allow_auth_errors"])
		if util.Truthy(m["run"]) {
			setDefault(entry, "name", util.Clip(PyStr(m["run"]), 60))
		} else {
			setDefault(entry, "name", entry["type"])
		}
		if key == "verify" {
			typ, _ := entry["type"].(string)
			if err := need(util.Contains(checks, typ), "verify[%d].type %s unknown; available %s", i, Repr(entry["type"]), ReprList(checks)); err != nil {
				return nil, err
			}
			if typ == "file_exists" {
				pattern, isStr := entry["path"].(string)
				valid := isStr && pattern != "" && !strings.Contains(pattern, "\x00") && !strings.HasPrefix(pattern, "/") &&
					!util.Contains(pathParts(pattern), "..")
				if err := need(valid, "verify[%d].path must be a non-empty glob beneath the workspace, without '..'", i); err != nil {
					return nil, err
				}
				if _, err := builtin.FileCount(entry); err != nil {
					return nil, Errorf("verify[%d].%s", i, err)
				}
			}
			if typ == "http" {
				u, _ := entry["url"].(string)
				if err := builtin.ValidateHTTPURL(u); err != nil {
					return nil, Errorf("verify[%d].%s", i, err)
				}
			}
		}
		if err := validateCheckPatterns(entry, fmt.Sprintf("%s[%d]", key, i)); err != nil {
			return nil, err
		}
		if v, there := m["signs_in"]; there && (key == "setup" || key == "preflight") {
			names := SignInsOf(m)
			if l, isList := v.([]any); len(names) == 0 || isList && len(l) != len(names) {
				return nil, Errorf("%s[%d].signs_in must name what the step signs in: \"task\", an auth profile, or a list of them", key, i)
			}
		}
		if key == "verify" {
			setDefault(entry, "location", "host")
		} else {
			setDefault(entry, "location", "environment")
		}
		if err := need(entry["location"] == "host" || entry["location"] == "environment", "%s[%d].location must be host|environment", key, i); err != nil {
			return nil, err
		}
		if err := need(entry["type"] == "shell" || entry["location"] == "host", "%s[%d]: only shell checks can use location='environment'", key, i); err != nil {
			return nil, err
		}
		out = append(out, entry)
	}
	return out, nil
}

// expandModels: `models = ["sonnet", "opus"]` is one cell per model, ids
// `<id>-<model>`, grouped under `<id>`.
func expandModels(cell M, i int) ([]M, error) {
	models, has := cell["models"]
	delete(cell, "models")
	if !has || models == nil {
		return []M{cell}, nil
	}
	list, isList := models.([]any)
	valid := isList && len(list) > 0
	var names []string
	for _, m := range list {
		s, ok := m.(string)
		if !ok || pyStrip(s) == "" {
			valid = false
		}
		names = append(names, s)
	}
	if err := need(valid, "cells[%d].models must be a non-empty list of model names", i); err != nil {
		return nil, err
	}
	if err := need(!util.Truthy(cell["model"]), "cells[%d]: set model or models, not both", i); err != nil {
		return nil, err
	}
	if err := need(len(util.Uniq(names)) == len(names), "cells[%d].models lists a model twice", i); err != nil {
		return nil, err
	}
	var out []M
	for _, model := range names {
		suffix := strings.Trim(notIDPattern.ReplaceAllString(strings.ToLower(model), "-"), "-.")
		cid := PyStr(cell["id"]) + "-" + suffix
		if err := need(idMatch(cid), "cells[%d]: cell id %s derived from model %s is not a short "+
			"lowercase slug; shorten the id or write a separate [[cells]] entry for this model", i, Repr(cid), Repr(model)); err != nil {
			return nil, err
		}
		one := util.Copy(cell)
		one["id"], one["model"], one["group"] = cid, model, cell["id"]
		out = append(out, one)
	}
	return out, nil
}

// HarnessNames lists registered harnesses plus the trial's declarative adapters, sorted.
func HarnessNames(spec M) []string {
	names := append([]string{}, plugin.Names("harness")...)
	names = append(names, util.SortedKeys(util.MapOr(spec["adapters"]))...)
	return util.Uniq(names)
}

// WorkerEnv is the variables ajx sets for a worker: trial [env], then the
// cell's env, then the auth profile's.
func WorkerEnv(spec, cell M, auth plugin.Auth) map[string]string {
	env := util.StrMap(spec["env"])
	for k, v := range util.MapOr(cell["env"]) {
		env[k] = PyStr(v)
	}
	noteTyped(spec, env)
	if auth == nil {
		return env
	}
	for k, v := range plugin.AuthEnv(auth) {
		env[k] = v
	}
	if EnvironmentFor(spec, cell) != nil {
		// Selecting an auth profile authorizes its explicitly required variables,
		// without inheriting unrelated caller credentials or harness settings.
		for _, name := range auth.Base().RequiredEnv {
			if _, ok := env[name]; ok {
				continue
			}
			if v, ok := os.LookupEnv(name); ok {
				env[name] = v
			}
		}
	}
	return env
}

// HarnessFor constructs the harness adapter for name: a trial's
// declarative [adapters.<name>] or a registered plugin.
func HarnessFor(spec M, name string) (plugin.Harness, error) {
	if conf, ok := util.MapOr(spec["adapters"])[name]; ok {
		return builtin.NewDeclarative(name, util.MapOr(conf)), nil
	}
	return plugin.NewHarness(name)
}

// AuthFor resolves a cell's auth: override, else the cell's auth, else the
// harness default. It may name a trial [auth.<profile>] or an auth plugin type.
func AuthFor(spec, cell M, override string) (plugin.Auth, error) {
	harnessName := util.Str(cell["harness"])
	h, err := HarnessFor(spec, harnessName)
	if err != nil {
		return nil, err
	}
	ref := override
	if ref == "" {
		ref = util.Str(cell["auth"])
	}
	if ref == "" {
		ref = h.Base().DefaultAuthName()
	}
	cid := PyStr(cell["id"])
	var typ string
	conf := M{}
	if profile := util.Map(util.MapOr(spec["auth"])[ref]); len(profile) > 0 {
		typ, conf = util.Str(profile["type"]), profile
	} else {
		names, shown := plugin.Names("auth"), "(not shown: it can be a key)"
		if idMatch(ref) {
			shown = Repr(ref)
		}
		if err := need(util.Contains(names, ref), "cell %s: auth %s is neither a [auth.*] profile "+
			"nor an auth type %s", cid, shown, ReprList(names)); err != nil {
			return nil, err
		}
		typ = ref
	}
	account, accountIn := "", ""
	if typ == "codex-chatgpt" { // worker, reporter and doctor: one account
		if home := util.Str(conf["codex_home"]); conf["codex_home"] != nil && home != "" {
			account = home
		} else if util.Get(conf, "env", "CODEX_HOME") != nil { // NamedButMissing asks for the profile's env
		} else if home := util.Get(cell, "env", "CODEX_HOME"); home != nil {
			account, accountIn = util.Str(home), "the env of cell "+cid
		} else if home := util.Get(spec, "env", "CODEX_HOME"); home != nil {
			account, accountIn = util.Str(home), "[env]"
		}
		var unset any
		if util.Contains(util.Strings(conf["unset"]), "CODEX_HOME") {
			unset = "" // the person's own CODEX_HOME does not count
		}
		home, err := util.CodexHome(conf["codex_home"], util.Get(conf, "env", "CODEX_HOME"), util.Get(cell, "env", "CODEX_HOME"),
			util.Get(spec, "env", "CODEX_HOME"), unset)
		if err != nil {
			return nil, Errorf("cell %s: %s", cid, err)
		}
		if home != "" {
			conf = util.Copy(conf)
			conf["codex_home"] = home
		}
	}
	auth, err := plugin.NewAuth(typ, conf)
	if err != nil {
		return nil, err
	}
	b := auth.Base()
	_, isAdapter := util.MapOr(spec["adapters"])[harnessName]
	if err := need(util.Contains(b.Harnesses, "*") || util.Contains(b.Harnesses, harnessName) || isAdapter,
		"cell %s: auth type %s is for %s, not %s", cid, Repr(auth.Name()), tupleRepr(b.Harnesses), harnessName); err != nil {
		return nil, err
	}
	b.Profile = ref
	b.Account, b.AccountIn = account, accountIn
	worker := slices.ContainsFunc(util.List(spec["cells"]), func(c any) bool { return util.Str(util.MapOr(c)["id"]) == util.Str(cell["id"]) }) // the reporter is on this machine
	if worker && cid != "reporter" && typ != "codex-chatgpt" && EnvironmentFor(spec, cell) == nil {                                            // a cell can be called so too
		b.Elsewhere = func(name string) bool { return onAnotherSide(spec, cell, name) }
	}
	b.Harness = harnessName
	b.Execute = util.Strings(util.Get(spec, "adapters", harnessName, "execute"))
	b.Named = override != "" || util.Str(cell["auth"]) != ""
	if a, ok := auth.(*builtin.OpenAIAPI); ok {
		_, a.Codex = h.(*builtin.Codex)
		if worker { // the reporter has no prefix
			a.CellArgs = append(util.Strings(cell["args"]), util.Strings(cell["permission_args"])...)
			if prefix, err := wrapperPrefix(spec, cell); err == nil && prefix != nil {
				a.KeepsBack = prefix.KeepsBack("CODEX_API_KEY", "OPENAI_API_KEY", "CODEX_HOME")
			}
		}
		a.OwnFolder = util.S(cell["config"]) == "user" && !util.Truthy(cell["agent_configuration"])
		a.Trial = []map[string]string{util.StrMap(cell["env"]), util.StrMap(spec["env"])}
		a.Unsure = lostAddress(spec, cell, a)
	}
	if util.Truthy(cell["environment"]) || util.Truthy(cell["agent_configuration"]) {
		environment := EnvironmentFor(spec, cell)
		// Resolve again at preparation, without caching secrets or binding host reporters
		// to the trial's worker environment.
		b.EnvironmentCheck = func() []string {
			return auth.EnvironmentProblems(WorkerEnv(spec, cell, auth), environment)
		}
	}
	return auth, nil
}

// onAnotherSide: the worker runs in a container or on another machine, which can have this variable by itself. Not when the
// runner names it without a value: it is then fetched from here. Any other prefix can hand on what this machine has.
func onAnotherSide(spec, cell M, name string) bool {
	conf, _ := util.Or(cell["runner"], spec["runner"]).(M)
	words, prefix := strings.Join(util.Strings(conf["args"]), " "), util.Strings(conf["prefix"])
	if conf["type"] == "wrapper" && len(prefix) > 0 && util.Contains([]string{"ssh", "docker", "podman", "kubectl"}, filepath.Base(prefix[0])) {
		words = strings.Join(prefix, " ")
	} else if !ownDocker(conf) {
		return false
	}
	return !strings.Contains(strings.ReplaceAll(words, name+"=", ""), name)
}

var (
	addressName  = regexp.MustCompile(`[A-Za-z0-9_]*[Bb][Aa][Ss][Ee]_[Uu][Rr][Ll][A-Za-z0-9_]*`)
	takesAddress = regexp.MustCompile(`(-u|unset)[ \t='"]*OPENAI_BASE_URL([^A-Za-z0-9_=]|$)`)
)

// namesAddress: v, a part of the trial, names an address that a key of OpenAI
// can be for: OPENAI_BASE_URL, Codex's own setting, one of a provider, or a
// file of variables. Another product's variable is none, nor is taking it away.
func namesAddress(v any) bool {
	switch v := v.(type) {
	case M:
		for key, item := range v {
			if namesAddress(key) || namesAddress(item) {
				return true
			}
		}
	case []any:
		return namesAddress(takesAddress.ReplaceAllString(strings.Join(util.Strings(v), " "), " ")) || slices.ContainsFunc(v, func(item any) bool {
			_, text := item.(string)
			return !text && namesAddress(item)
		})
	case string:
		return strings.Contains(v, "--env-file") || slices.ContainsFunc(addressName.FindAllString(v, -1), func(name string) bool {
			return strings.EqualFold(name, "OPENAI_BASE_URL") || name == "base_url"
		})
	}
	return false
}

// lostAddress is why ajx does not know the address that a key of openai-api is for.
func lostAddress(spec, cell M, auth *builtin.OpenAIAPI) string {
	const name = "OPENAI_BASE_URL"
	cure := ": write " + name + " in the env of [auth." + auth.Profile + "], with a profile of its own for each address (https://api.openai.com/v1 is OpenAI itself)"
	own, set := auth.Env()[name]
	mine, inCell := util.StrMap(cell["env"])[name]
	if set {
		if inCell && strings.TrimSpace(mine) != strings.TrimSpace(own) { // in [env] it can be for the task: the profile's counts
			return "the trial names one " + name + " for this agent, and auth " + auth.Profile + " another" + cure + ", or take it out of the env of the cell"
		}
		return ""
	}
	parts := []any{spec["env"], spec["cells"], spec["adapters"], spec["runner"], spec["reporter"]}
	for _, profile := range util.MapOr(spec["auth"]) {
		profile := util.Copy(util.MapOr(profile))
		delete(profile, "unset")
		parts = append(parts, profile)
	}
	if !slices.ContainsFunc(parts, namesAddress) {
		return ""
	}
	return "the trial names an address that an OpenAI key can be for (" + name + ", a base_url or --env-file), and auth " + auth.Profile +
		" has none, so its key could go to the wrong place" + cure
}

// RunnerFor constructs the cell's runner: the environment profile's runner,
// else the cell's or trial's legacy [runner], else local.
func RunnerFor(spec, cell M) (plugin.Runner, error) {
	if environment := EnvironmentFor(spec, cell); environment != nil {
		rn := environments.NewEnvironmentRunner(environment)
		if er, ok := rn.(*environments.EnvironmentRunner); ok && Older(spec) != nil {
			er.Older = EnvironmentFor(Older(spec), cell)
		}
		return rn, nil
	}
	conf := util.Or(cell["runner"], spec["runner"])
	if s, ok := conf.(string); ok && s != "" {
		conf = M{"type": s}
	}
	m := util.Map(conf)
	if len(m) == 0 {
		m = M{"type": "local"}
	}
	typ := "local"
	if t, ok := m["type"]; ok {
		typ = util.Str(t)
	}
	return plugin.NewRunner(typ, m)
}

// wrapperPrefix is the parsed prefix of a cell that uses the built-in wrapper
// runner, else nil.
func wrapperPrefix(spec, cell M) (*builtin.WrapperPrefix, error) {
	conf, _ := util.Or(cell["runner"], spec["runner"]).(M)
	if EnvironmentFor(spec, cell) != nil || conf["type"] != "wrapper" {
		return nil, nil
	}
	rn, err := RunnerFor(spec, cell)
	if err != nil {
		return nil, err
	}
	return builtin.WrapperPrefixOf(rn), nil
}

func cellOrTrial(spec, cell M, key string) any {
	if v, ok := cell[key]; ok {
		return v
	}
	return util.Get(spec, "trial", key)
}

// EnvironmentFor is the cell's normalized environment profile; the implicit
// local profile when only an agent configuration is selected; else nil.
func EnvironmentFor(spec, cell M) M {
	if ref := cellOrTrial(spec, cell, "environment"); util.Truthy(ref) {
		return util.Map(util.MapOr(spec["environments"])[util.Str(ref)])
	}
	if util.Truthy(cellOrTrial(spec, cell, "agent_configuration")) {
		return util.Map(spec["_configuration_environment"])
	}
	return nil
}

// CacheVars point package managers at the per-run cache when trial.cache = "isolated".
var CacheVars = []string{"npm_config_cache", "YARN_CACHE_FOLDER", "PNPM_STORE_DIR", "UV_CACHE_DIR",
	"PIP_CACHE_DIR", "POETRY_CACHE_DIR", "GOCACHE", "GOMODCACHE", "BUN_INSTALL_CACHE_DIR",
	"DENO_DIR", "NUGET_PACKAGES", "GRADLE_USER_HOME"}

// AgentConfigurationFor is the cell's normalized agent configuration profile, or nil.
func AgentConfigurationFor(spec, cell M) M {
	if ref := cellOrTrial(spec, cell, "agent_configuration"); util.Truthy(ref) {
		return util.Map(util.MapOr(spec["agent_configurations"])[util.Str(ref)])
	}
	return nil
}

// RunPlan is the interleaved, seeded order: every cell once for rep 1
// (shuffled), then rep 2, ... onlyCells may name a cell or the id of a
// `models = [...]` group. The order matches Python's random.Random(order_seed).
func RunPlan(spec M, onlyCells []string) ([]PlanItem, error) {
	all := util.Maps(spec["cells"])
	known := map[string]bool{}
	for _, c := range all {
		known[PyStr(c["id"])] = true
		if util.Truthy(c["group"]) {
			known[PyStr(c["group"])] = true
		}
	}
	var unknown []string
	for _, c := range onlyCells {
		if !known[c] {
			unknown = append(unknown, c)
		}
	}
	if len(unknown) > 0 {
		return nil, Errorf("unknown cell id(s) %s; cells are %s", ReprList(unknown), ReprList(util.SortedKeys(known)))
	}
	var cells []M
	for _, c := range all {
		if len(onlyCells) == 0 || util.Contains(onlyCells, PyStr(c["id"])) ||
			(c["group"] != nil && util.Contains(onlyCells, PyStr(c["group"]))) {
			cells = append(cells, c)
		}
	}
	seed, _ := pyInt(util.Get(spec, "trial", "order_seed"))
	reps, _ := pyInt(util.Get(spec, "trial", "repetitions"))
	rng := newPyRandom(seed)
	var plan []PlanItem
	for rep := 1; rep <= int(reps); rep++ {
		order := append([]M{}, cells...)
		shuffle(rng, order)
		for _, c := range order {
			plan = append(plan, PlanItem{Cell: c, Rep: rep})
		}
	}
	return plan, nil
}

// sortedCopy returns a sorted copy (kept for callers that list names).
func sortedCopy(items []string) []string {
	out := append([]string{}, items...)
	sort.Strings(out)
	return out
}

// noteTyped gives util.Hide what the trial file itself names: the secrets of
// env, and those in a check's url.
func noteTyped(spec M, env map[string]string) {
	for k, v := range env {
		if util.TypedValueIsSecret(k, v) { // typed into the trial file: "true" or "none" is none
			if util.MayShow(k) {
				k = ""
			}
			util.Give(k, v, 6)
		}
	}
	for _, check := range util.Maps(spec["verify"]) {
		if util.S(check["type"]) == "http" {
			builtin.NoteURL(util.S(check["url"]))
		}
	}
}

// onlyHost is a proxy's address without a sign-in; one without "@" that is not
// so has "user:password" where the host belongs.
var onlyHost = regexp.MustCompile(`^(\[.*|[^:]*|[0-9a-fA-F.]*:[0-9a-fA-F.]*:[0-9a-fA-F:.]*|[^:/]*:([0-9]{0,5}|[0-9]{1,5}[/?#,].*))$`)

// noteProxy notes the sign-in of a proxy's address, whole and in the pieces
// that / ? # @ : make of it: curl repeats an address that it cannot read, or
// the piece that it took for the host. A long user name can be a token.
func noteProxy(name, address string) {
	address = strings.TrimSpace(address)
	if _, rest, found := strings.Cut(address, "://"); found {
		address = rest
	}
	if at := strings.LastIndex(address, "@"); at >= 0 {
		address = address[:at]
	} else if onlyHost.MatchString(address) {
		return
	}
	user, password, _ := strings.Cut(address, ":")
	note := func(name, part string) {
		for _, piece := range append(strings.FieldsFunc(part, func(r rune) bool { return strings.ContainsRune("/?#@:", r) }), part) {
			util.GiveURL(name, piece)
		}
	}
	note(name+"_PASSWORD", password)
	if password == "" || len(user) >= 16 {
		note(name, user)
	}
}

// NoteSettings gives util.Hide the secrets in the env of the agent's settings
// files, by the rule of [env].
func NoteSettings(layers []plugin.SettingsLayer) {
	for _, layer := range layers {
		for name, value := range layer.Env {
			if !builtin.Placeholder(name, value) {
				noteTyped(M{}, map[string]string{name: value})
			}
		}
	}
}

// NoteCallers gives it what the caller's shell has for the sign-ins and the
// addresses that ajx knows, or that the trial, the person's Codex or the project
// in folder names.
func NoteCallers(spec M, folder string) {
	known := append(slices.Clone(builtin.NoCallersKey), "CLAUDE_CODE_MESSAGING_TOKEN")
	for _, name := range plugin.Names("auth") {
		if auth, err := plugin.NewAuth(name, M{}); err == nil {
			known = append(append(known, auth.Base().RequiredEnv...), auth.Base().ModelEnv...)
		}
	}
	keys, others := builtin.NamedIn(spec, folder)
	for name, value := range util.Environ() {
		knows := cloudauth.Matches(name, known)
		if util.Contains(keys, name) || knows && util.NamesASecret(name) || (knows || util.Contains(others, name)) && util.TypedValueIsSecret(name, value) {
			least := util.LongSecret
			if util.Contains(others, name) {
				least = 6
			}
			util.Give(name, value, least)
		}
		if util.Contains([]string{"http_proxy", "https_proxy", "ftp_proxy", "all_proxy"}, strings.ToLower(name)) {
			noteProxy(name, value)
		}
	}
}

// NoteWorkspace gives it what the settings files of this project give and name.
// Before each command: setup can have brought the project, and a later ajx goes on
// with it.
func NoteWorkspace(spec M, workspace string) {
	NoteSettings((&builtin.ClaudeCode{}).SettingsEnv(nil, workspace))
	NoteCallers(spec, workspace)
}

// NoteSecrets comes before the first command: one cell's command can print what
// another cell or the reporter signs in with, what the caller's shell has
// (NoteCallers), and what Claude Code's settings give.
func NoteSecrets(spec M) {
	fixture := util.S(util.Get(spec, "task", "fixture_dir"))
	NoteCallers(spec, fixture)
	reporter := util.Copy(util.MapOr(spec["reporter"]))
	reporter["id"] = "reporter"
	for _, cell := range append(util.Maps(spec["cells"]), reporter) {
		auth, err := AuthFor(spec, cell, "")
		if err != nil {
			auth = nil // whoever needs it says so
		}
		env := WorkerEnv(spec, cell, auth)
		if _, given := env["CLAUDE_CONFIG_DIR"]; !given {
			env["CLAUDE_CONFIG_DIR"] = os.Getenv("CLAUDE_CONFIG_DIR")
		}
		NoteSettings((&builtin.ClaudeCode{}).SettingsEnv(env, fixture))
	}
}

// Today is what the trial file says now of the task prompt and the named
// profiles, however the trial was loaded (a load for a cleanup takes them from
// the saved plan): "prompt", its file; "prompt_sha256", nil when it cannot be
// read; the profiles, or "<table>_problem", why a run cannot use them. A cleanup
// must not hang on a skill, so it asks without skills: then nothing is said of
// the agent profiles.
func Today(sp M, skills bool) M {
	raw := util.Map(sp["_today"])
	if raw == nil {
		return M{"prompt": util.Get(sp, "task", "prompt_path"), "prompt_sha256": util.Get(sp, "task", "prompt_sha256"),
			"environments": util.MapOr(sp["environments"]), "agent_configurations": util.MapOr(sp["agent_configurations"])}
	}
	base := filepath.Dir(util.S(sp["path"]))
	now := M{"prompt": nil, "prompt_sha256": nil}
	if pf, err := pathPart(raw["prompt_file"]); err == nil {
		now["prompt"] = Resolve(joinBase(base, pf))
		if info, err := os.Stat(util.S(now["prompt"])); err == nil && info.Mode().IsRegular() { // a pipe would never end
			if data, err := os.ReadFile(util.S(now["prompt"])); err == nil {
				now["prompt_sha256"] = util.Sha256Bytes(data)
			}
		}
	}
	for key, normalize := range map[string]func(M, string) (M, error){"environments": environments.NormalizeProfiles, "agent_configurations": agentconfig.NormalizeProfiles} {
		if key == "agent_configurations" && !skills {
			continue
		}
		table, isTable := raw[key].(M)
		if raw[key] != nil && !isTable {
			now[key+"_problem"] = key + " must contain named profile tables"
			continue
		}
		profiles, err := normalize(table, base)
		if err != nil {
			now[key+"_problem"] = profileError(err, "").Error()
			continue
		}
		now[key] = util.MapOr(profiles)
	}
	return now
}
