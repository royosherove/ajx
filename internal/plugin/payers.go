package plugin

import (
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
		{"CLAUDE_CODE_SKIP_BEDROCK_AUTH", "AWS_BEARER_TOKEN_BEDROCK", "AWS_PROFILE", "AWS_ACCESS_KEY_ID"},
		{"CLAUDE_CODE_SKIP_VERTEX_AUTH", "GOOGLE_APPLICATION_CREDENTIALS"},
		{"ANTHROPIC_FOUNDRY_AUTH_TOKEN", "ANTHROPIC_FOUNDRY_API_KEY", "CLAUDE_CODE_SKIP_FOUNDRY_AUTH", "AZURE_CLIENT_ID"},
	},
	"codex":        {{"CODEX_API_KEY", "CODEX_ACCESS_TOKEN"}}, // before a saved sign-in: CodexChatGPT.Withhold
	"copilot-cli":  {{"COPILOT_GITHUB_TOKEN", "GH_TOKEN", "GITHUB_TOKEN", "login"}},
	"cursor-agent": {{"CURSOR_API_KEY", "login"}},
	"gemini-cli": {{"GOOGLE_GENAI_USE_GCA", "GOOGLE_GENAI_USE_VERTEXAI", "GEMINI_API_KEY"},
		{"GOOGLE_API_KEY", "GOOGLE_APPLICATION_CREDENTIALS"}},
	"kiro-cli": {{"KIRO_API_KEY", "login"}}, // a saved login goes first; the key pays when that login has ended
}

// PayerOf is the credential that a sign-in type itself names.
var PayerOf = map[string]string{
	"claude-subscription": "CLAUDE_CODE_OAUTH_TOKEN", "claude-bedrock": "CLAUDE_CODE_USE_BEDROCK", "claude-vertex": "CLAUDE_CODE_USE_VERTEX",
	"claude-foundry": "CLAUDE_CODE_USE_FOUNDRY", "gemini-vertex": "GOOGLE_GENAI_USE_VERTEXAI",
	"kiro-login": "login", "cursor-login": "login", "github-login": "login",
}

// outranked are the variables of the caller's shell with which the agent would
// use another credential than the one that the trial names in its sign-in: by a
// type that the trial chose, in its env or its required_env, or as the variable
// that the type needs. Who names none goes on with what the shell has. env is
// what the trial gives this call.
func outranked(auth Auth, env map[string]string) (out []string) {
	b := auth.Base()
	agent := b.Harness
	if len(Payers[agent]) == 0 && len(b.Harnesses) > 0 { // a command of the trial's own
		agent = b.Harnesses[0]
	}
	named := util.Strings(b.Conf["required_env"])
	if b.Named {
		named = append(named, PayerOf[auth.Name()])
	}
	own := util.Map(b.Conf["env"])
	for _, name := range append(util.SortedKeys(own), b.RequiredEnv...) {
		if strings.TrimSpace(env[name]) != "" {
			named = append(named, name)
		}
	}
	for _, order := range Payers[agent] {
		at := slices.IndexFunc(order, func(rank string) bool {
			return slices.ContainsFunc(strings.Split(rank, "|"), func(name string) bool { return util.Contains(named, name) })
		})
		for _, name := range strings.Split(strings.Join(order[:at+1], "|"), "|") {
			if name != "" && name != "login" && !util.Contains(named, name) {
				out = append(out, name)
			}
		}
	}
	// A gateway that signs in for the caller: its address goes with it.
	for _, cloud := range []string{"BEDROCK", "VERTEX"} {
		if skip := "CLAUDE_CODE_SKIP_" + cloud + "_AUTH"; util.Contains(out, skip) && os.Getenv(skip) != "" {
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

// Kept are those of names that the shell has and the sign-in keeps from the agent.
func Kept(auth Auth, names []string) (out []string) {
	for _, name := range names {
		if os.Getenv(name) != "" && !util.Dropped(name, auth.Unset()) {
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
