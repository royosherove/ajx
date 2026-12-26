package builtin

import (
	"errors"
	"maps"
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

const claudeBase = "ANTHROPIC_BASE_URL"

// NoCallersKey are the keys and addresses that only a trial can bring into a box.
var NoCallersKey = []string{"CODEX_API_KEY", "ANTHROPIC_*", "CLAUDE_CODE_USE_*"}

// leave ends the line about an address that may not belong to the key.
const leave = ". If that address is not for this key, leave it as it is"

func cannotRead(file string) string {
	return "ajx cannot read your own settings in " + file + ", so it cannot tell whether they name another address for the key of this trial"
}

func both(a, b M) M {
	out := M{}
	maps.Copy(out, a)
	maps.Copy(out, b)
	return out
}

func elsewhere(address any, itself *regexp.Regexp) bool {
	text := strings.TrimSpace(util.S(address))
	return text != "" && !itself.MatchString(text)
}

// Call is one agent as the trial starts it (the worker with its account call, or
// the reporter), and what it gets.
type Call struct {
	Cell   M
	Auth   plugin.Auth
	Env    map[string]string // what the trial gives it
	Drop   []string          // what of the caller's own does not get there
	Direct bool              // it runs here: its command line and its variables get there together
	h      plugin.Harness
	args   []string          // those that each of its calls gets
	places map[string]string // where the trial names an address
	claude, codex,
	reads, // the person's own settings
	unsure bool // a command of the trial's own, which ajx does not know
}

// NewCall completes c: the env of the cell's [adapters] and [environments]
// table, an address in the words of its runner or its adapter, and for Claude
// Code the settings in the starting files count too.
func NewCall(sp M, c Call, h plugin.Harness) Call {
	if c.Auth == nil {
		return c
	}
	cell, reporter := c.Cell, isReporter(c.Cell)
	c.h, c.places = h, map[string]string{}
	give := func(env map[string]string, place string, over bool) { // later ones win; not over: c.Env has it already, or it is weaker
		for name := range env {
			c.places[name] = place
		}
		if over {
			c.Env = util.MergeEnv(c.Env, env)
		} else {
			c.Env = util.MergeEnv(env, c.Env)
		}
	}
	if !reporter {
		name := util.S(util.Or(cell["environment"], util.Get(sp, "trial", "environment")))
		give(util.StrMap(util.MapOr(util.MapOr(sp["environments"])[name])["env"]), "[environments."+name+"]", false)
		give(util.StrMap(sp["env"]), "[env]", false)
		give(util.StrMap(cell["env"]), "the env of cell "+util.Str(cell["id"]), false)
	}
	give(c.Auth.Env(), "[auth."+c.Auth.Base().Profile+"]", false)
	c.args = c.Auth.ExtraArgs()
	clean := cell["config"] != "user" || util.Truthy(cell["agent_configuration"])
	adapter, own := M{}, "[adapters."+util.S(cell["harness"])+"]"
	switch h := h.(type) {
	case *Codex:
		c.codex, c.reads = true, !clean && !util.Contains(slices.Concat(util.Strings(cell["args"]), c.args), "--ignore-user-config")
	case *ClaudeCode:
		c.claude, c.reads = true, !clean || !c.Auth.Base().IsolatesConfig && !util.Truthy(cell["agent_configuration"])
	case *Declarative:
		adapter = h.Conf
		give(util.StrMap(adapter["env"]), own, true)
		if clean {
			give(util.StrMap(adapter["clean_env"]), own, true)
		}
		c.args = slices.Concat(util.Strings(adapter["execute"]), util.Strings(cell["args"]), c.args)
		// one that gives the agent a folder of its own is as a clean cell
		c.codex, c.claude = strings.Contains(c.Env["CODEX_HOME"], "{config_dir}"), strings.Contains(c.Env["CLAUDE_CONFIG_DIR"], "{config_dir}")
		c.unsure = !c.starts("codex") && !c.starts("claude")
	}
	if reporter {
		return c
	}
	runner := util.MapOr(util.Or(cell["runner"], sp["runner"]))
	give(addressWords(util.Strings(adapter["execute"])), own, true)
	give(addressWords(slices.Concat(util.Strings(runner["prefix"]), util.Strings(runner["args"]))), "the runner", true)
	if fixture := util.S(util.Get(sp, "task", "fixture_dir")); fixture != "" && c.claude && !c.unsure {
		for _, name := range []string{"settings.json", "settings.local.json"} {
			text, _ := ownSettings(filepath.Join(fixture, ".claude", name))
			if v, err := newScope().decode([]byte(text)); err == nil { // it wins over all of these
				give(util.StrMap(util.MapOr(util.MapOr(v)["env"])), startingFile+name, true)
			}
		}
	}
	return c
}

const startingFile = "the starting files, .claude/"

var addressGiven = regexp.MustCompile(`\b(ANTHROPIC_BASE_URL|OPENAI_BASE_URL)=["']?([^\s"']+)`)

func addressWords(words []string) map[string]string {
	out := map[string]string{}
	for i, word := range words {
		for _, at := range addressGiven.FindAllStringSubmatch(word, -1) {
			out[at[1]] = at[2]
		}
		if name := strings.TrimPrefix(word, "--env="); name != word || i > 0 && (words[i-1] == "-e" || words[i-1] == "--env") {
			if v := os.Getenv(name); v != "" && (name == claudeBase || name == openaiBase) { // docker takes the caller's
				out[name] = v
			}
		}
	}
	return out
}

// starts: a command of the trial's own names this program.
func (c Call) starts(program string) bool {
	return slices.ContainsFunc(c.args, func(word string) bool { return filepath.Base(word) == program })
}

// KeyElsewhere is why this agent may not get its API key: the key goes without
// an address, and the person's own settings, which the agent does not read, send
// this very key to another one. note is a line for what ajx cannot tell for
// sure. No value of a setting is told.
func (c Call) KeyElsewhere() (why, note string) {
	if c.codex {
		why, note = c.codexElsewhere()
	} else if c.claude {
		why, note = c.claudeElsewhere()
	}
	if c.unsure && why != "" {
		return "", why + leave
	}
	return why, note
}

// codexKeyOf is the key that Codex uses (a CODEX_API_KEY goes before the one that
// `codex login` saved), and where it stands. folder is the one of a saved
// sign-in, "" when none counts.
func (c Call) codexKeyOf() (key, name, folder string) {
	key, name = givenKey(codexKey, c.Env, c.Drop), codexKey
	switch a := c.Auth.(type) {
	case *OpenAIAPI:
		if own, named := a.own(c.Env); named {
			return own, name, ""
		}
		key, _, _ = a.route(c.Env, c.Drop)
		return key, openaiKey, ""
	case *CodexChatGPT:
		if key == "" {
			folder = filepath.Dir(a.SignInSource())
			key, _ = savedKey(folder)
			name = short(a.SignInSource())
		}
	}
	return key, name, folder
}

// CodexAddress is an OPENAI_BASE_URL beside the sign-in, which Codex reads only
// before 0.119.0: for an API key ajx hands it over as openai_base_url too.
func (c Call) CodexAddress() string {
	if _, openai := c.Auth.(*OpenAIAPI); openai || c.Auth == nil || !c.codex || c.reads || !c.Direct || c.unsure || c.choosesProvider() { // openai-api does so itself
		return ""
	}
	base := strings.TrimSpace(c.Auth.Env()[openaiBase])
	if key, _, _ := c.codexKeyOf(); key == "" || !plainAddress.MatchString(base) {
		return ""
	}
	return base
}

func (c Call) choosesProvider() bool { return slices.ContainsFunc(c.args, choosesProvider.MatchString) }

// codexHasAddress: ajx hands this call the address of its key.
func (c Call) codexHasAddress() bool {
	a, ok := c.Auth.(*OpenAIAPI)
	if ok {
		_, base, _ := a.route(c.Env, c.Drop)
		ok = base != ""
	}
	return ok || c.CodexAddress() != ""
}

// openaiVariable is the OPENAI_BASE_URL that this agent gets: in a box not the caller's.
func (c Call) openaiVariable() string {
	drop := c.Drop
	if util.Dropped(codexKey, drop) {
		drop = []string{openaiBase}
	}
	return givenKey(openaiBase, c.Env, drop)
}

func (c Call) codexCure(key, folder string) string {
	if folder != "" {
		return addressCure(c.Cell, c.Auth, openaiBase, "codex-chatgpt", "https://api.openai.com/v1", "", "")
	}
	return addressCure(c.Cell, c.Auth, openaiBase, "openai-api", "https://api.openai.com/v1", codexKeyHeld(c.Auth, key), ", or use the auth type codex-provider")
}

func (c Call) codexElsewhere() (why, note string) {
	key, name, folder := c.codexKeyOf()
	if key == "" && folder == "" || c.codexHasAddress() {
		return "", ""
	}
	cure := c.codexCure(key, folder)
	if key != "" && !c.reads && slices.ContainsFunc(c.args, choosesProfile.MatchString) {
		return "the args of auth " + c.Auth.Base().Profile + " name a profile of your own Codex folder, which this agent does not read" + cure, ""
	}
	if c.choosesProvider() {
		return "", ""
	}
	setting, file, same, unread := c.codexSettings(key, folder)
	switch {
	case c.reads && (setting != "" || unread):
		return "", ""
	case unread:
		return "", cannotRead(file)
	case same:
		return setting + " in " + file + " sends this key (" + name + ") to another address, and this agent does not read that file" + cure, ""
	case key != "" && elsewhere(c.openaiVariable(), openaiAddress): // it can be for what the agent works on
		return "", openaiBase + " in " + util.OrStr(c.places[openaiBase], "your shell") + " is a variable that Codex reads only before 0.119.0, and this agent has a key (" + name + ")" + cure + leave
	case setting != "" && folder != "":
		return "", setting + " in " + file + " names another address, and this agent does not read that file: it uses the sign-in in " +
			short(filepath.Join(folder, "auth.json")) + ", at OpenAI. For the other address use the auth type codex-provider"
	}
	return "", ""
}

// codexSettings asks codexSendsElsewhere of the person's own config.toml.
func (c Call) codexSettings(key, folder string) (setting, file string, same, unread bool) {
	path := filepath.Join(util.OrStr(folder, util.OwnCodexHome()), "config.toml")
	text, bad := ownSettings(path)
	var conf M
	if _, err := toml.Decode(util.TOMLText(text), &conf); err != nil || bad != "" {
		return "", short(path), false, true
	}
	setting, same = codexSendsElsewhere(conf, key, filepath.Dir(path))
	return setting, short(path), same, false
}

// codexSendsElsewhere is the setting by which Codex goes to an address that is
// not OpenAI's, "" for none, and whether it sends this very key there.
func codexSendsElsewhere(conf M, key, folder string) (setting string, same bool) {
	text := func(v any) string { return strings.TrimSpace(util.S(v)) }
	profile := util.MapOr(util.MapOr(conf["profiles"])[util.S(conf["profile"])])
	provider := util.OrStr(text(profile["model_provider"]), util.OrStr(text(conf["model_provider"]), "openai"))
	setting, address, own := "openai_base_url", conf["openai_base_url"], true
	var keys, names []string
	if provider != "openai" {
		def := util.MapOr(util.MapOr(conf["model_providers"])[provider])
		setting, address = "model_provider", def["base_url"]
		names, keys = []string{text(def["env_key"])}, []string{text(def["experimental_bearer_token"])}
		own = names[0] == "" && def["requires_openai_auth"] == true // else env_key goes first
		for _, v := range util.MapOr(def["env_http_headers"]) {
			names = append(names, text(v))
		}
	}
	if !elsewhere(address, openaiAddress) {
		return "", false
	}
	if own { // CODEX_API_KEY or the one that `codex login` saved, else OPENAI_API_KEY (before 0.35.0)
		saved, there := savedKey(folder)
		names, keys = append(names, codexKey), append(keys, saved)
		if !there && os.Getenv(codexKey) == "" {
			names = append(names, openaiKey)
		}
	}
	for _, name := range names {
		if name != "" {
			keys = append(keys, strings.TrimSpace(os.Getenv(name)))
		}
	}
	return setting, key != "" && util.Contains(keys, key)
}

// savedKey is the API key that `codex login` saved in this folder, "" for
// another sign-in, and whether there is one at all.
func savedKey(folder string) (key string, there bool) {
	data, _ := ownSettings(filepath.Join(folder, "auth.json"))
	v, err := newScope().decode([]byte(data))
	if err != nil {
		return "", false
	}
	if mode := util.S(util.MapOr(v)["auth_mode"]); mode != "" && !strings.EqualFold(mode, "apikey") {
		return "", true
	}
	return strings.TrimSpace(util.S(util.MapOr(v)[openaiKey])), true
}

func (c Call) claudeCure(more string) string {
	return addressCure(c.Cell, c.Auth, claudeBase, c.Auth.Name(), "https://api.anthropic.com", "", more)
}

func (c Call) claudeElsewhere() (why, note string) {
	keys := c.bareClaudeKeys()
	if len(keys) == 0 || c.reads {
		return "", ""
	}
	own, file, bad := claudeSettings()
	if bad {
		return "", cannotRead(file)
	}
	theirs := claudeKeysOf(own, nil, claudeKeys)
	if len(theirs) == 0 {
		theirs = claudeKeysOf(own, nil, nil)
	}
	more := ""
	if isReporter(c.Cell) {
		more = `, or write auth = "inherit" there: with that it reads the file`
	}
	if name := sameKey(keys, theirs); elsewhere(own[claudeBase], anthropicAddress) {
		if name != "" {
			return claudeBase + " in " + file + " sends this key (" + name + ") to another address, and this agent does not read that file" + c.claudeCure(more), ""
		} else if len(theirs) == 0 {
			return "", claudeBase + " in " + file + " names another address, and this agent, which has a key (" + sameKey(keys, keys) + "), does not read that file" + c.claudeCure(more) + leave
		}
	}
	name := sameKey(keys, claudeKeysOf(M{}, nil, nil))
	if name != "" && elsewhere(os.Getenv(claudeBase), anthropicAddress) { // an image or an `unset` can mean that
		return "", "your shell has this key (" + name + ") together with an " + claudeBase + ", which this agent does not get" + c.claudeCure("") + leave
	}
	return "", ""
}

// bareClaudeKeys are the keys that go to Claude Code without an address.
func (c Call) bareClaudeKeys() map[string]string {
	own := M{}
	if c.reads {
		own, _, _ = claudeSettings() // one that cannot be read names no address
	}
	given, bad := settingsOption(c.args)
	if own = both(own, given); bad != "" || claudeHasAddress(c.Env, c.Drop, own) {
		return nil
	}
	return claudeKeysOf(own, c.Env, c.Drop)
}

// settingsOption is the env that a --settings of Claude Code brings: its text,
// or a file. bad is the name of one that ajx cannot read.
func settingsOption(args []string) (env M, bad string) {
	for i, arg := range args {
		value, one := strings.CutPrefix(arg, "--settings=")
		if arg == "--settings" && i+1 < len(args) {
			value, one = args[i+1], true
		}
		if !one {
			continue
		}
		text, name := value, "its text"
		if !strings.HasPrefix(strings.TrimSpace(value), "{") {
			text, name = "", short(value)
			if filepath.IsAbs(value) { // else it lies in the workspace, which is not there yet
				text, _ = ownSettings(value)
			}
		}
		v, err := newScope().decode([]byte(text))
		if err != nil {
			return nil, name
		}
		env = util.MapOr(util.MapOr(v)["env"])
	}
	return env, ""
}

// Use is an address that the trial names for a worker, and the keys that this
// worker has beside it.
type Use struct {
	keys    map[string]string // name to value
	setting string            // the name of the setting and its place, never its value
	sure    bool              // the worker itself sends them there; else it can be for what it works on
	claude  bool
}

var (
	baseArg = regexp.MustCompile(`\b(openai_base_url|base_url)\s*=\s*["']?([^"',}\s]+)`)
	keyArg  = regexp.MustCompile(`\benv_key\s*=\s*["']?([A-Za-z0-9_]+)`)
)

// Uses are the addresses that the trial names for this worker.
func (c Call) Uses() (uses []Use) {
	_, isClaude := c.h.(*ClaudeCode)
	_, isCodex := c.h.(*Codex)
	_, own := c.h.(*Declarative)
	args := slices.Concat(c.args, util.Strings(c.Cell["args"]), util.Strings(c.Cell["permission_args"]))
	// [env] and the env of a cell can be for what the worker works on, the tables of the agent itself cannot
	sure := func(name string) bool {
		return own && slices.ContainsFunc([]string{"[adapters.", "[auth.", "the runner"}, func(of string) bool { return strings.HasPrefix(c.places[name], of) })
	}
	settings := M{}
	if c.reads && isClaude {
		settings, _, _ = claudeSettings()
	}
	claudes := isClaude || own && c.starts("claude")
	if place := c.places[claudeBase]; elsewhere(c.Env[claudeBase], anthropicAddress) { // a clean one may not read the starting files
		uses = append(uses, Use{claudeKeysOf(settings, c.Env, c.Drop), claudeBase + " in " + place, sure(claudeBase) || claudes && !strings.HasPrefix(place, startingFile), true})
	}
	if isClaude || own {
		given, bad := settingsOption(args)
		keys := claudeKeysOf(both(settings, given), c.Env, c.Drop)
		if bad != "" {
			uses = append(uses, Use{keys, "a --settings that ajx cannot read (" + bad + ")", false, true})
		} else if elsewhere(given[claudeBase], anthropicAddress) {
			uses = append(uses, Use{keys, claudeBase + " in --settings", claudes, true})
		}
	}
	key, name, _ := c.codexKeyOf()
	codexes := isCodex || own && c.starts("codex")
	if at := baseArg.FindStringSubmatch(strings.Join(args, "\n")); (isCodex || own) && at != nil && elsewhere(at[2], openaiAddress) {
		key, name := key, name
		if of := keyArg.FindStringSubmatch(strings.Join(args, "\n")); of != nil && at[1] == "base_url" {
			key, name = givenKey(of[1], c.Env, c.Drop), of[1]
		}
		uses = append(uses, Use{map[string]string{name: key}, at[1] + " in args", codexes, false})
	}
	if elsewhere(c.Env[openaiBase], openaiAddress) {
		keys := map[string]string{openaiKey: givenKey(openaiKey, c.Env, c.Drop), codexKey: givenKey(codexKey, c.Env, c.Drop)}
		if isCodex {
			keys[name] = key
		}
		uses = append(uses, Use{keys, openaiBase + " in " + c.places[openaiBase], sure(openaiBase) || isCodex && c.codexHasAddress(), false})
	}
	return uses
}

// KeyOfAnother is why this agent may not get a key: the trial names an address
// for it, for a worker alone (uses). who: "the reporter", "another cell", or ""
// for the account call of that very worker. note as in KeyElsewhere.
func (c Call) KeyOfAnother(uses []Use, who string) (why, note string) {
	var keys map[string]string
	cure := ""
	if c.claude {
		keys, cure = c.bareClaudeKeys(), c.claudeCure("")
	} else if c.codex {
		key, name, folder := c.codexKeyOf()
		setting, _, _, unread := c.codexSettings(key, folder)
		if c.codexHasAddress() || c.choosesProvider() || c.reads && (setting != "" || unread) { // that file says where it goes
			return "", ""
		}
		keys, cure = map[string]string{name: key}, c.codexCure(key, folder)
	}
	for _, use := range uses {
		name := sameKey(keys, use.keys)
		if use.claude != c.claude || name == "" {
			continue
		}
		text := "the trial names " + use.setting + " for the worker only, and " + who + " has the same key (" + name + ")" + cure
		switch {
		case who == "" && use.sure:
			return "the cell's own args name an address for the worker only (" + use.setting + "), and the call in which the agent then tells how the work went " +
				"has the same key (" + name + "). Move them to args = [...] in [auth." + c.Auth.Base().Profile + `] (type = "` + c.Auth.Name() + `")`, ""
		case use.sure && who == "the reporter":
			return text, ""
		case note == "":
			note = text + leave
		}
	}
	return "", note
}

// claudeKeysOf are the keys that Claude Code gets, by name: its settings win over
// the variables.
func claudeKeysOf(own M, env map[string]string, drop []string) map[string]string {
	keys := map[string]string{}
	for _, name := range claudeKeys {
		if key := util.OrStr(strings.TrimSpace(util.S(own[name])), givenKey(name, env, drop)); key != "" {
			keys[name] = key
		}
	}
	return keys
}

// sameKey is the name in a of a key that b has too; "" for none.
func sameKey(a, b map[string]string) string {
	for _, name := range util.SortedKeys(a) {
		if a[name] != "" && slices.Contains(slices.Collect(maps.Values(b)), a[name]) {
			return name
		}
	}
	return ""
}

// claudeHasAddress: this call knows where its key goes, or needs none.
func claudeHasAddress(env map[string]string, drop []string, own M) bool {
	for _, name := range []string{"ANTHROPIC_BASE_URL", "CLAUDE_CODE_USE_BEDROCK", "CLAUDE_CODE_USE_VERTEX", "CLAUDE_CODE_USE_FOUNDRY"} {
		if givenKey(name, env, drop) != "" || strings.TrimSpace(util.S(own[name])) != "" {
			return true
		}
	}
	return false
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
	if typ == "codex-chatgpt" { // Codex before 0.119.0 reads the variable, a later one the option
		if table = "[auth." + name + "]"; isReporter(cell) {
			text, table = text+`a sign-in for the reporter alone: auth = "report" under [reporter], and `, "[auth.report]"
			if len(auth.Base().Conf) > 0 {
				table += " as a copy of [auth." + name + "]"
			}
		}
		return text + table + ` with type = "codex-chatgpt", env = { ` + added + ` } and args = ["-c", 'openai_base_url="..."']` + more
	}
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

// callOf is the call that ctx starts.
func callOf(ctx *plugin.Ctx, h plugin.Harness) Call {
	_, local := ctx.Runner.(*LocalRunner)
	_, managed := ctx.Runner.(plugin.ManagedRunner)
	return NewCall(ctx.Spec, Call{Cell: ctx.Cell, Auth: ctx.Auth, Env: ctx.Env, Drop: callersDrop(ctx), Direct: ctx.Runner == nil || local || managed}, h)
}

func keyStays(ctx *plugin.Ctx, h plugin.Harness) error {
	if why, _ := callOf(ctx, h).KeyElsewhere(); why != "" {
		return errors.New(why)
	}
	return nil
}
