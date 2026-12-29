package plugin

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/royosherove/ajx/internal/util"
)

// Payers is the order in which each agent takes its credentials, the first one
// first, by the public docs of each. A list is one way to sign in. Names with a
// "|" between them stand side by side. "login" is the one that the agent saved
// itself. skills/ajx/lib/ajx/payers.py has the same table, and
// skills/ajx/tests/fixtures/payers.json holds both to it.
var Payers = map[string][][]string{
	"claude-code": {
		{"CLAUDE_CODE_USE_BEDROCK", "CLAUDE_CODE_USE_VERTEX|CLAUDE_CODE_USE_FOUNDRY|CLAUDE_CODE_USE_MANTLE|CLAUDE_CODE_USE_ANTHROPIC_AWS|CLAUDE_CODE_USE_ANTHROPIC_GOOGLE_CLOUD",
			"ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_API_KEY", "CLAUDE_CODE_OAUTH_TOKEN|ANTHROPIC_PROFILE|ANTHROPIC_FEDERATION_RULE_ID"},
		{"CLAUDE_CODE_SKIP_BEDROCK_AUTH", "AWS_BEARER_TOKEN_BEDROCK", "AWS_PROFILE", "AWS_ACCESS_KEY_ID", "AWS_WEB_IDENTITY_TOKEN_FILE",
			"AWS_CONTAINER_CREDENTIALS_FULL_URI|AWS_CONTAINER_CREDENTIALS_RELATIVE_URI"},
		{"CLAUDE_CODE_SKIP_BEDROCK_AUTH", "AWS_BEARER_TOKEN_BEDROCK", "AWS_CONFIG_FILE|AWS_SHARED_CREDENTIALS_FILE"},
		{"CLAUDE_CODE_SKIP_VERTEX_AUTH", "GOOGLE_APPLICATION_CREDENTIALS"},
		{"ANTHROPIC_FOUNDRY_AUTH_TOKEN", "ANTHROPIC_FOUNDRY_API_KEY", "CLAUDE_CODE_SKIP_FOUNDRY_AUTH", "AZURE_CLIENT_ID"},
	},
	"codex":        {{"CODEX_API_KEY", "CODEX_ACCESS_TOKEN"}}, // before a saved sign-in: CodexChatGPT.Withhold
	"copilot-cli":  {{"COPILOT_GITHUB_TOKEN", "GH_TOKEN", "GITHUB_TOKEN", "login"}},
	"cursor-agent": {{"CURSOR_API_KEY", "login"}},
	"gemini-cli": {{"GOOGLE_GENAI_USE_GCA", "GOOGLE_GENAI_USE_VERTEXAI", "GEMINI_API_KEY"},
		{"GOOGLE_API_KEY", "GOOGLE_APPLICATION_CREDENTIALS"}},
	"kiro-cli": {{"login", "KIRO_API_KEY"}},
}

// PayerOf is the credential that a sign-in type itself names, or the first of
// those that it is for.
var PayerOf = map[string]string{
	"anthropic-api": "ANTHROPIC_AUTH_TOKEN", "claude-subscription": "CLAUDE_CODE_OAUTH_TOKEN", "claude-bedrock": "CLAUDE_CODE_USE_BEDROCK", "claude-vertex": "CLAUDE_CODE_USE_VERTEX",
	"claude-foundry": "CLAUDE_CODE_USE_FOUNDRY", "gemini-api": "GEMINI_API_KEY", "gemini-vertex": "GOOGLE_GENAI_USE_VERTEXAI",
	"kiro-login": "login", "cursor-login": "login", "github-login": "login",
}

var programs = map[string]string{"claude": "claude-code", "codex": "codex", "copilot": "copilot-cli", "cursor-agent": "cursor-agent", "gemini": "gemini-cli", "kiro-cli": "kiro-cli"}

// AgentOf is the known agent that this sign-in is for: also when a command of
// the trial's own ([adapters.*]) starts it. "" for none.
func AgentOf(auth Auth) string {
	b := auth.Base()
	if len(Payers[b.Harness]) > 0 {
		return b.Harness
	}
	for i, word := range b.Execute {
		if agent := programs[filepath.Base(word)]; agent != "" && (i == 0 || !strings.HasPrefix(b.Execute[i-1], "-")) {
			return agent
		}
	}
	if len(b.Harnesses) > 0 && len(Payers[b.Harnesses[0]]) > 0 {
		return b.Harnesses[0]
	}
	return ""
}

// halves go with the variable that Payers has: only together are they a sign-in.
var halves = map[string]string{"AWS_SECRET_ACCESS_KEY": "AWS_ACCESS_KEY_ID", "AWS_SESSION_TOKEN": "AWS_ACCESS_KEY_ID",
	"AZURE_CLIENT_SECRET": "AZURE_CLIENT_ID", "AZURE_TENANT_ID": "AZURE_CLIENT_ID"}

// SignsIn: the agent takes this variable as a credential, and it is not the one
// that the sign-in type needs. Named in the [auth.*] table, it can pay.
func SignsIn(auth Auth, name string) bool {
	name = util.OrStr(halves[name], name)
	return !util.Contains(auth.Base().RequiredEnv, name) && slices.ContainsFunc(Payers[AgentOf(auth)], func(order []string) bool {
		return slices.Contains(strings.Split(strings.Join(order, "|"), "|"), name)
	})
}

// isOn: "0" and its like switch a variable such as CLAUDE_CODE_USE_BEDROCK off.
func isOn(value string) bool {
	return !util.Contains([]string{"", "0", "false", "no", "off"}, strings.ToLower(strings.TrimSpace(value)))
}

// ShellPayer is the variable of the shell with which an agent whose sign-in names none pays, "" for none or for a sign-in that names one.
func ShellPayer(auth Auth) string {
	orders := Payers[AgentOf(auth)]
	if auth.Name() != "inherit" || len(orders) == 0 {
		return ""
	}
	env := auth.Env()
	for _, name := range strings.Split(strings.Join(orders[0], "|"), "|") {
		if name == "login" || strings.TrimSpace(env[name]) != "" { // ajx cannot see whether a login is saved
			return ""
		}
		if _, given := env[name]; !given && isOn(os.Getenv(name)) && !util.Dropped(name, auth.Unset()) {
			return name
		}
	}
	return ""
}

// AskAWS is argv for a question to aws about Claude Code on Bedrock: its SDK
// takes AWS_PROFILE before the keys beside it, aws only a --profile.
func AskAWS(argv []string, env map[string]string) []string {
	if filepath.Base(argv[0]) != "aws" || env["CLAUDE_CODE_USE_BEDROCK"] == "" || env["AWS_PROFILE"] == "" || env["AWS_ACCESS_KEY_ID"] == "" ||
		slices.ContainsFunc(argv, func(word string) bool { return strings.HasPrefix(word, "--profile") }) {
		return argv
	}
	return append(slices.Clone(argv), "--profile", env["AWS_PROFILE"])
}

// GivenBeforeLogin are the credentials that the trial itself gives the agent,
// wherever it does, beside a type that means the saved login (one order each).
func GivenBeforeLogin(auth Auth, env map[string]string) []string {
	if PayerOf[auth.Name()] != "login" {
		return nil
	}
	return slices.DeleteFunc(slices.Clone(Payers[AgentOf(auth)][0]), func(name string) bool {
		return strings.TrimSpace(env[name]) == "" && (os.Getenv(name) == "" || !util.Contains(util.Strings(auth.Base().Conf["required_env"]), name))
	})
}

// outranked are the variables of the caller's shell with which the agent would
// use another credential than the one that the trial names in its sign-in: by a
// type that the trial chose, in its env or its required_env, or as the variable
// that the type needs. Who names none goes on with what the shell has. env is
// what the trial gives this call.
func outranked(auth Auth, env map[string]string) (out []string) {
	b := auth.Base()
	named, typed := util.Strings(b.Conf["required_env"]), ""
	if b.Named {
		typed = PayerOf[auth.Name()]
	}
	own := util.Map(b.Conf["env"])
	for _, name := range append(util.SortedKeys(own), b.RequiredEnv...) {
		if strings.TrimSpace(env[name]) != "" {
			named = append(named, name)
		}
	}
	if given := GivenBeforeLogin(auth, env); typed != "" && len(given) > 0 { // the login is not what pays
		named, typed = append(named, given...), ""
	}
	for _, order := range Payers[AgentOf(auth)] {
		for _, by := range [][]string{{typed}, named} {
			at := slices.IndexFunc(order, func(rank string) bool {
				return slices.ContainsFunc(strings.Split(rank, "|"), func(name string) bool { return util.Contains(by, name) })
			})
			for _, name := range strings.Split(strings.Join(order[:at+1], "|"), "|") {
				if name != "" && name != "login" && !util.Contains(append(by, named...), name) && !util.Contains(out, name) {
					out = append(out, name)
				}
			}
		}
	}
	// A gateway that signs in for the caller: its address goes with it.
	for _, cloud := range []string{"BEDROCK", "VERTEX", "FOUNDRY"} {
		if skip := "CLAUDE_CODE_SKIP_" + cloud + "_AUTH"; util.Contains(out, skip) && isOn(os.Getenv(skip)) && (cloud != "FOUNDRY" || env["ANTHROPIC_FOUNDRY_RESOURCE"] != "") {
			out = append(out, "ANTHROPIC_"+cloud+"_BASE_URL")
		}
	}
	// A folder of its own is how Claude Code keeps two accounts apart. Without a login there it can be for settings alone.
	if folder := env["CLAUDE_CONFIG_DIR"]; auth.Name() == "claude-subscription" && own["CLAUDE_CONFIG_DIR"] != nil && folder != "" {
		if _, err := os.Stat(filepath.Join(folder, ".credentials.json")); err == nil && env["CLAUDE_CODE_OAUTH_TOKEN"] == "" {
			out = append(out, "CLAUDE_CODE_OAUTH_TOKEN")
		}
	}
	return out
}

// NamedButMissing is why no call with this sign-in may start: its table names a variable that has no value here, whatever it is for,
// so a call or a command could act with another account, address or setting. "" for none. env is what the trial gives.
func NamedButMissing(auth Auth, env map[string]string) string {
	if auth == nil {
		return ""
	}
	b, out := auth.Base(), []string{}
	var missing, named []string
	ask := func(name string, refs []string) {
		for _, ref := range refs {
			if strings.TrimSpace(os.Getenv(ref)) == "" {
				missing, named = append(missing, ref), append(named, name)
			}
		}
	}
	say := func(place string) {
		if len(missing) > 0 {
			what := strings.Join(util.Uniq(missing), ", ")
			out = append(out, fmt.Sprintf("auth %s has no value for %s, so its calls could use another account, address or setting: set %s, or take %s out of %s",
				b.Profile, what, what, strings.Join(util.Uniq(named), ", "), place))
		}
		missing, named = nil, nil
	}
	own := util.Map(b.Conf["env"])
	for _, name := range util.SortedKeys(own) {
		if !mayBeMissing(auth, env, name) {
			ask(name, EnvRefs(util.S(own[name])))
		}
	}
	for _, arg := range util.List(b.Conf["args"]) {
		ask("args", EnvRefs(util.S(arg)))
	}
	if auth.Name() != "codex-chatgpt" { // as written: it has no effect
		ask("codex_home", EnvRefs(util.S(b.Conf["codex_home"])))
	} else if b.AccountIn == "" {
		ask("codex_home", EnvRefs(b.Account))
	}
	for _, name := range util.Strings(b.Conf["required_env"]) {
		value := env[name]
		if name == "CODEX_HOME" && auth.Name() == "codex-chatgpt" { // not env: a call has its own there
			value = b.Account
		}
		if len(EnvRefs(util.S(own[name]))) == 0 && !b.elsewhere(name) && strings.TrimSpace(value) == "" && !mayBeMissing(auth, env, name) {
			if ask(name, []string{name}); own[name] != nil && !util.Contains(missing, name) { // the table blanks what the shell has
				missing, named = append(missing, name), append(named, name)
			}
		}
	}
	say("[auth." + b.Profile + "]")
	if b.AccountIn != "" {
		ask("CODEX_HOME", EnvRefs(b.Account))
		say(b.AccountIn)
	}
	return strings.Join(out, "; ")
}

// paysOnly are keys that nothing but the agent signs in with: without one, a check or a cleanup acts in no other account.
var paysOnly = map[string]string{"ANTHROPIC_API_KEY": "claude-code", "ANTHROPIC_AUTH_TOKEN": "claude-code", "CLAUDE_CODE_OAUTH_TOKEN": "claude-code",
	"CODEX_API_KEY": "codex", "CODEX_ACCESS_TOKEN": "codex", "OPENAI_API_KEY": "codex", "COPILOT_GITHUB_TOKEN": "copilot-cli",
	"CURSOR_API_KEY": "cursor-agent", "GEMINI_API_KEY": "gemini-cli", "KIRO_API_KEY": "kiro-cli"}

// AgentKey: nothing but an agent signs in with it.
func AgentKey(name string) bool { return paysOnly[name] != "" }

// AgentKeys are all of them.
func AgentKeys() []string { return slices.Sorted(maps.Keys(paysOnly)) }

// TableNames are the variables of the shell that a sign-in table names for the checks and the cleanup.
func TableNames(auth Auth) (names []string) {
	if auth == nil {
		return nil
	}
	conf := auth.Base().Conf
	own, agent := util.Map(conf["env"]), AgentOf(auth)
	for _, name := range append(util.SortedKeys(own), util.Strings(conf["required_env"])...) {
		if value, given := own[name]; given && (agent == "" || paysOnly[name] != agent) {
			names = append(names, EnvRefs(util.S(value))...)
		} else if agent == "" || paysOnly[name] != agent {
			names = append(names, name)
		}
	}
	return names
}

// PaysWith are the variables of the shell from which a sign-in takes the key of its own agent. TableNames leaves them out: only
// missing, they hold nothing.
func PaysWith(auth Auth) (names []string) {
	if auth == nil {
		return nil
	}
	own := util.Map(auth.Base().Conf["env"])
	for _, name := range slices.Concat(util.SortedKeys(own), util.Strings(auth.Base().Conf["required_env"]), auth.Base().RequiredEnv) {
		if value, given := own[name]; AgentKey(name) && given {
			names = append(names, EnvRefs(util.S(value))...)
		} else if AgentKey(name) {
			names = append(names, name)
		}
	}
	return names
}

// AgentsOwn are the variables of the shell that the sign-in tables hand to an agent: all of codex_home (home), or of its own key (keys). Not
// one in a longer text or in args: a stage or a database can stand there.
func AgentsOwn(spec map[string]any) (home, keys []string) {
	whole := func(text any) []string {
		if refs := EnvRefs(util.S(text)); len(refs) == 1 && text == "${"+refs[0]+"}" {
			return refs
		}
		return nil
	}
	for _, table := range util.MapOr(spec["auth"]) {
		conf := util.MapOr(table)
		home = append(home, whole(conf["codex_home"])...)
		for name, value := range util.MapOr(conf["env"]) {
			if AgentKey(name) {
				keys = append(keys, whole(value)...)
			}
		}
	}
	return home, keys
}

// CommandsMiss are the variables without a value that the checks and the cleanup would get by this sign-in. args and codex_home
// reach the agent alone, and paysOnly pays it alone.
func CommandsMiss(auth Auth, env map[string]string) (missing []string) {
	if auth == nil {
		return nil
	}
	b, own := auth.Base(), util.Map(auth.Base().Conf["env"])
	for _, name := range append(util.SortedKeys(own), util.Strings(b.Conf["required_env"])...) {
		refs := EnvRefs(util.S(own[name]))
		if _, given := own[name]; !given && !b.elsewhere(name) && strings.TrimSpace(env[name]) == "" {
			refs = []string{name}
		}
		if agent := AgentOf(auth); agent != "" && paysOnly[name] == agent || mayBeMissing(auth, env, name) {
			continue
		}
		for _, ref := range refs {
			if strings.TrimSpace(os.Getenv(ref)) == "" {
				missing = append(missing, ref)
			}
		}
	}
	slices.Sort(missing)
	return util.Uniq(missing)
}

// mayBeMissing are the only names that a sign-in can go without: a lasting AWS key has no session token, codex_home counts before
// CODEX_HOME, and of two credentials of one agent the one that it takes first, when the table gives the next one too. The other way
// round the agent would not use the missing one: it is there for the task.
func mayBeMissing(auth Auth, env map[string]string, name string) bool {
	b := auth.Base()
	own, required := util.Map(b.Conf["env"]), util.Strings(b.Conf["required_env"])
	given := func(name string) bool {
		value, here := own[name]
		if !here && util.Contains(required, name) {
			if of, blanked := env[name]; blanked || util.Dropped(name, auth.Unset()) { // by [env], the cell or unset
				value = of
			} else {
				value = os.Getenv(name)
			}
		}
		return !isSwitch(name) && value != nil && strings.TrimSpace(Resolve(value)) != ""
	}
	if name == "AWS_SESSION_TOKEN" || name == "CODEX_HOME" && b.Account != "" && b.AccountIn == "" {
		return true
	}
	return !isSwitch(name) && slices.ContainsFunc(Payers[AgentOf(auth)], func(order []string) bool {
		at := slices.IndexFunc(order, func(rank string) bool { return slices.Contains(strings.Split(rank, "|"), name) })
		return at >= 0 && slices.ContainsFunc(strings.Split(strings.Join(order[at+1:], "|"), "|"), given) &&
			!slices.ContainsFunc(strings.Split(strings.Join(order[:at], "|"), "|"), given)
	})
}

func isSwitch(name string) bool {
	return strings.Contains(name, "_USE_") || strings.Contains(name, "_SKIP_")
}

func (a *AuthBase) elsewhere(name string) bool { return a.Elsewhere != nil && a.Elsewhere(name) }

// Problems are what auth asks itself and what NamedButMissing says: for each name of its table the same answer as a start gives.
func Problems(auth Auth, env map[string]string) []string {
	b := auth.Base()
	asked := func(problem string) bool { // by NamedButMissing
		for name, value := range util.Map(b.Conf["env"]) {
			for _, ref := range EnvRefs(util.S(value)) {
				if problem == emptyRef(name, ref) || problem == missingVar(name) && strings.TrimSpace(os.Getenv(ref)) == "" {
					return true
				}
			}
		}
		return slices.ContainsFunc(util.Strings(b.Conf["required_env"]), func(name string) bool { return problem == missingVar(name) })
	}
	out := slices.DeleteFunc(auth.Problems(nil), asked)
	if why := NamedButMissing(auth, env); why != "" {
		out = append(out, why)
	}
	return out
}

// OnlyThere are the names of required_env that this machine lacks and that the worker's container or other machine can have.
func OnlyThere(auth Auth, env map[string]string) []string {
	b := auth.Base()
	return slices.DeleteFunc(util.Uniq(util.Strings(b.Conf["required_env"])), func(name string) bool {
		return !b.elsewhere(name) || strings.TrimSpace(env[name]) != "" || strings.TrimSpace(os.Getenv(name)) != ""
	})
}

// Kept are those of names that the shell has and the sign-in keeps from the agent.
func Kept(auth Auth, names []string) (out []string) {
	for _, name := range names {
		if isOn(os.Getenv(name)) && !util.Dropped(name, auth.Unset()) {
			out = append(out, name)
		}
	}
	return out
}

// noteKept puts them on record for the call that ctx starts: an attempt of an
// older ajx has none (builtin: payerChanges).
func noteKept(ctx *Ctx, record M) {
	if ctx.Auth == nil || record == nil || ctx.EnvironmentProfile != nil {
		return
	}
	if kept := Kept(ctx.Auth, WithheldFrom(ctx, ctx.Env)); len(kept) > 0 {
		record["kept_from_agent"] = toAny(kept)
	}
}

// PayWith is how the trial names this credential of the shell, so that it pays.
func PayWith(auth Auth, name string) string {
	return "write " + name + ` = "${` + name + `}" in the env of [auth.` + auth.Base().Profile + `] (type = "` + auth.Name() + `")`
}
