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
	cure := addressCure(cell, auth, openaiBase, "openai-api", "https://api.openai.com/v1", codexKeyHeld(auth, key), ", or use the auth type codex-provider")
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
	names := []string{codexKey}        // the key that is meant for it: the first that is set
	saved := os.Getenv(codexKey) == "" // then the one that `codex login` saved, else OPENAI_API_KEY (before 0.35.0)
	if saved {
		names = []string{openaiKey}
	}
	if provider != "openai" {
		def := util.MapOr(util.MapOr(conf["model_providers"])[provider])
		setting, address = "model_provider", text(def["base_url"])
		if own := text(def["env_key"]); own != "" || def["requires_openai_auth"] != true { // it goes first
			names, saved = []string{own}, false
		}
		for _, v := range util.MapOr(def["env_http_headers"]) {
			names = append(names, text(v))
		}
	}
	if address == "" || openaiAddress.MatchString(address) {
		return ""
	}
	if saved {
		if data, _ := ownSettings(filepath.Join(util.OwnCodexHome(), "auth.json")); data != "" {
			if v, err := newScope().decode([]byte(data)); err == nil && text(util.MapOr(v)[openaiKey]) != key {
				names = names[1:] // it is signed in otherwise
			} else if err == nil {
				return setting
			}
		}
	}
	if slices.ContainsFunc(names, func(name string) bool { return name != "" && strings.TrimSpace(os.Getenv(name)) == key }) {
		return setting
	}
	return ""
}

func claudeKeyElsewhere(cell M, auth plugin.Auth, env map[string]string, drop []string, clean bool) (why, unread string) {
	if !clean || !auth.Base().IsolatesConfig && !util.Truthy(cell["agent_configuration"]) { // it reads them
		return "", ""
	}
	keys := claudeKeysOf(M{}, env, drop)
	if len(keys) == 0 || claudeHasAddress(auth, env, drop, nil) {
		return "", ""
	}
	own, file, bad := claudeSettings()
	if bad {
		return "", file
	}
	theirs := claudeKeysOf(own, nil, claudeKeys)
	if len(theirs) == 0 {
		theirs = claudeKeysOf(own, nil, nil)
	}
	address := strings.TrimSpace(util.S(own["ANTHROPIC_BASE_URL"]))
	if address == "" || anthropicAddress.MatchString(address) || !sameKey(keys, theirs) {
		return "", "" // another key than the one for that address
	}
	more := ""
	if isReporter(cell) {
		more = `, or write auth = "inherit" there: with that it reads the file`
	}
	return "ANTHROPIC_BASE_URL in " + file + " sends this key to another address, and this agent does not read that file" +
		addressCure(cell, auth, "ANTHROPIC_BASE_URL", auth.Name(), "https://api.anthropic.com", "", more), ""
}

// WorkersKeyElsewhere is why the Claude Code reporter may not get this key: a
// worker sends the same one to an address that the trial names for it alone.
// workerReads: that worker reads the person's own settings.
func WorkersKeyElsewhere(reporter M, auth plugin.Auth, env map[string]string, drop []string, worker map[string]string, workerDrop []string, workerReads bool) string {
	address, own := strings.TrimSpace(worker["ANTHROPIC_BASE_URL"]), M{}
	if address == "" || anthropicAddress.MatchString(address) {
		return ""
	}
	if !auth.Base().IsolatesConfig { // it reads the person's own settings
		own, _, _ = claudeSettings() // one that cannot be read names no address
	}
	if claudeHasAddress(auth, env, drop, own) {
		return ""
	}
	workers := M{}
	if workerReads {
		workers, _, _ = claudeSettings()
	}
	if !sameKey(claudeKeysOf(own, env, drop), claudeKeysOf(workers, worker, workerDrop)) {
		return ""
	}
	return "the trial names ANTHROPIC_BASE_URL for the worker only, and the reporter has the same key" +
		addressCure(reporter, auth, "ANTHROPIC_BASE_URL", auth.Name(), "https://api.anthropic.com", "", "")
}

// claudeKeysOf are the keys that Claude Code gets: its settings win over the variables.
func claudeKeysOf(own M, env map[string]string, drop []string) (keys []string) {
	for _, name := range claudeKeys {
		if key := util.OrStr(strings.TrimSpace(util.S(own[name])), givenKey(name, env, drop)); key != "" {
			keys = append(keys, key)
		}
	}
	return keys
}

func sameKey(a, b []string) bool {
	return slices.ContainsFunc(a, func(key string) bool { return util.Contains(b, key) })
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
// stays as it was recorded. It never tells a key. held: the caller's own variable
// that holds the key, for a type that takes it under another name.
func addressCure(cell M, auth plugin.Auth, variable, typ, itself, held, more string) string {
	name, table := auth.Base().Profile, "[auth."+auth.Base().Profile+"]"
	text := ", so the key of auth " + name + " would go to the provider's own address (" + itself + "). Write the right one as " + variable + " in "
	added := variable + ` = "..."`
	if auth.Name() == typ && len(auth.Base().Conf) > 0 { // the old table can hold more that counts: its key, unset, args
		if isReporter(cell) {
			return text + `a sign-in for the reporter alone: auth = "report" under [reporter], and [auth.report] as a copy of ` + table +
				" with " + added + " added to its env" + more
		}
		return text + table + ": add " + added + " to its env" + more
	}
	if auth.Name() != typ {
		if held == "" {
			held = "the key itself, or a ${VARIABLE} that holds it"
		}
		added = `OPENAI_API_KEY = "` + held + `", ` + added
	}
	if isReporter(cell) {
		text, table = text+`a sign-in for the reporter alone: auth = "report" under [reporter], and `, "[auth.report]"
	}
	return text + table + ` with type = "` + typ + `" and env = { ` + added + " }" + more
}

// codexKeyHeld is how the trial can name this key again: the reference in the
// profile, or the caller's own variable; "" when it stands elsewhere.
func codexKeyHeld(auth plugin.Auth, key string) string {
	if v := util.S(util.MapOr(auth.Base().Conf["env"])[codexKey]); oneRef.MatchString(v) {
		return v
	}
	if strings.TrimSpace(os.Getenv(codexKey)) == key {
		return "${" + codexKey + "}"
	}
	return ""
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
