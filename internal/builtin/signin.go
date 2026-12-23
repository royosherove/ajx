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
	semver            = regexp.MustCompile(`(\d{1,9})\.(\d{1,9})\.(\d{1,9})`)
)

func atLeast(version string, since [3]int) bool {
	m := semver.FindStringSubmatch(version)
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

// credentialRefs are the variables with which a profile of type env or
// codex-provider hands a sign-in over, as far as they have a value.
func credentialRefs(auth plugin.Auth, env map[string]string) string {
	names := append([]string{}, auth.Base().RequiredEnv...)
	conf := util.Map(auth.Base().Conf["env"])
	for _, key := range util.SortedKeys(conf) {
		if len(plugin.EnvRefs(util.Str(conf[key]))) > 0 {
			names = append(names, key)
		}
	}
	return isSet(env, names...)
}

// SignInOf says what is known about the sign-in that h gets from auth in env,
// the agent's own environment. clean: it runs with a fresh configuration folder.
// run starts one free command there; nil when the agent works elsewhere.
func SignInOf(h plugin.Harness, auth plugin.Auth, clean bool, env map[string]string, binary string, run func(env map[string]string, argv ...string) plugin.CommandProbe) SignIn {
	name := h.Name()
	if name == "console-demo" {
		return SignIn{State: SignInNone}
	}
	if plugin.Source("harness", name) != "builtin" {
		return SignIn{State: SignInUnknown}
	}
	typ := auth.Name()
	if typ == "env" || typ == "codex-provider" {
		if v := credentialRefs(auth, env); v != "" {
			return given(v)
		}
	}
	switch name {
	case "claude-code":
		return claudeSignIn(env, binary, run)
	case "codex":
		return codexSignIn(auth, clean, env, binary, run)
	case "kiro-cli":
		if v := isSet(env, "KIRO_API_KEY"); v != "" {
			return given(v)
		}
		return statusSignIn(env, run, "kiro-cli", "whoami")
	case "cursor-agent":
		if v := isSet(env, "CURSOR_API_KEY"); v != "" {
			return given(v)
		}
		return statusSignIn(env, run, binary, "status")
	case "gemini-cli":
		return geminiSignIn(env, run != nil)
	case "copilot-cli":
		if v := isSet(env, "COPILOT_GITHUB_TOKEN", "GH_TOKEN", "GITHUB_TOKEN"); v != "" {
			return given(v)
		}
		return SignIn{SignInOpen, "GitHub Copilot CLI has no command that says whether it is signed in"}
	}
	return SignIn{State: SignInUnknown}
}

func statusSignIn(env map[string]string, run func(map[string]string, ...string) plugin.CommandProbe, argv ...string) SignIn {
	if run == nil {
		return SignIn{State: SignInOpen}
	}
	asked := "`" + filepath.Base(argv[0]) + " " + strings.Join(argv[1:], " ") + "`"
	p := run(env, argv...)
	if p.OK && !notSignedIn.MatchString(p.Output) {
		return SignIn{SignInGiven, "signed in, says " + asked}
	}
	if notSignedIn.MatchString(p.Output) {
		return SignIn{SignInOut, "not signed in, says " + asked}
	}
	return SignIn{SignInOpen, asked + " gave no answer (" + p.Failure() + ")"}
}

var notSignedIn = regexp.MustCompile(`(?i)\bnot (currently )?(logged|signed) in\b|\bnot authenticated\b`)

func claudeSignIn(env map[string]string, binary string, run func(map[string]string, ...string) plugin.CommandProbe) SignIn {
	switch {
	case env["CLAUDE_CODE_USE_BEDROCK"] != "":
		if v := isSet(env, "AWS_BEARER_TOKEN_BEDROCK", "CLAUDE_CODE_SKIP_BEDROCK_AUTH"); v != "" {
			return given(v)
		}
		if run != nil && util.WhichIn("aws", env) != "" {
			p := run(env, "aws", "sts", "get-caller-identity", "--output", "text")
			if p.OK {
				return SignIn{SignInShown, util.OneLine(p.Output, 200)}
			}
			return SignIn{SignInOut, "`aws sts get-caller-identity` failed (" + p.Failure() + "): " + util.OneLine(p.Output, 200)}
		}
		if env["AWS_ACCESS_KEY_ID"] != "" && env["AWS_SECRET_ACCESS_KEY"] != "" {
			return given("AWS_ACCESS_KEY_ID")
		}
		return SignIn{SignInOpen, "Claude Code signs in to Amazon Bedrock with the AWS sign-in, and there is no `aws` program to ask"}
	case env["CLAUDE_CODE_USE_VERTEX"] != "":
		return googleSignIn(env, run != nil)
	case env["CLAUDE_CODE_USE_FOUNDRY"] != "":
		if v := isSet(env, "ANTHROPIC_FOUNDRY_API_KEY", "ANTHROPIC_FOUNDRY_AUTH_TOKEN", "AZURE_CLIENT_SECRET"); v != "" {
			return given(v)
		}
		return SignIn{SignInOpen, "Claude Code signs in to Microsoft Foundry with the Azure sign-in, which AJX does not ask"}
	}
	if v := isSet(env, "ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "CLAUDE_CODE_OAUTH_TOKEN"); v != "" {
		return given(v)
	}
	if run == nil {
		return SignIn{State: SignInOpen}
	}
	if v := run(env, binary, "--version").Output; !atLeast(v, claudeStatusSince) {
		return SignIn{SignInOpen, "`claude auth status` can say it, but this Claude Code is older than 2.1.325, where asking is safe: update it"}
	}
	p := run(env, binary, "auth", "status")
	var status struct {
		LoggedIn *bool   `json:"loggedIn"`
		Method   string  `json:"authMethod"`
		Ends     *string `json:"loginExpiresAt"`
	}
	if json.Unmarshal([]byte(p.Output), &status) != nil || status.LoggedIn == nil {
		return SignIn{SignInOpen, "`claude auth status` gave no answer (" + util.OrStr(p.Failure(), "no JSON") + ")"}
	}
	if !*status.LoggedIn {
		return SignIn{SignInOut, "not signed in, says `claude auth status`. Sign in with `claude auth login`"}
	}
	if status.Ends != nil {
		if ends, err := time.Parse(time.RFC3339, *status.Ends); err == nil && ends.Before(time.Now()) {
			return SignIn{SignInOut, "the saved sign-in ended on " + ends.UTC().Format("2006-01-02") + ", says `claude auth status`. Sign in with `claude auth login`"}
		}
	}
	method := ""
	if plainWord.MatchString(status.Method) {
		method = " (" + status.Method + ")"
	}
	return SignIn{SignInGiven, "signed in, says `claude auth status`" + method}
}

var plainWord = regexp.MustCompile(`^[a-z_.]{1,30}$`)

func codexSignIn(auth plugin.Auth, clean bool, env map[string]string, binary string, run func(map[string]string, ...string) plugin.CommandProbe) SignIn {
	saved, _ := auth.(*CodexChatGPT)
	if auth.Name() == "codex-provider" {
		return SignIn{SignInOpen, "AJX does not know whether this model provider needs a sign-in, and has nothing to ask"}
	}
	if saved == nil {
		if v := isSet(env, "CODEX_API_KEY", "OPENAI_API_KEY"); v != "" {
			return given(v)
		}
	}
	if run == nil {
		return SignIn{State: SignInOpen}
	}
	if saved != nil && clean { // ajx copies the file from there
		env = util.MergeEnv(env, map[string]string{"CODEX_HOME": filepath.Dir(saved.source())})
	}
	if v := run(env, binary, "--version").Output; !atLeast(v, codexStatusSince) {
		return SignIn{SignInOpen, "`codex login status` can say it, but this Codex is older than 0.30.0, where asking is safe: update it"}
	}
	in := statusSignIn(env, run, binary, "login", "status")
	if in.State == SignInOut {
		if saved == nil && !clean {
			return SignIn{SignInOpen, in.Text + "; a model provider in your Codex configuration may not need it"}
		}
		in.Text += ". Sign in with `codex login`"
	}
	return in
}

// googleSignIn is Vertex AI: a key, or Application Default Credentials.
func googleSignIn(env map[string]string, here bool) SignIn {
	if v := isSet(env, "GOOGLE_API_KEY"); v != "" {
		return given(v)
	}
	if file := env["GOOGLE_APPLICATION_CREDENTIALS"]; file != "" {
		if _, err := os.Stat(file); here && os.IsNotExist(err) {
			return SignIn{SignInOut, "GOOGLE_APPLICATION_CREDENTIALS names a file that is not there: " + file}
		}
		return given("GOOGLE_APPLICATION_CREDENTIALS")
	}
	return SignIn{SignInOpen, "Vertex AI signs in with Google's Application Default Credentials, which AJX does not ask"}
}

func geminiSignIn(env map[string]string, here bool) SignIn {
	if env["GOOGLE_GENAI_USE_VERTEXAI"] != "" {
		return googleSignIn(env, here)
	}
	if v := isSet(env, "GEMINI_API_KEY"); v != "" {
		return given(v)
	}
	// Every Gemini CLI sign-in leaves this folder; these variables sign in without it.
	home := util.OrStr(env["GEMINI_CLI_HOME"], env["HOME"])
	if here && home != "" && isSet(env, "GOOGLE_GENAI_USE_GCA", "CLOUD_SHELL") == "" {
		folder := filepath.Join(home, ".gemini")
		if _, err := os.Stat(folder); os.IsNotExist(err) {
			return SignIn{SignInOut, fmt.Sprintf("Gemini CLI was never signed in: there is no %s. Start `gemini` once and sign in", folder)}
		}
	}
	return SignIn{SignInOpen, "Gemini CLI has no command that says whether it is signed in"}
}

// AskDocker is why the docker runner cannot start a worker here: no docker, or
// a Docker that does not answer. missing says that a run will pull the image.
// It starts no container and pulls nothing.
func AskDocker(ctx *plugin.Ctx, env map[string]string) (problem, missing string) {
	if util.Which("docker") == "" {
		return "docker is not on the PATH", ""
	}
	if _, errText, err := dockerCall(ctx.Context(), 10*time.Second, env, "ps", "-q"); err != nil {
		return "Docker does not answer: " + util.OneLine(errText, 300), ""
	}
	image := util.Str(ctx.Runner.Base().Conf["image"])
	if _, _, err := dockerCall(ctx.Context(), 10*time.Second, env, "image", "inspect", image); err != nil {
		return "", "Docker does not have the image " + image + " yet: `ajx run` pulls it. "
	}
	return "", ""
}
