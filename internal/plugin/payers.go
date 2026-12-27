package plugin

import (
	"fmt"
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

// signsInWith: without this switch the order that begins with this name is not the agent's, and its variables can be for the task.
var signsInWith = map[string]string{"CLAUDE_CODE_SKIP_BEDROCK_AUTH": "CLAUDE_CODE_USE_BEDROCK", "CLAUDE_CODE_SKIP_VERTEX_AUTH": "CLAUDE_CODE_USE_VERTEX",
	"ANTHROPIC_FOUNDRY_AUTH_TOKEN": "CLAUDE_CODE_USE_FOUNDRY", "GOOGLE_API_KEY": "GOOGLE_GENAI_USE_VERTEXAI"}

var otherHalf = map[string]string{"AWS_ACCESS_KEY_ID": "AWS_SECRET_ACCESS_KEY", "AZURE_CLIENT_ID": "AZURE_CLIENT_SECRET"} // no credential without it

// NamedButMissing is why no call with this sign-in may start: it names a variable that is missing or empty here, so the agent would go
// on with another account, address or setting. "" for none. env is what the trial gives. A credential is emptyCredential's to judge.
func NamedButMissing(auth Auth, env map[string]string) string {
	if auth == nil {
		return ""
	}
	b, out := auth.Base(), []string{}
	if why := emptyCredential(auth, env); why != "" {
		out = append(out, why)
	}
	judged := map[string]bool{"AWS_SESSION_TOKEN": true} // a lasting key has none, and without it no other sign-in counts
	for _, name := range strings.Split(strings.Join(slices.Concat(Payers[AgentOf(auth)]...), "|"), "|") {
		if !strings.Contains(name, "_USE_") && !strings.Contains(name, "_SKIP_") {
			judged[name], judged[otherHalf[name]] = true, true
		}
	}
	if AgentOf(auth) == "codex" && (auth.Name() == "codex-chatgpt" || auth.Name() == "openai-api" && b.Harness == "codex" || env["CODEX_API_KEY"] != "" || env["CODEX_ACCESS_TOKEN"] != "") {
		judged["OPENAI_API_KEY"] = true // it does not pay beside these, and openai-api asks for it itself
	}
	if b.Account != "" && b.AccountIn == "" {
		judged["CODEX_HOME"] = true // codex_home counts
	}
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
		if !judged[name] || strings.TrimSpace(Resolve(own[name])) != "" { // not env: a call has its own CODEX_HOME there
			ask(name, EnvRefs(util.S(own[name])))
		}
	}
	for _, arg := range util.List(b.Conf["args"]) {
		ask("args", EnvRefs(util.S(arg)))
	}
	if b.AccountIn == "" {
		ask("codex_home", EnvRefs(b.Account))
	}
	for _, name := range util.Strings(b.Conf["required_env"]) {
		value := env[name]
		if name == "CODEX_HOME" && auth.Name() == "codex-chatgpt" { // not env: a call has its own there
			value = b.Account
		}
		if _, given := own[name]; !given && !judged[name] && !b.elsewhere(name) && strings.TrimSpace(value) == "" {
			ask(name, []string{name})
		}
	}
	say("[auth." + b.Profile + "]")
	if b.AccountIn != "" {
		ask("CODEX_HOME", EnvRefs(b.Account))
		say(b.AccountIn)
	}
	return strings.Join(out, "; ")
}

func (a *AuthBase) elsewhere(name string) bool { return a.Elsewhere != nil && a.Elsewhere(name) }

// Problems are what auth says itself, else what NamedButMissing says: a type can have questions of its own alone.
func Problems(auth Auth, env map[string]string) []string {
	out := auth.Problems(nil)
	if why := NamedButMissing(auth, env); why != "" && len(out) == 0 {
		out = []string{why}
	}
	return out
}

// emptyCredential is why no call with this sign-in may start: its env or required_env names a credential that is empty here. "" for
// none, when env (what the trial gives) has another one for the same way to sign in, and for a type that means a saved login.
func emptyCredential(auth Auth, env map[string]string) string {
	if auth == nil || strings.HasSuffix(auth.Name(), "-login") || AgentOf(auth) == "codex" && !util.Contains([]string{"env", "inherit"}, auth.Name()) { // openai-api: MissingKey
		return ""
	}
	b, kind, ways := auth.Base(), auth.Name(), map[string][]string{} // by the switch: more than one order can be of one way
	required, own, taken := util.Strings(b.Conf["required_env"]), util.Map(b.Conf["env"]), append(outranked(auth, env), auth.Unset()...)
	value := func(name string, shell bool) string {
		if v := strings.TrimSpace(env[name]); v != "" || !shell {
			return v
		}
		return strings.TrimSpace(os.Getenv(name))
	}
	for _, order := range Payers[AgentOf(auth)] {
		ways[signsInWith[order[0]]] = append(ways[signsInWith[order[0]]], order...)
	}
	for _, by := range util.SortedKeys(ways) {
		if by != "" && !isOn(value(by, !util.Dropped(by, taken))) {
			continue
		}
		empty, set, given := []string{}, []string{}, false
		for _, name := range util.Uniq(strings.Split(strings.Join(ways[by], "|"), "|")) {
			before := len(empty)
			for _, name := range []string{name, otherHalf[name]} {
				refs, asked := EnvRefs(util.S(own[name])), util.Contains(required, name)
				if len(refs) == 0 && asked && !b.elsewhere(name) {
					refs = []string{name}
				}
				if len(refs) > 0 && value(name, asked) == "" && !strings.Contains(name, "_USE_") && !strings.Contains(name, "_SKIP_") {
					empty, set = append(empty, name), append(set, refs...)
				}
			}
			given = given || len(empty) == before && isOn(value(name, util.Contains(required, name)))
		}
		if len(empty) > 0 && !given && (kind != "claude-subscription" || util.Contains(empty, PayerOf[kind])) {
			return fmt.Sprintf("auth %s has no value for %s, so another sign-in could pay: set %s, or take %[2]s out of [auth.%[1]s] to go on with what the agent finds by itself",
				b.Profile, strings.Join(empty, ", "), strings.Join(util.Uniq(set), ", "))
		}
	}
	return ""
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
