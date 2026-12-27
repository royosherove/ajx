package builtin

import (
	"errors"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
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

const claudeBase, claudeToken, codexToken = "ANTHROPIC_BASE_URL", "CLAUDE_CODE_OAUTH_TOKEN", "CODEX_ACCESS_TOKEN"

// NoCallersKey are the keys and addresses that only a trial can bring into a box.
var NoCallersKey = []string{"CODEX_API_KEY", codexToken, claudeToken, "ANTHROPIC_*", "CLAUDE_CODE_USE_*"}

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
	Cell     M
	Auth     plugin.Auth
	Env      map[string]string // what the trial gives it
	Drop     []string          // what of the caller's own does not get there
	Direct   bool              // it runs here: its command line and its variables get there together
	Boxed    bool              // it runs in a box: the caller's own keys and settings do not get there
	State    M                 // of the attempt, when there is one
	h        plugin.Harness
	output   string            // the trial's folder of attempts
	withheld []string          // the caller's own that would count before the sign-in
	args     []string          // those that each of its calls gets
	execute  []string          // the command of an [adapters.*] agent
	taken    []string          // what the sign-in takes away of the caller's own
	mends    bool              // a step of the trial may sign Codex in before this call
	helper   bool              // a command in the starting files gives the key
	fixture  string            // the starting files
	places   map[string]string // where the trial names an address
	claude, codex,
	reads, // the person's own settings
	unsure, // a command of the trial's own, which ajx does not know
	inBox bool // it would read them, but has not these
}

// NewCall completes c: the env of the cell's [adapters] and [environments]
// table, an address in the words of its runner or its adapter, and for Claude
// Code the settings in the starting files count too.
func NewCall(sp M, c Call, h plugin.Harness) Call {
	if c.Auth == nil {
		return c
	}
	cell, reporter := c.Cell, isReporter(c.Cell)
	c.output = util.S(util.Get(sp, "trial", "output_dir"))
	var runner M
	if !reporter {
		runner = util.MapOr(util.Or(cell["runner"], sp["runner"]))
	}
	env, handing := c.Env, plugin.RunnerWords(runner)
	if d, ok := h.(*Declarative); ok { // it hands over what its table has
		env = util.MergeEnv(env, util.StrMap(d.Conf["env"]))
		if cell["config"] != "user" {
			env = util.MergeEnv(env, util.StrMap(d.Conf["clean_env"]))
		}
		handing = append(handing, util.Strings(d.Conf["execute"])...)
	}
	c.withheld = plugin.Withheld(c.Auth, sp, cell, env, c.State, handing)
	c.Drop = slices.Concat(c.Drop, c.withheld)
	c.h, c.places, c.taken = h, map[string]string{}, c.Drop
	if c.Boxed {
		c.Drop = NoCallersKey
	}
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
	for _, step := range append(util.Maps(sp["setup"]), util.Maps(sp["preflight"])...) { // a clean worker has its copy by then
		c.mends = c.mends || (reporter || !clean) && (step["signs_in"] != nil || codexLogin.MatchString(util.S(step["run"])))
	}
	adapter, own := M{}, "[adapters."+util.S(cell["harness"])+"]"
	switch h := h.(type) {
	case *Codex:
		c.codex, c.reads = true, !clean && !util.Contains(slices.Concat(util.Strings(cell["args"]), c.args), "--ignore-user-config")
	case *ClaudeCode:
		c.claude, c.reads = true, !clean || !c.Auth.Base().IsolatesConfig && !util.Truthy(cell["agent_configuration"])
		if of := noUser.FindStringSubmatch(strings.Join(slices.Concat(c.args, util.Strings(cell["args"])), "\n")); of != nil && !strings.Contains(of[1], "user") {
			c.reads = false
		}
	case *Declarative:
		adapter = h.Conf
		give(util.StrMap(adapter["env"]), own, true)
		if clean {
			give(util.StrMap(adapter["clean_env"]), own, true)
		}
		c.execute = util.Strings(adapter["execute"])
		c.args = slices.Concat(c.execute, util.Strings(cell["args"]), c.args)
		// one that gives the agent a folder of its own is as a clean cell
		given, _ := c.wordsGive(util.Strings(adapter["execute"]))
		give(given, own, true)
		isolated := func(name, program, other string) bool {
			return !c.starts(other) && strings.Contains(c.Env[name], "{config_dir}") || c.starts(program) && strings.Contains(c.Env["HOME"], "{config_dir}")
		}
		c.codex = isolated("CODEX_HOME", "codex", "claude") || c.starts("codex") && util.Contains(c.args, "--ignore-user-config")
		c.claude = isolated("CLAUDE_CONFIG_DIR", "claude", "codex")
		c.unsure = !c.starts("codex") && !c.starts("claude")
	}
	if c.Boxed && c.reads { // shortcut: a docker runner that mounts ~/.claude does read it, until one asks for more
		c.reads, c.inBox = false, true
	}
	if reporter {
		return c
	}
	words, handed := c.wordsGive(plugin.RunnerWords(runner))
	for name, value := range words {
		place := "the runner"
		if handed[name] {
			place = util.OrStr(c.places[name], "your shell")
		}
		give(map[string]string{name: value}, place, true)
	}
	if c.fixture = util.S(util.Get(sp, "task", "fixture_dir")); c.fixture != "" && c.claude && !c.unsure {
		for _, name := range []string{"settings.json", "settings.local.json"} {
			text, _ := ownSettings(filepath.Join(c.fixture, ".claude", name))
			if v, err := newScope().decode([]byte(text)); err == nil { // it wins over all of these
				give(util.StrMap(util.MapOr(util.MapOr(v)["env"])), startingFile+name, true)
				c.helper = c.helper || settingsEnv(v)[keyHelper] == true
			}
		}
	}
	return c
}

const startingFile = "the starting files, .claude/"

var (
	wordGiven = regexp.MustCompile(`\b(ANTHROPIC_BASE_URL|ANTHROPIC_API_KEY|ANTHROPIC_AUTH_TOKEN|OPENAI_BASE_URL|OPENAI_API_KEY|CODEX_API_KEY|CLAUDE_CODE_OAUTH_TOKEN|CODEX_ACCESS_TOKEN|CODEX_HOME|CLAUDE_CONFIG_DIR)=["']?(\$\{[^}]*\}|[^\s"';&|)]+)`)
	shellRef  = regexp.MustCompile(`^\$(?:([A-Za-z_]\w*)|\{([A-Za-z_]\w*)(?::?-([^}]*))?\})$`)
	wordNamed = regexp.MustCompile(`^(ANTHROPIC_BASE_URL|ANTHROPIC_API_KEY|ANTHROPIC_AUTH_TOKEN|OPENAI_BASE_URL|OPENAI_API_KEY|CODEX_API_KEY|CLAUDE_CODE_OAUTH_TOKEN|CODEX_ACCESS_TOKEN)$`)
	noUser    = regexp.MustCompile(`(?m)^--setting-sources[=\n](.*)$`)
)

// wordsGive are the variables that these words set: docker takes the value that
// its own caller has, and so does a shell for $NAME (handed).
func (c Call) wordsGive(words []string) (out map[string]string, handed map[string]bool) {
	out, handed = map[string]string{}, map[string]bool{}
	give := func(word string, named bool) {
		for _, at := range wordGiven.FindAllStringSubmatch(word, -1) {
			out[at[1]], handed[at[1]] = at[2], false
			if of := shellRef.FindStringSubmatch(at[2]); of != nil { // else it keeps its $, and ajx cannot tell
				v := givenKey(of[1]+of[2], c.Env, c.taken)
				handed[at[1]] = v != "" && of[1]+of[2] == at[1]
				if v = util.OrStr(v, of[3]); v != "" || strings.HasSuffix(at[1], "_URL") || strings.Contains(at[2], "-") {
					out[at[1]] = v
				}
			}
		}
		if v := givenKey(word, c.Env, c.taken); named && v != "" && wordNamed.MatchString(word) {
			out[word], handed[word] = v, true
		}
	}
	for i, word := range words {
		option, value, one := strings.Cut(word, "=")
		if !one && i > 0 {
			option, value = words[i-1], word
		}
		if option == "--env-file" {
			text, _ := ownSettings(value)
			for _, line := range strings.Split(text, "\n") {
				if line = strings.TrimSpace(line); !strings.HasPrefix(line, "#") {
					give(line, true)
				}
			}
			continue
		}
		give(word, false)
		give(value, option == "-e" || option == "--env")
	}
	return out, handed
}

// starts: a command of the trial's own names this program.
func (c Call) starts(program string) bool {
	i := slices.IndexFunc(c.execute, func(word string) bool { return filepath.Base(word) == program })
	return i == 0 || i > 0 && !strings.HasPrefix(c.execute[i-1], "-")
}

// KeyElsewhere is why this agent may not get its API key: the key goes without
// an address, and the person's own settings, which the agent does not read, send
// this very key to another one. note is a line for what ajx cannot tell for
// sure. No value of a setting is told.
func (c Call) KeyElsewhere() (why, note string) {
	if a, ok := c.Auth.(*CodexChatGPT); ok && !c.Boxed && (c.codex || c.starts("codex")) {
		if why := a.noAccount(c); why != "" && !c.mends {
			return why, ""
		}
	}
	why, note = c.keyElsewhere()
	return why, util.OrStr(util.OrStr(c.payerChanges(), note), util.OrStr(c.onlyLogin(), c.tokenFirst()))
}

// LoginAlone stands in what onlyLogin says.
const LoginAlone = " names the login that the agent itself saved, and "

// onlyLogin: the trial names the login that the agent saved. ajx cannot tell
// whether there is one, and until now a key of the shell paid.
func (c Call) onlyLogin() string {
	kept := plugin.Kept(c.Auth, c.withheld)
	if c.Boxed || len(kept) == 0 || plugin.PayerOf[c.Auth.Name()] != "login" || len(plugin.GivenBeforeLogin(c.Auth, c.Env)) > 0 {
		return ""
	}
	return "auth " + c.Auth.Base().Profile + LoginAlone + notUsed(kept) + ". To use it, " + plugin.PayWith(c.Auth, kept[0])
}

const TokenFirst = "ANTHROPIC_AUTH_TOKEN in your shell pays, not ANTHROPIC_API_KEY" // stands in what tokenFirst says

func (c Call) tokenFirst() string { // the type is for both, the shell has both, and the trial names neither
	if c.Auth == nil || c.Auth.Name() != "anthropic-api" || c.Boxed || !c.claude && !c.starts("claude") {
		return ""
	}
	for _, name := range []string{"ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_API_KEY"} {
		if strings.TrimSpace(c.Env[name]) != "" || strings.TrimSpace(os.Getenv(name)) == "" || util.Dropped(name, c.Drop) || util.Contains(util.Strings(c.Auth.Base().Conf["required_env"]), name) {
			return ""
		}
	}
	return "auth " + c.Auth.Base().Profile + ": " + TokenFirst + ", because Claude Code takes the token first. To pay with the key, " + plugin.PayWith(c.Auth, "ANTHROPIC_API_KEY")
}

func (c Call) keyElsewhere() (why, note string) {
	if c.codex {
		why, note = c.codexElsewhere()
	} else if c.claude {
		why, note = c.claudeElsewhere()
	}
	if (c.unsure || c.inBox) && why != "" {
		return "", why + leave
	}
	if why == "" && note == "" {
		why, note = c.loginElsewhere()
	}
	return why, note
}

// loginElsewhere is the same from the other side: a login (of Claude or ChatGPT,
// or its token) goes to an address that is not its own. Who does that on
// purpose gets a line. It is refused when the address belongs to a key of the
// shell that this sign-in takes away.
func (c Call) loginElsewhere() (why, note string) {
	_, isClaude := c.h.(*ClaudeCode)
	_, isCodex := c.h.(*Codex)
	const goes = " goes to another address by "
	const fine = ". Leave it as it is when you mean that; else take the address away"
	if isClaude || c.starts("claude") {
		own, file := M{}, ""
		if c.reads || !isClaude && !c.claude {
			own, file, _ = claudeSettings(c.Env["CLAUDE_CONFIG_DIR"])
		}
		given, _ := settingsOption(slices.Concat(c.args, util.Strings(c.Cell["args"])), c.fixture)
		login := "your Claude login"
		if givenKey(claudeToken, c.Env, c.Drop) != "" {
			login = "the login in " + claudeToken
		} else if (file == "" || c.Boxed) && len(claudeKeysOf(M{}, c.Env, c.Drop)) == 0 {
			return "", "" // there is none
		}
		place := util.OrStr(c.places[claudeBase], "your shell")
		if util.S(given[claudeBase]) != "" {
			place = "--settings"
		} else if util.S(own[claudeBase]) != "" {
			place = file
		}
		own = both(own, given)
		address := util.OrStr(util.S(own[claudeBase]), givenKey(claudeBase, c.Env, c.Drop))
		keys, shell := claudeKeysOf(own, c.Env, c.Drop), claudeKeysOf(M{}, nil, nil)
		if token := keys[claudeKeys[0]]; token != "" { // it goes before the key
			keys = map[string]string{claudeKeys[0]: token}
		}
		if name := sameKey(keys, keys); len(keys) > 0 && !strings.Contains(keys[name], "$") && elsewhere(address, anthropicAddress) && place == "your shell" && len(shell) > 0 && sameKey(keys, shell) == "" && !claudeInCloud(c.Env, c.Drop, own) {
			return "", "the key of auth " + c.Auth.Base().Profile + " (" + name + ")" + goes + claudeBase + " in your shell, which is there for another key" + fine
		}
		if !elsewhere(address, anthropicAddress) || len(keys) > 0 || claudeInCloud(c.Env, c.Drop, own) || own[keyHelper] == true || c.helper {
			return "", ""
		}
		if name := sameKey(shell, shell); place == "your shell" && name != "" {
			at, how := "[auth."+c.Auth.Base().Profile+"]", ` and unset = ["`+claudeBase+`"]`
			if util.Truthy(c.Auth.Base().Conf["unset"]) {
				how = ` and "` + claudeBase + `" added to its unset`
			}
			if alone(c.Cell, c.Auth) {
				copied := ""
				if len(c.Auth.Base().Conf) > 0 {
					copied = " as a copy of " + at
				}
				at = `a sign-in for the reporter alone: auth = "report" under [reporter], and [auth.report]` + copied
			}
			return login + " would go to the " + claudeBase + " of your shell, which is there for its " + name + ": auth " + c.Auth.Base().Profile +
				" takes only that key away. Write " + at + ` with type = "` + c.Auth.Name() + `"` + how, ""
		}
		return "", login + goes + claudeBase + " in " + place + fine
	}
	_, api := c.Auth.(*OpenAIAPI)
	key, name, _ := c.codexKeyOf()
	if shell := strings.TrimSpace(os.Getenv(openaiKey)); isCodex && api && key != "" && !strings.Contains(key, "$") && shell != "" && shell != key && c.Env[openaiBase] == "" &&
		elsewhere(givenKey(openaiBase, c.Env, c.taken), openaiAddress) {
		return "", "the key of auth " + c.Auth.Base().Profile + " (" + name + ")" + goes + openaiBase + " in your shell, which is there for another key" + fine
	}
	if !isCodex && !c.starts("codex") || api || givenKey(codexKey, c.Env, c.Drop) != "" {
		return "", ""
	}
	reads := c.reads || !isCodex && !c.codex
	a, saved := c.Auth.(*CodexChatGPT)
	file, folder := c.configFile(""), ""
	if folder = filepath.Dir(file); saved {
		folder = filepath.Dir(a.SignInSource())
	}
	login := "the login in " + codexToken
	if givenKey(codexToken, c.Env, c.Drop) == "" {
		if key, there := savedKey(folder); key != "" || !there || c.inBox || !saved && !reads {
			return "", ""
		}
		login = "the login in " + short(filepath.Join(folder, "auth.json"))
	}
	var conf M
	home := ""
	if text, _ := ownSettings(file); reads {
		home = filepath.Dir(file)
		_, _ = toml.Decode(util.TOMLText(text), &conf)
	}
	place := "args"
	if at, _, _, _ := codexSendsElsewhere(conf); at != "" {
		place = short(file)
	}
	if setting, _, _, own := codexSendsElsewhere(codexArgs(conf, slices.Concat(c.args, util.Strings(c.Cell["args"])), home)); setting != "" && own {
		return "", login + goes + setting + " in " + place + fine
	}
	if elsewhere(c.Auth.Env()[openaiBase], openaiAddress) {
		return "", login + goes + openaiBase + " in " + c.places[openaiBase] + " when Codex is older than 0.119.0; a newer one does not read it" + fine
	}
	return "", ""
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
		if key == "" && !c.inBox && givenKey(codexToken, c.Env, c.Drop) == "" { // a token goes before the file, and is not for another address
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
	_, openai := c.Auth.(*OpenAIAPI) // it does so itself
	if _, codex := c.h.(*Codex); openai || !codex || c.reads || !c.Direct || c.choosesProvider() {
		return ""
	}
	base := strings.TrimSpace(c.Auth.Env()[openaiBase])
	beside := strings.TrimSpace(c.Auth.Env()[openaiKey]) // another key than Codex's: the address is for that one
	if key, _, _ := c.codexKeyOf(); key == "" || beside != "" && beside != key || !plainAddress.MatchString(base) {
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

// openaiVariable is the OPENAI_BASE_URL of the trial or the caller, for a key
// beside it: in a box only the trial's.
func (c Call) openaiVariable() string {
	if _, ok := c.Auth.(*OpenAIAPI); ok || c.Boxed { // openai-api takes the caller's itself
		return c.Env[openaiBase]
	}
	return givenKey(openaiBase, c.Env, nil)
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
	setting, file, keys, unread := c.codexSettings(folder)
	switch {
	case c.reads && (setting != "" || unread):
		return "", ""
	case unread:
		return "", cannotRead(file)
	case setting != "" && util.Contains(keys, key):
		return setting + " in " + file + " sends this key (" + name + ") to another address, and this agent does not read that file" + cure, ""
	case key != "" && elsewhere(c.openaiVariable(), openaiAddress) && (util.OrStr(givenKey(openaiKey, c.Env, c.Drop), key) == key ||
		c.Auth.Env()[codexKey] != "" && c.Auth.Env()[openaiBase] != ""): // it can be for what the agent works on
		return "", openaiBase + " in " + util.OrStr(c.places[openaiBase], "your shell") + " is a variable that Codex reads only before 0.119.0, and this agent has a key (" + name + ")" + cure + leave
	case setting != "" && len(keys) == 0 && folder == "":
		return "", setting + " in " + file + " names another address, and this agent, which has a key (" + name + "), does not read that file" + cure + leave
	case setting != "" && folder != "":
		return "", setting + " in " + file + " names another address, and this agent does not read that file: it uses the sign-in in " +
			short(filepath.Join(folder, "auth.json")) + ", at OpenAI. For the other address use the auth type codex-provider"
	}
	return "", ""
}

// configFile is the config.toml beside the sign-in, else the one that the agent
// reads, else the person's own.
func (c Call) configFile(folder string) string {
	home := ""
	if a, ok := c.Auth.(*CodexChatGPT); ok && c.reads {
		home = filepath.Dir(a.SignInSource())
	} else if c.reads {
		home = c.Env["CODEX_HOME"]
	}
	return filepath.Join(util.OrStr(util.OrStr(folder, home), util.OwnCodexHome()), "config.toml")
}

// codexSettings is where that file sends which keys of the person.
func (c Call) codexSettings(folder string) (setting, file string, keys []string, unread bool) {
	path := c.configFile(folder)
	text, bad := ownSettings(path)
	var conf M
	if _, err := toml.Decode(util.TOMLText(text), &conf); err != nil || bad != "" {
		return "", short(path), nil, true
	}
	setting, names, keys, own := codexSendsElsewhere(conf)
	if own { // CODEX_API_KEY or the one that `codex login` saved, else OPENAI_API_KEY (before 0.35.0)
		saved, there := savedKey(filepath.Dir(path))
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
	return setting, short(path), slices.DeleteFunc(keys, func(key string) bool { return key == "" }), false
}

var codexLogin = regexp.MustCompile(`\bcodex\b.*\blogin\b|\bauth\.json\b`)

// codexProviderOf is the model provider that this configuration chooses.
func codexProviderOf(conf M) string {
	profile := util.MapOr(util.MapOr(conf["profiles"])[util.S(conf["profile"])])
	return util.OrStr(strings.TrimSpace(util.S(profile["model_provider"])), util.OrStr(strings.TrimSpace(util.S(conf["model_provider"])), "openai"))
}

// codexSendsElsewhere is the setting by which Codex goes to an address that is
// not OpenAI's, "" for none; the variables and the texts that hold a key for it;
// and whether the key of Codex itself goes there (own).
func codexSendsElsewhere(conf M) (setting string, names, keys []string, own bool) {
	text := func(v any) string { return strings.TrimSpace(util.S(v)) }
	provider := codexProviderOf(conf)
	setting, address, own := "openai_base_url", conf["openai_base_url"], true
	if provider != "openai" {
		def := util.MapOr(util.MapOr(conf["model_providers"])[provider])
		setting, address = "model_provider", def["base_url"]
		names, keys = []string{text(def["env_key"])}, []string{text(def["experimental_bearer_token"])}
		own = names[0] == "" && def["requires_openai_auth"] == true // else env_key goes first
		for _, v := range util.MapOr(def["env_http_headers"]) {
			names = append(names, text(v))
		}
		for _, v := range util.MapOr(def["http_headers"]) {
			keys = append(keys, strings.TrimPrefix(text(v), "Bearer "))
		}
	}
	if !elsewhere(address, openaiAddress) {
		return "", nil, nil, false
	}
	return setting, names, keys, own
}

// How a text of the trial or of a config.toml names a variable, and a header that
// carries a secret.
var (
	keyFrom     = regexp.MustCompile(`\b(?:env_key|bearer_token_env_var)["']*[\s\v]*=["'\s\v]*([A-Za-z_]\w*)`)
	headersFrom = regexp.MustCompile(`\benv_http_headers(["']*[\s\v]*=[\s\v]*\{[^}]*|["']*[\s\v]*\][^\[]*|\.[^=\n]*=["'\s\v]*\w+)`)
	tomlComment = regexp.MustCompile(`("""(?s:\\.|[^\\])*?"""|'''(?s:.)*?'''|"(?:\\.|[^"\\\n])*"|'[^'\n]*')|#[^\n]*`) // a bracket in it would end a list
	varsFrom    = regexp.MustCompile(`\benv_vars["']*[\s\v]*=[\s\v]*\[([^\]]*)`)
	varName     = regexp.MustCompile(`[A-Za-z_]\w*`)
	headerFrom  = regexp.MustCompile(`([\w-]+)["']*[\s\v]*=["'\s\v]*([A-Za-z_]\w*)`)
	keyHeader   = regexp.MustCompile(`(?i)(?:^|[-_])(?:api)?(?:key|token|secret|password|auth|authorization|cookie)$`)
	handsOver   = regexp.MustCompile(`[\s\v"'](?:--(?:set)?env\b|--preserve-env=|-[A-Za-z]*?e)[=\s\v"',]*([A-Za-z_]\w*(?:,[A-Za-z_]\w*)*)`)
	jsonEscape  = regexp.MustCompile(`\\.`)
)

var (
	passwordName = regexp.MustCompile(`PASS|PWD|PW|PIN|SECRET`)
	placeholder  = regexp.MustCompile(`^([a-z]{1,8}|[0-9]{1,9})$`)
)

// Placeholder is a short word or a number beside KEY or TOKEN in a settings file:
// ANTHROPIC_AUTH_TOKEN=lmstudio, MAX_MCP_OUTPUT_TOKENS=100000. It is no secret.
func Placeholder(name, value string) bool {
	return !passwordName.MatchString(strings.ToUpper(name)) && placeholder.MatchString(value)
}

// NamedIn are the variables from which Codex takes a key (keys): in the
// config.toml of the person or of the project in folder, or in an option that the
// trial has; and those that can hold a secret or not: for its other headers, what
// its MCP servers get, and what a runner or a command of the trial hands over by name.
func NamedIn(sp M, folder string) (keys, others []string) {
	holders := append([]M{sp, util.MapOr(sp["reporter"])}, util.Maps(sp["cells"])...)
	trial := util.Compact(sp["runner"])
	for _, name := range []string{"reporter", "auth", "adapters", "environments", "cells"} {
		trial += "\n" + util.Compact(sp[name])
		for _, one := range util.Map(sp[name]) {
			holders = append(holders, util.MapOr(one))
		}
	}
	trial = jsonEscape.ReplaceAllString(trial, " ") // a quote or a line end in a text: a blank
	homes, text := []string{util.OwnCodexHome()}, trial
	for _, one := range holders {
		if home, err := util.CodexHome(one["codex_home"], util.MapOr(one["env"])["CODEX_HOME"]); err == nil && home != "" {
			homes = append(homes, home)
		}
	}
	if folder != "" {
		homes = append(homes, filepath.Join(folder, ".codex"))
	}
	for _, home := range util.Uniq(homes) {
		files, _ := os.ReadDir(home)
		for _, file := range files { // with the profiles, which are files beside it in newer versions
			if strings.HasSuffix(file.Name(), "config.toml") {
				own, _ := ownSettings(filepath.Join(home, file.Name()))
				text += "\n" + tomlComment.ReplaceAllString(own, "$1")
			}
		}
	}
	for _, m := range keyFrom.FindAllStringSubmatch(text, -1) {
		keys = append(keys, m[1])
	}
	for _, m := range handsOver.FindAllStringSubmatch(trial, -1) {
		others = append(others, strings.Split(m[1], ",")...)
	}
	for _, m := range varsFrom.FindAllStringSubmatch(text, -1) {
		for _, name := range varName.FindAllString(m[1], -1) {
			if !Placeholder(name, os.Getenv(name)) {
				others = append(others, name)
			}
		}
	}
	for _, found := range headersFrom.FindAllStringSubmatch(text, -1) {
		for _, m := range headerFrom.FindAllStringSubmatch(found[1], -1) {
			if keyHeader.MatchString(m[1]) || util.TypedSecret(m[2]) {
				keys = append(keys, m[2])
			} else {
				others = append(others, m[2])
			}
		}
	}
	return keys, others
}

var profileArg = regexp.MustCompile(`^(?:--profile(?:=|$)|-p=?)(.*)$`)

// codexArgs is conf with what the options of a command line set over it. A profile
// is a table of config.toml, in newer versions a file beside it (in home, if read).
func codexArgs(conf M, args []string, home string) M {
	profile := func(i int) (string, bool) {
		of := profileArg.FindStringSubmatch(args[i])
		if of != nil && of[1] == "" && i+1 < len(args) {
			of[1] = args[i+1]
		}
		return strings.Join(of[min(len(of), 1):], ""), of != nil
	}
	for i := range args { // each -c goes over such a file, wherever it stands
		var file M
		if name, one := profile(i); one && home != "" && name == filepath.Base(name) {
			text, _ := ownSettings(filepath.Join(home, name+".config.toml"))
			_, _ = toml.Decode(util.TOMLText(text), &file)
		}
		conf = deep(conf, file)
	}
	for i, arg := range args {
		value, one := strings.CutPrefix(arg, "--config=")
		if arg == "-c" || arg == "--config" {
			value, one = "", i+1 < len(args)
			if one {
				value = args[i+1]
			}
		} else if !one && strings.HasPrefix(arg, "-c") {
			value, one = strings.TrimPrefix(arg[2:], "="), true
		}
		if name, named := profile(i); named {
			value, one = "profile="+name, true
		}
		name, text, _ := strings.Cut(value, "=")
		var set M
		if _, err := toml.Decode(value, &set); one && err != nil { // as Codex does: then it is a text
			set = nil
			_, _ = toml.Decode(name+" = "+strconv.Quote(strings.TrimSpace(text)), &set)
		}
		conf = deep(conf, set)
	}
	return conf
}

func deep(a, b M) M {
	out := both(a, nil)
	for name, v := range b {
		if old, ok := out[name].(M); ok && util.Map(v) != nil {
			v = deep(old, util.Map(v))
		}
		out[name] = v
	}
	return out
}

// savedKey is the API key that `codex login` saved in this folder, "" for
// another sign-in, and whether there is one at all.
func savedKey(folder string) (key string, there bool) {
	data, _ := ownSettings(filepath.Join(folder, "auth.json"))
	v, err := newScope().decode([]byte(data))
	if err != nil {
		return "", false
	}
	mode := util.S(util.MapOr(v)["auth_mode"])
	for _, other := range []string{"personal_access_token", "bedrock_api_key", "bedrock_access_keys"} { // they go before the key when no mode is named
		if mode == "" && util.MapOr(v)[other] != nil {
			mode = other
		}
	}
	if mode != "" && !strings.EqualFold(mode, "apikey") {
		return "", true
	}
	return strings.TrimSpace(util.S(util.MapOr(v)[openaiKey])), true
}

func (c Call) claudeCure(more string) string {
	return addressCure(c.Cell, c.Auth, claudeBase, c.Auth.Name(), "https://api.anthropic.com", "", more)
}

func (c Call) claudeElsewhere() (why, note string) {
	keys := c.bareClaudeKeys()
	own, file, bad := claudeSettings("")
	if at := c.Env["CLAUDE_CONFIG_DIR"]; c.reads && (at == "" || short(filepath.Join(at, "settings.json")) == file) {
		own, bad = M{}, false // it reads them
	}
	if len(keys) == 0 {
		return "", ""
	}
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
		own, _, _ = claudeSettings(c.Env["CLAUDE_CONFIG_DIR"]) // one that cannot be read names no address
	}
	given, bad := settingsOption(c.args, c.fixture)
	if own = both(own, given); bad != "" || claudeHasAddress(c.Env, c.Drop, own) {
		return nil
	}
	return claudeKeysOf(own, c.Env, c.Drop)
}

// settingsOption is the env that a --settings of Claude Code brings: its text,
// or a file. bad is the name of one that ajx cannot read.
func settingsOption(args []string, dir string) (env M, bad string) {
	for i, arg := range args {
		value, one := strings.CutPrefix(arg, "--settings=")
		if arg == "--settings" && i+1 < len(args) {
			value, one = args[i+1], true
		}
		if !one {
			continue
		}
		text, name := value, "its text"
		if fileName.MatchString(value) {
			text, name = "", short(value)
			if !filepath.IsAbs(value) && dir != "" { // it lies in the workspace, which is not there yet
				value = filepath.Join(dir, value)
			}
			if filepath.IsAbs(value) {
				text, _ = ownSettings(value)
			}
		}
		v, err := newScope().decode([]byte(text))
		if err != nil {
			return nil, name
		}
		env = settingsEnv(v)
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
	baseArg  = regexp.MustCompile(`\b(openai_base_url|base_url)\s*=\s*["']?([^"',}\s]+)`)
	fileName = regexp.MustCompile(`^[\w./~ -]+$`) // else it can be a text with a key in it
)

// Uses are the addresses that the trial names for this worker.
func (c Call) Uses() (uses []Use) {
	_, isClaude := c.h.(*ClaudeCode)
	_, isCodex := c.h.(*Codex)
	_, own := c.h.(*Declarative)
	args := slices.Concat(c.args, util.Strings(c.Cell["args"]), util.Strings(c.Cell["permission_args"]))
	// [env] and the env of a cell can be for what the worker works on, the tables of the agent itself cannot
	sure := func(name string) bool {
		return own && !strings.Contains(c.Env[name], "$") && slices.ContainsFunc([]string{"[adapters.", "[auth.", "the runner"}, func(of string) bool { return strings.HasPrefix(c.places[name], of) })
	}
	settings := M{}
	if c.reads && isClaude {
		file := ""
		if settings, file, _ = claudeSettings(c.Env["CLAUDE_CONFIG_DIR"]); elsewhere(settings[claudeBase], anthropicAddress) {
			uses = append(uses, Use{claudeKeysOf(settings, c.Env, c.Drop), claudeBase + " in " + file, true, true})
		}
	}
	claudes := (isClaude || own && c.starts("claude")) && !claudeInCloud(c.Env, c.Drop, settings)
	if place := c.places[claudeBase]; elsewhere(c.Env[claudeBase], anthropicAddress) { // a clean one may not read the starting files
		uses = append(uses, Use{claudeKeysOf(settings, c.Env, c.Drop), claudeBase + " in " + place, sure(claudeBase) && !claudeInCloud(c.Env, c.Drop, settings) || claudes && !strings.HasPrefix(place, startingFile) && !strings.Contains(c.Env[claudeBase], "$"), true})
	}
	if isClaude || own {
		given, bad := settingsOption(args, c.fixture)
		keys := claudeKeysOf(both(settings, given), c.Env, c.Drop)
		if bad != "" {
			uses = append(uses, Use{keys, "a --settings that ajx cannot read (" + bad + ")", false, true})
		} else if elsewhere(given[claudeBase], anthropicAddress) {
			uses = append(uses, Use{keys, claudeBase + " in --settings", claudes, true})
		}
	}
	key, name, folder := c.codexKeyOf()
	if isCodex || own && c.starts("codex") {
		var conf M
		home, place, at := "", "args", ""
		if c.reads {
			at = filepath.Dir(c.configFile(folder))
			_, home, _, _ = c.codexSettings(folder)
			text, _ := ownSettings(c.configFile(folder))
			_, _ = toml.Decode(util.TOMLText(text), &conf)
		}
		setting, names, texts, itself := codexSendsElsewhere(codexArgs(conf, args, at))
		if at, _, _, _ := codexSendsElsewhere(conf); at != "" && at == setting {
			place = home
		}
		keys := map[string]string{}
		for _, of := range names {
			keys[of] = givenKey(of, c.Env, c.Drop)
		}
		for _, text := range texts {
			keys["its text "+strconv.Itoa(len(keys))] = text
		}
		if itself {
			keys[name] = key
		}
		if setting != "" {
			uses = append(uses, Use{keys, setting + " in " + place, true, false})
		}
	}
	if elsewhere(c.Env[openaiBase], openaiAddress) {
		keys := map[string]string{openaiKey: givenKey(openaiKey, c.Env, c.Drop), codexKey: givenKey(codexKey, c.Env, c.Drop)}
		if keys[openaiKey] != "" { // else the address is beside another key
			delete(keys, codexKey)
		}
		if isCodex && (keys[openaiKey] == "" || c.codexHasAddress()) {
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
		setting, _, _, unread := c.codexSettings(folder)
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
		// Claude Code takes the token before the key
		sure := use.sure && (!c.claude || util.OrStr(use.keys[claudeKeys[0]], keys[name]) == keys[name])
		text := "the trial names " + use.setting + " for the worker only, and " + who + " has the same key (" + name + ")" + cure
		switch {
		case who == "" && sure:
			return "the cell's own args name an address for the worker only (" + use.setting + "), and the call in which the agent then tells how the work went " +
				"has the same key (" + name + "). Move them to args = [...] in [auth." + c.Auth.Base().Profile + `] (type = "` + c.Auth.Name() + `")`, ""
		case sure && who == "the reporter":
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
	names := util.SortedKeys(a)
	slices.Reverse(names) // the token of Claude Code goes before its key
	for _, name := range names {
		if a[name] != "" && slices.Contains(slices.Collect(maps.Values(b)), a[name]) {
			return name
		}
	}
	return ""
}

// claudeHasAddress: this call knows where its key goes, or needs none.
func claudeHasAddress(env map[string]string, drop []string, own M) bool {
	return util.S(own[claudeBase]) != "" || givenKey(claudeBase, env, drop) != "" || claudeInCloud(env, drop, own)
}

// claudeInCloud: it sends no key of Anthropic's at all.
func claudeInCloud(env map[string]string, drop []string, own M) bool {
	return slices.ContainsFunc([]string{"CLAUDE_CODE_USE_BEDROCK", "CLAUDE_CODE_USE_VERTEX", "CLAUDE_CODE_USE_FOUNDRY"}, func(name string) bool {
		v := util.OrStr(strings.TrimSpace(util.S(own[name])), givenKey(name, env, drop))
		return v != "" && !util.Contains([]string{"0", "false", "no", "off"}, strings.ToLower(v))
	})
}

// claudeSettings is the env of the person's own Claude Code settings. bad: the
// file is there and cannot be read. folder: the one that the trial names, if any.
func claudeSettings(folder string) (own M, file string, bad bool) {
	path := filepath.Join(util.OrStr(util.OrStr(folder, os.Getenv("CLAUDE_CONFIG_DIR")), filepath.Join(util.Home(), ".claude")), "settings.json")
	text, unread := ownSettings(path)
	if text == "" {
		return M{}, short(path), unread != ""
	}
	v, err := newScope().decode([]byte(text))
	return settingsEnv(v), short(path), err != nil
}

const keyHelper = "" // no variable has this name

// settingsEnv is the env of a settings file; keyHelper is true in it when a
// command of the person gives the key.
func settingsEnv(v any) M {
	env := both(util.MapOr(util.MapOr(v)["env"]), nil)
	if util.S(util.MapOr(v)["apiKeyHelper"]) != "" {
		env[keyHelper] = true
	}
	return env
}

func givenKey(name string, env map[string]string, drop []string) string {
	v, named := env[name]
	if !named && !util.Dropped(name, drop) {
		v = os.Getenv(name)
	}
	return strings.TrimSpace(v)
}

// alone: the reporter has no sign-in of its own yet.
func alone(cell M, auth plugin.Auth) bool { return isReporter(cell) && auth.Base().Profile != "report" }

func isReporter(cell M) bool { return cell["id"] == "reporter" && cell["environment"] == nil }

// addressCure: the reporter gets a sign-in of its own, so that a finished attempt
// stays as it was recorded. It never tells a key. held: the caller's own variable
// that holds the key, for a type that takes it under another name.
func addressCure(cell M, auth plugin.Auth, variable, typ, itself, held, more string) string {
	name, table := auth.Base().Profile, "[auth."+auth.Base().Profile+"]"
	text := ", so the key of auth " + name + " would go to the provider's own address (" + itself + "). Write the right one (that one counts too) as " + variable + " in "
	added := variable + ` = "..."`
	if typ == "codex-chatgpt" { // Codex before 0.119.0 reads the variable, a later one the option
		if table = "[auth." + name + "]"; alone(cell, auth) {
			text, table = text+`a sign-in for the reporter alone: auth = "report" under [reporter], and `, "[auth.report]"
			if len(auth.Base().Conf) > 0 {
				table += " as a copy of [auth." + name + "]"
			}
		}
		return text + table + ` with type = "codex-chatgpt", env = { ` + added + ` } and args = ["-c", 'openai_base_url="..."']` + more
	}
	if auth.Name() == typ && len(auth.Base().Conf) > 0 { // the old table can hold more that counts: its key, unset, args
		if alone(cell, auth) {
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
	if alone(cell, auth) {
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

// boxed: in an environment or a docker runner nothing of the caller's own reaches
// the agent of this call.
func boxed(ctx *plugin.Ctx) bool {
	_, docker := ctx.Runner.(*DockerRunner)
	return docker || ctx.EnvironmentProfile != nil
}

// callersDrop is what of the caller's own variables does not reach it.
func callersDrop(ctx *plugin.Ctx) []string {
	if boxed(ctx) {
		return NoCallersKey
	}
	return slices.Concat(ctx.UnsetEnv, plugin.WithheldFrom(ctx, ctx.Env))
}

// callOf is the call that ctx starts.
func callOf(ctx *plugin.Ctx, h plugin.Harness) Call {
	_, local := ctx.Runner.(*LocalRunner)
	_, managed := ctx.Runner.(plugin.ManagedRunner)
	return NewCall(ctx.Spec, Call{Cell: ctx.Cell, Auth: ctx.Auth, Env: ctx.Env, Drop: ctx.UnsetEnv, State: ctx.State, Boxed: boxed(ctx), Direct: ctx.Runner == nil || local || managed}, h)
}

func keyStays(ctx *plugin.Ctx, h plugin.Harness) error {
	if why, _ := callOf(ctx, h).KeyElsewhere(); why != "" {
		return errors.New(why)
	}
	return nil
}
