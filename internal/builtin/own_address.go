package builtin

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/BurntSushi/toml"

	"github.com/royosherove/ajx/internal/plugin"
	"github.com/royosherove/ajx/internal/util"
)

var (
	anthropicAddress = regexp.MustCompile(`^(?i:https://api\.anthropic\.com)(:443)?(/.*)?$`)
	choosesProfile   = regexp.MustCompile(`^(--profile(=|$)|-p|(-c=?|--config=)?[\s\v\x{85}\p{Z}]*profile[\s\v\x{85}\p{Z}]*=)`)
	oneRef           = regexp.MustCompile(`^\$\{[A-Za-z_][A-Za-z0-9_]*\}$`)
	claudeKeys       = []string{"ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_API_KEY"}
)

// NoCallersKey are the keys and addresses that only a trial can bring into a box.
var NoCallersKey = []string{"CODEX_API_KEY", "ANTHROPIC_*", "CLAUDE_CODE_USE_*"}

// KeyElsewhere is why an API key may not go to an agent that does not read the
// person's own settings (the reporter, a clean cell): there they name another
// address for it, and the key would go to the provider's own. unread is a
// settings file that ajx cannot read. No value of one is told.
func KeyElsewhere(cell M, h plugin.Harness, auth plugin.Auth, env map[string]string, drop []string) (why, unread string) {
	if auth == nil {
		return "", ""
	}
	clean := cell["config"] != "user" || util.Truthy(cell["agent_configuration"])
	switch h.(type) {
	case *Codex:
		return codexKeyElsewhere(cell, auth, env, drop, clean)
	case *ClaudeCode:
		return claudeKeyElsewhere(cell, auth, env, drop, clean)
	}
	return "", ""
}

func codexKeyElsewhere(cell M, auth plugin.Auth, env map[string]string, drop []string, clean bool) (why, unread string) {
	key, args := givenKey(codexKey, env, drop), auth.ExtraArgs()
	if a, ok := auth.(*OpenAIAPI); ok {
		var address string
		if key, address, _ = a.route(env, drop); address != "" {
			return "", ""
		}
		if own, named := a.own(env); named {
			key = own
		}
	}
	if key == "" || !clean && !util.Contains(args, "--ignore-user-config") {
		return "", ""
	}
	cure := addressCure(cell, auth, openaiBase, "openai-api", "https://api.openai.com/v1", ", or use the auth type codex-provider")
	if slices.ContainsFunc(args, choosesProfile.MatchString) {
		return "the args of auth " + auth.Base().Profile + " name a profile of your own Codex folder, which this agent does not read" + cure, ""
	}
	if slices.ContainsFunc(args, choosesProvider.MatchString) {
		return "", ""
	}
	path := filepath.Join(util.OwnCodexHome(), "config.toml")
	text, unread := ownSettings(path)
	var conf M
	if _, err := toml.Decode(util.TOMLText(text), &conf); err != nil {
		return "", short(path)
	}
	if setting := codexSendsElsewhere(conf, key); setting != "" {
		return setting + " in " + short(path) + " sends this key to another address, and this agent does not read that file" + cure, ""
	}
	return "", unread
}

// codexSendsElsewhere is the setting by which Codex sends this very key to an
// address that is not OpenAI's; "" for none.
func codexSendsElsewhere(conf M, key string) string {
	text := func(v any) string { return strings.TrimSpace(util.S(v)) }
	profile := util.MapOr(util.MapOr(conf["profiles"])[util.S(conf["profile"])])
	provider := util.OrStr(text(profile["model_provider"]), util.OrStr(text(conf["model_provider"]), "openai"))
	setting, address := "openai_base_url", text(conf["openai_base_url"])
	names := []string{codexKey} // the key that is meant for it: the first that is set
	if os.Getenv(codexKey) == "" {
		names = []string{openaiKey}
	}
	if provider != "openai" {
		def := util.MapOr(util.MapOr(conf["model_providers"])[provider])
		setting, address = "model_provider", text(def["base_url"])
		if def["requires_openai_auth"] != true {
			names = []string{text(def["env_key"])}
		}
		for _, v := range util.MapOr(def["env_http_headers"]) {
			names = append(names, text(v))
		}
	}
	if address == "" || openaiAddress.MatchString(address) || !slices.ContainsFunc(names, func(name string) bool {
		return name != "" && strings.TrimSpace(os.Getenv(name)) == key
	}) {
		return ""
	}
	return setting
}

func claudeKeyElsewhere(cell M, auth plugin.Auth, env map[string]string, drop []string, clean bool) (why, unread string) {
	if !clean || !auth.Base().IsolatesConfig && !util.Truthy(cell["agent_configuration"]) { // it reads them
		return "", ""
	}
	token, key := givenKey(claudeKeys[0], env, drop), givenKey(claudeKeys[1], env, drop)
	if token+key == "" || claudeHasAddress(auth, env, drop, nil) {
		return "", ""
	}
	own, file, bad := claudeSettings()
	if bad {
		return "", file
	}
	ownToken, ownKey := strings.TrimSpace(util.S(own[claudeKeys[0]])), strings.TrimSpace(util.S(own[claudeKeys[1]]))
	if ownToken+ownKey == "" {
		ownToken, ownKey = strings.TrimSpace(os.Getenv(claudeKeys[0])), strings.TrimSpace(os.Getenv(claudeKeys[1]))
	}
	address := strings.TrimSpace(util.S(own["ANTHROPIC_BASE_URL"]))
	if address == "" || anthropicAddress.MatchString(address) || (token == "" || token != ownToken) && (key == "" || key != ownKey) {
		return "", "" // another key than the one for that address
	}
	more := ""
	if isReporter(cell) {
		more = `, or write auth = "inherit" there: with that it reads the file`
	}
	return "ANTHROPIC_BASE_URL in " + file + " sends this key to another address, and this agent does not read that file" +
		addressCure(cell, auth, "ANTHROPIC_BASE_URL", auth.Name(), "https://api.anthropic.com", more), ""
}

// WorkersKeyElsewhere is why the Claude Code reporter may not get this key: a
// worker sends the same one to an address that the trial names for it alone.
func WorkersKeyElsewhere(reporter M, auth plugin.Auth, env map[string]string, drop []string, worker map[string]string, workerDrop []string) string {
	address, own := strings.TrimSpace(worker["ANTHROPIC_BASE_URL"]), M{}
	if address == "" || anthropicAddress.MatchString(address) {
		return ""
	}
	if !auth.Base().IsolatesConfig { // it reads the person's own settings
		var bad bool
		if own, _, bad = claudeSettings(); bad {
			return ""
		}
	}
	if claudeHasAddress(auth, env, drop, own) {
		return ""
	}
	for _, name := range claudeKeys {
		if key := givenKey(name, env, drop); key != "" && key == givenKey(name, worker, workerDrop) {
			return "the trial names ANTHROPIC_BASE_URL for the worker only, and the reporter has the same key" +
				addressCure(reporter, auth, "ANTHROPIC_BASE_URL", auth.Name(), "https://api.anthropic.com", "")
		}
	}
	return ""
}

// claudeHasAddress: this call knows where its key goes, or needs none.
func claudeHasAddress(auth plugin.Auth, env map[string]string, drop []string, own M) bool {
	for _, name := range []string{"ANTHROPIC_BASE_URL", "CLAUDE_CODE_USE_BEDROCK", "CLAUDE_CODE_USE_VERTEX", "CLAUDE_CODE_USE_FOUNDRY"} {
		if givenKey(name, env, drop) != "" || strings.TrimSpace(util.S(own[name])) != "" {
			return true
		}
	}
	return slices.ContainsFunc(auth.ExtraArgs(), func(arg string) bool { return strings.HasPrefix(arg, "--settings") })
}

// claudeSettings is the env of the person's own Claude Code settings. bad: the
// file is there and cannot be read.
func claudeSettings() (own M, file string, bad bool) {
	path := filepath.Join(util.OrStr(os.Getenv("CLAUDE_CONFIG_DIR"), filepath.Join(util.Home(), ".claude")), "settings.json")
	text, unread := ownSettings(path)
	if text == "" {
		return M{}, short(path), unread != ""
	}
	v, err := newScope().decode([]byte(text))
	return util.MapOr(util.MapOr(v)["env"]), short(path), err != nil
}

func givenKey(name string, env map[string]string, drop []string) string {
	v, named := env[name]
	if !named && !util.Dropped(name, drop) {
		v = os.Getenv(name)
	}
	return strings.TrimSpace(v)
}

func isReporter(cell M) bool { return cell["id"] == "reporter" && cell["environment"] == nil }

// addressCure: the reporter gets a sign-in of its own, so that a finished attempt
// stays as it was recorded. It names the variable that holds the key, never the key.
func addressCure(cell M, auth plugin.Auth, variable, typ, itself, more string) string {
	name, conf, names := auth.Base().Profile, util.MapOr(auth.Base().Conf["env"]), claudeKeys
	if typ == "openai-api" {
		if names = []string{openaiKey, codexKey}; auth.Name() != typ { // that type takes the key under its own name
			conf = M{openaiKey: util.Or(conf[codexKey], "${"+codexKey+"}")}
		}
	}
	env := ""
	for _, key := range names {
		if v, ok := conf[key]; ok {
			if !oneRef.MatchString(util.S(v)) { // it can hold the key itself
				v = "as in [auth." + name + "]"
			}
			env += key + ` = "` + util.S(v) + `", `
		}
	}
	env = "env = { " + env + variable + ` = "..." }` + more
	text := ", so the key of auth " + name + " would go to the provider's own address (" + itself + "). Write the right one as " + variable
	if isReporter(cell) {
		return text + ` in a sign-in for the reporter alone: auth = "report" under [reporter], and [auth.report] with type = "` + typ + `" and ` + env
	}
	return text + " in [auth." + name + `], with type = "` + typ + `" and ` + env
}

// ownSettings is the text of a settings file; unread is its name when it is there
// and cannot be read.
func ownSettings(path string) (text, unread string) {
	at, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", ""
	}
	if err != nil || !at.Mode().IsRegular() { // a pipe would never end
		return "", short(path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", short(path)
	}
	return strings.TrimPrefix(string(data), "\ufeff"), ""
}

func short(path string) string {
	if rest, ok := strings.CutPrefix(path, util.Home()+"/"); ok {
		return "~/" + rest
	}
	return path
}

// callersDrop is what of the caller's own variables does not reach the agent of
// this call: in an environment or a docker runner no key does.
func callersDrop(ctx *plugin.Ctx) []string {
	if _, docker := ctx.Runner.(*DockerRunner); docker || ctx.EnvironmentProfile != nil {
		return NoCallersKey
	}
	return ctx.UnsetEnv
}

func keyStays(ctx *plugin.Ctx, h plugin.Harness) error {
	if why, _ := KeyElsewhere(ctx.Cell, h, ctx.Auth, ctx.Env, callersDrop(ctx)); why != "" {
		return errors.New(why)
	}
	return nil
}
