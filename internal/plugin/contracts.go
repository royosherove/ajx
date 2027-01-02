package plugin

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/royosherove/ajx/internal/util"
)

// ErrNotImplemented marks an optional contract method an adapter lacks.
var ErrNotImplemented = errors.New("not implemented")

// SettingsLayer is env a harness applies from its own settings files.
type SettingsLayer struct {
	Source string
	Env    map[string]string
}

// ---------------------------------------------------------------- harness

// Harness is an agent harness adapter (Python base.Harness).
type Harness interface {
	Base() *BaseHarness
	Name() string
	Available() bool
	// Version is the first line of the version command; "" when n/a.
	Version() string
	// CleanEnv isolates harness config for config='clean' (e.g. a per-run home).
	CleanEnv(ctx *Ctx) map[string]string
	// SettingsEnv is env the harness applies from its own settings on top of
	// the process env, lowest precedence first.
	SettingsEnv(env map[string]string, projectDir string) []SettingsLayer
	// ToolShell is the shell the agent's tool commands run in (`<shell> -c`).
	ToolShell(env map[string]string) string
	// Plan returns facts knowable before launch (e.g. a pre-chosen session id).
	Plan(ctx *Ctx) M
	Execute(ctx *Ctx) (M, error)
	// Narrate resumes the worker's session read-only; (nil, nil) = unsupported.
	Narrate(ctx *Ctx, prompt string) (M, error)
	// Report returns M{proc, text, structured} from a fresh restricted session.
	Report(ctx *Ctx, prompt string, schema M) (M, error)
	Normalize(ctx *Ctx, stage string, excludeMessageIDs []string) (M, error)
	// Progress returns recent events for live status: M{at, kind, text}.
	Progress(runDir, stage string, limit int) []M
}

// BaseHarness holds the class attributes and default behavior of a harness.
type BaseHarness struct {
	Self           Harness
	PluginName     string
	BinaryName     string
	VersionArgv    []string
	CanResume      bool // can re-enter the worker's own session to self-narrate
	SaysInPieces   bool // its words come in small pieces, which Normalize joins
	CanReport      bool // fresh reporting call with restricted tool permissions
	CleanSupported bool // can run with user skills/memory/MCP/instructions disabled
	EnforcesBudget bool // stops a worker at [trial] max_budget_usd
	// Takes: which of the cell keys model, effort, permission_mode and
	// permission_args it passes on; nil: it does not say (ajx then claims
	// nothing about them).
	Takes             []string
	VerifiedLive      bool // validated against a real installed CLI
	DefaultAuth       string
	StripEnv          []string // env vars (or 'PREFIX*') coupling a child to a parent agent session
	Telemetry         string   // human-readable summary for doctor/report
	ToolShellObserved bool
	ToolShellRestores []string
	Stop              context.Context // cancelled by a stop: ends a version command that still runs (nil: none)
}

// Bind sets the Self pointer of a hand-built harness and returns it.
func Bind(h Harness) Harness {
	h.Base().Self = h
	return h
}

func (b *BaseHarness) self() Harness {
	if b.Self != nil {
		return b.Self
	}
	return b
}

func (b *BaseHarness) Base() *BaseHarness { return b }
func (b *BaseHarness) Name() string {
	if b.PluginName == "" {
		return "base"
	}
	return b.PluginName
}
func (b *BaseHarness) Available() bool {
	return b.BinaryName != "" && util.Which(b.BinaryName) != ""
}
func (b *BaseHarness) Version() string {
	if len(b.VersionArgv) == 0 || !b.self().Available() {
		return ""
	}
	return versionOf(b.Stop, b.VersionArgv)
}
func (b *BaseHarness) CleanEnv(ctx *Ctx) map[string]string                   { return map[string]string{} }
func (b *BaseHarness) SettingsEnv(map[string]string, string) []SettingsLayer { return nil }
func (b *BaseHarness) Plan(ctx *Ctx) M                                       { return M{} }
func (b *BaseHarness) Narrate(ctx *Ctx, prompt string) (M, error)            { return nil, nil }
func (b *BaseHarness) Progress(runDir, stage string, limit int) []M          { return nil }
func (b *BaseHarness) Execute(ctx *Ctx) (M, error)                           { return nil, ErrNotImplemented }
func (b *BaseHarness) Normalize(ctx *Ctx, stage string, ex []string) (M, error) {
	return nil, ErrNotImplemented
}
func (b *BaseHarness) Report(ctx *Ctx, prompt string, schema M) (M, error) {
	return nil, fmt.Errorf("%s has no reporter adapter", b.self().Name())
}

// ToolShell defaults to $SHELL (assumed, not observed).
func (b *BaseHarness) ToolShell(env map[string]string) string {
	if s := env["SHELL"]; s != "" {
		return s
	}
	return "/bin/sh"
}

// DefaultAuthName is the harness's default auth type ("inherit" when unset).
func (b *BaseHarness) DefaultAuthName() string {
	if b.DefaultAuth == "" {
		return "inherit"
	}
	return b.DefaultAuth
}

// TelemetrySummary is the telemetry label ("wall clock only" when unset).
func (b *BaseHarness) TelemetrySummary() string {
	if b.Telemetry == "" {
		return "wall clock only"
	}
	return b.Telemetry
}

// RunOpts configures BaseHarness.Run.
type RunOpts struct {
	StdinData *string
	Timeout   int // seconds; 0 = ctx default (narrate: ctx.NarrateTimeout or 900)
	ExtraEnv  map[string]string
}

// Run launches argv for stage, capturing stdout/stderr under ctx.RunDir. The
// returned proc carries a redacted argv (secrets and prompts never reach
// state.json). Interruption returns util.ErrInterrupted after aborting a
// managed environment's worker.
func (b *BaseHarness) Run(ctx *Ctx, argv []string, stage string, o RunOpts) (M, error) {
	drop := append(append([]string{}, b.StripEnv...), ctx.UnsetEnv...)
	env := util.MergeEnv(ctx.Env, o.ExtraEnv)
	if why := NamedButMissing(ctx.Auth, env); why != "" {
		return nil, errors.New(why)
	}
	drop = append(drop, WithheldFrom(ctx, env)...)
	env = util.MergeEnv(env, ForAgent(ctx.Auth, env, drop))
	environment := ctx.EnvironmentProfile != nil
	mr, managed := ctx.Runner.(ManagedRunner)
	var fullEnv map[string]string
	if checked, ok := ctx.Runner.(CheckedManagedRunner); environment && ok {
		var err error
		if fullEnv, err = checked.ChildEnvChecked(env, drop); err != nil {
			return nil, err
		}
	} else if environment && managed {
		fullEnv = mr.ChildEnv(env, drop)
	} else {
		fullEnv = util.ChildEnv(env, drop)
	}
	if environment && ctx.Auth != nil {
		if problems := ctx.Auth.EnvironmentProblems(fullEnv, ctx.EnvironmentProfile); len(problems) > 0 {
			return nil, fmt.Errorf("environment authentication configuration is not ready: %s", strings.Join(problems, "; "))
		}
	}
	fullArgv, err := ctx.Runner.Wrap(argv, ctx, env)
	if err != nil {
		return nil, err
	}
	timeout := o.Timeout
	if stage == "narrate" && timeout == 0 {
		timeout = ctx.NarrateTimeout
		if timeout == 0 {
			timeout = 900
		}
	}
	if timeout == 0 {
		timeout = ctx.Timeout
	}
	stopper, _ := ctx.Runner.(WorkerStopper)
	settler, _ := ctx.Runner.(WorkerSettler)
	if stopper != nil {
		if fullArgv, err = stopper.PrepareWorker(ctx, fullArgv, fullEnv); err != nil {
			return nil, err
		}
	}
	// Every agent runs under an owner, which ends all that it started. The worker's
	// is the runner's to end: what it left stays up for the checks. That of every
	// other call ends here, with the call.
	goCtx, call := ctx.Context(), ""
	if stage != "execute" {
		call = ctx.RunDir + "/" + stage + ".process.json"
		goCtx = util.WithProcessRecord(goCtx, call)
		defer util.EndCall(call, ctx.Say) // also when the call panics
	}
	stray := ctx.Stray
	if stopper != nil || environment && util.S(ctx.EnvironmentProfile["backend"]) != "local" { // the runner ends what its client leaves
		stray = nil
	}
	began := time.Now()
	proc, err := util.RunStreaming(goCtx, fullArgv, ctx.Workspace,
		ctx.RunDir+"/"+stage+".raw.jsonl", ctx.RunDir+"/"+stage+".stderr.txt",
		time.Duration(timeout)*time.Second,
		util.StreamOpts{Env: fullEnv, StdinData: o.StdinData, ReapAfterExit: stage != "execute",
			Container: containerOf(ctx.Runner, fullArgv, fullEnv), Stray: stray, Pieces: b.SaysInPieces})
	if call != "" {
		util.EndCall(call, ctx.Say)
		if proc != nil && proc["process_record"] != nil { // of the owner, which is over
			proc["pid"] = proc["worker_pid"]
			delete(proc, "worker_pid")
			delete(proc, "process_record")
		}
	}
	problem := ""
	if settler != nil && err == nil && !util.Truthy(proc["timed_out"]) {
		var until time.Time
		if timeout > 0 {
			until = began.Add(time.Duration(timeout) * time.Second)
		}
		if problem, err = settler.SettleWorker(ctx, fullArgv, ctx.RunDir+"/"+stage+".stderr.txt", proc, until); problem != "" && err == nil {
			problem = util.Hide(problem) // it can repeat the program's arguments
			proc["runner_problem"], proc["exit_code"] = problem, nil
			err = errors.New(problem)
		}
	}
	if stopper != nil {
		// Ending the local process does not end a worker the runner put
		// elsewhere: after an exit, the time limit and a cancel alike.
		if stopped := stopper.StopWorker(ctx); stopped != nil {
			if proc != nil {
				proc["runner_stop"] = stopped
			}
			if stopped["confirmed"] != true && (err == nil || problem != "") {
				err = errors.New(util.OrStr(util.S(stopped["reason"]), "the runner could not confirm that its worker stopped"))
			}
		}
	}
	if err != nil {
		if environment && managed {
			mr.Abort(ctx)
		}
		return proc, err
	}
	if lost := util.Map(proc["output_lost"]); lost != nil && stage != "execute" {
		// The worker's evidence is kept with its hole. An answer with a hole is no answer.
		return proc, fmt.Errorf("the disk did not take all of the agent's answer (%s); it is not used", util.S(lost["error"]))
	}
	if environment && managed && util.Truthy(proc["timed_out"]) {
		// Killing a Docker client does not stop the process inside its container.
		proc["environment_abort"] = mr.Abort(ctx)
	}
	var hide []string
	if o.StdinData != nil {
		hide = []string{*o.StdinData}
	}
	proc["argv"] = toAny(b.SafeArgv(ctx, argv, hide))
	noteKept(ctx, proc)
	return proc, nil
}

// containerOf is the container that an agent runs in, when the process that ajx
// starts is only its docker client; nil: there is none.
func containerOf(runner Runner, argv []string, env map[string]string) *util.LeftContainer {
	if r, ok := runner.(interface{ WorkerContainer() (id, host string) }); ok {
		if id, host := r.WorkerContainer(); id != "" {
			return &util.LeftContainer{ID: id, Env: map[string]string{"DOCKER_HOST": host}}
		}
	}
	if len(argv) == 5 && slices.Equal(argv[:4], []string{"docker", "start", "-a", "-i"}) {
		in := &util.LeftContainer{ID: argv[4], Env: map[string]string{}}
		for _, name := range []string{"DOCKER_HOST", "DOCKER_CONTEXT"} {
			if env[name] != "" {
				in.Env[name] = env[name]
			}
		}
		if r, ok := runner.(interface{ ContainerPlace() map[string]string }); ok { // also when docker's own choice counted, which `docker context use` changes
			in.Env = r.ContainerPlace()
		}
		return in
	}
	return nil
}

func toAny(items []string) []any {
	out := make([]any, len(items))
	for i, s := range items {
		out[i] = s
	}
	return out
}

// SafeArgv is argv for the record: prompts replaced by a marker, auth values
// redacted in any spelling ("--key=<redacted>" keeps the flag name).
func (b *BaseHarness) SafeArgv(ctx *Ctx, argv []string, hide []string) []string {
	var auth Auth
	if ctx != nil {
		auth = ctx.Auth
	}
	redact := AuthRedactor(auth)
	out := make([]string, 0, len(argv))
	for _, a := range argv {
		if a != "" && util.Contains(hide, a) {
			out = append(out, "<prompt>")
		} else {
			out = append(out, redact(a))
		}
	}
	return out
}

// Redacted stands in a record for a value ajx resolved for an auth setting.
const Redacted = util.Redacted

// ForAgent is what the auth type gives the agent's own program beside its
// environment env, and no setup, check or cleanup command. drop are the
// caller's variables that the launch takes away.
func ForAgent(auth Auth, env map[string]string, drop []string) map[string]string {
	if a, ok := auth.(interface {
		ForAgent(env map[string]string, drop []string) map[string]string
	}); ok {
		return a.ForAgent(env, drop)
	}
	return nil
}

// Withheld are the caller's own variables that the auth type keeps from the
// agent's own program, and from no setup, check or cleanup command: with them
// another sign-in would count. What the trial itself hands over stays: in env,
// or by name in the words of its runner (docker's -e NAME). state is the attempt's.
func Withheld(auth Auth, sp, cell M, env map[string]string, state M, words []string) (out []string) {
	if auth == nil {
		return nil
	}
	names := outranked(auth, env)
	if a, ok := auth.(interface {
		Withhold(sp, cell, state M) []string
	}); ok {
		names = append(names, a.Withhold(sp, cell, state)...)
	}
	handed := strings.FieldsFunc(strings.Join(words, "\n"), func(r rune) bool {
		return r != '_' && (r < '0' || r > '9') && (r < 'A' || r > 'Z') && (r < 'a' || r > 'z')
	})
	for _, name := range names {
		if _, own := env[name]; !own && !util.Contains(out, name) && !util.Contains(handed, name) {
			out = append(out, name)
		}
	}
	return out
}

// typeKeeps are the names that the sign-in type itself has in Unset, beside those that the trial wrote.
func typeKeeps(auth Auth) []string {
	if a, ok := auth.(interface{ KeptFromAgent() []string }); ok {
		return a.KeptFromAgent()
	}
	return nil
}

// ForCommands is unset, what the agent does not get, for a setup, check or cleanup command: that one gets what the sign-in type keeps
// from the agent alone. What the trial itself wrote under unset stays away from both.
func ForCommands(auth Auth, unset []string) []string {
	keeps := typeKeeps(auth)
	return slices.DeleteFunc(slices.Clone(unset), func(name string) bool {
		return util.Contains(keeps, name) && !util.Contains(util.Strings(auth.Base().Conf["unset"]), name)
	})
}

// CommandsUnset are the caller's variables that no setup, check or cleanup command gets. UnsetEnv is for the agent.
func (c *Ctx) CommandsUnset() []string {
	if OlderCommands(c.State) {
		return c.UnsetEnv
	}
	return ForCommands(c.Auth, c.UnsetEnv)
}

// OlderCommands: an older ajx began this attempt, and its commands had no key that the type keeps from the agent. It goes on so: what the
// setup made without the key is not for the cleanup to look for in the account of a key that nobody has a mark of.
func OlderCommands(state M) bool {
	return util.Truthy(state["paths"]) && util.MapOr(state["shell_values"])["type_names"] != true
}

// ForCommandsAlone are the variables of the shell that the commands get and the agent does not. env is what the trial gives both.
func ForCommandsAlone(auth Auth, env map[string]string, withheld []string) (out []string) {
	for _, name := range util.Uniq(append(slices.Clone(typeKeeps(auth)), withheld...)) {
		if _, given := env[name]; !given && isOn(os.Getenv(name)) && !util.Dropped(name, ForCommands(auth, auth.Unset())) {
			out = append(out, name)
		}
	}
	return out
}

// RunnerWords are the prefix and the args of the trial's runner.
func RunnerWords(conf M) []string {
	return append(util.Strings(conf["prefix"]), util.Strings(conf["args"])...)
}

func runnerWords(ctx *Ctx) []string {
	if ctx.Runner == nil || ctx.Runner.Base() == nil {
		return nil
	}
	return RunnerWords(ctx.Runner.Base().Conf)
}

// WithheldFrom is Withheld for the call that ctx starts.
func WithheldFrom(ctx *Ctx, env map[string]string) []string {
	return Withheld(ctx.Auth, ctx.Spec, ctx.Cell, env, ctx.State, runnerWords(ctx))
}

// AuthEnv is auth.Env(), and util.Hide gets every value the profile brings: a
// command can print it.
func AuthEnv(auth Auth) map[string]string {
	if copier, ok := auth.(SignInCopier); ok { // ajx copies it for the agent: util.Hide reads it
		util.SignInFile(copier.SignInSource())
	}
	env, b := auth.Env(), auth.Base()
	for name, value := range env {
		util.Give(name, value, util.LongSecret)
	}
	names := append(append([]string{}, b.RequiredEnv...), util.Strings(b.Conf["required_env"])...)
	for _, name := range b.ModelEnv {
		if util.NamesASecret(name) {
			names = append(names, name)
		}
	}
	for _, v := range util.List(b.Conf["args"]) {
		names = append(names, EnvRefs(util.S(v))...)
	}
	for key, v := range util.Map(b.Conf["env"]) {
		for _, ref := range EnvRefs(util.S(v)) {
			if util.NamesASecret(key) {
				util.Give(key, os.Getenv(ref), 1)
			} else {
				names = append(names, ref)
			}
		}
	}
	for _, name := range names {
		util.Give(name, os.Getenv(name), 1)
	}
	return env
}

// AuthRedactor returns a function that hides auth's values in one argument
// (Python base.auth_redactor). Hidden: every value a ${VAR} in the profile's
// env or args resolved to, every env value of 8 or more characters, and a
// whole argument equal to one of the profile's args that is not a flag.
// shortcut: a value under 8 characters is hidden only as a whole argument or
// as the end of one after "=", because hiding "1" inside every word would
// leave no readable record; upgrade if short secrets inside longer words matter.
func AuthRedactor(auth Auth) func(string) string {
	if auth == nil {
		return func(arg string) string { return arg }
	}
	whole, values := map[string]bool{}, map[string]bool{}
	for _, v := range auth.Env() {
		if util.RuneLen(v) >= 8 {
			values[v] = true
		}
	}
	for _, a := range auth.ExtraArgs() {
		if !strings.HasPrefix(a, "-") {
			whole[a] = true
		}
	}
	if a, ok := auth.(interface{ Unrecorded() []string }); ok {
		for _, v := range a.Unrecorded() {
			values[v] = true
		}
	}
	conf := auth.Base().Conf
	// An argument of the profile is recorded as written, each ${VAR} hidden:
	// exact for any length of value, and for values joined into one word.
	written := map[string]string{}
	raw := util.List(conf["args"])
	for _, item := range raw {
		text, ok := item.(string)
		if !ok {
			continue
		}
		for _, name := range EnvRefs(text) {
			if os.Getenv(name) != "" { // with every variable unset, the empty value stays visible
				written[Resolve(text)] = util.EnvRef.ReplaceAllLiteralString(text, Redacted)
				break
			}
		}
	}
	for _, v := range util.Map(conf["env"]) {
		raw = append(raw, v)
	}
	for _, item := range raw {
		text, ok := item.(string)
		if !ok {
			continue
		}
		for _, name := range EnvRefs(text) {
			values[os.Getenv(name)] = true
		}
	}
	delete(values, "")
	delete(whole, "")
	delete(written, "")
	var long, short []string
	for v := range values {
		if util.RuneLen(v) >= 8 {
			long = append(long, v)
		} else {
			short = append(short, v)
		}
	}
	// Longest first, so a value that begins with another is hidden whole.
	for _, list := range [][]string{long, short} {
		sort.Slice(list, func(i, j int) bool {
			if len(list[i]) != len(list[j]) {
				return len(list[i]) > len(list[j])
			}
			return list[i] < list[j]
		})
	}
	pairs := make([]string, 0, 2*len(long))
	for _, v := range long {
		pairs = append(pairs, v, Redacted)
	}
	hideLong := strings.NewReplacer(pairs...) // one pass, first listed value wins at a position
	return func(arg string) string {
		if whole[arg] || values[arg] {
			return Redacted
		}
		if text, ok := written[arg]; ok {
			arg = text // typed text around the ${VAR} can still hold a value
		}
		arg = hideLong.Replace(arg)
		for _, v := range short {
			if strings.HasSuffix(arg, "="+v) {
				return strings.TrimSuffix(arg, v) + Redacted
			}
		}
		return arg
	}
}

// ReportResult is the common response extraction for reporters using
// normalized event streams: returns M{proc, text, structured: nil}.
func (b *BaseHarness) ReportResult(ctx *Ctx, proc M) (M, error) {
	tel, err := b.self().Normalize(ctx, ctx.StageName, nil)
	if err != nil {
		return nil, err
	}
	var tokens any
	if usage := util.Maps(tel["usage"]); len(usage) > 0 {
		sum := 0.0
		for _, u := range usage {
			if f, ok := util.Num(u["output_tokens"]); ok {
				sum += f
			}
		}
		tokens = int64(sum)
	}
	var models any
	if ids := util.Strings(tel["model_ids"]); len(ids) > 0 {
		models = strings.Join(ids, ",")
	}
	stop := util.S(tel["stop_reason"])
	code, hasCode := proc["exit_code"]
	isErr := util.Truthy(proc["timed_out"]) || (hasCode && code != nil && util.Int(code, 0) != 0) ||
		stop == "error" || stop == "failed" || stop == "cancelled"
	proc["output_tokens"] = tokens
	proc["model_ids"] = models
	proc["result_subtype"] = tel["stop_reason"]
	proc["is_error"] = isErr
	lim := util.List(tel["limitations"])
	if lim == nil {
		lim = []any{}
	}
	proc["limitations"] = lim
	return M{"proc": proc, "text": util.S(tel["final_text"]), "structured": nil}, nil
}

// ---------------------------------------------------------------- auth

// Auth is a credential/provider profile for a harness (Python base.Auth).
type Auth interface {
	Base() *AuthBase
	Name() string
	// Env is the env to set for the worker (conf env with ${VAR} resolution).
	Env() map[string]string
	ExtraArgs() []string
	Unset() []string
	Prepare(ctx *Ctx) error
	Cleanup(ctx *Ctx) error
	// Problems checks credentials; a non-nil env checks against that explicit
	// worker environment only.
	Problems(env map[string]string) []string
	EnvironmentProblems(env map[string]string, environment M) []string
	Describe() M
	ModelVars(env map[string]string) []string
	// Identity is who the model calls authenticate as; ok=false when unknown.
	Identity(env map[string]string) (string, bool)
}

// SignInCopier is an Auth whose Prepare copies this sign-in file, which Codex
// can renew, into ctx.ConfigDir under the same name.
type SignInCopier interface{ SignInSource() string }

// NoteRenewal is util.NoteRenewal for the copy that auth made in configDir.
func NoteRenewal(auth Auth, configDir string) string {
	if a, ok := auth.(SignInCopier); ok && configDir != "" {
		return util.NoteRenewal(a.SignInSource(), filepath.Join(configDir, filepath.Base(a.SignInSource())))
	}
	return ""
}

// AuthBase holds an auth profile's configuration and default behavior.
type AuthBase struct {
	Self             Auth
	PluginName       string
	Conf             M
	Profile          string
	Harness          string   // set by spec.AuthFor to the cell's harness
	Execute          []string // of an [adapters.*] agent
	Named            bool     // the trial chose this sign-in: it is not the default of the agent
	EnvironmentCheck func() []string
	Harnesses        []string // harness plugin names this applies to ("*" = all)
	Description      string
	RequiredEnv      []string
	IsolatesConfig   bool
	ModelEnv         []string
	StagesSignIn     bool            // Prepare copies a sign-in into the attempt: without it the sign-in is not there yet
	Stop             context.Context // cancelled by a stop: ends an identity command that still runs (nil: none)
	identityProbe    *CommandProbe
	IdentityDry      bool // AsksIdentity: record the question, run nothing
	// The folder of the Codex account as the trial writes it (spec.AuthFor), and where, when that is not this profile.
	Account, AccountIn string
	Elsewhere          func(name string) bool // the worker's container or other machine can have this variable on its own side; nil: no
}

// NewAuthBase builds the defaults for conf (Python Auth.__init__).
func NewAuthBase(conf M) *AuthBase {
	b := &AuthBase{Conf: util.Copy(util.MapOr(conf)), Harnesses: []string{"*"},
		Description: "use whatever the caller's environment already provides", IsolatesConfig: true}
	if v, ok := b.Conf["isolates_config"]; ok {
		b.IsolatesConfig = util.Truthy(v)
	}
	return b
}

func (a *AuthBase) self() Auth {
	if a.Self != nil {
		return a.Self
	}
	return a
}

func (a *AuthBase) Base() *AuthBase { return a }
func (a *AuthBase) Name() string {
	if a.PluginName == "" {
		return "inherit"
	}
	return a.PluginName
}

func (a *AuthBase) Env() map[string]string {
	out := map[string]string{}
	for k, v := range util.Map(a.Conf["env"]) {
		out[k] = Resolve(v)
	}
	return out
}

func (a *AuthBase) ExtraArgs() []string {
	var out []string
	for _, v := range util.List(a.Conf["args"]) {
		out = append(out, Resolve(v))
	}
	return out
}

func (a *AuthBase) Unset() []string {
	return util.Strings(a.Conf["unset"])
}

func (a *AuthBase) Prepare(ctx *Ctx) error {
	noteKept(ctx, ctx.State)
	return nil
}
func (a *AuthBase) Cleanup(ctx *Ctx) error { return nil }

// Missing names the required variables that have no value. The profile can name some with any type
// of sign-in. Only type "env" hands those on to an explicit environment: with another one it is the
// caller's environment that must have them.
func (a *AuthBase) Missing(env map[string]string) (out []string) {
	for _, v := range a.RequiredEnv {
		if env[v] == "" && !(a.Name() == "anthropic-api" && strings.TrimSpace(env["ANTHROPIC_AUTH_TOKEN"]) != "") && // that type is for both
			!(util.Contains(util.Strings(a.Conf["required_env"]), v) && mayBeMissing(a.self(), env, v)) {
			out = append(out, missingVar(v))
		}
	}
	for _, v := range util.Strings(a.Conf["required_env"]) {
		if !util.Contains(a.RequiredEnv, v) && env[v] == "" && os.Getenv(v) == "" && !mayBeMissing(a.self(), env, v) {
			out = append(out, missingVar(v))
		}
	}
	return out
}

func (a *AuthBase) Problems(env map[string]string) []string {
	explicit := env != nil
	if env == nil {
		env = util.MergeEnv(util.Environ(), a.self().Env())
	}
	out := a.Missing(env)
	confEnv := util.Map(a.Conf["env"])
	for _, key := range util.SortedKeys(confEnv) {
		if _, ok := env[key]; explicit && !ok || mayBeMissing(a.self(), env, key) {
			continue
		}
		for _, ref := range EnvRefs(util.Str(confEnv[key])) {
			if os.Getenv(ref) == "" {
				out = append(out, emptyRef(key, ref))
			}
		}
	}
	return out
}

func missingVar(name string) string { return "missing env var " + name }

func emptyRef(name, ref string) string {
	return fmt.Sprintf("env %s references ${%s} which is empty in the caller's environment", name, ref)
}

func (a *AuthBase) EnvironmentProblems(env map[string]string, environment M) []string { return nil }

func (a *AuthBase) Describe() M {
	env := a.self().Env()
	return M{"type": a.self().Name(), "env_names": toAny(util.SortedKeys(env)), "unset": toAny(nonNil(a.self().Unset())),
		"required_env": toAny(nonNil(a.RequiredEnv)), "isolates_config": a.IsolatesConfig}
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func (a *AuthBase) ModelVars(env map[string]string) []string {
	var out []string
	out = append(out, util.SortedKeys(util.Map(a.Conf["env"]))...)
	out = append(out, a.RequiredEnv...)
	out = append(out, a.self().Unset()...)
	out = append(out, a.ModelEnv...)
	out = append(out, util.Strings(a.Conf["model_env"])...)
	return out
}

func (a *AuthBase) Identity(env map[string]string) (string, bool) {
	return a.IdentityOf(util.Strings(a.Conf["identity_cmd"]), env)
}

// IdentityOf runs an identity command (argv) and returns its excerpted output.
func (a *AuthBase) IdentityOf(argv []string, env map[string]string) (string, bool) {
	if len(argv) == 0 {
		return "", false
	}
	if env == nil {
		env = util.ChildEnv(a.self().Env(), a.self().Unset())
	}
	if a.IdentityDry {
		a.identityProbe = &CommandProbe{}
		return "", false
	}
	p := ProbeCommand(a.Stop, AskAWS(argv, env), 30*time.Second, env)
	a.identityProbe = &p
	out := Excerpt(p.Output, 400)
	if !p.OK {
		return strings.TrimSpace("identity check failed (" + p.Failure() + "): " + out), true
	}
	return out, true
}

// ---------------------------------------------------------------- runner

// Runner is where a worker process executes (Python base.Runner).
type Runner interface {
	Base() *RunnerBase
	Name() string
	// LocalTranscripts: harness transcript files are readable on this machine.
	LocalTranscripts() bool
	Wrap(argv []string, ctx *Ctx, env map[string]string) ([]string, error)
	Describe() M
}

// WorkerSettler is a runner whose launch command is only the client of the
// place where the worker runs. The end of a client is not the end of a worker,
// and its exit code is not the worker's until that place was asked.
//
// SettleWorker is called when the client ended by itself. It waits (at most
// until the time limit; zero: none) for a worker that outlived its client, and
// writes the worker's own exit code, or timed_out, into proc. problem says why
// the worker has no end of its own: it never started, its place is gone, or
// nobody answers. A stop returns util.ErrInterrupted.
type WorkerSettler interface {
	SettleWorker(ctx *Ctx, argv []string, errPath string, proc M, until time.Time) (problem string, err error)
}

// WorkerStopper is a runner whose worker a signal to the local process group
// cannot end (a container). PrepareWorker makes what must exist before the
// launch and returns the argv to stream. StopWorker ends what this run's
// last PrepareWorker made and proves it: nil when there is nothing, else
// M{confirmed, container, status | reason}. It is safe to call again.
type WorkerStopper interface {
	PrepareWorker(ctx *Ctx, argv []string, env map[string]string) ([]string, error)
	StopWorker(ctx *Ctx) M
}

// ManagedRunner is a runner that owns an execution environment
// (environments.EnvironmentRunner): explicit env construction, environment-
// located commands, cancellation and release.
type ManagedRunner interface {
	Runner
	ChildEnv(overrides map[string]string, unset []string) map[string]string
	EnvironmentEnv(ctx *Ctx) map[string]string
	HostEnv(ctx *Ctx, overrides map[string]string, unset []string) map[string]string
	Shell(command string, ctx *Ctx, timeout int, env map[string]string) M
	Doctor(ctx *Ctx) M
	Plan(ctx *Ctx) (M, error)
	Prepare(ctx *Ctx) (M, error)
	Abort(ctx *Ctx) M
	Release(ctx *Ctx) (M, error)
	RestoreWorkerOwnership(ctx *Ctx) (M, error)
}

// CheckedManagedRunner is optionally implemented by a ManagedRunner whose
// environment construction and environment shell report the errors Python
// raises (environments.EnvironmentRunner does). ContextShellChecked and
// BaseHarness.Run prefer these methods; timeout is in seconds.
type CheckedManagedRunner interface {
	ChildEnvChecked(overrides map[string]string, unset []string) (map[string]string, error)
	HostEnvChecked(ctx *Ctx, overrides map[string]string, unset []string) (map[string]string, error)
	ShellChecked(command string, ctx *Ctx, timeout float64, env map[string]string) (M, error)
}

// RunnerBase holds a runner's configuration and default behavior.
type RunnerBase struct {
	Self       Runner
	PluginName string
	Conf       M
	// NoLocalTranscripts: harness transcripts live elsewhere (inverse of Python local_transcripts).
	NoLocalTranscripts bool
}

func (r *RunnerBase) self() Runner {
	if r.Self != nil {
		return r.Self
	}
	return r
}

func (r *RunnerBase) Base() *RunnerBase { return r }
func (r *RunnerBase) Name() string {
	if r.PluginName == "" {
		return "local"
	}
	return r.PluginName
}
func (r *RunnerBase) LocalTranscripts() bool { return !r.NoLocalTranscripts }
func (r *RunnerBase) Wrap(argv []string, ctx *Ctx, env map[string]string) ([]string, error) {
	return append([]string(nil), argv...), nil
}
func (r *RunnerBase) Describe() M {
	out := M{"type": r.self().Name()}
	for k, v := range r.Conf {
		if k != "type" {
			out[k] = v
		}
	}
	return out
}

// ---------------------------------------------------------------- check

// Check is a deterministic verification step: Run returns M{passed, detail, ...}.
type Check interface {
	Name() string
	Run(check M, ctx *Ctx) (M, error)
}
