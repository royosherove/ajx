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

var anthropicAddress = regexp.MustCompile(`^(?i:https://api\.anthropic\.com)(:443)?(/.*)?$`)
var choosesProfile = regexp.MustCompile(`^(--profile(=|$)|-p|(-c=?|--config=)?[\s\v\x{85}\p{Z}]*profile[\s\v\x{85}\p{Z}]*=)`)

// KeyElsewhere is why an API key may not go to an agent that does not read the
// person's own settings (the reporter, a clean cell): there they name another
// address for it, and the key would go to the provider's own. unread is a
// settings file that ajx cannot read. No value of one is told.
func KeyElsewhere(cell M, h plugin.Harness, auth plugin.Auth, env map[string]string, drop []string) (why, unread string) {
	if auth == nil {
		return "", ""
	}
	given := func(name string) string {
		v, named := env[name]
		if !named && !util.Dropped(name, drop) {
			v = os.Getenv(name)
		}
		return strings.TrimSpace(v)
	}
	clean := cell["config"] != "user" || util.Truthy(cell["agent_configuration"])
	name, base := auth.Base().Profile, auth.Base()
	end := func(variable, typ, itself, more string) string {
		return addressCure(cell, name, variable, typ, itself, more)
	}
	switch h.(type) {
	case *Codex:
		key, args := given(codexKey), auth.ExtraArgs()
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
		cure := end(openaiBase, "openai-api", "https://api.openai.com/v1", ", or use the auth type codex-provider")
		if slices.ContainsFunc(args, choosesProfile.MatchString) {
			return "the args of auth " + name + " name a profile of your own Codex folder, which this agent does not read" + cure, ""
		}
		if slices.ContainsFunc(args, choosesProvider.MatchString) {
			return "", ""
		}
		file := filepath.Join(util.OwnCodexHome(), "config.toml")
		text, unread := ownSettings(file)
		var conf M
		if _, err := toml.Decode(util.TOMLText(text), &conf); err != nil {
			return "", short(file)
		}
		if setting := codexSendsElsewhere(conf, key, util.MapOr(base.Conf["env"])); setting != "" {
			return setting + " in " + short(file) + " sends this key to another address, and this agent does not read that file" + cure, ""
		}
		return "", unread
	case *ClaudeCode:
		token, key := given("ANTHROPIC_AUTH_TOKEN"), given("ANTHROPIC_API_KEY")
		if token+key == "" || !clean || !base.IsolatesConfig && !util.Truthy(cell["agent_configuration"]) || given("ANTHROPIC_BASE_URL") != "" ||
			given("CLAUDE_CODE_USE_BEDROCK")+given("CLAUDE_CODE_USE_VERTEX")+given("CLAUDE_CODE_USE_FOUNDRY") != "" ||
			slices.ContainsFunc(auth.ExtraArgs(), func(arg string) bool { return strings.HasPrefix(arg, "--settings") }) {
			return "", ""
		}
		folder := util.OrStr(os.Getenv("CLAUDE_CONFIG_DIR"), filepath.Join(util.Home(), ".claude"))
		file := filepath.Join(folder, "settings.json")
		text, unread := ownSettings(file)
		if text == "" {
			return "", unread
		}
		s := newScope()
		v, err := s.decode([]byte(text))
		if err != nil {
			return "", short(file)
		}
		own := util.MapOr(util.MapOr(v)["env"])
		ownToken, ownKey := util.S(own["ANTHROPIC_AUTH_TOKEN"]), util.S(own["ANTHROPIC_API_KEY"])
		address := strings.TrimSpace(util.S(own["ANTHROPIC_BASE_URL"]))
		if address == "" || anthropicAddress.MatchString(address) ||
			ownToken+ownKey != "" && (ownToken == "" || ownToken != token) && (ownKey == "" || ownKey != key) { // the address has a key of its own
			return "", ""
		}
		more := ""
		if isReporter(cell) {
			more = `, or write auth = "inherit" there: with that it reads the file`
		}
		return "ANTHROPIC_BASE_URL in " + short(file) + " sends this key to another address, and this agent does not read that file" +
			end("ANTHROPIC_BASE_URL", auth.Name(), "https://api.anthropic.com", more), ""
	}
	return "", ""
}

func isReporter(cell M) bool { return cell["id"] == "reporter" && cell["environment"] == nil }

// addressCure: the reporter gets a sign-in of its own, so that a finished attempt
// stays as it was recorded.
func addressCure(cell M, name, variable, typ, itself, more string) string {
	text := ", so the key of auth " + name + " would go to the provider's own address (" + itself + "). Write the right one as " + variable
	if isReporter(cell) {
		return text + ` in the env of a sign-in for the reporter alone: auth = "report" under [reporter], and [auth.report] with type = "` + typ +
			`" and env = { ` + variable + ` = "..." }` + more
	}
	return text + " in the env of [auth." + name + `] (type = "` + typ + `")` + more
}

// WorkersKeyElsewhere is why the Claude Code reporter may not get this key: a
// worker sends the same one to an address that the trial names for it alone.
func WorkersKeyElsewhere(reporter M, auth plugin.Auth, env map[string]string, drop []string, worker map[string]string, workerDrop []string) string {
	given := func(name string, env map[string]string, drop []string) string {
		v, named := env[name]
		if !named && !util.Dropped(name, drop) {
			v = os.Getenv(name)
		}
		return strings.TrimSpace(v)
	}
	address := strings.TrimSpace(worker["ANTHROPIC_BASE_URL"])
	if address == "" || anthropicAddress.MatchString(address) || given("ANTHROPIC_BASE_URL", env, drop) != "" {
		return ""
	}
	for _, name := range []string{"ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_API_KEY"} {
		if key := given(name, env, drop); key != "" && key == given(name, worker, workerDrop) {
			return "the trial names ANTHROPIC_BASE_URL for the worker only, and the reporter has the same key" +
				addressCure(reporter, auth.Base().Profile, "ANTHROPIC_BASE_URL", auth.Name(), "https://api.anthropic.com", "")
		}
	}
	return ""
}

// codexSendsElsewhere is the setting by which Codex sends the key, known by its
// name or its value, to an address that is not OpenAI's; "" for none.
func codexSendsElsewhere(conf M, key string, env M) string {
	setting := "openai_base_url"
	profile := util.MapOr(util.MapOr(conf["profiles"])[util.S(conf["profile"])])
	provider := util.OrStr(util.S(profile["model_provider"]), util.OrStr(util.S(conf["model_provider"]), "openai"))
	address := util.S(conf["openai_base_url"])
	if provider != "openai" {
		setting = "model_provider"
		def := util.MapOr(util.MapOr(conf["model_providers"])[provider])
		address = util.S(def["base_url"])
		names := []string{util.S(def["env_key"])}
		for _, v := range util.MapOr(def["env_http_headers"]) {
			names = append(names, util.S(v))
		}
		known := append(plugin.EnvRefs(util.S(env[openaiKey])+" "+util.S(env[codexKey])), openaiKey, codexKey)
		if def["requires_openai_auth"] != true && !slices.ContainsFunc(names, func(name string) bool {
			return name != "" && (util.Contains(known, name) || strings.TrimSpace(os.Getenv(name)) == key)
		}) {
			return ""
		}
	}
	address = strings.TrimSpace(address)
	if address == "" || openaiAddress.MatchString(address) {
		return ""
	}
	return setting
}

// ownSettings is the text of a settings file; unread is its path when it is there
// and cannot be read.
func ownSettings(file string) (text, unread string) {
	at, err := os.Stat(file)
	if errors.Is(err, os.ErrNotExist) {
		return "", ""
	}
	if err != nil || !at.Mode().IsRegular() { // a pipe would never end
		return "", short(file)
	}
	data, err := os.ReadFile(file)
	if err != nil {
		return "", short(file)
	}
	return strings.TrimPrefix(string(data), "\ufeff"), ""
}

func short(file string) string {
	if rest, ok := strings.CutPrefix(file, util.Home()+"/"); ok {
		return "~/" + rest
	}
	return file
}

// callersDrop is what of the caller's own variables does not reach the agent of
// this call: in an environment or a docker runner no key does.
func callersDrop(ctx *plugin.Ctx) []string {
	if _, docker := ctx.Runner.(*DockerRunner); docker || ctx.EnvironmentProfile != nil {
		return NoCallersKey
	}
	return ctx.UnsetEnv
}

// NoCallersKey are the keys and addresses that only a trial can bring there.
var NoCallersKey = []string{"CODEX_API_KEY", "ANTHROPIC_*", "CLAUDE_CODE_USE_*"}

func keyStays(ctx *plugin.Ctx, h plugin.Harness) error {
	if why, _ := KeyElsewhere(ctx.Cell, h, ctx.Auth, ctx.Env, callersDrop(ctx)); why != "" {
		return errors.New(why)
	}
	return nil
}
