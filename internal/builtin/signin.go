package builtin

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/royosherove/ajx/internal/plugin"
	"github.com/royosherove/ajx/internal/util"
)

// SignInState is what doctor can tell about an agent's sign-in without a model
// call and without reading a secret.
type SignInState int

const (
	SignInUnknown SignInState = iota // not a built-in agent: AJX knows no way to ask it
	SignInNone                       // the simulated agent: there is no sign-in
	SignInShown                      // the provider answered with who this is
	SignInGiven                      // a sign-in is there; whether the provider takes it is open
	SignInOpen                       // nothing here can tell
	SignInOut                        // there is no sign-in, or it has ended
)

// SignIn is one answer: the state, and what a person reads about it.
type SignIn struct {
	State SignInState
	Text  string
}

// AskedAWS is the answer for an identity that aws gave: a failure is open when
// Claude Code gets its AWS sign-in from its own settings.
func AskedAWS(q SignInQuery, failed bool) SignIn {
	if failed && q.Harness.Name() == "claude-code" && !util.Truthy(q.Auth.Base().Conf["identity_cmd"]) && AWSFromSettings(q) {
		return SignIn{SignInOpen, awsFromSettings}
	}
	return SignIn{State: SignInShown}
}

// ownStatus are the auth types that ask the agent's own status command.
var ownStatus = map[string]bool{"kiro-login": true, "cursor-login": true}

// AsksOwnStatus reports whether the identity of auth is the agent's own status
// command, not a command of the trial. Ask it before Identity, which fills it in.
func AsksOwnStatus(auth plugin.Auth) bool {
	return ownStatus[auth.Name()] && !util.Truthy(auth.Base().Conf["identity_cmd"])
}

// The oldest versions whose status command is safe to run. An older claude takes
// the words for a task (before 2.1.41) or can lose a sign-in that it is renewing
// (fixed in 2.1.317) or leave a lock behind (fixed in 2.1.325).
var (
	claudeStatusSince = [3]int{2, 1, 325}
	codexStatusSince  = [3]int{0, 30, 0}
	codexKeySince     = [3]int{0, 44, 0} // the first that reads CODEX_API_KEY
	// The agent's own words only: a wrapper may print the version of another program first.
	claudeVersion = regexp.MustCompile(`(\d{1,9})\.(\d{1,9})\.(\d{1,9}) \(Claude Code\)`)
	codexVersion  = regexp.MustCompile(`codex(?:-cli)? v?(\d{1,9})\.(\d{1,9})\.(\d{1,9})`)
)

// oldCodex: a Codex that does not read CODEX_API_KEY yet.
func oldCodex(version string) bool {
	return codexVersion.MatchString(version) && !atLeast(version, codexVersion, codexKeySince)
}

func atLeast(version string, words *regexp.Regexp, since [3]int) bool {
	m := words.FindStringSubmatch(version)
	if m == nil {
		return false
	}
	for i, want := range since {
		if have, _ := strconv.Atoi(m[i+1]); have != want {
			return have > want
		}
	}
	return true
}

func isSet(env map[string]string, names ...string) string {
	for _, name := range names {
		if env[name] != "" {
			return name
		}
	}
	return ""
}

func given(name string) SignIn { return SignIn{SignInGiven, name + " is set"} }

var credentialName = regexp.MustCompile(`(?i)key|token|secret|password|credential`)

// credentialRefs is the variable with which a profile hands a sign-in over to a
// model provider of the person's own, as far as it has a value. An address, a
// region or a PATH is no sign-in. The variables that an agent itself reads are
// known by name: a token of another service is not its sign-in.
func credentialRefs(auth plugin.Auth, env map[string]string) string {
	names := append([]string{}, auth.Base().RequiredEnv...)
	conf := util.Map(auth.Base().Conf["env"])
	for _, key := range util.SortedKeys(conf) {
		if len(plugin.EnvRefs(util.Str(conf[key]))) > 0 {
			names = append(names, key)
		}
	}
	for _, name := range names {
		if credentialName.MatchString(name) && env[name] != "" {
			return name
		}
	}
	return ""
}

// SignInQuery is what an answer depends on.
type SignInQuery struct {
	Harness plugin.Harness
	Auth    plugin.Auth
	Clean   bool              // it runs with a fresh configuration folder
	Env     map[string]string // the agent's own environment
	Args    []string          // what the cell adds to its command line
	Binary  string
	Dir     string   // the folder it works in: its settings files count
	Kept    []string // the caller's own that the sign-in keeps from it (plugin.Kept)
	// Run starts one free command there; nil when the agent works elsewhere.
	Run func(dir string, env map[string]string, argv ...string) plugin.CommandProbe
}

func (q SignInQuery) run(argv ...string) plugin.CommandProbe { return q.Run(q.Dir, q.Env, argv...) }

// passes reports whether an argument of the agent's command line holds one of words.
func (q SignInQuery) passes(words ...string) bool {
	for _, arg := range append(append([]string{}, q.Auth.ExtraArgs()...), q.Args...) {
		for _, word := range words {
			if strings.Contains(arg, word) {
				return true
			}
		}
	}
	return false
}

// NotUsed is what doctor adds about the credentials of the shell that the sign-in
// of the trial keeps from this agent. codexSignIn says its own.
func (q SignInQuery) NotUsed(out bool) string {
	if _, saved := q.Auth.(*CodexChatGPT); saved || len(q.Kept) == 0 {
		return ""
	}
	text := ". " + strings.Join(q.Kept, ", ") + " in your shell is not used"
	if out {
		text += ": to use it, " + plugin.PayWith(q.Auth, q.Kept[0])
	}
	return text
}

// PaysFirst is a credential that Claude Code takes before the AWS account that
// an identity_cmd of the trial asks for; "" for none.
func (q SignInQuery) PaysFirst() string {
	argv := util.Strings(q.Auth.Base().Conf["identity_cmd"])
	if q.Harness.Name() != "claude-code" || q.Env["CLAUDE_CODE_USE_BEDROCK"] == "" || len(argv) == 0 || filepath.Base(argv[0]) != "aws" {
		return ""
	}
	return isSet(q.Env, "CLAUDE_CODE_SKIP_BEDROCK_AUTH", "AWS_BEARER_TOKEN_BEDROCK")
}

// AsClaude is env for a question to aws about Claude Code on Bedrock: its SDK
// takes AWS_PROFILE before the keys beside it, aws itself the other way round.
func AsClaude(h plugin.Harness, env map[string]string) map[string]string {
	if h.Name() != "claude-code" || env["CLAUDE_CODE_USE_BEDROCK"] == "" || env["AWS_PROFILE"] == "" {
		return env
	}
	env = util.MergeEnv(env)
	for _, name := range []string{"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN", "AWS_DEFAULT_PROFILE"} {
		delete(env, name)
	}
	return env
}

// SignInOf says what is known about the sign-in of an agent.
func SignInOf(q SignInQuery) SignIn {
	name, env := q.Harness.Name(), q.Env
	if name == "console-demo" {
		return SignIn{State: SignInNone}
	}
	if plugin.Source("harness", name) != "builtin" {
		return SignIn{State: SignInUnknown}
	}
	switch name {
	case "claude-code":
		return claudeSignIn(q)
	case "codex":
		return codexSignIn(q)
	case "kiro-cli":
		if v := isSet(env, "KIRO_API_KEY"); v != "" { // a saved login goes before it
			if q.Run != nil {
				q.Env = SavedKiro(env)
				if in := statusSignIn(q, "kiro-cli", "whoami"); in.State == SignInGiven {
					in.Text += ". Kiro CLI takes this saved login before " + v
					return in
				}
			}
			return given(v)
		}
		return statusSignIn(q, "kiro-cli", "whoami")
	case "cursor-agent":
		if v := isSet(env, "CURSOR_API_KEY"); v != "" {
			return given(v)
		}
		return statusSignIn(q, q.Binary, "status")
	case "gemini-cli":
		return geminiSignIn(q)
	case "copilot-cli":
		if v := isSet(env, "COPILOT_GITHUB_TOKEN", "GH_TOKEN", "GITHUB_TOKEN"); v != "" {
			return given(v)
		}
		return SignIn{SignInOpen, "GitHub Copilot CLI has no command that says whether it is signed in"}
	}
	return SignIn{State: SignInUnknown}
}

// SavedKiro is env for a question about Kiro's saved login alone.
func SavedKiro(env map[string]string) map[string]string {
	env = util.MergeEnv(env)
	delete(env, "KIRO_API_KEY")
	return env
}

func statusSignIn(q SignInQuery, argv ...string) SignIn {
	if q.Run == nil {
		return SignIn{State: SignInOpen}
	}
	asked := "`" + filepath.Base(argv[0]) + " " + strings.Join(argv[1:], " ") + "`"
	p := q.run(argv...)
	if SaysSignedOut(p.Output) {
		return SignIn{SignInOut, "not signed in, says " + asked}
	}
	if p.OK {
		return SignIn{SignInGiven, "signed in, says " + asked}
	}
	return SignIn{SignInOpen, asked + " gave no answer (" + p.Failure() + ")"}
}

// SaysSignedOut reports whether the text of a status command says so.
func SaysSignedOut(text string) bool { return signedOut.MatchString(text) }

var (
	signedOut = regexp.MustCompile(`(?i)\bnot (currently )?(logged|signed) in\b|\bnot authenticated\b`)
	// What aws says about the sign-in itself. A question that did not get through says nothing about it.
	awsSignedOut = regexp.MustCompile(`(?i)credentials|expired|\bsso\b|InvalidClientTokenId|SignatureDoesNotMatch|AuthFailure|config profile .* could not be found|aws (sso )?login`)
)

// AWSFromSettings reports whether Claude Code gets its AWS sign-in from a command
// in its own settings: then what aws says is not the answer. Only the names of
// the settings are looked at.
func AWSFromSettings(q SignInQuery) bool {
	folder := util.OrStr(q.Env["CLAUDE_CONFIG_DIR"], filepath.Join(q.Env["HOME"], ".claude"))
	for _, file := range []string{filepath.Join(folder, "settings.json"), filepath.Join(q.Dir, ".claude", "settings.json"),
		filepath.Join(q.Dir, ".claude", "settings.local.json"), ClaudeManagedSettings} {
		settings := util.ReadMap(file)
		if util.Truthy(settings["awsCredentialExport"]) || util.Truthy(settings["awsAuthRefresh"]) {
			return true
		}
	}
	return q.passes("--settings")
}

const awsFromSettings = "`aws sts get-caller-identity` failed, but a command in Claude Code's own settings may sign it in"

func claudeSignIn(q SignInQuery) SignIn {
	env, here := q.Env, q.Run != nil
	switch {
	case env["CLAUDE_CODE_USE_BEDROCK"] != "":
		if v := isSet(env, "CLAUDE_CODE_SKIP_BEDROCK_AUTH", "AWS_BEARER_TOKEN_BEDROCK"); v != "" {
			return given(v)
		}
		if here && util.WhichIn("aws", env) != "" {
			p := q.run("aws", "sts", "get-caller-identity", "--output", "text")
			switch said := util.OneLine(p.Output, 200); {
			case p.OK:
				return SignIn{SignInShown, said}
			case p.TimedOut || !awsSignedOut.MatchString(p.Output):
				return SignIn{SignInOpen, "`aws sts get-caller-identity` gave no answer (" + p.Failure() + "): " + said}
			case AWSFromSettings(q):
				return SignIn{SignInOpen, awsFromSettings}
			default:
				return SignIn{SignInOut, "`aws sts get-caller-identity` failed (" + p.Failure() + "): " + said}
			}
		}
		if env["AWS_ACCESS_KEY_ID"] != "" && env["AWS_SECRET_ACCESS_KEY"] != "" {
			return given("AWS_ACCESS_KEY_ID")
		}
		return SignIn{SignInOpen, "Claude Code signs in to Amazon Bedrock with the AWS sign-in, and there is no `aws` program to ask"}
	case env["CLAUDE_CODE_USE_MANTLE"] != "":
		return SignIn{SignInOpen, "Claude Code signs in with the AWS sign-in, which AJX does not ask here"}
	case env["CLAUDE_CODE_USE_VERTEX"] != "":
		return googleSignIn(q)
	case env["CLAUDE_CODE_USE_FOUNDRY"] != "":
		if v := isSet(env, "ANTHROPIC_FOUNDRY_AUTH_TOKEN", "ANTHROPIC_FOUNDRY_API_KEY", "AZURE_CLIENT_SECRET"); v != "" {
			return given(v)
		}
		return SignIn{SignInOpen, "Claude Code signs in to Microsoft Foundry with the Azure sign-in, which AJX does not ask"}
	}
	if v := isSet(env, "ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_API_KEY", "CLAUDE_CODE_OAUTH_TOKEN"); v != "" {
		return given(v)
	}
	if !here {
		return SignIn{State: SignInOpen}
	}
	if p := q.run(q.Binary, "--version"); !p.OK {
		return SignIn{SignInOpen, "`claude --version` gave no answer (" + p.Failure() + ")"}
	} else if !atLeast(p.Output, claudeVersion, claudeStatusSince) {
		return SignIn{SignInOpen, "`claude auth status` can say it, but this Claude Code is older than 2.1.325, where asking is safe: update it"}
	}
	p := q.run(q.Binary, "auth", "status")
	var status M
	if json.Unmarshal([]byte(p.Output), &status) != nil {
		status = nil
	}
	in, isBool := status["loggedIn"].(bool)
	if !isBool {
		return SignIn{SignInOpen, "`claude auth status` gave no answer (" + util.OrStr(p.Failure(), "no JSON") + ")"}
	}
	out := func(said string) SignIn {
		said += ", says `claude auth status`"
		if isSet(env, "ANTHROPIC_BASE_URL", "ANTHROPIC_CUSTOM_HEADERS") != "" || q.passes("--settings", "--setting-sources") ||
			anyFile(q.Dir, ".claude/settings.json", ".claude/settings.local.json") {
			return SignIn{SignInOpen, said + "; the settings or the gateway of this trial may sign it in"}
		}
		return SignIn{SignInOut, said + ". Sign in with `claude auth login`"}
	}
	if !in {
		return out("not signed in")
	}
	if text, _ := status["loginExpiresAt"].(string); text != "" {
		if ends, err := time.Parse(time.RFC3339, text); err == nil && ends.Before(time.Now()) {
			return out("the saved sign-in ended on " + ends.UTC().Format("2006-01-02"))
		}
	}
	method, _ := status["authMethod"].(string)
	if method = " (" + method + ")"; !plainWord.MatchString(method) {
		method = ""
	}
	return SignIn{SignInGiven, "signed in, says `claude auth status`" + method}
}

// anyFile reports whether dir has one of the files.
func anyFile(dir string, names ...string) bool {
	for _, name := range names {
		if _, err := os.Stat(filepath.Join(dir, name)); err == nil {
			return true
		}
	}
	return false
}

var plainWord = regexp.MustCompile(`^ \([a-z_.]{1,30}\)$`)

func codexSignIn(q SignInQuery) SignIn {
	saved, _ := q.Auth.(*CodexChatGPT)
	if q.Auth.Name() == "codex-provider" || q.passes("model_provider", "profile", "--oss") || util.Contains(q.Args, "-p") {
		if v := credentialRefs(q.Auth, q.Env); v != "" {
			return given(v)
		}
		return SignIn{SignInOpen, "AJX does not know whether this model provider needs a sign-in, and has nothing to ask"}
	}
	openai := q.Auth.Name() == "openai-api"
	if a, ok := q.Auth.(*OpenAIAPI); ok {
		if why := util.OrStr(a.Refusal(), a.MissingKey(q.Env, a.Unset())); why != "" {
			return SignIn{SignInOut, why}
		}
	}
	key, oldKey := isSet(q.Env, "CODEX_API_KEY", "CODEX_ACCESS_TOKEN"), false
	if openai && (key != "" || q.Run == nil && q.Env["OPENAI_API_KEY"] != "") {
		key = "OPENAI_API_KEY" // ajx gives it to Codex as CODEX_API_KEY
	}
	if key != "" {
		if q.Run != nil && key != "CODEX_ACCESS_TOKEN" {
			oldKey = oldCodex(q.run(q.Binary, "--version").Output)
		}
		if !oldKey {
			return given(key) // it wins over a saved sign-in
		}
	} else if openai && q.Run != nil {
		return SignIn{SignInOut, "Codex gets no CODEX_API_KEY, the name by which it reads the key: a command of your own has an address"}
	}
	if q.Run == nil {
		return SignIn{State: SignInOpen}
	}
	if saved != nil && q.Clean { // ajx copies the file from there
		q.Env = util.MergeEnv(q.Env, saved.SavedSignInEnv())
	}
	p := q.run(q.Binary, "--version")
	if !p.OK {
		return SignIn{SignInOpen, "`codex --version` gave no answer (" + p.Failure() + ")"}
	} else if !atLeast(p.Output, codexVersion, codexStatusSince) {
		return SignIn{SignInOpen, "`codex login status` can say it, but this Codex is older than 0.30.0, where asking is safe: update it"}
	}
	in := statusSignIn(q, q.Binary, "login", "status")
	switch {
	case in.State == SignInOut && oldKey:
		in.Text += ". This Codex is older than 0.44.0, the first that reads CODEX_API_KEY: update it"
	case in.State == SignInOut && saved == nil && !openai && q.Env["OPENAI_API_KEY"] != "":
		in.Text += ". Codex does not read OPENAI_API_KEY by itself: use the auth type openai-api, and ajx gives it that key"
	case in.State == SignInOut && saved != nil:
		in.Text += ". Sign in with `" + loginAt(filepath.Dir(saved.SignInSource())) + "`"
	case in.State == SignInOut && q.Clean:
		in.Text += ". Sign in with `codex login`"
	case in.State == SignInGiven && openai && !q.Clean:
		return SignIn{SignInOpen, "This Codex is older than 0.44.0 and takes a sign-in saved in your Codex folder before this key: update it"}
	}
	if name := withheldKey(q.Env, q.Auth.Unset()); saved != nil && name != "" { // it paid until now
		if in.Text += ". " + name + " in your shell is not used"; in.State == SignInOut {
			in.Text += ": to " + payWith(name)
		}
	}
	if in.State == SignInOut && saved == nil && !q.Clean && !openai {
		return SignIn{SignInOpen, in.Text + "; a model provider in your Codex configuration may not need it"}
	}
	return in
}

// googleSignIn is Vertex AI: a key, or Application Default Credentials.
func googleSignIn(q SignInQuery) SignIn {
	env := q.Env
	if v := isSet(env, "GOOGLE_API_KEY"); v != "" && q.Harness.Name() == "gemini-cli" {
		return given(v)
	}
	if file := env["GOOGLE_APPLICATION_CREDENTIALS"]; file != "" {
		if q.Run == nil { // the name gets there; whether the file does, only that place can say
			return SignIn{State: SignInOpen}
		}
		at := file
		if !filepath.IsAbs(at) {
			at = filepath.Join(q.Dir, at) // the agent looks from its own folder
		}
		if _, err := os.Stat(at); os.IsNotExist(err) {
			return SignIn{SignInOut, "GOOGLE_APPLICATION_CREDENTIALS names a file that is not there: " + file}
		}
		return given("GOOGLE_APPLICATION_CREDENTIALS")
	}
	return SignIn{SignInOpen, "Vertex AI signs in with Google's Application Default Credentials, which AJX does not ask"}
}

func geminiSignIn(q SignInQuery) SignIn {
	env, here := q.Env, q.Run != nil
	if env["GOOGLE_GENAI_USE_VERTEXAI"] != "" {
		return googleSignIn(q)
	}
	if v := isSet(env, "GEMINI_API_KEY"); v != "" && env["GOOGLE_GENAI_USE_GCA"] != "true" {
		return given(v)
	}
	// Every Gemini CLI sign-in leaves this folder; these variables, and a .env file, sign in without it.
	home := util.OrStr(env["GEMINI_CLI_HOME"], env["HOME"])
	if here && home != "" && isSet(env, "GOOGLE_GENAI_USE_GCA", "CLOUD_SHELL") == "" && !anyFile(home, ".gemini", ".env") && !anyFile(q.Dir, ".gemini", ".env") {
		text := fmt.Sprintf("Gemini CLI was never signed in: there is no %s. Start `gemini` once and sign in", filepath.Join(home, ".gemini"))
		if os.Getenv("GEMINI_API_KEY") != "" {
			text += ", or use your GEMINI_API_KEY with auth = \"gemini-api\""
		}
		return SignIn{SignInOut, text}
	}
	return SignIn{SignInOpen, "Gemini CLI has no command that says whether it is signed in"}
}

// AskDocker is why the docker runner cannot start a worker here: no docker, or
// a Docker that does not answer. missing says that a run will pull the image.
// It starts no container and pulls nothing. env is the worker's: ajx starts
// docker with it, and looks for docker on its own PATH too.
func AskDocker(rn plugin.Runner, env map[string]string, ask func(argv ...string) plugin.CommandProbe) (problem, missing string) {
	if util.Which("docker") == "" {
		return "docker is not on the PATH", ""
	}
	if util.WhichIn("docker", env) == "" {
		return "docker is not on the PATH that this trial gives the worker (" + env["PATH"] + ")", ""
	}
	if p := ask("docker", "ps", "-q"); !p.OK {
		return "Docker does not answer (" + p.Failure() + "): " + util.OneLine(p.Output, 300), ""
	}
	image := util.Str(rn.Base().Conf["image"])
	if !ask("docker", "image", "inspect", image).OK {
		return "", "Docker does not have the image " + image + " yet: `ajx run` pulls it. "
	}
	return "", ""
}
