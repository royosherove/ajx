package builtin

// OpenAI Codex CLI (`codex exec --json`). NOT verified live by ajx tests.
//
// Event schema (documented JSONL): thread.started{thread_id}, turn.started,
// item.started/item.updated/item.completed{item:{id,type,...}},
// turn.completed{usage:{input_tokens,cached_input_tokens,output_tokens}},
// turn.failed{error}, error{message}. Item types: agent_message{text},
// reasoning, command_execution{command,aggregated_output,exit_code,status},
// file_change{changes}, mcp_tool_call{server,tool,status}, web_search{query}.

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"github.com/royosherove/ajx/internal/plugin"
	"github.com/royosherove/ajx/internal/util"
)

var codexToolItems = []string{"command_execution", "file_change", "mcp_tool_call", "web_search", "todo_list"}

// Codex is the codex harness adapter.
type Codex struct{ plugin.BaseHarness }

func newCodex() plugin.Harness {
	h := &Codex{}
	h.BinaryName = "codex"
	h.VersionArgv = []string{"codex", "--version"}
	h.CanResume = true
	h.CanReport = true
	h.CleanSupported = true // per-run CODEX_HOME (no user AGENTS.md / config / MCP)
	h.DefaultAuth = "codex-chatgpt"
	h.Takes = []string{"model", "effort", "permission_args"}
	h.Telemetry = "per-turn output tokens (turn.completed), command/file/mcp items; arrival timestamps"
	return h
}

func (h *Codex) isolated(ctx *plugin.Ctx) bool {
	return configuration(ctx) || cellConfig(ctx) == "clean"
}

func (h *Codex) cleanEnv(ctx *plugin.Ctx) (map[string]string, error) {
	if configuration(ctx) {
		return launchEnv(ctx, h)
	}
	if h.isolated(ctx) {
		return map[string]string{"CODEX_HOME": ctx.ConfigDir}, nil
	}
	return codexAccount(ctx), nil
}

// codexAccount leads a worker with the person's own settings to the account
// that the trial names.
func codexAccount(ctx *plugin.Ctx) map[string]string {
	if auth, ok := ctx.Auth.(*CodexChatGPT); ok && util.S(auth.Conf["codex_home"]) != "" {
		return map[string]string{"CODEX_HOME": util.S(auth.Conf["codex_home"])}
	}
	return map[string]string{}
}

// CleanEnvErr is CleanEnv with the profile error, if any.
func (h *Codex) CleanEnvErr(ctx *plugin.Ctx) (map[string]string, error) { return h.cleanEnv(ctx) }

func (h *Codex) CleanEnv(ctx *plugin.Ctx) map[string]string { return envOr(h.cleanEnv(ctx)) }

func (h *Codex) commonArgs(ctx *plugin.Ctx) ([]string, error) {
	if err := keyStays(ctx, h); err != nil {
		return nil, err
	}
	var args []string
	if m := cellStr(ctx, "model"); m != "" {
		args = append(args, "--model", m)
	}
	if e := cellStr(ctx, "effort"); e != "" {
		args = append(args, "-c", "model_reasoning_effort="+e)
	}
	if auth, ok := ctx.Auth.(*OpenAIAPI); ok {
		base, err := auth.baseArgs(ctx)
		if err != nil {
			return nil, err
		}
		args = append(args, base...)
	} else if base := callOf(ctx, h).CodexAddress(); base != "" {
		args = append(args, "-c", `openai_base_url="`+base+`"`)
	}
	args = append(args, plugin.AuthArgs(ctx)...)
	extra, err := launchArgs(ctx, h)
	if err != nil {
		return nil, err
	}
	return append(args, extra...), nil
}

func (h *Codex) Execute(ctx *plugin.Ctx) (M, error) {
	argv := []string{launchBinary(ctx, h), "exec", "--json", "--skip-git-repo-check", "--cd", ctx.Workspace}
	common, err := h.commonArgs(ctx)
	if err != nil {
		return nil, err
	}
	argv = append(argv, common...)
	if ctx.RunToken != "" { // Codex can keep variables with TOKEN in their name from the commands it runs
		argv = append(argv, "-c", fmt.Sprintf("shell_environment_policy.set.AJX_RUN_TOKEN=%q", ctx.RunToken))
	}
	argv = append(argv, permissionArgs(ctx, "--dangerously-bypass-approvals-and-sandbox")...)
	argv = append(append(argv, cellList(ctx, "args")...), "-")
	env, err := h.cleanEnv(ctx)
	if err != nil {
		return nil, err
	}
	key, takeOut, err := putProviderInFolder(ctx)
	if err != nil {
		return nil, err
	}
	defer takeOut()
	proc, err := run(h, launchContext(ctx), argv, "execute", plugin.RunOpts{StdinData: strp(ctx.PromptText), ExtraEnv: util.MergeEnv(env, key)})
	if proc != nil {
		proc["session_id"] = codexThread(rawPath(ctx.RunDir, "execute"))
		proc["kept_from_agent"] = anyList(plugin.WithheldFrom(ctx, ctx.Env))
	}
	return proc, err
}

func codexThread(raw string) any {
	for _, r := range newScope().records(raw) {
		if ev := r.evMap(); ev != nil && ev["type"] == "thread.started" {
			return ev["thread_id"]
		}
	}
	return nil
}

func (h *Codex) Narrate(ctx *plugin.Ctx, prompt string) (M, error) {
	sidV := ctx.StageState("execute")["session_id"]
	if !util.Truthy(sidV) {
		return nil, nil
	}
	if why := KeyWithoutProvider(ctx.Cell, ctx.Auth, ctx.Env, callersDrop(ctx)); why != "" { // an attempt from before ajx refused the trial
		return nil, errors.New(why)
	}
	sid := util.Str(sidV)
	// --sandbox belongs to exec, not to its resume subcommand (codex-rs/exec/src/cli.rs).
	// So do --profile, --oss and --local-provider, which an auth profile's args can hold.
	// They stand first: --image takes every word up to the next option.
	argv := []string{launchBinary(ctx, h), "exec"}
	common, err := h.commonArgs(ctx)
	if err != nil {
		return nil, err
	}
	argv = append(append(argv, common...), "--sandbox", "read-only", "resume", sid, "--json", "--skip-git-repo-check", "-")
	env, err := h.cleanEnv(ctx)
	if err != nil {
		return nil, err
	}
	key, takeOut, err := putProviderInFolder(ctx)
	if err != nil {
		return nil, err
	}
	defer takeOut()
	proc, err := run(h, launchContext(ctx), argv, "narrate", plugin.RunOpts{StdinData: strp(prompt), ExtraEnv: util.MergeEnv(env, key)})
	if proc != nil {
		proc["session_id"] = sidV
		proc["tools_disabled"] = "read-only sandbox (commands may still run read-only)"
	}
	return proc, err
}

func (h *Codex) Report(ctx *plugin.Ctx, prompt string, schema M) (M, error) {
	if err := ensureReporterContext(ctx); err != nil {
		return nil, err
	}
	stage := ctx.StageName
	response := filepath.Join(ctx.RunDir, stage+".response.txt")
	_ = os.Remove(response)
	argv := []string{"codex", "exec", "--json", "--skip-git-repo-check", "--ephemeral",
		"--ignore-user-config", "--ignore-rules", "--sandbox", "read-only",
		"-c", `approval_policy="never"`, "--cd", ctx.Workspace,
		"--output-last-message", response}
	common, err := h.commonArgs(ctx)
	if err != nil {
		return nil, err
	}
	argv = append(argv, common...)
	if len(schema) > 0 {
		schemaPath := filepath.Join(ctx.RunDir, stage+".schema.json")
		if err := os.WriteFile(schemaPath, []byte(newScope().dumps(schema, true)), 0o644); err != nil {
			return nil, err
		}
		argv = append(argv, "--output-schema", schemaPath)
	}
	env, err := h.cleanEnv(ctx)
	if err != nil {
		return nil, err
	}
	proc, err := run(h, ctx, append(argv, "-"), stage, plugin.RunOpts{StdinData: strp(prompt), ExtraEnv: env})
	if err != nil {
		return nil, err
	}
	proc["kept_from_agent"] = anyList(plugin.WithheldFrom(ctx, ctx.Env))
	proc["tools_policy"] = "read-only sandbox; read-only commands may still run"
	result, err := h.ReportResult(ctx, proc)
	if err != nil {
		return nil, err
	}
	if data, err := os.ReadFile(response); err == nil {
		result["text"] = string(data)
	}
	return result, nil
}

func (h *Codex) Normalize(ctx *plugin.Ctx, stage string, excludeMessageIDs []string) (M, error) {
	s := newScope()
	out := plugin.EmptyTelemetry(M{"model_ids": []any{util.OrStr(cellStr(ctx, "model"), "codex default (unrecorded)")},
		"timestamp_source": "ajx line-arrival timestamps"})
	limitations := []any{"codex adapter not verified live by ajx tests"}
	hr := out["harness_reported"].(M)
	items := map[string]M{}
	events := []any{}
	usage := []any{}
	var texts []string
	turns := 0
	var stop any
	for _, r := range s.records(rawPath(ctx.RunDir, stage)) {
		ev := r.evMap()
		if !util.Truthy(ev) {
			continue
		}
		t := ev["type"]
		switch t {
		case "thread.started":
			out["session_id"] = ev["thread_id"]
		case "item.started", "item.completed":
			item := util.MapOr(util.Or(ev["item"], M{}))
			iid := item["id"]
			itype := util.Or(item["type"], item["item_type"])
			itypeS, _ := itype.(string)
			if util.Contains(codexToolItems, itypeS) {
				key := idKey(iid)
				if _, ok := items[key]; !ok {
					var pairs []any
					for _, k := range []string{"command", "changes", "server", "tool", "query"} {
						if v, present := item[k]; present && v != nil {
							pairs = append(pairs, k, v)
						}
					}
					items[key] = s.toolEvent(iid, itype, s.obj(pairs...), r.at, nil)
					events = append(events, items[key])
				}
				if t == "item.completed" {
					code, hasCode := item["exit_code"]
					failed := item["status"] == "failed" || (hasCode && code != nil && !(isNum(code) && toFloat(code) == 0))
					s.finishTool(items[key], r.at, failed, util.Or(item["aggregated_output"], item["result"]))
				}
			} else if itype == "agent_message" && t == "item.completed" {
				text, _ := util.Or(item["text"], "").(string)
				events = append(events, s.textEvent(text, r.at, nil))
				texts = append(texts, text)
			}
		case "turn.completed":
			turns++
			u := util.MapOr(util.Or(ev["usage"], M{}))
			usage = append(usage, M{"id": fmt.Sprintf("turn-%d", turns), "at": r.at,
				"output_tokens": pyIntOf(util.Or(u["output_tokens"], int64(0)))})
			tu, _ := hr["turn_usage"].([]any)
			hr["turn_usage"] = append(tu, u)
		case "turn.failed", "error":
			stop = "error"
			detail := util.Or(ev["error"], ev["message"])
			limitations = append(limitations, fmt.Sprintf("%s: %s: %s", stage, t, util.Clip(s.pyStr(detail), 200)))
		}
	}
	out["events"] = events
	out["usage"] = usage
	if len(texts) > 0 && stage == "execute" {
		out["final_text"] = texts[len(texts)-1]
	} else {
		out["final_text"] = strings.Join(texts, "\n\n")
	}
	if !util.Truthy(stop) && turns > 0 {
		stop = "completed"
	}
	out["stop_reason"] = stop
	if len(usage) > 0 {
		out["usage_status"] = "partial"
		limitations = append(limitations, "codex usage is per turn with no independent session total; partial")
	}
	if len(events) > 0 {
		out["tool_status"] = "partial"
	} else {
		out["tool_status"] = "unavailable"
	}
	out["limitations"] = limitations
	return out, nil
}

// ---------------------------------------------------------------- auth

// CodexChatGPT copies the ChatGPT sign-in (auth.json) into an isolated
// CODEX_HOME for clean runs and removes it afterwards.
type CodexChatGPT struct{ *plugin.AuthBase }

// SignInSource is the person's own file, which Prepare copies. spec.AuthFor put
// the folder that the trial names into codex_home, as a whole path.
func (a *CodexChatGPT) SignInSource() string {
	home := util.S(a.Conf["codex_home"])
	if home == "" {
		home = util.OwnCodexHome()
	}
	return filepath.Join(home, "auth.json")
}

// SavedSignInEnv points a command at the person's own sign-in, the one that
// Prepare copies: before that the agent's folder holds none.
func (a *CodexChatGPT) SavedSignInEnv() map[string]string {
	return map[string]string{"CODEX_HOME": filepath.Dir(a.SignInSource())}
}

// elsewhere: the options and the settings that this cell's Codex reads choose a
// model provider or an address of their own, so its calls are not the account's.
func (a *CodexChatGPT) elsewhere(cell M) bool {
	args := slices.Concat(a.ExtraArgs(), util.Strings(cell["args"]), util.Strings(cell["permission_args"]))
	var conf M
	home := ""
	if util.S(cell["config"]) == "user" && !util.Truthy(cell["agent_configuration"]) && !util.Contains(args, "--ignore-user-config") {
		home = filepath.Dir(a.SignInSource())
		text, _ := ownSettings(filepath.Join(home, "config.toml"))
		_, _ = util.DecodeTOML(util.TOMLText(text), &conf)
	}
	conf = codexArgs(conf, args, home)
	setting, _, _, _ := codexSendsElsewhere(conf)
	return setting != "" || codexProviderOf(conf) != "openai" || slices.ContainsFunc(args, localProvider.MatchString)
}

var localProvider = regexp.MustCompile(`^--(oss|local-provider)(=|$)`)

// signedIn: a sign-in is saved there. One that ajx cannot read counts.
func (a *CodexChatGPT) signedIn() bool {
	text, unread := ownSettings(a.SignInSource())
	if unread != "" {
		return true
	}
	v, err := newScope().decode([]byte(text))
	for name, value := range util.MapOr(v) {
		if name != "auth_mode" && name != "last_refresh" && util.Truthy(value) {
			return err == nil
		}
	}
	return false
}

// named: the sign-in itself names the account's folder. A CODEX_HOME in some env
// can be there for its settings alone, but not one that is not there. ajx does not
// know a folder that only the attempt has.
func (a *CodexChatGPT) named(sp M) bool {
	home := util.S(util.Get(sp, "auth", a.Profile, "codex_home"))
	if home == "" {
		home = strings.ReplaceAll(util.S(util.Get(a.Conf, "env", "CODEX_HOME")), "${", "")
		if _, err := os.Stat(filepath.Dir(a.SignInSource())); !os.IsNotExist(err) {
			return false
		}
	}
	return home != "" && !strings.Contains(util.EnvRef.ReplaceAllString(home, ""), "{")
}

// Withhold are the caller's own key and token when there is a ChatGPT account
// that has to pay: Codex would take them before it. Who names no account and
// had none saved when the attempt began (an API key is none) goes on with the key.
func (a *CodexChatGPT) Withhold(sp, cell, state M) []string {
	key, _ := savedKey(filepath.Dir(a.SignInSource()))
	if copied, known := state["sign_in_copied"].(bool); !a.named(sp) && (key != "" || !copied && (known || !a.signedIn())) {
		return nil
	}
	if a.elsewhere(cell) {
		if key != "" { // a ChatGPT token is not for that address, a saved key can be
			return []string{codexToken}
		}
		return nil
	}
	return []string{codexKey, codexToken}
}

// noAccount is why the call of a named account may not start: nobody signed in
// there, and until now a key of the caller's paid in its place.
func (a *CodexChatGPT) noAccount(c Call) string {
	name := withheldKey(c.Env, a.Unset())
	if name == "" || !util.Contains(c.withheld, name) || a.signedIn() || c.State["sign_in_copied"] == true || plugin.NamedButMissing(a, c.Env) != "" {
		return ""
	}
	home := filepath.Dir(a.SignInSource())
	return "the trial names the Codex account in " + home + ", but no sign-in is saved there, and " + name + " in your shell is not that account. Sign in with `mkdir -p " +
		shellWord(home) + " && " + loginAt(home) + "`, or " + payWith(name)
}

// PayerChanges begins what payerChanges says.
const PayerChanges = "from here on "

// payerChanges: an older ajx handed a credential of the caller's, which this
// call does not get, to calls like it in the trial's output folder. What this
// ajx made says kept_from_agent.
func (c Call) payerChanges() string {
	kept := plugin.Kept(c.Auth, c.withheld)
	if c.Boxed || len(kept) == 0 {
		return ""
	}
	runs, _ := os.ReadDir(filepath.Join(c.output, "runs"))
	for _, run := range runs {
		number, mine := strings.CutPrefix(run.Name(), util.Str(c.Cell["id"])+"-r")
		if _, err := strconv.Atoi(number); !isReporter(c.Cell) && (!mine || err != nil) {
			continue
		}
		folder := filepath.Join(c.output, "runs", run.Name())
		text, _ := ownSettings(filepath.Join(folder, "state.json"))
		if text == "" || strings.Contains(text, `"kept_from_agent"`) {
			continue
		}
		v, _ := newScope().decode([]byte(text))
		paid := util.Contains([]string{"done", "error", "interrupted", "running"}, util.S(util.Get(util.MapOr(v), "stages", "execute", "status")))
		if isReporter(c.Cell) {
			paid = util.Get(util.MapOr(v), "extract", "harness") == util.S(c.Cell["harness"])
		}
		had := util.Strings(util.ReadMap(filepath.Join(folder, "environment.json"))["caller_env_names"])
		if at := slices.IndexFunc(kept, func(name string) bool { return util.Contains(had, name) }); paid && at >= 0 {
			name, who := kept[at], "the sign-in that auth "+c.Auth.Base().Profile+" names"
			way := name
			if strings.HasSuffix(name, "_BASE_URL") { // of a gateway that signs in: what says so stands first
				way = kept[0]
			}
			cure := "go on with that one, start a new output folder and " + plugin.PayWith(c.Auth, way)
			if a, ok := c.Auth.(*CodexChatGPT); ok && isSet(c.Env, codexKey, codexToken) == "" {
				who, cure = "the ChatGPT account in "+filepath.Dir(a.SignInSource()), "go on with the key, start a new output folder and "+payWith(name)
			}
			return PayerChanges + who + " pays. Earlier calls of this trial (" + run.Name() + ") got " + name + " from your shell. To " + cure
		}
	}
	return ""
}

// loginAt is the command that signs in to the account in this folder.
func loginAt(home string) string {
	if home == util.OwnCodexHome() {
		return "codex login"
	}
	return "CODEX_HOME=" + shellWord(home) + " codex login"
}

func shellWord(s string) string {
	if plainShellWord.MatchString(s) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

var plainShellWord = regexp.MustCompile(`^[A-Za-z0-9_@%+=:,./-]+$`)

// withheldKey is the caller's key or token that this agent does not get, "" when
// there is none, or the trial gives one of its own or takes it away.
func withheldKey(env map[string]string, unset []string) string {
	if isSet(env, codexKey, codexToken) != "" {
		return ""
	}
	for _, name := range []string{codexKey, codexToken} {
		if os.Getenv(name) != "" && !util.Dropped(name, unset) {
			return name
		}
	}
	return ""
}

func payWith(name string) string {
	if name == codexToken {
		return `use the token: auth = "token", and [auth.token] with type = "env" and env = { CODEX_ACCESS_TOKEN = "${CODEX_ACCESS_TOKEN}" }`
	}
	return `use the key: auth = "key", and [auth.key] with type = "openai-api" and env = { OPENAI_API_KEY = "${CODEX_API_KEY}" }`
}

func (a *CodexChatGPT) Prepare(ctx *plugin.Ctx) error {
	if ctx.State != nil { // on record, for payerChanges
		ctx.State["kept_from_agent"] = anyList(plugin.WithheldFrom(ctx, ctx.Env))
	}
	src := a.SignInSource()
	if _, err := os.Stat(src); err != nil || ctx.ConfigDir == "" {
		return nil
	}
	if err := os.MkdirAll(ctx.ConfigDir, 0o755); err != nil {
		return err
	}
	util.NoteOriginal(src)
	if st, err := os.Stat(ctx.ConfigDir); err != nil || util.OriginalFolder(st) {
		return err // the person's own folder: there is nothing to copy, and nothing to clean
	}
	target := filepath.Join(ctx.ConfigDir, "auth.json")
	if err := util.CopySignIn(src, target); err != nil {
		return err
	}
	if runnerBackend(ctx) == "container" && geteuid() == 0 {
		info, err := os.Stat(ctx.ConfigDir)
		if err != nil {
			return err
		}
		if st, ok := info.Sys().(*syscall.Stat_t); ok {
			return chown(target, int(st.Uid), int(st.Gid))
		}
	}
	return nil
}

// Cleanup removes the copy. Whatever the agent put in place of ajx's folder or
// file: never the person's own sign-in.
func (a *CodexChatGPT) Cleanup(ctx *plugin.Ctx) error {
	util.NoteOriginal(a.SignInSource())
	if ctx.ConfigDir == "" {
		return nil
	}
	copied := filepath.Join(ctx.ConfigDir, "auth.json")
	if _, err := os.Stat(copied); err != nil {
		return nil
	}
	folder, err := os.Stat(ctx.ConfigDir)
	if err != nil {
		return err
	}
	entry, err := os.Lstat(copied)
	if err != nil {
		return err
	}
	if util.OriginalFolder(folder) || util.OriginalsLastName(entry) {
		return nil
	}
	return os.Remove(copied)
}

func (a *CodexChatGPT) Problems(env map[string]string) []string {
	src, out := a.SignInSource(), a.Missing(util.MergeEnv(util.Environ(), a.Env()))
	if _, err := os.Stat(src); err != nil && len(plugin.EnvRefs(src)) == 0 { // a variable without a value: plugin.Problems says it
		out = append(out, fmt.Sprintf("no codex login found at %s (run `codex login`)", src))
	}
	return out
}

// geteuid and chown are replaced in tests.
var geteuid, chown = os.Geteuid, os.Chown

// runnerBackend is the execution environment's backend ("container",
// "local"...) when the runner owns one; "" for legacy runners.
func runnerBackend(ctx *plugin.Ctx) string {
	if b, ok := ctx.Runner.(interface{ Backend() string }); ok {
		return b.Backend()
	}
	if _, managed := ctx.Runner.(plugin.ManagedRunner); managed {
		return util.S(ctx.EnvironmentProfile["backend"])
	}
	return ""
}

// OpenAIAPI is an OpenAI API key in OPENAI_API_KEY. Codex reads that variable
// itself only before 0.35.0, and CODEX_API_KEY from 0.44.0; its address comes
// from OPENAI_BASE_URL only before 0.119.0, and from openai_base_url since. So
// ajx hands both over in both ways, and never the key without its address: a
// gateway's key is not for OpenAI.
type OpenAIAPI struct {
	*simpleAuth
	// What spec.AuthFor knows of the trial.
	Trial     []map[string]string // the cell's env, then [env]
	Codex     bool                // the built-in agent, not a command of the trial's own
	KeepsBack string              // the program in runner.prefix that may not pass the key on, though the address on the command line gets there
	OwnFolder bool                // the cell runs in the person's own Codex folder
	Unsure    string              // an address is named where ajx cannot follow it
	CellArgs  []string            // the options that only the worker gets, not the call that resumes its session
}

const openaiKey, openaiBase, codexKey = "OPENAI_API_KEY", "OPENAI_BASE_URL", "CODEX_API_KEY"

var openaiAddress = regexp.MustCompile(`^(?i:https://api\.openai\.com)(:443)?(/.*)?$`)

// choosesProvider: an option of Codex that says where its calls go. A resumed
// session keeps the provider's name at most (from 0.129.0), never its address.
var choosesProvider = regexp.MustCompile(`^(--(profile|oss|local-provider)(=|$)|-p|(-c=?|--config=)?[\s\v\x{85}\p{Z}]*(profile|openai_base_url|model_provider|(profiles|model_providers)[\s\v\x{85}\p{Z}]*(\.[^=]*)?)[\s\v\x{85}\p{Z}]*=)`)

// lostProvider is why a key may not go to the call that resumes the session:
// only the worker gets these options, and one says where Codex sends its calls.
func lostProvider(args []string, ownFolder bool, profile, typ string) string {
	if !slices.ContainsFunc(args, func(arg string) bool {
		return choosesProvider.MatchString(arg) || ownFolder && arg == "--ignore-user-config"
	}) {
		return ""
	}
	return "the cell's own options choose where Codex sends its calls, and the call in which the agent tells how the work went does not get " +
		"them: the key of auth " + profile + " could go to another address. Move them to args = [...] in [auth." + profile + `] (type = "` + typ + `")`
}

// KeyWithoutProvider is lostProvider for the other auth types: Codex takes a
// CODEX_API_KEY of the trial or the caller before any other sign-in.
func KeyWithoutProvider(cell M, auth plugin.Auth, env map[string]string, drop []string) string {
	key, named := env[codexKey]
	if !named && !util.Dropped(codexKey, drop) {
		key = os.Getenv(codexKey)
	}
	if _, own := auth.(*OpenAIAPI); own || auth == nil || strings.TrimSpace(key) == "" { // route says it for openai-api
		return ""
	}
	return lostProvider(append(util.Strings(cell["args"]), util.Strings(cell["permission_args"])...),
		util.S(cell["config"]) == "user" && !util.Truthy(cell["agent_configuration"]), auth.Base().Profile, auth.Name())
}

var plainAddress = regexp.MustCompile(`^(?i:https?)://[!#-;=A-Z\[\]_a-z~]+$`) // no user, query or quote

// value is a variable as the agent gets it. What the trial sets counts, also
// beside an unset of the name, which takes away the caller's own only. env is
// the agent's environment as far as it is known. named: the trial names it.
func (a *OpenAIAPI) value(name string, env map[string]string, drop []string) (value string, named bool) {
	for _, env := range append([]map[string]string{env, a.Env()}, a.Trial...) {
		if v, ok := env[name]; ok {
			return strings.TrimSpace(v), true
		}
	}
	if util.Dropped(name, drop) {
		return "", false
	}
	return strings.TrimSpace(os.Getenv(name)), false
}

// route is the key and its address, or why Codex gets neither.
func (a *OpenAIAPI) route(env map[string]string, drop []string) (key, base, why string) {
	key, _ = a.value(openaiKey, env, drop)
	base, named := a.value(openaiBase, env, drop)
	_, own := a.own(env)
	switch {
	case named && base == "":
		why = openaiBase + " is named but empty, so ajx does not know where the key may go: write the address, " + openaiItself
	case a.Unsure != "":
		why = a.Unsure
	case a.Codex && lostProvider(a.CellArgs, a.OwnFolder, a.Profile, a.Name()) != "":
		why = lostProvider(a.CellArgs, a.OwnFolder, a.Profile, a.Name())
	case base != "" && !plainAddress.MatchString(base):
		why = openaiBase + " is not a plain http address: write http:// or https://, a host and a path. It stands on Codex's command line, so it may hold no user, password or query. For a gateway that asks for one use the auth type codex-provider, with the secret in a variable that its env_key or env_http_headers names"
	case base != "" && a.Codex && !openaiAddress.MatchString(base) && (a.OwnFolder || a.KeepsBack != ""):
		why = openaiBase + " is not OpenAI's own address, and "
		if a.OwnFolder {
			why += `with config = "user" a Codex before 0.44.0 would send the sign-in saved in your Codex folder there: write config = "clean" in the cell`
		} else {
			why += a.KeepsBack + " in runner.prefix may not pass the key on, so Codex could send a sign-in of that side there: set key and address up on that side and use the auth type inherit"
		}
		if !named {
			why += `, or write unset = ["` + openaiBase + `"] in [auth.` + a.Profile + "]"
		}
	case a.Codex && util.Dropped(codexKey, drop) && !own:
		found := drop[slices.IndexFunc(drop, func(name string) bool { return util.Dropped(codexKey, []string{name}) })]
		why = "`unset` takes CODEX_API_KEY away, the name by which Codex reads the key: take " + found + " out of `unset`. The key of this profile stands in place of the caller's CODEX_API_KEY anyway"
	}
	return key, base, why
}

// own is a CODEX_API_KEY that the profile itself names, and whether it does.
func (a *OpenAIAPI) own(env map[string]string) (string, bool) {
	own, named := a.Env()[codexKey]
	if v, ok := env[codexKey]; ok && named {
		own = v
	}
	return strings.TrimSpace(own), named
}

// MissingKey is why Codex may not start without a key: it would take another
// sign-in to the address of this one. "" for none.
func (a *OpenAIAPI) MissingKey(env map[string]string, drop []string) string {
	name := codexKey
	key, own := a.own(env)
	if !own {
		name = openaiKey
		key, _ = a.value(openaiKey, env, drop)
	}
	if !a.Codex || key != "" {
		return ""
	}
	var empty []string
	for _, ref := range plugin.EnvRefs(util.S(util.MapOr(a.Conf["env"])[name])) {
		if strings.TrimSpace(os.Getenv(ref)) == "" {
			empty = append(empty, ref)
		}
	}
	cure := "set " + util.OrStr(strings.Join(empty, ", "), name)
	if own && len(empty) == 0 {
		cure = "take the empty CODEX_API_KEY out of its env"
	} else if len(empty) == 0 && strings.TrimSpace(os.Getenv(name)) != "" {
		cure = "the trial leaves " + name + " empty or takes it away. Write " + name + ` = "${` + name + `}" in the env of [auth.` + a.Profile + "]"
	}
	return "auth " + a.Profile + " has no key, and Codex could use another sign-in: " + cure
}

const openaiItself = "or https://api.openai.com/v1 for OpenAI itself"

// Refusal is what the trial has to change before any call of this profile; ""
// for nothing. A missing key is no part of it.
func (a *OpenAIAPI) Refusal() string {
	if !a.Codex {
		return ""
	}
	_, _, why := a.route(nil, a.Unset())
	return why
}

// ForAgent gives Codex the key and the address under the names that it reads.
func (a *OpenAIAPI) ForAgent(env map[string]string, drop []string) map[string]string {
	key, base, why := a.route(env, drop)
	own, named := a.own(env)
	if named { // also as OPENAI_API_KEY: a Codex before 0.35.0 reads only that, and the caller's own is not for this address
		key = own
		if !a.Codex {
			return nil
		}
	}
	if why != "" || key == "" || base != "" && !a.Codex { // ajx cannot tell a command of the trial's own the address
		return nil
	}
	out := map[string]string{openaiKey: key, codexKey: key}
	if base != "" {
		out[openaiBase] = base
	}
	return out
}

func (a *OpenAIAPI) baseArgs(ctx *plugin.Ctx) ([]string, error) {
	_, base, why := a.route(ctx.Env, ctx.UnsetEnv)
	if why == "" {
		why = a.MissingKey(ctx.Env, ctx.UnsetEnv)
	}
	if why != "" {
		return nil, errors.New(why)
	}
	if folder, err := a.folderAddress(ctx); err != nil || base == "" || folder != "" {
		return nil, err
	}
	return []string{"-c", `openai_base_url="` + base + `"`}, nil
}

// folderAddress is the address when it goes into the worker's own Codex folder,
// not onto its command line: behind a prefix, in a docker runner or with a
// runner plugin the command line always gets there, but CODEX_HOME and the key
// may not. Then Codex would send the sign-in of that side to this address.
// OpenAI's own is written there too: a login shell on the way can bring another
// address or key.
func (a *OpenAIAPI) folderAddress(ctx *plugin.Ctx) (string, error) {
	_, base, _ := a.route(ctx.Env, ctx.UnsetEnv)
	_, local := ctx.Runner.(*LocalRunner)
	_, managed := ctx.Runner.(plugin.ManagedRunner)
	if ctx.Runner == nil || local || managed || !a.Codex || a.OwnFolder {
		return "", nil
	}
	if util.Contains(append(cellList(ctx, "args"), permissionArgs(ctx, "")...), "--ignore-user-config") {
		if base != "" && !openaiAddress.MatchString(base) {
			return "", errors.New("the cell gives Codex --ignore-user-config, and behind this runner ajx tells it OPENAI_BASE_URL in that file: take it out")
		}
		return "", nil
	}
	return util.OrStr(base, "https://api.openai.com/v1"), nil
}

// FolderNames is the variable that Codex needs beside its folder then, for
// doctor's word about a prefix that drops some.
func (a *OpenAIAPI) FolderNames(ctx *plugin.Ctx) []string {
	if base, err := a.folderAddress(ctx); err != nil || base == "" { // the launch says an error
		return nil
	}
	return []string{"AJX_OPENAI_API_KEY"}
}

// putProviderInFolder: while Codex runs, its own folder says where the key goes
// (folderAddress), and under which name it finds that key: one of ajx's own,
// which no shell profile on the way sets. takeOut ends that.
func putProviderInFolder(ctx *plugin.Ctx) (key map[string]string, takeOut func(), err error) {
	base := ""
	if a, ok := ctx.Auth.(*OpenAIAPI); ok {
		if base, err = a.folderAddress(ctx); err != nil {
			return nil, nil, err
		}
		key = map[string]string{"AJX_OPENAI_API_KEY": a.ForAgent(ctx.Env, ctx.UnsetEnv)[codexKey]}
	}
	if base == "" {
		return nil, func() {}, nil
	}
	file := filepath.Join(ctx.ConfigDir, "config.toml")
	line := "model_provider = \"ajx\"\n" +
		`model_providers.ajx = { name = "OpenAI", base_url = "` + base + `", env_key = "AJX_OPENAI_API_KEY", wire_api = "responses" }` + "\n"
	put := func(first string) error {
		if at, err := os.Lstat(ctx.ConfigDir); err != nil || !at.IsDir() {
			return errors.New("a link stands in place of the agent's Codex folder")
		}
		old := ""
		if at, err := os.Lstat(file); err == nil && at.Mode().IsRegular() {
			data, err := os.ReadFile(file)
			if err != nil && !errors.Is(err, os.ErrPermission) { // else a container's own user wrote it
				return err
			}
			old = string(data)
		}
		text := first + strings.TrimPrefix(old, line)
		if text == "" {
			if old != "" {
				return os.Remove(file)
			}
			return nil
		}
		out, err := os.CreateTemp(ctx.ConfigDir, "ajx-")
		if err != nil {
			return err
		}
		_, err = out.WriteString(text)
		if err := errors.Join(err, out.Close()); err != nil {
			return err
		}
		return os.Rename(out.Name(), file)
	}
	return key, func() { _ = put("") }, put(line) // the address is no secret
}

// Unrecorded is the caller's own address: it stays out of the records.
func (a *OpenAIAPI) Unrecorded() []string { return []string{strings.TrimSpace(os.Getenv(openaiBase))} }

// CodexProvider is Azure OpenAI, Ollama, OpenRouter, or any
// [model_providers.X] Codex supports:
//
//	[auth.azure]
//	type = "codex-provider"
//	provider = "azure"                       # passed as -c model_provider=azure
//	config = ['model_providers.azure.base_url="https://..."', 'model_providers.azure.env_key="AZURE_OPENAI_API_KEY"']
//	env = { AZURE_OPENAI_API_KEY = "${AZURE_OPENAI_API_KEY}" }
type CodexProvider struct{ *plugin.AuthBase }

func (a *CodexProvider) ExtraArgs() []string {
	var args []string
	if util.Truthy(a.Conf["provider"]) {
		args = append(args, "-c", "model_provider="+util.Str(a.Conf["provider"]))
	}
	for _, c := range util.Strings(a.Conf["config"]) {
		args = append(args, "-c", c)
	}
	return append(args, a.AuthBase.ExtraArgs()...)
}

func registerCodex() {
	plugin.RegisterHarness("codex", "builtin", newCodex)
	plugin.RegisterAuth("codex-chatgpt", "builtin", func(conf M) plugin.Auth {
		b := plugin.NewAuthBase(conf)
		b.Harnesses = []string{"codex"}
		b.Description = "ChatGPT sign-in (auth.json in codex_home, else in $CODEX_HOME or ~/.codex); copied into an isolated CODEX_HOME for clean runs"
		b.ModelEnv = []string{"CODEX_HOME"}
		b.StagesSignIn = true
		return &CodexChatGPT{AuthBase: b}
	})
	plugin.RegisterAuth("openai-api", "builtin", func(conf M) plugin.Auth {
		a := &OpenAIAPI{simpleAuth: newSimpleAuth(conf, true)}
		a.Harnesses = []string{"codex"}
		a.Description = "OpenAI API key (OPENAI_API_KEY, which Codex gets as CODEX_API_KEY too); optional OPENAI_BASE_URL"
		a.RequiredEnv = []string{"OPENAI_API_KEY"}
		a.ModelEnv = []string{"OPENAI_*", "CODEX_API_KEY"}
		return a
	})
	plugin.RegisterAuth("codex-provider", "builtin", func(conf M) plugin.Auth {
		b := plugin.NewAuthBase(conf)
		b.Harnesses = []string{"codex"}
		b.Description = "custom/Azure/OSS model provider via `-c model_provider=...` overrides"
		return &CodexProvider{AuthBase: b}
	})
}
