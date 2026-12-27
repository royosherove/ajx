// Package envcheck ports lib/ajx/envcheck.py: what a worker really sees, and
// whether cleanup can work.
//
// A cloud task's credentials pass through three environments that can disagree:
//
//	harness process   ajx's worker env (trial [env], cell env, auth env), then the harness's own
//	                  settings env on top (Claude Code applies `env` from settings.json over its
//	                  process env). The model calls use this.
//	agent tool shell  the harness process env, then the startup files of `<shell> -c` (Claude Code
//	                  runs every Bash call that way, so zsh reads ~/.zshenv). The agent's commands
//	                  use this, including the model's credentials it inherits.
//	check shell       verify, teardown and preflight: ajx's env under /bin/sh, with no harness
//	                  settings and no startup files, plus AJX_RUN_TOKEN and AJX_TRIAL_DIR.
//
// doctor and validate compare them before a run, prepare records them, and teardown, preflight
// and verify output is scanned for credential errors so an exit 0 cannot hide a cleanup that
// never authenticated.
//
// The view returned by WorkerView/InspectCell is a util.M holding secrets
// (never record it): intended, launch, process, effective and source are
// map[string]string, settings is []plugin.SettingsLayer, shell is a string
// and errors is []string. Use Effective and ViewShell to read it.
package envcheck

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
	"sort"
	"strings"
	"time"

	"github.com/royosherove/ajx/internal/builtin"
	"github.com/royosherove/ajx/internal/plugin"
	"github.com/royosherove/ajx/internal/spec"
	"github.com/royosherove/ajx/internal/util"
)

type M = util.M

// AuthErrorPatterns are the compiled credential and permission patterns.
var AuthErrorPatterns = compileAll(append(append([]string{}, util.CredentialPatterns...), util.PermissionPatterns...))

// loosePatterns also match what a good product or its test runner prints: the
// name of a test, a log line, a page. They count on error output, not on
// standard output.
var loosePatterns = append([]string{util.CredentialPatterns[0], util.CredentialPatterns[12],
	`(?i)\b(token|credentials?)( has| have| is)? expired\b`,
	`(?i)\bno (existing |valid )?credentials (found|provided|available)\b`,
	`(?i)\bbad credentials\b`}, util.PermissionPatterns...)

// What a program inside a script says about its sign-in, in whole sentences.
var signInSentence = regexp.MustCompile(`(?i)\btoken has expired and refresh failed\b|\bAn error occurred \([A-Za-z.]+\) when calling the \w+ operation\b`)

// CheckAuthErrors are the credential errors a shell check printed. Error
// output counts as it is. Standard output is often the product's own, so it
// counts only where the command sends error output there (`2>&1`), and then not:
// the line of a passed test, words that expect_stdout asks for, and words that
// stand in the check's own command. Unless a program that signs in (aws, gcloud,
// gh, ...) runs in the command, only whole sentences count, not a bare error
// code: test runners print those for good products.
func CheckAuthErrors(check, res M) []string {
	cmd := util.S(check["run"])
	lines := append(util.PlainLines(util.S(res["stdout"])), util.AuthLinesSeen(res, cmd, "stdout")...)
	hits := util.CheckAuthErrorsOf(res, cmd)
	if merged, _ := spec.ErrorOutput(cmd, false); check["type"] != "shell" || !merged {
		return hits
	}
	wanted, err := regexp.Compile("(?m)" + util.S(check["expect_stdout"]))
	if util.S(check["expect_stdout"]) == "" || err != nil {
		wanted = nil
	}
	own, signsIn := strings.ToLower(cmd), spec.SignsIn(cmd)
	asked := func(at []int, line string) bool { // expect_stdout names these very words: not only the line, nor just anything (`.+`)
		if code := awsErrorCode.FindStringSubmatchIndex(line); code != nil {
			at = code[2:4] // the rest of that sentence shares words with many products ("token", "request")
		}
		names := false
		for _, word := range longWord.FindAllString(strings.ToLower(util.S(check["expect_stdout"])), -1) {
			names = names || strings.Contains(strings.ToLower(line[at[0]:at[1]]), word)
		}
		if !names {
			return false
		}
		for _, w := range allMatches(wanted, line) {
			if w[0] < at[1] && at[0] < w[1] {
				return true
			}
		}
		return false
	}
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if util.PassedTest.MatchString(line) || !signsIn && !strictAuthError(line) {
			continue
		}
		wantedLine, alarm := false, false
		for _, p := range AuthErrorPatterns {
			if at := p.FindStringIndex(line); at != nil && !strings.Contains(own, strings.ToLower(line[at[0]:at[1]])) {
				wantedLine, alarm = wantedLine || asked(at, line), true
			}
		}
		if alarm && !wantedLine {
			if clipped := util.Clip(line, 240); len(hits) < 5 && !util.Contains(hits, clipped) {
				hits = append(hits, clipped)
			}
		}
	}
	return hits
}

var awsErrorCode = regexp.MustCompile(`\bAn error occurred \(([A-Za-z.]+)\)`)

var longWord = regexp.MustCompile(`[a-z]{4,}`)

func allMatches(p *regexp.Regexp, line string) [][]int {
	if p == nil {
		return nil
	}
	return p.FindAllStringIndex(line, -1)
}

func strictAuthError(line string) bool {
	for _, p := range AuthErrorPatterns {
		if !util.Contains(loosePatterns, p.String()) && p.MatchString(line) {
			return true
		}
	}
	return signInSentence.MatchString(line)
}

func compileAll(patterns []string) []*regexp.Regexp {
	out := make([]*regexp.Regexp, len(patterns))
	for i, p := range patterns {
		out[i] = regexp.MustCompile(p)
	}
	return out
}

const (
	FixCollision = "The worker has one environment for both, so the task's value either breaks model calls or is replaced " +
		"before the agent sees it. Give the model an explicit, isolated auth profile of its own, and give the task " +
		"its account without [env]: name it in the task prompt and pass it explicitly in [task] identity_cmd, " +
		"[[preflight]], [[verify]] and [[teardown]]."
	FixCollisionAWS = " For Bedrock: [auth.<name>] type = \"claude-bedrock\", env = { AWS_PROFILE = \"<model profile>\", " +
		"AWS_REGION = \"<region>\" }; for the task, --profile <task profile> (an explicit --profile beats AWS_PROFILE " +
		"in the environment). AWS_CONFIG_FILE and AWS_SHARED_CREDENTIALS_FILE are read by the model's AWS SDK too; " +
		"put them in [env] only when the model does not authenticate through AWS."
	SkipHint = "set shell_startup = \"skip\" in [trial] to redirect ZDOTDIR and unset BASH_ENV/ENV for legacy local launches; this does not trace or block all startup-file reads"
	// DefaultAWSIdentity is what an aws call that omits --profile acts as.
	DefaultAWSIdentity = "aws sts get-caller-identity --output text"
)

// ProviderHinter is implemented by auth types that describe their model
// provider for an env (Python Auth.provider_hint).
type ProviderHinter interface {
	ProviderHint(env map[string]string) string
}

func hasSuffix(s string, suffixes []string) bool {
	for _, x := range suffixes {
		if strings.HasSuffix(s, x) {
			return true
		}
	}
	return false
}

// Shown is a value for terminal output and logs: only allowlisted,
// non-secret-looking names show a value. value is nil (unset) or a string.
func Shown(name string, value any) string {
	if value == nil {
		return "<unset>"
	}
	v := util.Str(value)
	if !util.MayShow(name) {
		return "<value hidden>"
	}
	if util.RuneLen(v) > 80 {
		v = util.Clip(v, 77) + "..."
	}
	return asciiJSON(v)
}

// asciiJSON is json.dumps(s) with Python's default ensure_ascii=True.
func asciiJSON(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch {
		case r == '"':
			b.WriteString(`\"`)
		case r == '\\':
			b.WriteString(`\\`)
		case r == '\n':
			b.WriteString(`\n`)
		case r == '\r':
			b.WriteString(`\r`)
		case r == '\t':
			b.WriteString(`\t`)
		case r == '\b':
			b.WriteString(`\b`)
		case r == '\f':
			b.WriteString(`\f`)
		case r < 0x20 || (r > 0x7e && r <= 0xffff):
			fmt.Fprintf(&b, `\u%04x`, r)
		case r > 0xffff:
			r -= 0x10000
			fmt.Fprintf(&b, `\u%04x\u%04x`, 0xd800+(r>>10), 0xdc00+(r&0x3ff))
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}

// Matches reports whether name equals a pattern or starts with a 'PREFIX*' pattern.
func Matches(name string, patterns []string) bool {
	for _, p := range patterns {
		if name == p || (strings.HasSuffix(p, "*") && strings.HasPrefix(name, p[:len(p)-1])) {
			return true
		}
	}
	return false
}

// RunTokenVar holds the attempt's token, for the worker and for every command
// of the trial. NoRunToken is its value when the attempt has none on record:
// no resource has that tag.
const (
	RunTokenVar = "AJX_RUN_TOKEN"
	NoRunToken  = "no-run-token-recorded"
)

// CheckVars are the variables ajx adds for setup, preflight, verify and
// teardown commands: the run token that tags and finds a run's resources,
// which the worker gets too, and the directory holding trial.toml, which it
// does not. The token is never empty: `delete everything tagged ""` could
// reach what other runs and people made.
func CheckVars(sp M, runToken string) map[string]string {
	out := map[string]string{RunTokenVar: util.OrStr(runToken, NoRunToken)}
	if trialFile := util.Str(util.Get(sp, "path")); trialFile != "" {
		out["AJX_TRIAL_DIR"] = filepath.Dir(trialFile)
	}
	return out
}

// CommandEnv is the env of verify/teardown/preflight commands, which ajx runs under /bin/sh.
func CommandEnv(env map[string]string, unset []string, runToken string, sp M) map[string]string {
	return util.ChildEnv(util.MergeEnv(env, CheckVars(sp, runToken)), unset)
}

// ScratchWorkspace is a stand-in workspace for doctor/validate: the fixture,
// as prepare would copy it, in a temp dir. Returns the workspace path.
func ScratchWorkspace(sp M, tmp string) (string, error) {
	ws := filepath.Join(tmp, "workspace")
	if fixture := util.Str(util.Get(sp, "task", "fixture_dir")); fixture != "" {
		leaveOut, err := spec.FixtureFilter(sp, ws)
		if err != nil {
			return ws, err
		}
		if err := CopyTree(fixture, ws, leaveOut); err != nil {
			return ws, err
		}
		if _, err := spec.OwnCopy(sp, ws, true); err != nil {
			return ws, err
		}
	}
	if err := os.Mkdir(ws, 0o755); err != nil && !os.IsExist(err) {
		return ws, err
	}
	return ws, nil
}

// CopyTree is shutil.copytree(src, dst, dirs_exist_ok=True, ignore=...):
// symlinks are followed, file modes and modification times are kept. A folder
// or link that leaveOut names is not copied.
func CopyTree(src, dst string, leaveOut func(path string) bool) error {
	info, err := os.Stat(src)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dst, info.Mode().Perm()|0o700); err != nil {
		return err
	}
	entries, err := os.ReadDir(src)
	if err != nil {
		return err
	}
	var errs []string
	for _, e := range entries {
		s, d := filepath.Join(src, e.Name()), filepath.Join(dst, e.Name())
		if spec.GitLock(s) {
			continue
		}
		if (e.IsDir() || e.Type()&os.ModeSymlink != 0) && leaveOut(s) {
			continue
		}
		st, err := os.Stat(s)
		if err != nil {
			errs = append(errs, err.Error())
			continue
		}
		if st.IsDir() {
			if err := CopyTree(s, d, leaveOut); err != nil {
				errs = append(errs, err.Error())
			}
			continue
		}
		if err := copyFile(s, d, st); err != nil {
			errs = append(errs, err.Error())
		}
	}
	_ = os.Chmod(dst, info.Mode().Perm())
	_ = os.Chtimes(dst, info.ModTime(), info.ModTime())
	if len(errs) > 0 {
		return fmt.Errorf("copytree %s: %s", src, strings.Join(errs, "; "))
	}
	return nil
}

func copyFile(src, dst string, st os.FileInfo) error {
	if st.Mode()&os.ModeNamedPipe != 0 { // to open it would wait for ever
		return fmt.Errorf("`%s` is a named pipe", src)
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, st.Mode().Perm()|0o200)
	if err != nil {
		return err
	}
	if err := util.CopyBytes(nil, out, in, st.Size()); err != nil {
		out.Close()
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	_ = os.Chmod(dst, st.Mode().Perm())
	return os.Chtimes(dst, st.ModTime(), st.ModTime())
}

// PlaceholderCtx is a full run ctx for doctor/validate, pointing at scratch
// dirs instead of a run. Set Go on the result for cancellation.
func PlaceholderCtx(sp, cell M, auth plugin.Auth, runner plugin.Runner, tmp string) *plugin.Ctx {
	env := spec.WorkerEnv(sp, cell, auth)
	env[RunTokenVar] = "doctor"
	spec.OwnCompose(sp, cell, env, DoctorProject(tmp))
	var unset []string
	if auth != nil {
		unset = append(unset, auth.Unset()...)
	}
	if spec.EnvironmentFor(sp, cell) == nil && cell["shell_startup"] == "skip" {
		quiet := filepath.Join(tmp, "no-shell-startup")
		_ = os.MkdirAll(quiet, 0o755)
		for k, v := range spec.ShellStartupSkipEnv {
			env[k] = v
		}
		env["ZDOTDIR"] = quiet
		unset = append(unset, spec.ShellStartupDrop...)
	}
	if unset == nil {
		unset = []string{}
	}
	workspace := filepath.Join(tmp, "workspace")
	drop := append([]string{}, unset...)
	if h, err := spec.HarnessFor(sp, util.S(cell["harness"])); err == nil {
		drop = append(drop, h.Base().StripEnv...)
	}
	spec.OwnEnv(sp, workspace, env, spec.EnvironmentFor(sp, cell) == nil && runner != nil && runner.Name() != "docker", drop)
	return &plugin.Ctx{
		Spec: sp, Cell: cell, RunDir: tmp, Workspace: workspace,
		ConfigDir: filepath.Join(tmp, "harness-config"), CacheDir: filepath.Join(tmp, "cache"),
		RunToken: "doctor", Timeout: util.Int(util.Get(sp, "trial", "timeout_seconds"), 1800),
		NarrateTimeout: util.Int(util.Get(sp, "trial", "narrate_timeout_seconds"), 900),
		PromptText:     util.Str(util.Get(sp, "task", "prompt_text")),
		State:          M{}, Env: env, UnsetEnv: unset, Runner: runner, Auth: auth,
		CheckEnv: util.MergeEnv(env, CheckVars(sp, "doctor")),
	}
}

// EnvironmentCtx is PlaceholderCtx for a cell with an environment profile: the
// environment that prepare gives the cell, in fresh folders under tmp. Cells
// with the same profile, auth and variables share them.
func EnvironmentCtx(sp, cell M, auth plugin.Auth, runner plugin.ManagedRunner, tmp string) (*plugin.Ctx, error) {
	tmp, err := filepath.EvalSymlinks(tmp) // an environment refuses a linked path, as in a run
	if err != nil {
		return nil, err
	}
	ctx := PlaceholderCtx(sp, cell, auth, runner, tmp)
	key := []string{util.Str(cell["environment"]), auth.Base().Profile, util.Str(cell["harness"])}
	base := filepath.Join(tmp, "environment-"+util.Sha256Bytes([]byte(util.PyJSON(M{"cell": key, "env": util.AnyMap(ctx.Env)})))[:16])
	ctx.RunDir, ctx.HomeDir = filepath.Join(base, "run"), filepath.Join(base, "home")
	ctx.ConfigDir, ctx.CacheDir = filepath.Join(base, "config"), filepath.Join(base, "cache")
	for _, dir := range []string{ctx.RunDir, ctx.HomeDir, ctx.ConfigDir, ctx.CacheDir} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, err
		}
	}
	// Its own copy of the fixture: what one cell's preflight or tool leaves is not another's.
	if len(util.List(sp["preflight"])) > 0 || len(util.List(spec.EnvironmentFor(sp, cell)["tools"])) > 0 {
		ctx.Workspace = filepath.Join(base, "workspace")
		if _, err := os.Stat(ctx.Workspace); err != nil {
			if _, err := ScratchWorkspace(sp, base); err != nil {
				return nil, err
			}
		}
	}
	ctx.EnvironmentProfile = spec.EnvironmentFor(sp, cell)
	ctx.Cell = util.Copy(cell)
	delete(ctx.Cell, "agent_configuration") // prepare installs it; the sign-in does not depend on it
	if util.S(util.Get(sp, "trial", "cache")) == "isolated" {
		for _, v := range spec.CacheVars {
			ctx.Env[v] = filepath.Join(ctx.CacheDir, strings.ToLower(v))
		}
	}
	declared, hasPath := ctx.Env["PATH"]
	folders := []string{filepath.Join(ctx.HomeDir, ".local", "bin")}
	own := map[string]string{}
	if checked, ok := runner.(interface {
		EnvironmentEnvChecked(*plugin.Ctx) (map[string]string, error)
	}); ok {
		if own, err = checked.EnvironmentEnvChecked(ctx); err != nil {
			return nil, err // for example a TMPDIR in a system folder
		}
	} else {
		own = runner.EnvironmentEnv(ctx)
	}
	for k, v := range own {
		ctx.Env[k] = v
		if k != "PATH" {
			folders = append(folders, v)
		}
	}
	for _, dir := range folders { // prepare makes them too
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, err
		}
	}
	if hasPath {
		ctx.Env["PATH"] = declared
	}
	ctx.CheckEnv = util.MergeEnv(ctx.Env, CheckVars(sp, "doctor"))
	return ctx, nil
}

func cleanEnv(h plugin.Harness, ctx *plugin.Ctx) (extra map[string]string, errs []string) {
	defer func() {
		if r := recover(); r != nil {
			extra = map[string]string{}
			errs = []string{fmt.Sprintf("%s.clean_env failed: %v", h.Name(), r)}
		}
	}()
	// Adapters whose clean env can fail expose the error Python's clean_env raises.
	if checker, ok := h.(interface {
		CleanEnvErr(*plugin.Ctx) (map[string]string, error)
	}); ok {
		var err error
		if extra, err = checker.CleanEnvErr(ctx); err != nil {
			return map[string]string{}, []string{fmt.Sprintf("%s.clean_env failed: %s: %v", h.Name(), errTypeName(err), err)}
		}
	} else {
		extra = h.CleanEnv(ctx)
	}
	if extra == nil {
		extra = map[string]string{}
	}
	return extra, []string{}
}

// WorkerView is the env a worker's harness process gets (as Harness.Run
// builds it from ctx), the harness's own settings env on top of it, and the
// shell its tool commands run in. Holds secrets: never record it.
func WorkerView(sp M, h plugin.Harness, auth plugin.Auth, ctx *plugin.Ctx) M {
	extra, errs := cleanEnv(h, ctx)
	unset := ctx.UnsetEnv
	if unset == nil && auth != nil {
		unset = auth.Unset()
	}
	drop := append(append([]string{}, h.Base().StripEnv...), unset...)
	drop = append(drop, plugin.WithheldFrom(ctx, util.MergeEnv(ctx.Env, extra))...)
	extra = util.MergeEnv(extra, plugin.ForAgent(auth, util.MergeEnv(ctx.Env, extra), drop))
	merged := util.MergeEnv(ctx.Env, extra)
	var process map[string]string
	if mr, ok := ctx.Runner.(plugin.ManagedRunner); ok && ctx.EnvironmentProfile != nil {
		process = mr.ChildEnv(merged, drop)
	} else {
		process = util.ChildEnv(merged, drop)
	}
	layers := h.SettingsEnv(process, ctx.Workspace)
	spec.NoteSettings(layers) // again, with the workspace: setup can have brought the project
	spec.NoteCallers(sp, ctx.Workspace)
	effective, source := util.MergeEnv(process), map[string]string{}
	for _, layer := range layers {
		for k, v := range layer.Env {
			effective[k] = v
			source[k] = "harness settings " + layer.Source
		}
	}
	if layers == nil {
		layers = []plugin.SettingsLayer{}
	}
	return M{"intended": util.MergeEnv(ctx.Env), "launch": util.MergeEnv(extra), "process": process,
		"effective": effective, "settings": layers, "source": source, "shell": h.ToolShell(effective), "errors": errs}
}

func viewMap(view M, key string) map[string]string {
	if m, ok := view[key].(map[string]string); ok {
		return m
	}
	return util.StrMap(view[key])
}

// Effective is the env the worker's harness applies (view["effective"]).
func Effective(view M) map[string]string { return viewMap(view, "effective") }

// Intended are the variables that ajx itself gives the worker, without those of
// the caller: all that a docker runner hands over.
func Intended(view M) map[string]string {
	return util.MergeEnv(viewMap(view, "intended"), viewMap(view, "launch"))
}

// ViewShell is the shell the agent's tool commands run in (view["shell"]).
func ViewShell(view M) string { return util.Str(view["shell"]) }

func viewLayers(view M) []plugin.SettingsLayer {
	if l, ok := view["settings"].([]plugin.SettingsLayer); ok {
		return l
	}
	return nil
}

func viewErrors(view M) []string {
	if l, ok := view["errors"].([]string); ok {
		return l
	}
	return util.Strings(view["errors"])
}

const envMark = "__AJX_ENV__"

// ShellEnv is the exported variables a command sees inside `<shell> -c`,
// after the shell's startup files; nil when the shell could not be probed.
// `env -0` first; a Python dump where env has no -0.
func ShellEnv(ctx context.Context, shell string, env map[string]string, cwd string) map[string]string {
	if ctx == nil {
		ctx = context.Background()
	}
	envBin := util.Which("env")
	if envBin == "" {
		envBin = "/usr/bin/env"
	}
	dumpers := []string{util.ShellQuote(envBin) + " -0"}
	if py := util.Which("python3"); py != "" {
		dumpers = append(dumpers, util.ShellQuote(py)+` -I -c 'import os, sys; sys.stdout.write(chr(0).join(k + "=" + v for k, v in os.environ.items()))'`)
	}
	path := shell
	if !strings.Contains(shell, "/") {
		if path = util.WhichIn(shell, env); path == "" {
			return nil
		}
	}
	for _, dump := range dumpers {
		cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		cmd := exec.CommandContext(cctx, path, "-c", "printf %s "+envMark+"; exec "+dump)
		util.OwnGroup(cmd) // a startup file can start programs of its own
		cmd.Args[0] = shell
		cmd.Dir = cwd
		cmd.Env = util.EnvList(env)
		var stdout bytes.Buffer
		cmd.Stdout = &stdout
		cmd.Stderr = io.Discard
		cmd.WaitDelay = time.Second
		err := util.Answered(cmd.Run())
		timedOut := cctx.Err() != nil
		cancel()
		if timedOut {
			return nil
		}
		if err != nil {
			if _, exited := err.(*exec.ExitError); !exited {
				return nil
			}
			continue
		}
		out := string(bytes.ToValidUTF8(stdout.Bytes(), []byte("�")))
		i := strings.LastIndex(out, envMark)
		if i < 0 {
			continue
		}
		vars := map[string]string{}
		for _, item := range strings.Split(out[i+len(envMark):], "\x00") {
			if item == "" {
				continue
			}
			k, v, _ := strings.Cut(item, "=")
			vars[k] = v
		}
		return vars
	}
	return nil
}

func optGet(m map[string]string, k string) any {
	if m == nil {
		return nil
	}
	if v, ok := m[k]; ok {
		return v
	}
	return nil
}

// EnvFindings are variables ajx sets that the harness or the agent's tool
// shell will not see as set. shellVars nil means the tool shell was not probed.
func EnvFindings(sp, cell M, auth plugin.Auth, view M, shellVars map[string]string) []any {
	var names []string
	origin := map[string]string{}
	add := func(keys []string, label string) {
		for _, k := range keys {
			if _, seen := origin[k]; !seen {
				names = append(names, k)
			}
			origin[k] = label
		}
	}
	add(util.SortedKeys(util.MapOr(sp["env"])), "[env]")
	add(util.SortedKeys(util.MapOr(cell["env"])), fmt.Sprintf("cell %s env", util.Str(cell["id"])))
	add(util.SortedKeys(auth.Env()), "auth "+auth.Base().Profile)
	intended, effective, source, launch := viewMap(view, "intended"), viewMap(view, "effective"),
		viewMap(view, "source"), viewMap(view, "launch")
	out := []any{}
	for _, name := range names {
		want, harnessVal := optGet(intended, name), optGet(effective, name)
		toolVal := harnessVal
		if shellVars != nil {
			toolVal = optGet(shellVars, name)
		}
		if harnessVal == want && toolVal == harnessVal {
			continue
		}
		var src any
		if s := source[name]; s != "" {
			src = s
		} else if _, ok := launch[name]; ok {
			src = "the harness's launch env"
		}
		var settingsSource, startup any
		if harnessVal != want {
			settingsSource = src
		}
		if toolVal != harnessVal {
			if s := StartupSource(name, effective); s != "" {
				startup = s
			}
		}
		out = append(out, M{"name": name, "origin": origin[name], "set": want, "harness": harnessVal,
			"tool_shell": toolVal, "settings_source": settingsSource, "shell_startup": toolVal != harnessVal,
			"model_affected": harnessVal != want, "startup_source": startup})
	}
	return out
}

type bashOnly struct {
	re    *regexp.Regexp
	label string
}

var bashOnlySyntax = []bashOnly{
	{regexp.MustCompile(`[<>]\(`), "process substitution <(...)"},
	{regexp.MustCompile(`\[\[`), "[[ ... ]] tests"},
	{regexp.MustCompile(`\{[^{}\s]+\.\.[^{}\s]+\}`), "brace ranges {a..b}"},
	{regexp.MustCompile(`(^|[;&|]\s*|\s)source\s`), "source (use . instead)"},
}

// BashOnlyPatterns are the bash-only syntax checks as [pattern, label] pairs
// (Python [[p.pattern, label] for p, label in envcheck._BASH_ONLY]).
func BashOnlyPatterns() [][2]string {
	out := make([][2]string, len(bashOnlySyntax))
	for i, b := range bashOnlySyntax {
		out[i] = [2]string{b.re.String(), b.label}
	}
	return out
}

// ShellSyntaxWarnings flags bash-only syntax in lifecycle commands, which
// run as `/bin/sh -c`, before a run (a teardown that cannot parse would leave
// the task's resources behind).
func ShellSyntaxWarnings(sp M) []string {
	out := []string{}
	for _, key := range []string{"setup", "preflight", "verify", "teardown"} {
		for i, cmd := range util.Maps(sp[key]) {
			typ := "shell"
			if t, ok := cmd["type"]; ok {
				typ = util.Str(t)
			}
			run := util.Str(cmd["run"])
			if typ != "shell" || !util.Truthy(cmd["run"]) {
				continue
			}
			var found []string
			for _, b := range bashOnlySyntax {
				if b.re.MatchString(run) {
					found = append(found, b.label)
				}
			}
			if len(found) > 0 {
				out = append(out, fmt.Sprintf("[[%s]] %d (%s) uses %s, which /bin/sh may not "+
					"support; AJX runs it with /bin/sh -c. Use POSIX syntax or wrap it in bash -c '...'",
					key, i+1, spec.PyStr(cmd["name"]), strings.Join(found, ", ")))
			}
		}
	}
	return out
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

// StartupSource is where a non-login `zsh -c` or `bash -c` would set name:
// "~/.zshenv line 3", or "" when not found.
func StartupSource(name string, env map[string]string) string {
	home := env["HOME"]
	if home == "" {
		home = util.Home()
	}
	base := env["ZDOTDIR"]
	if base == "" {
		base = home
	}
	files := []string{filepath.Join(base, ".zshenv")}
	if b := env["BASH_ENV"]; b != "" {
		files = append(files, filepath.Clean(expandUser(b)))
	}
	pattern := regexp.MustCompile(`^\s*(?:export\s+|typeset\s+-x\s+)?` + regexp.QuoteMeta(name) + `=`)
	for _, path := range files {
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		text := string(bytes.ToValidUTF8(data, []byte("�")))
		for number, line := range util.SplitLines(text) {
			if pattern.MatchString(line) {
				shown := path
				if strings.HasPrefix(path, home) {
					shown = strings.Replace(path, home, "~", 1)
				}
				return fmt.Sprintf("%s line %d", shown, number+1)
			}
		}
	}
	return ""
}

// OverrideText is the warning sentence for one EnvFindings entry.
func OverrideText(finding M, shell any) string {
	n := util.Str(finding["name"])
	text := fmt.Sprintf("%s sets %s=%s, but ", util.Str(finding["origin"]), n, Shown(n, finding["set"]))
	if util.Truthy(finding["model_affected"]) {
		text += fmt.Sprintf("the harness applies %s from %s over it "+
			"(model calls use that); ", Shown(n, finding["harness"]), spec.PyStr(finding["settings_source"]))
	}
	text += fmt.Sprintf("the agent's tool shell (%s) sees %s", spec.PyStr(shell), Shown(n, finding["tool_shell"]))
	if util.Truthy(finding["shell_startup"]) {
		if source := finding["startup_source"]; util.Truthy(source) {
			text += fmt.Sprintf(" (set by %s; %s)", util.Str(source), SkipHint)
		} else {
			text += " (set by that shell's startup files)"
		}
	}
	if !util.Truthy(finding["model_affected"]) && strings.HasPrefix(util.Str(finding["origin"]), "auth ") {
		text += "; model calls keep the profile's value"
	}
	return text
}

// ProviderLabel names the auth profile and its model provider.
func ProviderLabel(auth plugin.Auth, env map[string]string) string {
	if h, ok := auth.(ProviderHinter); ok {
		return fmt.Sprintf("auth %s: %s", auth.Base().Profile, h.ProviderHint(env))
	}
	return fmt.Sprintf("auth %s: %s", auth.Base().Profile, auth.Base().Description)
}

// CollisionFindings are trial [env] / cell env keys that are also the
// harness's model credentials under this auth. A key the auth profile itself
// supplies with the identical value (after ${VAR} resolution) can break
// neither side and is not reported; values are only compared, never printed.
func CollisionFindings(sp, cell M, auth plugin.Auth, view M) []string {
	patterns := auth.ModelVars(Effective(view))
	supplied := auth.Env()
	trialEnv, cellEnv := util.StrMap(sp["env"]), util.StrMap(cell["env"])
	layered := util.MergeEnv(trialEnv, cellEnv)
	keys := util.SortedKeys(trialEnv)
	for _, k := range util.SortedKeys(cellEnv) {
		if _, ok := trialEnv[k]; !ok {
			keys = append(keys, k)
		}
	}
	out := []string{}
	for _, k := range keys {
		if !Matches(k, patterns) {
			continue
		}
		if v, ok := supplied[k]; ok && v == layered[k] {
			continue
		}
		out = append(out, k)
	}
	return out
}

// CollisionText is the warning for CollisionFindings names.
func CollisionText(names []string, auth plugin.Auth, view M) string {
	text := fmt.Sprintf("%s from [env]/cell env also drive the harness's model access (%s). ",
		strings.Join(names, ", "), ProviderLabel(auth, Effective(view))) + FixCollision
	for _, n := range names {
		if strings.HasPrefix(n, "AWS_") {
			return text + FixCollisionAWS
		}
	}
	return text
}

// AuthIdentity is auth.Identity(env): who the model calls authenticate as,
// as nil (unknown) or a string, ready for the report's auth_identity.
func AuthIdentity(auth plugin.Auth, env map[string]string) any {
	if auth == nil {
		return nil
	}
	id, ok := auth.Identity(env)
	if !ok {
		return nil
	}
	return util.Hide(id)
}

// IdentityResult runs an identity command as `<shell> -c` (shell "": /bin/sh,
// like verify and teardown) with a 60 s timeout.
func IdentityResult(ctx context.Context, cmd, cwd string, env map[string]string, shell string) M {
	res := util.RunShell(ctx, cmd, cwd, 60*time.Second, util.ShellOpts{Env: env, Shell: shell})
	stdout, stderr := util.Str(res["stdout"]), util.Str(res["stderr"])
	errs := util.AuthErrorsOf(res, "stdout", "stderr")
	ok := isZero(res["exit_code"]) && !util.Truthy(res["timed_out"]) && len(errs) == 0
	var text string
	if ok {
		text = strings.TrimSpace(stdout)
	} else if text = strings.Join(errs, "\n"); text == "" {
		text = strings.TrimSpace(util.OrStr(stderr, stdout))
	}
	sh := shell
	if sh == "" {
		sh = "/bin/sh"
	}
	return M{"cmd": cmd, "shell": sh + " -c", "exit_code": res["exit_code"], "timed_out": res["timed_out"],
		"ok": ok, "output": plugin.Excerpt(text, 400), "auth_errors": util.List(errs)}
}

func isZero(code any) bool {
	f, ok := util.Num(code)
	return ok && f == 0
}

// UsesAWS: the model reads AWS credentials (Bedrock) or the task identity is an aws command.
func UsesAWS(sp M, auth plugin.Auth, view M) bool {
	eff := Effective(view)
	var found string
	if p, ok := eff["PATH"]; ok {
		found = util.WhichIn("aws", map[string]string{"PATH": p})
	} else {
		found = util.Which("aws")
	}
	if found == "" {
		return false
	}
	ident := strings.TrimLeft(util.Str(util.Get(sp, "task", "identity_cmd")), " \t\n\r\v\f")
	vars := auth.ModelVars(eff)
	if a, ok := auth.(interface {
		SignInVars(map[string]string) []string
	}); ok { // not what a declared adapter merely may read
		vars = a.SignInVars(eff)
	}
	return Matches("AWS_PROFILE", vars) || strings.HasPrefix(ident, "aws ")
}

// InspectOpts are InspectCell's optional arguments.
type InspectOpts struct {
	// Identities also runs the auth, task and default AWS identity commands.
	Identities bool
}

// ConfigurationControls describes requested adapter controls, not an observed
// filesystem boundary or evidence of which credential source authenticated.
func ConfigurationControls(cell M, h plugin.Harness, auth plugin.Auth) M {
	mode := util.OrStr(util.Str(cell["config"]), "clean")
	var authAllows any
	if auth != nil {
		authAllows = auth.Base().IsolatesConfig
	}
	note := "Clean configuration was requested; inspect state.execute.config_isolated or the explicit configuration manifest for runtime evidence."
	switch {
	case mode == "user":
		note = "User configuration was requested; no clean-configuration guarantee is made."
	case !h.Base().CleanSupported:
		note = "This adapter does not support clean configuration; a fresh task session does not remove caller configuration."
	case authAllows == false:
		note = "This auth profile requires caller configuration to remain available; clean mode applies only the adapter's supported controls. This does not establish which credential source was used."
	}
	return M{"requested_mode": mode, "auth_allows_isolation": authAllows,
		"clean_supported": h.Base().CleanSupported,
		"note":            note + " Configuration controls do not establish filesystem or network isolation."}
}

// ShellStartupControls records the controls prepared in ctx. The worker has not
// necessarily started, and even a shell environment probe does not trace reads.
func ShellStartupControls(cell M, ctx *plugin.Ctx) M {
	mode := util.OrStr(util.Str(cell["shell_startup"]), "inherit")
	scope := "worker_prepare"
	if ctx.RunToken == "doctor" {
		scope = "doctor_probe"
	}
	configured, unset := []any{}, []any{}
	note := "Shell startup behavior is inherited; startup-file reads are not traced."
	if ctx.EnvironmentProfile != nil {
		note = "The explicit environment profile controls the launch; legacy shell_startup controls are not applied. Startup-file reads are not traced."
	} else if mode == "skip" {
		if ctx.RunDir != "" && ctx.Env["ZDOTDIR"] != "" &&
			filepath.Clean(ctx.Env["ZDOTDIR"]) == filepath.Join(ctx.RunDir, "no-shell-startup") {
			configured = append(configured, "ZDOTDIR")
		}
		for _, name := range spec.ShellStartupDrop {
			if util.Contains(ctx.UnsetEnv, name) {
				unset = append(unset, name)
			}
		}
		note = "The prepared launch environment redirects ZDOTDIR and unsets BASH_ENV/ENV. This does not disable harness settings, system startup files, or every shell snapshot, and does not prove which files a worker reads."
		if len(configured) != 1 || len(unset) != len(spec.ShellStartupDrop) {
			note = "Skip was requested; only the listed launch environment adjustments were prepared. Startup-file reads are not traced."
		}
	}
	return M{"requested_mode": mode, "evidence_scope": scope,
		"configured_env_names": configured, "unset_env_names": unset,
		"startup_files_read": nil, "note": note}
}

func awsSettingsSources(view M) []any {
	grouped := map[string][]string{}
	for name, source := range viewMap(view, "source") {
		if Matches(name, plugin.AWSCredentialEnv) {
			grouped[source] = append(grouped[source], name)
		}
	}
	sources := make([]string, 0, len(grouped))
	for source := range grouped {
		sources = append(sources, source)
	}
	sort.Strings(sources)
	out := []any{}
	for _, source := range sources {
		sort.Strings(grouped[source])
		out = append(out, M{"source": source, "names": util.List(grouped[source])})
	}
	return out
}

// runsHere: a wrapper prefix that only starts the worker (nice, timeout), on
// this machine and as this user.
func runsHere(runner plugin.Runner) bool {
	prefix := builtin.WrapperPrefixOf(runner)
	if prefix == nil {
		return false
	}
	_, _, here := prefix.Reach()
	return here
}

// setForWorker is what ajx sets for the worker as {what it is, name}: the
// trial's [env], the sign-in and the config folder. Names only.
func setForWorker(sp, cell M, auth plugin.Auth, ctx *plugin.Ctx, view M) (out [][2]string) {
	add := func(what string, names []string) {
		for _, name := range names {
			out = append(out, [2]string{what, name})
		}
	}
	add("[env]", util.SortedKeys(util.MapOr(sp["env"])))
	add("[env]", util.SortedKeys(util.MapOr(cell["env"])))
	if auth != nil {
		names := append(util.SortedKeys(auth.Env()), auth.Base().RequiredEnv...)
		names = append(names, util.SortedKeys(plugin.ForAgent(auth, ctx.Env, ctx.UnsetEnv))...)
		if a, ok := auth.(*builtin.OpenAIAPI); ok {
			names = append(names, a.FolderNames(ctx)...)
		}
		sort.Strings(names)
		add("sign-in", names)
	}
	launch := viewMap(view, "launch")
	for _, name := range util.SortedKeys(launch) {
		if ctx.ConfigDir != "" && launch[name] == ctx.ConfigDir {
			add("config folder", []string{name})
		}
	}
	return out
}

// InspectCell is what doctor, validate and prepare report about one cell's
// environment. Returns (report, view): the report holds no env values except
// identity output, the view holds secrets. Commands honor ctx.Go.
func InspectCell(sp, cell M, h plugin.Harness, auth plugin.Auth, runner plugin.Runner, cwd string, ctx *plugin.Ctx, o InspectOpts) (M, M) {
	local := runner.Name() == "local" || util.Str(util.Get(ctx.EnvironmentProfile, "backend")) == "local"
	view := WorkerView(sp, h, auth, ctx)
	if !local { // the worker's env is rebuilt elsewhere; its harness settings and shell are unknown here
		view["effective"] = util.MergeEnv(viewMap(view, "process"))
		view["settings"] = []plugin.SettingsLayer{}
		view["source"] = map[string]string{}
	}
	eff := Effective(view)
	shell := ViewShell(view)
	var shellVars map[string]string
	if local {
		shellVars = ShellEnv(ctx.Context(), shell, eff, cwd)
	}
	observed := h.Base().ToolShellObserved
	settings := []any{}
	for _, l := range viewLayers(view) {
		settings = append(settings, M{"source": l.Source, "names": util.List(util.SortedKeys(l.Env))})
	}
	var toolShell any
	if local {
		ts := shell + " -c"
		if !observed {
			ts += " (assumed)"
		}
		toolShell = ts
	}
	overrides := []any{}
	if shellVars != nil {
		overrides = EnvFindings(sp, cell, auth, view, shellVars)
	}
	leads := []string{}
	for _, name := range spec.ShellLeadsBack(sp, cwd, shellVars) {
		leads = append(leads, name+" "+util.OrStr(StartupSource(name, eff), "in its startup files"))
	}
	restored := []string{}
	restores := h.Base().ToolShellRestores
	for _, n := range append(util.SortedKeys(util.MapOr(sp["env"])), util.SortedKeys(util.MapOr(cell["env"]))...) {
		if util.Contains(restores, n) {
			restored = append(restored, n)
		}
	}
	sort.Strings(restored)
	configuration := ConfigurationControls(cell, h, auth)
	notPassed, envWarning := []string{}, ""
	if prefix := builtin.WrapperPrefixOf(runner); prefix != nil {
		if env, _, _ := prefix.Reach(); env != "yes" {
			configuration["known_where_worker_runs"] = false
			configuration["note"] = util.Str(configuration["note"]) + " The worker runs behind runner.prefix: ajx cannot know which " +
				"configuration it loads there, nor whether that is clean."
		}
		envWarning, notPassed = prefix.EnvWarning(setForWorker(sp, cell, auth, ctx, view))
	}
	report := M{
		"local_runner":         local,
		"runs_here":            local || runsHere(runner),
		"env_warning":          envWarning,
		"env_not_passed_on":    util.List(notPassed),
		"harness_settings":     settings,
		"tool_shell":           toolShell,
		"tool_shell_probed":    shellVars != nil,
		"overrides":            overrides,
		"shell_leads_back":     util.List(leads),
		"collisions":           util.List(CollisionFindings(sp, cell, auth, view)),
		"snapshot_restored":    util.List(restored),
		"errors":               util.List(viewErrors(view)),
		"configuration":        configuration,
		"shell_startup":        ShellStartupControls(cell, ctx),
		"aws_settings_sources": awsSettingsSources(view),
	}
	if o.Identities {
		if local || ctx.EnvironmentProfile == nil {
			report["auth_identity"] = AuthIdentity(auth, eff)
		} else {
			report["auth_identity"] = nil
		}
		cmd := util.Str(util.Get(sp, "task", "identity_cmd"))
		report["task_identity"] = nil
		if cmd != "" && local {
			report["task_identity"] = IdentityResult(ctx.Context(), cmd, cwd, ctx.Guarded(eff), shell)
		}
		report["default_aws_identity"] = nil
		if local && UsesAWS(sp, auth, view) {
			report["default_aws_identity"] = IdentityResult(ctx.Context(), DefaultAWSIdentity, cwd, eff, shell)
		}
		report["aws_profile_source"] = nil
		if local {
			for _, n := range []string{"AWS_PROFILE", "AWS_DEFAULT_PROFILE"} {
				if s := StartupSource(n, eff); s != "" {
					report["aws_profile_source"] = s
					break
				}
			}
		}
	}
	return report, view
}

// Warnings are the doctor/validate/prepare warnings for an InspectCell report.
func Warnings(report M, auth plugin.Auth, view M) []string {
	out := []string{}
	for _, e := range util.Strings(report["errors"]) {
		out = append(out, "could not model the worker's env: "+e)
	}
	for _, f := range util.Maps(report["overrides"]) {
		out = append(out, OverrideText(f, report["tool_shell"]))
	}
	for _, name := range util.Strings(report["shell_leads_back"]) {
		out = append(out, util.AsksFirst("the shell of the agent's tool commands sets a path in your own folder of starting files again: "+name+". Commands of the worker "+
			"that use it work with your files, not the workspace's: take it out there, or set shell_startup = \"skip\" in the cell"))
	}
	if c := util.Strings(report["collisions"]); len(c) > 0 {
		out = append(out, CollisionText(c, auth, view))
	}
	for _, name := range util.Strings(report["snapshot_restored"]) {
		out = append(out, name+" is reset before every tool command from the harness's shell snapshot (taken from a login "+
			"shell with your rc files), so the agent may not see the value ajx sets; not probed")
	}
	if w := util.Str(report["env_warning"]); w != "" {
		out = append(out, w)
	}
	if util.Truthy(report["local_runner"]) && !util.Truthy(report["tool_shell_probed"]) {
		out = append(out, fmt.Sprintf("could not probe the agent's tool shell (%s -c); [env] overrides are unchecked", ViewShell(view)))
	}
	return out
}

// DefaultIdentityWarning warns when an aws command without the task's
// --profile would act as someone else; "" when there is nothing to say.
func DefaultIdentityWarning(report M) string {
	def, task := util.Map(report["default_aws_identity"]), util.Map(report["task_identity"])
	if len(def) == 0 || !util.Truthy(def["ok"]) {
		return ""
	}
	if len(task) > 0 && util.Truthy(task["ok"]) && util.Str(task["output"]) == util.Str(def["output"]) {
		return ""
	}
	whose := ""
	if util.Str(def["output"]) == strings.TrimSpace(util.Str(report["auth_identity"])) {
		whose = " (the model's account)"
	}
	text := fmt.Sprintf("an aws command or SDK call in the agent's tool shell that omits the task's --profile acts as "+
		"%s%s, not as the task identity; teardown does not look there", util.Str(def["output"]), whose)
	if src := report["aws_profile_source"]; util.Truthy(src) {
		text += fmt.Sprintf(". %s sets the AWS profile for that shell; %s", util.Str(src), SkipHint)
	}
	for _, source := range util.Maps(report["aws_settings_sources"]) {
		text += fmt.Sprintf(". Effective AWS environment settings %s come from %s; skipping shell startup does not disable these harness settings",
			strings.Join(util.Strings(source["names"]), ", "), util.Str(source["source"]))
	}
	return text
}

// Record is the environment.json form of a report: names and sources only.
func Record(report M) M {
	overrides := []any{}
	for _, f := range util.Maps(report["overrides"]) {
		overrides = append(overrides, M{"name": f["name"], "origin": f["origin"], "settings_source": f["settings_source"],
			"shell_startup": f["shell_startup"], "model_affected": f["model_affected"]})
	}
	return M{"harness_settings": report["harness_settings"], "tool_shell": report["tool_shell"],
		"tool_shell_probed": report["tool_shell_probed"], "collisions": report["collisions"],
		"snapshot_restored": report["snapshot_restored"], "errors": report["errors"], "overrides": overrides,
		"configuration": report["configuration"], "shell_startup": report["shell_startup"],
		"aws_settings_sources": report["aws_settings_sources"], "env_not_passed_on": report["env_not_passed_on"]}
}

// RecordedNotes is one sentence per recorded override or collision
// (environment.json), for reports and the digest.
func RecordedNotes(environment M) []string {
	checks := util.MapOr(util.Get(environment, "env_checks"))
	out := []string{}
	for _, o := range util.Maps(checks["overrides"]) {
		var where []string
		if util.Truthy(o["settings_source"]) {
			where = append(where, util.Str(o["settings_source"]))
		}
		if util.Truthy(o["shell_startup"]) {
			where = append(where, "the tool shell's startup files")
		}
		who := "the agent's commands"
		if util.Truthy(o["model_affected"]) {
			who = "the harness (model calls) and the agent's commands"
		}
		out = append(out, fmt.Sprintf("%s %s was replaced by %s; %s did not see the value ajx set",
			util.Str(o["origin"]), util.Str(o["name"]), strings.Join(where, " and "), who))
	}
	if c := util.Strings(checks["collisions"]); len(c) > 0 {
		out = append(out, strings.Join(c, ", ")+" set for the task also drive the harness's model access; "+
			"one of the two did not get its intended value")
	}
	return out
}

// PreflightOpts are RunPreflight's optional arguments.
type PreflightOpts struct {
	StopOnFailure bool
	// Executor runs one command entry (the runner's location-aware shell);
	// nil runs it with util.RunShell in cwd with env.
	Executor func(cmd M) M
}

// RunPreflight runs preflight commands. One passes when it exits 0 within its
// timeout and prints no credential errors (unless the entry sets
// allow_auth_errors). Interruption returns the results so far and
// util.ErrInterrupted.
func RunPreflight(ctx context.Context, commands []M, cwd string, env map[string]string, o PreflightOpts) ([]M, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	results := []M{}
	for _, cmd := range commands {
		var res M
		if o.Executor != nil {
			res = o.Executor(cmd)
		} else {
			res = util.RunShell(ctx, util.Str(cmd["run"]), cwd, time.Duration(util.Int(cmd["timeout"], 600))*time.Second,
				util.ShellOpts{Env: env})
		}
		if util.Truthy(res["interrupted"]) || ctx.Err() != nil {
			return results, util.ErrInterrupted
		}
		rec := M{"name": cmd["name"]}
		for _, k := range []string{"cmd", "exit_code", "timed_out", "started_at", "stopped_at", "stdout", "stderr"} {
			rec[k] = res[k]
		}
		authErrors := []string{}
		if !util.Truthy(cmd["allow_auth_errors"]) {
			authErrors = util.AuthErrorsOf(res, "stdout", "stderr")
		}
		rec["auth_errors"] = util.List(authErrors)
		if loc, ok := res["location"]; ok {
			rec["location"] = loc
		}
		passed := isZero(res["exit_code"]) && !util.Truthy(res["timed_out"]) && len(authErrors) == 0
		rec["passed"] = passed
		results = append(results, rec)
		if o.StopOnFailure && !passed {
			break
		}
	}
	return results, nil
}

// PreflightFailure is a one-line reason for a failed preflight record.
func PreflightFailure(rec M) string {
	why := "exit " + spec.PyStr(intish(rec["exit_code"]))
	if util.Truthy(rec["timed_out"]) {
		why = "timed out"
	}
	detail := strings.Join(util.Strings(rec["auth_errors"]), "; ")
	if detail == "" {
		detail = plugin.Excerpt(strings.TrimSpace(util.OrStr(util.Str(rec["stderr"]), util.Str(rec["stdout"]))), 300)
	}
	if detail != "" {
		return why + ": " + detail
	}
	return why
}

// intish turns an integral float64 (JSON) into int64 so it prints as Python's int.
func intish(v any) any {
	if f, ok := v.(float64); ok && f == float64(int64(f)) {
		return int64(f)
	}
	return v
}

// TeardownSummary: status ok | failed (a command exited non-zero or timed
// out) | auth_errors (credential or permission errors printed, whatever the
// exit code) | skipped (no workspace, so nothing ran). defined is the number
// of [[teardown]] entries.
func TeardownSummary(results []M, defined int, ran bool) M {
	failed := []any{}
	errs := []string{}
	for i, r := range results {
		if !isZero(r["exit_code"]) || util.Truthy(r["timed_out"]) {
			failed = append(failed, int64(i))
		}
		errs = append(errs, util.Strings(r["auth_errors"])...)
	}
	status := "ok"
	switch {
	case defined == 0:
		status = "ok"
	case !ran:
		status = "skipped"
	case len(errs) > 0:
		status = "auth_errors"
	case len(failed) > 0:
		status = "failed"
	}
	if len(errs) > 10 {
		errs = errs[:10]
	}
	return M{"status": status, "commands": int64(len(results)), "failed": failed, "auth_errors": util.List(errs)}
}

// NotRun says which [[teardown]] commands had not ended well when the person confirmed the cleanup; "" for none.
// not_run is their list, or how many there are where the text of a command does not belong (a report).
func NotRun(teardown M) string {
	var names []string
	for _, run := range util.Strings(teardown["not_run"]) {
		names = append(names, "`"+util.OneLine(run, 200)+"`")
	}
	what := strings.Join(names, ", ")
	if n := util.Int(teardown["not_run"], 0); n > 0 {
		what = fmt.Sprintf("%d command(s), which `ajx status` names", n)
	} else if what == "" {
		return ""
	}
	return "its cleanup was confirmed by hand, and this [[teardown]] had not ended well and was not run again: " + what +
		". What it removes is still there, unless you removed it"
}

// WorkerProblem says in plain words why the worker of a run did not end well:
// the time limit, an interruption, an error exit, a signal or a failed launch.
// "" means that it exited 0, or that the run records nothing about it.
func WorkerProblem(state M) string {
	ex, stage := util.MapOr(state["execute"]), util.MapOr(util.Get(state, "stages", "execute"))
	stop, status := util.S(ex["stop_reason"]), util.S(stage["status"])
	code, hasCode := util.Num(ex["exit_code"])
	switch {
	case util.S(ex["runner_problem"]) != "":
		return util.S(ex["runner_problem"])
	case util.Truthy(ex["timed_out"]) || stop == "timeout":
		return "the worker reached the time limit"
	case util.Truthy(ex["interrupted"]) || stop == "interrupted" || status == "interrupted":
		return "the worker was interrupted"
	case hasCode && code < 0:
		return fmt.Sprintf("the worker was ended by signal %.0f", -code)
	case hasCode && code != 0:
		problem := fmt.Sprintf("the worker exited with an error (exit %.0f)", code)
		if cause := util.S(ex["argument_problem"]); cause != "" {
			problem += "; " + cause
		}
		return problem
	case status == "error":
		return "running the worker failed"
	case strings.HasPrefix(stop, "exit_"):
		return "the worker ended without an exit code"
	}
	return ""
}

// NoVerdict says why the checks of a run gave no result: their stage ended in an
// error. "" means that they did, or did not run. A verify.json beside it is the
// answer of an earlier check.
func NoVerdict(state M) string {
	stage := util.MapOr(util.Get(state, "stages", "verify"))
	if stage["status"] != "error" {
		return ""
	}
	why := util.S(stage["error"])
	if _, text, ok := strings.Cut(why, "Error: "); ok {
		why = text
	}
	return "the checks gave no result: " + util.Clip(why, 600)
}

// OutputLost says that the recording of what the worker printed has a hole: the
// disk did not take a part of it. "" means that it is whole.
func OutputLost(state M) string {
	lost := util.Map(util.Get(state, "execute", "output_lost"))
	if lost == nil {
		return ""
	}
	what := "the recording of the worker's output is not whole"
	if n := util.Int(lost["stdout_lines"], 0); n > 0 {
		what = fmt.Sprintf("%d line(s) of the worker's output were lost", n)
	}
	if n := util.Int(lost["stderr_lines"], 0); n > 0 {
		what += fmt.Sprintf("; %d line(s) of its error output were lost", n)
	}
	return what + " (" + util.S(lost["error"]) + "): the transcript is incomplete, and what is counted from it (tool calls, " +
		"failures, tokens) can be too low"
}

// ChecksProveNothing follows a WorkerProblem wherever a "worker_failed" outcome is explained.
const ChecksProveNothing = "the checks passed, but they do not show that the worker did the task"

// ChecksJudgeWhatIsLeft follows a WorkerProblem beside checks that failed.
const ChecksJudgeWhatIsLeft = "the checks judged only what it left behind"

// TaskOutcome is the verified outcome of a run: what its checks returned,
// except that checks that all pass after a worker that did not end well are
// "worker_failed", never "succeeded". They can hold on the starting files
// ("the tests still pass"), so they do not show that the task was done. Every
// reader goes through it, so a folder an older ajx made reads the same way.
//
// A verdict counts only while no later check was begun: one that was cut, that
// failed to run or that still runs leaves "check_cut", never the older verdict.
func TaskOutcome(outcome any, state M) any {
	if status := util.S(util.Get(state, "stages", "verify", "status")); util.Truthy(outcome) &&
		(status == "running" || status == "interrupted" || status == "error") {
		return "check_cut"
	}
	return CheckedOutcome(outcome, state)
}

// WasCut reports that no verdict of this run counts, because a later check of
// it was begun and has not finished.
func WasCut(state M) bool { return TaskOutcome("succeeded", state) == "check_cut" }

// CheckCut explains a "check_cut" outcome.
const CheckCut = "the last check has not finished, so an earlier result does not count; `ajx run <trial>` asks again, or says why it cannot"

// CheckedOutcome is the outcome that finished checks give.
func CheckedOutcome(outcome any, state M) any {
	if outcome == "succeeded" && WorkerProblem(state) != "" {
		return "worker_failed"
	}
	return outcome
}

// VerdictDoubt is what must stand beside a verified outcome wherever it is
// shown: checks that hit credential errors measured ajx's access, and checks
// that failed after a worker that did not end well judged only what it left,
// and the notes in verify are of checks whose answer can say something else
// than it seems to, or whose program was not there.
// "" when the outcome needs no such words.
func VerdictDoubt(outcome any, checksWithAuthErrors int, verify, state M) string {
	if WasCut(state) {
		return "" // nor does what the earlier checks met
	}
	var parts []string
	if checksWithAuthErrors > 0 {
		parts = append(parts, fmt.Sprintf("%d check(s) hit credential errors", checksWithAuthErrors))
	}
	missing := len(util.List(verify["checks_without_program"]))
	if missing > 0 {
		parts = append(parts, fmt.Sprintf("%d check(s) did not find a program they need", missing))
	}
	if notes := InDoubt(verify); notes > 0 {
		parts = append(parts, fmt.Sprintf("%d check(s) in doubt", notes))
	}
	if outcome == "failed" || outcome == "partial" {
		if closed := util.S(state["image_user_problem"]); closed != "" {
			parts = append(parts, closed)
		}
		if problem := WorkerProblem(state); problem != "" {
			parts = append(parts, problem)
		}
	}
	return strings.Join(parts, "; ")
}

// CheckNotes are the notes of checks whose answer can say something else than it
// seems to, "<check>: <note>" each. A program that was not found is told apart
// (checks_without_program). nil while a later check has not finished.
func CheckNotes(verify, state M) (notes []string) {
	if WasCut(state) {
		return nil
	}
	for _, c := range util.Maps(verify["checks"]) {
		if note := util.S(c["note"]); note != "" {
			notes = append(notes, util.Clip(util.Str(c["name"]), 120)+": "+note)
		}
	}
	return notes
}

// CheckSide says where the checks of a run in a container ran, to stand beside
// its verdict: "" without a container, and while no verdict counts.
func CheckSide(verify, state M) string {
	total, inside := 0, 0
	for _, c := range util.Maps(verify["checks"]) {
		if util.Truthy(c["not_made"]) {
			continue
		}
		total++
		if util.Or(c["location"], util.Get(c, "definition", "location")) == "environment" {
			inside++
		}
	}
	switch {
	case util.S(util.Get(state, "environment", "backend")) != "container" || total == 0 || WasCut(state):
		return ""
	case inside == 0:
		return "checked on the machine that runs ajx, not in the container"
	case inside == total:
		return "checked in the container"
	}
	return fmt.Sprintf("%d of %d checks ran in the container, the others on the machine that runs ajx", inside, total)
}

// InDoubt is how many checks have such a note; what holds check_notes is
// verify.json or run.json, which has nothing of checks that do not count.
func InDoubt(record M) int {
	return max(0, len(util.List(record["check_notes"]))-len(util.List(record["checks_without_program"])))
}

// DoubtNotes are those notes in check_notes of verify.json or run.json: the
// first one of a check without its program says only that.
func DoubtNotes(record M) []string {
	notes := util.Strings(record["check_notes"])
	for _, name := range util.Strings(record["checks_without_program"]) {
		for i, note := range notes {
			if strings.HasPrefix(note, name+": ") {
				notes = append(notes[:i:i], notes[i+1:]...)
				break
			}
		}
	}
	return notes
}

// errTypeName is the Python exception class name a typed error reports
// (TypeName), else "ValueError" for validation errors and "Exception" otherwise.
func errTypeName(err error) string {
	var named interface{ TypeName() string }
	if errors.As(err, &named) {
		return named.TypeName()
	}
	return "Exception"
}
