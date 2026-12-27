package parity

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	ajx "github.com/royosherove/ajx"
	"github.com/royosherove/ajx/internal/testenv"
)

// The ways a program that doctor starts can fail. Each is a stand-in written
// here and put first on PATH; "" leaves the program out.
const (
	standInOK = "#!/bin/sh\necho \"${0##*/} 0.0.0-fake\"\n"
	// A claude and a codex that are signed in, and new enough to be asked.
	claudeIn = `#!/bin/sh
case "$1 $2" in
'auth status') echo '{"loggedIn": true, "authMethod": "claude.ai", "email": "someone@example.com"}';;
'--help ') echo '--setting-sources --settings --disable-slash-commands --strict-mcp-config';;
*) echo '2.1.330 (Claude Code)';;
esac
`
	codexIn        = "#!/bin/sh\nif [ \"$1\" = login ]; then echo 'Logged in using ChatGPT' >&2; else echo 'codex-cli 0.170.0'; fi\n"
	standInSilent  = "#!/bin/sh\nexit 3\n"
	standInGarbage = "#!/bin/sh\necho 'hello from a program that was asked something else'\n"
	standInHang    = "#!/bin/sh\nexec sleep 150\n"
)

func standInText(text string, code int) string {
	return fmt.Sprintf("#!/bin/sh\necho %q >&2\nexit %d\n", text, code)
}

// What the real aws prints, with exit 255, when the sign-in is broken.
var awsSignInFailures = []string{
	"Error loading SSO Token: Token for sandbox does not exist",
	`Could not connect to the endpoint URL: "https://sts.us-east-1.amazonaws.com/"`,
	"Partial credentials found in env, missing: AWS_SECRET_ACCESS_KEY",
}

const (
	doctorTrial = `[trial]
id = "doctor-parity"
product = "demo"
workspace_root = "@DIR@/ws"
output_dir = "@DIR@/out"

[task]
prompt_file = "task-prompt.md"
@TASK@
[[verify]]
name = "always"
type = "shell"
run = "true"
`
	// A claude-code worker and reporter that sign in through one auth profile.
	claudeCells = `
[reporter]
harness = "claude-code"
auth = "mine"

[auth.mine]
type = "env"
identity_cmd = ["model-who"]

[[cells]]
id = "cc"
harness = "claude-code"
auth = "mine"
`
	// A claude-code worker and reporter on Bedrock: doctor asks aws who it is.
	bedrockCells = `
[reporter]
harness = "claude-code"

[[cells]]
id = "cc"
harness = "claude-code"
`
	// The same worker in an environment profile that runs on this machine.
	profileCells = `
[reporter]
harness = "claude-code"

[auth.mine]
type = "env"
env = { PATH = "@DIR@/bin:/usr/bin:/bin" }
identity_cmd = ["model-who"]

[environments.here]
backend = "local"

[[cells]]
id = "boxed"
harness = "claude-code"
auth = "mine"
environment = "here"
`
	// Only the reporter signs in: the worker is a plain command.
	reporterOnlyCells = `
[reporter]
harness = "claude-code"
auth = "mine"

[auth.mine]
type = "env"
identity_cmd = ["model-who"]

[adapters.plain]
execute = ["sh", "-c", "true"]

[[cells]]
id = "plain"
harness = "plain"
`
)

// A worker and reporter on a saved codex sign-in that is not there.
const codexCells = `
[reporter]
harness = "codex"
auth = "saved"

[auth.saved]
type = "codex-chatgpt"
codex_home = "@DIR@/no-codex"

[[cells]]
id = "cx"
harness = "codex"
auth = "saved"
config = "user"
`

// A clean codex worker: a run copies the saved sign-in of @DIR@/saved.
const copiedCells = `
[reporter]
harness = "claude-code"

[auth.saved]
type = "codex-chatgpt"
codex_home = "@DIR@/saved"
identity_cmd = ["sh", "-c", "test -f $CODEX_HOME/auth.json && echo me from $CODEX_HOME"]

[[cells]]
id = "cx"
harness = "codex"
auth = "saved"
`

type doctorCase struct {
	check, way string
	cells      string            // which cells and reporter the trial has
	task       string            // extra lines for [task], or tables after it
	bins       map[string]string // stand-ins by name; a missing name is a missing program
	env        []string
	offline    bool
	breakRoot  bool              // put trial.workspace_root under a regular file
	want       string            // the verdict both CLIs must print
	says       string            // a line, or the start of one, that both must print
	ends       string            // what the output must hold too
	files      map[string]string // more files, and links, of the trial's folder
	links      map[string]string
	args       []string
	hint       string // the sign-in that both name in the way out; "" for no such line
	code       int
	slow       bool // waits for a time limit that cannot be set
	minutes    bool // waits for more than a minute of them
}

// ownCells is one worker that signs in by itself; "copied" is a saved codex sign-in.
func ownCells(harness, auth string) string {
	return "\n[reporter]\nharness = \"claude-code\"\nauth = \"rep\"\n[auth.rep]\ntype = \"env\"\nenv = { ANTHROPIC_API_KEY = \"made-up\" }\n" +
		"[auth.copied]\ntype = \"codex-chatgpt\"\ncodex_home = \"@DIR@/saved\"\n\n[[cells]]\nid = \"w\"\nharness = \"" + harness + "\"\nauth = \"" + auth + "\"\n"
}

// configured gives the profile cell an agent configuration.
func configured(cells string) string {
	cells = strings.Replace(cells, "type = \"env\"\n", "type = \"anthropic-api\"\n", 1)
	return strings.Replace(cells, "[[cells]]", "[agent_configurations.plain]\nskills = { mode = \"none\" }\nplugins = { mode = \"none\" }\n"+
		"hooks = { mode = \"none\" }\n\n[[cells]]\nagent_configuration = \"plain\"", 1)
}

func claudeSays(status string, code int) string {
	return fmt.Sprintf("#!/bin/sh\nif [ \"$1 $2\" = 'auth status' ]; then echo '%s'; exit %d; fi\necho '2.1.330 (Claude Code)'\n", status, code)
}

const codexOut = "#!/bin/sh\ncase \"$1\" in login|whoami) echo 'Not logged in' >&2; exit 1;; esac\necho 'codex-cli 0.170.0'\n"

var verdictRe = regexp.MustCompile(`(?m)^(READY|NOT FULLY CHECKED|NOT READY \(offline\)|NOT READY|CONFIG OK, SIGN-IN NOT CHECKED):`)

var runnerRe = regexp.MustCompile(`(?m)^    runner=(wrapper|docker) .*\n`)

func verdict(out string) string {
	found := verdictRe.FindAllString(out, -1)
	if len(found) != 1 {
		return fmt.Sprintf("%d verdict lines", len(found))
	}
	return strings.TrimSuffix(found[0], ":")
}

func doctorCases() []doctorCase {
	ok := map[string]string{"claude": claudeIn, "model-who": "#!/bin/sh\necho 'me@example.com'\n",
		"task-who": "#!/bin/sh\necho 'task-account-1'\n", "pf-check": "#!/bin/sh\nexit 0\n",
		"aws": "#!/bin/sh\necho '000000000000 arn:aws:iam::000000000000:user/fake AIDAFAKE'\n"}
	with := func(name, script string) map[string]string {
		bins := map[string]string{}
		for k, v := range ok {
			bins[k] = v
		}
		if script == "" {
			delete(bins, name)
		} else {
			bins[name] = script
		}
		return bins
	}
	codex, signedOut := with("codex", codexIn), with("codex", codexOut)
	bedrock := []string{"CLAUDE_CODE_USE_BEDROCK=1"}
	behind := func(prefix, cells string) string {
		return "[runner]\ntype = \"wrapper\"\nprefix = " + prefix + "\n" + cells
	}
	const dockerIn = "#!/bin/sh\nexit 0\n"
	docker := "[runner]\ntype = \"docker\"\nimage = \"i\"\n"
	plainSetup := "[[setup]]\nrun = \"true\"\n"
	setup := plainSetup + "signs_in = [\"mine\", \"task\", \"saved\"]\n"
	hosted := "[[preflight]]\nname = \"access\"\nrun = \"pf-check\"\nlocation = \"host\"\n"
	taskWho := "identity_cmd = \"task-who\"\n"
	preflight := "\n[[preflight]]\nname = \"account\"\nrun = \"pf-check\"\ntimeout = 2\n"
	const expired = "An error occurred (ExpiredToken) when calling the GetCallerIdentity operation"
	cases := []doctorCase{
		{check: "baseline", way: "every program answers", cells: claudeCells, task: taskWho + preflight, bins: ok, want: "READY"},

		{check: "harness version", way: "program missing", cells: claudeCells, bins: with("claude", ""), want: "NOT READY", code: 1},
		{check: "harness version", way: "exits non-zero, no output", cells: claudeCells, bins: with("claude", standInSilent), want: "NOT READY", code: 1},
		{check: "harness version", way: "exits non-zero with text", cells: claudeCells, bins: with("claude", standInText("claude: cannot start", 1)), want: "NOT READY", code: 1},
		// A version command is asked whether the program starts, not who is signed in.
		{check: "harness version", way: "exits 0 with error text", cells: claudeCells, bins: with("claude", standInText("Unable to locate credentials", 0)), want: "READY"},
		{check: "harness version", way: "prints something else", cells: claudeCells, bins: with("claude", standInGarbage), want: "READY"},
		{check: "harness version", way: "never answers", cells: claudeCells, bins: with("claude", standInHang), want: "NOT READY", code: 1, slow: true},

		{check: "model identity", way: "program missing", cells: claudeCells, bins: with("model-who", ""), want: "NOT READY", code: 1},
		{check: "model identity", way: "exits non-zero, no output", cells: claudeCells, bins: with("model-who", standInSilent), want: "NOT READY", code: 1},
		{check: "model identity", way: "exits 0 with error text", cells: claudeCells, bins: with("model-who", standInText(expired, 0)), want: "NOT READY", code: 1},
		// Exit 0 and text no rule knows: nothing tells it from a real answer.
		{check: "model identity", way: "prints something else", cells: claudeCells, bins: with("model-who", standInGarbage), want: "READY"},
		// The reporter keeps its default sign-in here, so the 30 s limit is waited for once.
		{check: "model identity", way: "never answers", cells: strings.Replace(claudeCells, "auth = \"mine\"\n", "", 1), bins: with("model-who", standInHang), want: "NOT READY", code: 1, slow: true},

		{check: "model identity (aws, Bedrock)", way: "exits non-zero, no output", cells: bedrockCells, env: bedrock, bins: with("aws", standInSilent), want: "NOT READY", code: 1},
		{check: "model identity (aws, Bedrock)", way: "exits 0 with error text", cells: bedrockCells, env: bedrock, bins: with("aws", standInText(expired, 0)), want: "NOT READY", code: 1},
		// Without aws on PATH neither CLI can ask, and both say so.
		{check: "model identity (aws, Bedrock)", way: "program missing", cells: bedrockCells, env: bedrock, bins: with("aws", ""), want: "NOT FULLY CHECKED", code: 4,
			says: "WARNING NOT CHECKED cc: model sign-in. Claude Code signs in to Amazon Bedrock with the AWS sign-in, and there is no `aws` program to ask."},

		{check: "reporter identity", way: "program missing", cells: reporterOnlyCells, bins: with("model-who", ""), want: "NOT READY", code: 1},
		{check: "reporter identity", way: "exits non-zero, no output", cells: reporterOnlyCells, bins: with("model-who", standInSilent), want: "NOT READY", code: 1},
		{check: "reporter identity", way: "exits 0 with error text", cells: reporterOnlyCells, bins: with("model-who", standInText(expired, 0)), want: "NOT READY", code: 1},
		{check: "reporter identity", way: "prints something else", cells: reporterOnlyCells, bins: with("model-who", standInGarbage), want: "READY"},
		{check: "reporter identity", way: "never answers", cells: reporterOnlyCells, bins: with("model-who", standInHang), want: "NOT READY", code: 1, slow: true},

		{check: "task identity", way: "program missing", cells: claudeCells, task: taskWho, bins: with("task-who", ""), want: "NOT READY", code: 1},
		{check: "task identity", way: "exits non-zero, no output", cells: claudeCells, task: taskWho, bins: with("task-who", standInSilent), want: "NOT READY", code: 1},
		{check: "task identity", way: "exits 0 with error text", cells: claudeCells, task: taskWho, bins: with("task-who", standInText(expired, 0)), want: "NOT READY", code: 1},
		{check: "task identity", way: "prints something else", cells: claudeCells, task: taskWho, bins: with("task-who", standInGarbage), want: "READY"},
		// Asked twice (the worker's shell, then /bin/sh), 60 s each: only with AJX_PARITY_SLOW=1.
		{check: "task identity", way: "never answers", cells: claudeCells, task: taskWho, bins: with("task-who", standInHang), want: "NOT READY", code: 1, minutes: true},

		{check: "preflight", way: "program missing", cells: claudeCells, task: preflight, bins: with("pf-check", ""), want: "NOT READY", code: 1},
		{check: "preflight", way: "exits non-zero, no output", cells: claudeCells, task: preflight, bins: with("pf-check", standInSilent), want: "NOT READY", code: 1},
		{check: "preflight", way: "exits 0 with error text", cells: claudeCells, task: preflight, bins: with("pf-check", standInText(expired, 0)), want: "NOT READY", code: 1},
		{check: "preflight", way: "prints something else", cells: claudeCells, task: preflight, bins: with("pf-check", standInGarbage), want: "READY"},
		{check: "preflight", way: "never answers", cells: claudeCells, task: preflight, bins: with("pf-check", standInHang), want: "NOT READY", code: 1},

		{check: "trial folders", way: "workspace_root under a file", cells: claudeCells, bins: ok, breakRoot: true, want: "NOT READY", code: 1},
		{check: "trial folders", way: "workspace_root under a file, --offline", cells: claudeCells, bins: ok, breakRoot: true, offline: true, want: "NOT READY (offline)", code: 1},
		{check: "offline", way: "a sign-in that would fail is not asked", cells: claudeCells, bins: with("model-who", standInSilent), offline: true, want: "CONFIG OK, SIGN-IN NOT CHECKED"},
		{check: "offline", way: "program missing (harness)", cells: claudeCells, bins: with("claude", ""), offline: true, want: "NOT READY (offline)", code: 1},
		// An environment profile changes where a cell runs, never whether doctor says what it did not check.
		{check: "profile", way: "every program answers", cells: profileCells, task: taskWho + preflight, bins: ok, want: "READY",
			says: "harness auth identity (model credentials): me@example.com\n"},
		{check: "profile", way: "sign-in fails", cells: profileCells, bins: with("model-who", standInSilent), want: "NOT READY", code: 1,
			says: "FAILED model identity check: exit 3\n"},
		{check: "profile", way: "sign-in fails before setup", cells: profileCells, task: setup, bins: with("model-who", standInText(expired, 3)),
			want: "NOT FULLY CHECKED", code: 4, says: "WARNING NOT CHECKED boxed: model sign-in. It failed here (exit 3: "},
		{check: "profile", way: "sign-in program not in the environment", cells: profileCells, bins: with("model-who", ""),
			want: "NOT FULLY CHECKED", code: 4, says: "WARNING NOT CHECKED boxed: model sign-in. Nothing was asked (executable not found: model-who "},
		{check: "profile", way: "sign-in fails without the profile too", cells: strings.Replace(profileCells, "[[cells]]",
			"[[cells]]\nid = \"plain\"\nharness = \"claude-code\"\nauth = \"mine\"\n\n[[cells]]", 1), bins: with("model-who", standInSilent),
			want: "NOT READY", code: 1, says: "FAILED model identity check: exit 3\n"},
		{check: "profile", way: "task identity fails", cells: profileCells, task: taskWho, bins: with("task-who", standInSilent),
			want: "NOT READY", code: 1, says: "task identity (worker tool shell, "},
		{check: "profile", way: "task identity fails before setup", cells: profileCells, task: taskWho + setup, bins: with("task-who", standInSilent),
			want: "NOT FULLY CHECKED", code: 4, says: "WARNING NOT CHECKED boxed: task identity. It failed here (exit 3), "},
		{check: "profile", way: "preflight fails", cells: profileCells, task: preflight, bins: with("pf-check", standInSilent),
			want: "NOT READY", code: 1, says: "preflight account: FAILED (exit 3)\n"},
		{check: "profile", way: "a preflight uses the run token", cells: profileCells, task: "[[preflight]]\nname = \"tag\"\nrun = \"exit 3 # $AJX_RUN_TOKEN\"\n", bins: ok,
			want: "NOT FULLY CHECKED", code: 4, says: "WARNING NOT CHECKED boxed: preflight tag. Its text, or that of a file that it names, has $AJX_RUN_TOKEN"},
		{check: "profile", way: "preflight fails before the agent configuration is there", cells: strings.Replace(profileCells, "[[cells]]",
			"[agent_configurations.plain]\nskills = { mode = \"none\" }\nplugins = { mode = \"none\" }\nhooks = { mode = \"none\" }\n\n[[cells]]\nagent_configuration = \"plain\"", 1),
			task: preflight, bins: with("pf-check", standInSilent), want: "NOT FULLY CHECKED", code: 4,
			says: "WARNING NOT CHECKED boxed: preflight account. It failed here (exit 3), but a run first installs the agent configuration"},
		{check: "profile", way: "a preflight signs in", cells: strings.Replace(profileCells, "[\"model-who\"]", `["sh", "-c", "test -f $HOME/signed-in"]`, 1),
			task: "[[preflight]]\nname = \"login\"\nsigns_in = \"mine\"\nrun = \"touch $HOME/signed-in\"\n", bins: ok, want: "NOT FULLY CHECKED", code: 4,
			says: "WARNING NOT CHECKED boxed: model sign-in. It failed here (exit 1), but a run first does a [[preflight]] that makes this sign-in"},
		{check: "profile", way: "a host preflight signs in through the workspace", cells: profileCells,
			task: "identity_cmd = \"test -f signed-in\"\n[[preflight]]\nname = \"login\"\nsigns_in = \"task\"\nlocation = \"host\"\nrun = \"touch signed-in\"\n", bins: ok,
			want: "NOT FULLY CHECKED", code: 4, says: "WARNING NOT CHECKED boxed: task identity. It failed here (exit 1), but a run first does a [[preflight]] that makes this sign-in"},
		{check: "profile", way: "a preflight uses the folders and caches of the environment", cells: profileCells,
			task: "[[preflight]]\nname = \"tool\"\nrun = \"set -u; touch $HOME/.local/bin/tool $XDG_DATA_HOME/x $GOPATH/x $TMPDIR/x; echo $GOMODCACHE\"\n",
			bins: ok, want: "READY", says: "preflight tool: ok\n"},
		{check: "profile", way: "TMPDIR is a place an environment refuses", cells: profileCells, env: []string{"TMPDIR=@DIR@/a:b"},
			task: "[[preflight]]\nname = \"tool\"\nrun = \"touch $HOME/.local/bin/tool\"\n", bins: ok, want: "READY",
			says: "preflight tool: ok\n"},
		{check: "profile", way: "each cell has its own workspace", cells: profileCells + "\n[[cells]]\nid = \"other\"\nharness = \"claude-code\"\nauth = \"mine\"\n" +
			"environment = \"here\"\nenv = { OTHER = \"1\" }\n", task: "[[preflight]]\nname = \"clone\"\nrun = \"mkdir project\"\n", bins: ok, want: "READY",
			says: "preflight clone: ok\n"},
		{check: "profile", way: "host preflight fails", cells: profileCells, task: hosted, bins: with("pf-check", standInSilent),
			want: "NOT READY", code: 1, says: "preflight access: FAILED (exit 3)\n"},
		{check: "profile", way: "a required tool is missing", cells: strings.Replace(profileCells, "backend = \"local\"",
			"backend = \"local\"\ntools = [{ name = \"frob\", argv = [\"frob\", \"--version\"] }]", 1), bins: ok,
			want: "NOT READY", code: 1, says: "FAILED required tool frob: exit 127\n"},
		{check: "profile", way: "a required tool answers", cells: strings.Replace(profileCells, "backend = \"local\"",
			"backend = \"local\"\ntools = [{ name = \"who\", argv = [\"task-who\", \"it's me\"] }]", 1), bins: ok,
			want: "READY", says: "tool who: ok\n"},
		{check: "profile", way: "a required tool leaves a server behind", cells: strings.Replace(profileCells, "backend = \"local\"",
			"backend = \"local\"\ntools = [{ name = \"srv\", argv = [\"sh\", \"-c\", \"sleep 40 & echo 1.0\"] }]", 1), bins: ok,
			want: "READY", says: "tool srv: ok\n"},
		{check: "profile", way: "cells do not see what a tool of another left", cells: strings.Replace(profileCells, "backend = \"local\"",
			"backend = \"local\"\ntools = [{ name = \"mk\", argv = [\"mkdir\", \"made\"] }]", 1) +
			"\n[[cells]]\nid = \"same\"\nharness = \"claude-code\"\nmodel = \"m2\"\nauth = \"mine\"\nenvironment = \"here\"\n" +
			"\n[[cells]]\nid = \"other\"\nharness = \"claude-code\"\nauth = \"mine\"\nenvironment = \"here\"\nenv = { OTHER = \"1\" }\n",
			bins: ok, want: "READY", says: "tool mk: ok\n"},
		{check: "saved sign-in", way: "setup may write it", cells: codexCells, task: setup, bins: signedOut, want: "NOT FULLY CHECKED", code: 4,
			says: "WARNING NOT CHECKED cx: saved sign-in. It failed here (no codex login found at "},
		{check: "saved sign-in", way: "setup may write the reporter's", cells: codexCells, task: setup, bins: signedOut, want: "NOT FULLY CHECKED", code: 4,
			says: "WARNING NOT CHECKED reporter: saved sign-in. It failed here (no codex login found at "},
		{check: "saved sign-in", way: "missing, no step", cells: codexCells, bins: signedOut, want: "NOT READY", code: 1,
			says: "PROBLEMS: ['no codex login found at "},
		{check: "saved sign-in", way: "a clean cell copies it before setup", cells: strings.Replace(codexCells, "\"user\"", "\"clean\"", 1), task: setup,
			bins: signedOut, want: "NOT READY", code: 1, says: "PROBLEMS: ['no codex login found at "},
		{check: "plain cell", way: "setup may sign in", cells: claudeCells, task: taskWho + setup, bins: with("model-who", standInSilent),
			want: "NOT FULLY CHECKED", code: 4, says: "WARNING NOT CHECKED cc: model sign-in. It failed here (exit 3), but a run first does a [[setup]] that makes this sign-in"},
		{check: "plain cell", way: "task identity fails, a preflight signs in", cells: claudeCells, task: taskWho + preflight + "signs_in = \"task\"\n",
			bins: with("task-who", standInSilent), want: "NOT FULLY CHECKED", code: 4,
			says: "WARNING NOT CHECKED cc: task identity in the verify/teardown shell. It failed here (exit 3), but a run first does a [[preflight]] that makes this sign-in"},
		{check: "reporter identity", way: "setup may sign in", cells: reporterOnlyCells, task: setup, bins: with("model-who", standInSilent),
			want: "NOT FULLY CHECKED", code: 4, says: "WARNING NOT CHECKED reporter: model sign-in. It failed here (exit 3), but a run first does a [[setup]] that makes this sign-in"},
		// The agent's own sign-in, when no identity command is given.
		{check: "own sign-in", way: "claude is signed out", cells: ownCells("claude-code", "claude-subscription"), bins: with("claude", claudeSays(`{"loggedIn": false}`, 1)),
			want: "NOT READY", code: 1, says: "FAILED model sign-in: not signed in, says `claude auth status`"},
		{check: "own sign-in", way: "claude's sign-in has ended", cells: ownCells("claude-code", "inherit"), bins: with("claude", claudeSays(`{"loggedIn": true, "loginExpiresAt": "2026-01-02T03:04:05Z"}`, 0)),
			want: "NOT READY", code: 1, says: "FAILED model sign-in: the saved sign-in ended on 2026-01-02"},
		{check: "own sign-in", way: "claude is signed in", cells: ownCells("claude-code", "claude-subscription"), bins: ok,
			want: "READY", says: "harness auth identity (model credentials): signed in, says `claude auth status` (claude.ai)\n",
			ends: "Not checked: whether the provider accepts the sign-in of claude-code (no model was called).\n"},
		{check: "own sign-in", way: "claude is too old to be asked", cells: ownCells("claude-code", "inherit"), bins: with("claude", standInOK),
			want: "NOT FULLY CHECKED", code: 4, says: "WARNING NOT CHECKED w: model sign-in. `claude auth status` can say it, but"},
		{check: "own sign-in", way: "a key is set", cells: ownCells("claude-code", "anthropic-api"), bins: with("claude", claudeSays("", 9)), env: []string{"ANTHROPIC_API_KEY=made-up"},
			want: "READY", says: "harness auth identity (model credentials): ANTHROPIC_API_KEY is set\n", ends: "accepts the sign-in of claude-code"},
		{check: "own sign-in", way: "codex is signed out", cells: ownCells("codex", "copied"), bins: with("codex", codexOut),
			want: "NOT READY", code: 1, says: "FAILED model sign-in: not signed in, says `codex login status`. Sign in with `CODEX_HOME="},
		{check: "own sign-in", way: "codex is signed in", cells: ownCells("codex", "copied"), bins: codex, want: "READY",
			says: "harness auth identity (model credentials): signed in, says `codex login status`\n", ends: "accepts the sign-in of claude-code, codex (no model was called)"},
		{check: "own sign-in", way: "codex is signed in at another place", cells: strings.Replace(codexCells, "harness = \"codex\"\nauth = \"saved\"\n\n", "harness = \"claude-code\"\n\n", 1),
			bins: codex, want: "READY", says: "harness auth identity (model credentials): signed in, says `codex login status`\n"},
		{check: "own sign-in", way: "codex with a provider of the person's own", cells: ownCells("codex", "inherit") + "config = \"user\"\n", bins: with("codex", codexOut),
			want: "NOT FULLY CHECKED", code: 4, says: "WARNING NOT CHECKED w: model sign-in. not signed in, says `codex login status`; a model provider"},
		{check: "own sign-in", way: "an address, a PATH or a token of another service is no sign-in", cells: "[auth.gate]\ntype = \"env\"\nenv = { PATH = \"/none:${PATH}\", SOME_REGION = \"${HOME}\", OTHER_TOKEN = \"${HOME}\" }\n" + ownCells("claude-code", "gate"),
			bins: with("claude", claudeSays(`{"loggedIn": false}`, 1)), want: "NOT READY", code: 1, says: "FAILED model sign-in: not signed in, says `claude auth status`"},
		{check: "own sign-in", way: "a settings file among the starting files may sign claude in", cells: ownCells("claude-code", "inherit"), task: "fixture_dir = \"fx\"\n",
			files: map[string]string{"fx/.claude/settings.json": "{}"}, bins: with("claude", claudeSays(`{"loggedIn": false}`, 1)), want: "NOT FULLY CHECKED", code: 4,
			says: "WARNING NOT CHECKED w: model sign-in. not signed in, says `claude auth status`; the settings"},
		{check: "own sign-in", way: "claude is asked in the worker's folder", cells: ownCells("claude-code", "inherit"), task: "fixture_dir = \"fx\"\n", files: map[string]string{"fx/here": "x"},
			bins: with("claude", "#!/bin/sh\nif [ \"$1\" = auth ]; then [ -f here ] && echo '{\"loggedIn\": true}'; else echo '2.1.330 (Claude Code)'; fi\n"),
			want: "READY", says: "harness auth identity (model credentials): signed in, says `claude auth status`\n"},
		{check: "own sign-in", way: "the version of another program is not claude's", cells: ownCells("claude-code", "inherit"),
			bins: with("claude", "#!/bin/sh\n[ \"$1\" = auth ] && touch \"$HOME/asked\"\necho 'Now using node v20.11.1'; echo '2.1.30 (Claude Code)'\n"),
			want: "NOT FULLY CHECKED", code: 4, says: "WARNING NOT CHECKED w: model sign-in. `claude auth status` can say it, but"},
		{check: "own sign-in", way: "AWS cannot be reached", cells: ownCells("claude-code", "bed"), env: []string{"AWS_REGION=us-east-1"},
			task: "[auth.bed]\ntype = \"claude-bedrock\"\n", bins: with("aws", standInText(awsSignInFailures[1], 255)), want: "NOT FULLY CHECKED", code: 4,
			says: "WARNING NOT CHECKED w: model sign-in. `aws sts get-caller-identity` gave no answer (exit 255): Could not connect"},
		{check: "own sign-in", way: "the AWS sign-in has ended", cells: ownCells("claude-code", "bed"), env: []string{"AWS_REGION=us-east-1"},
			task: "[auth.bed]\ntype = \"claude-bedrock\"\n", bins: with("aws", standInText(expired, 254)), want: "NOT READY", code: 1,
			says: "FAILED model sign-in: `aws sts get-caller-identity` failed (exit 254): "},
		{check: "own sign-in", way: "codex with another model provider", cells: strings.Replace(ownCells("codex", "oss"), "[auth.copied]", "[auth.oss]\ntype = \"env\"\nargs = [\"-c\", \"model_provider=ollama\"]\n[auth.copied]", 1),
			bins: with("codex", codexOut), want: "NOT FULLY CHECKED", code: 4, says: "WARNING NOT CHECKED w: model sign-in. AJX does not know whether this model provider"},
		{check: "own sign-in", way: "a model provider with a key of its own", cells: strings.Replace(ownCells("codex", "oss"), "[auth.copied]",
			"[auth.oss]\ntype = \"codex-provider\"\nprovider = \"mine\"\nenv = { MINE_KEY = \"${HOME}\" }\n[auth.copied]", 1),
			bins: with("codex", codexOut), want: "READY", says: "harness auth identity (model credentials): MINE_KEY is set\n"},
		{check: "own sign-in", way: "claude's sign-in has ended, and a gateway may sign it in", cells: ownCells("claude-code", "inherit"), env: []string{"ANTHROPIC_BASE_URL=http://127.0.0.1:9"},
			bins: with("claude", claudeSays(`{"loggedIn": true, "loginExpiresAt": "2026-01-02T03:04:05Z"}`, 0)), want: "NOT FULLY CHECKED", code: 4,
			says: "WARNING NOT CHECKED w: model sign-in. the saved sign-in ended on 2026-01-02, says `claude auth status`; the settings"},
		{check: "own sign-in", way: "claude's settings get the AWS sign-in", cells: bedrockCells, env: bedrock,
			files: map[string]string{"home/.claude/settings.json": `{"awsCredentialExport": "/x"}`}, bins: with("aws", standInText("Unable to locate credentials", 253)),
			want: "NOT FULLY CHECKED", code: 4, says: "WARNING NOT CHECKED cc: model sign-in. `aws sts get-caller-identity` failed, but a command in Claude Code's own settings"},
		{check: "own sign-in", way: "codex has only a key", cells: strings.NewReplacer("identity_cmd", "unused", "codex_home", "# codex_home").Replace(copiedCells) + "\n[[cells]]\nid = \"own\"\nharness = \"codex\"\nauth = \"saved\"\nconfig = \"user\"\n",
			env: []string{"CODEX_API_KEY=made-up"}, bins: signedOut, want: "READY", says: "harness auth identity (model credentials): CODEX_API_KEY is set\n"},
		{check: "own sign-in", way: "codex has only a key and no saved sign-in", cells: strings.Replace(codexCells, "codex_home", "# codex_home", 1), env: []string{"CODEX_API_KEY=made-up"}, bins: signedOut, want: "READY",
			says: "harness auth identity (model credentials): CODEX_API_KEY is set\n"},
		{check: "own sign-in", way: "a key, and a named account that nobody signed in", cells: codexCells, env: []string{"CODEX_API_KEY=made-up"}, bins: signedOut, want: "NOT READY", code: 1,
			says: "PROBLEMS: [", ends: "but no sign-in is saved there, and CODEX_API_KEY in your shell is not that account. Sign in with `mkdir -p "},
		{check: "own sign-in", way: "a key beside a named account", cells: ownCells("codex", "copied"), env: []string{"CODEX_API_KEY=made-up"}, bins: codex, want: "READY",
			says: "harness auth identity (model credentials): signed in, says `codex login status`. CODEX_API_KEY in your shell is not used\n"},
		{check: "own sign-in", way: "a token beside a named account that is signed out", cells: ownCells("codex", "copied"), env: []string{"CODEX_ACCESS_TOKEN=made-up"}, bins: signedOut, want: "NOT READY", code: 1,
			says: "FAILED model sign-in: not signed in, says `codex login status`. Sign in with `CODEX_HOME=", ends: "/saved codex login`. CODEX_ACCESS_TOKEN in your shell is not used: to use the token: auth = \"token\", and [auth.token] with type = \"env\" and env = { CODEX_ACCESS_TOKEN = \"${CODEX_ACCESS_TOKEN}\" }\n"},
		{check: "own sign-in", way: "a key, and a clean worker that has its copy before the step that signs in", cells: strings.Replace(codexCells, "config = \"user\"", "config = \"clean\"", 1), task: setup,
			env: []string{"CODEX_API_KEY=made-up"}, bins: signedOut, want: "NOT READY", code: 1, says: "PROBLEMS: ["},
		{check: "own sign-in", way: "a key, and a step that signs the named account in", cells: codexCells, task: setup,
			env: []string{"CODEX_API_KEY=made-up"}, bins: signedOut, want: "NOT FULLY CHECKED", code: 4, says: "WARNING NOT CHECKED cx: saved sign-in. It failed here"},
		{check: "own sign-in", way: "a key for the reporter, and a step that may sign it in", cells: strings.NewReplacer("config = \"user\"", "config = \"clean\"", "codex_home", "# codex_home").Replace(codexCells), task: setup,
			env: []string{"CODEX_API_KEY=made-up"}, bins: signedOut, want: "READY", says: "harness auth identity (model credentials): CODEX_API_KEY is set\n"},
		{check: "own sign-in", way: "codex is signed in beside OPENAI_API_KEY", cells: ownCells("codex", "inherit") + "config = \"user\"\n", env: []string{"OPENAI_API_KEY=made-up"}, bins: codex,
			want: "READY", says: "harness auth identity (model credentials): signed in, says `codex login status`\n"},
		{check: "own sign-in", way: "OPENAI_API_KEY alone", cells: ownCells("codex", "openai-api"), env: []string{"OPENAI_API_KEY=made-up"}, bins: signedOut,
			want: "READY", says: "harness auth identity (model credentials): OPENAI_API_KEY is set\n"},
		{check: "plain step", way: "a dropped setting is no failed sign-in", cells: strings.Replace(codexCells, "@DIR@/no-codex", "@DIR@/saved", 1) + "enviroment = \"x\"\n", task: plainSetup, bins: codex,
			want: "NOT READY", code: 1, says: "PROBLEMS: ['cell has no setting enviroment"},
		{check: "own sign-in", way: "gemini has a key in a file", cells: ownCells("gemini-cli", "gemini-login"), files: map[string]string{"home/.env": "x"}, bins: with("gemini", standInOK),
			want: "NOT FULLY CHECKED", code: 4, says: "WARNING NOT CHECKED w: model sign-in. Gemini CLI has no command"},
		{check: "own sign-in", way: "docker gets only the variables of the trial", cells: "[runner]\nimage = \"x:1\"\ntype = \"docker\"\n" + ownCells("claude-code", "anthropic-api"),
			env: []string{"ANTHROPIC_API_KEY=made-up"}, bins: with("docker", "#!/bin/sh\nexit 0\n"), want: "NOT FULLY CHECKED", code: 4,
			says: "WARNING NOT CHECKED w: model sign-in where the worker runs. "},
		{check: "own sign-in", way: "kiro is signed out", cells: ownCells("kiro-cli", "kiro-login"), bins: with("kiro-cli", codexOut), want: "NOT READY", code: 1,
			says: "FAILED model sign-in: not signed in, says its own status command\n"},
		{check: "own sign-in", way: "kiro has a key", cells: ownCells("kiro-cli", "kiro-login"), bins: with("kiro-cli", codexOut), env: []string{"KIRO_API_KEY=made-up"},
			want: "READY", says: "harness auth identity (model credentials): KIRO_API_KEY is set\n", ends: "accepts the sign-in of claude-code, kiro-cli"},
		{check: "own sign-in", way: "cursor says it on standard output, exit 0", cells: ownCells("cursor-agent", "cursor-login"),
			bins: with("cursor-agent", "#!/bin/sh\necho 'Not logged in'\n"), want: "NOT READY", code: 1, says: "FAILED model sign-in: not signed in, says its own status command\n"},
		{check: "own sign-in", way: "gemini was never signed in", cells: ownCells("gemini-cli", "gemini-login"), bins: with("gemini", standInOK),
			want: "NOT READY", code: 1, says: "FAILED model sign-in: Gemini CLI was never signed in: there is no <dir>/home/.gemini."},
		{check: "own sign-in", way: "copilot cannot be asked", cells: ownCells("copilot-cli", "github-login"), bins: with("copilot", standInOK),
			want: "NOT FULLY CHECKED", code: 4, says: "WARNING NOT CHECKED w: model sign-in. GitHub Copilot CLI has no command",
			ends: "doctor could not settle 1 check(s) here: model sign-in (w)."},
		{check: "own sign-in", way: "an adapter", cells: strings.Replace(reporterOnlyCells, "auth = \"mine\"\n", "", 1), bins: ok, want: "READY",
			says: "harness auth identity (model credentials): n/a\n", ends: "Not checked: whether plain needs a sign-in and has it (AJX has no way to ask"},
		{check: "own sign-in", way: "a Google file that is not there", cells: ownCells("claude-code", "inherit"), bins: ok,
			env:  []string{"CLAUDE_CODE_USE_VERTEX=1", "GOOGLE_APPLICATION_CREDENTIALS=@DIR@/none.json"},
			want: "NOT READY", code: 1, says: "FAILED model sign-in: GOOGLE_APPLICATION_CREDENTIALS names a file that is not there: <dir>/none.json\n"},
		// The agent's program, where the run looks for it.
		{check: "agent program", way: "not on the PATH of the environment", cells: strings.Replace(profileCells, "@DIR@/bin:", "", 1), bins: ok,
			want: "NOT READY", code: 1, says: "FAILED agent program: claude is not on the PATH that this environment gives the worker (/usr/bin:/bin). " +
				"Yours is <dir>/bin/claude: add PATH = \"<dir>/bin:/usr/bin:/bin\" in the env of [auth.mine]\n"},
		{check: "agent program", way: "only on the PATH of the environment", cells: strings.Replace(profileCells, "[[cells]]\nid = \"boxed\"\nharness = \"claude-code\"\nauth = \"mine\"\n",
			"[auth.bare]\ntype = \"env\"\n[adapters.far]\nexecute = [\"farcli\"]\nversion = [\"farcli\"]\n[[cells]]\nid = \"boxed\"\nharness = \"far\"\nauth = \"bare\"\nenv = { PATH = \"@DIR@/bin/far:/usr/bin:/bin\" }\n", 1),
			bins: with("far/farcli", standInOK), want: "READY", says: "agent program in this environment: <dir>/bin/far/farcli\n"},
		{check: "agent program", way: "there, and it does not start", cells: profileCells, bins: with("claude", "#!/bin/sh\necho 'env: node: No such file' >&2; exit 127\n"),
			want: "NOT READY", code: 1, says: "FAILED agent program: <dir>/bin/claude is there and does not start in this environment (exit 127: env: node: No such file)\n"},
		{check: "agent program", way: "a setup may install it", cells: strings.Replace(profileCells, "@DIR@/bin:", "", 1), task: plainSetup, bins: ok,
			want: "NOT FULLY CHECKED", code: 4, says: "WARNING NOT CHECKED boxed: agent program. It failed here (claude is not on the PATH"},
		{check: "agent program", way: "the trial's own PATH leaves it out", cells: strings.Replace(claudeCells, "id = \"cc\"", "id = \"cc\"\nenv = { PATH = \"/usr/bin:/bin\" }", 1), bins: ok,
			want: "NOT READY", code: 1, says: "FAILED agent program: claude is not on the PATH that this trial gives the worker (/usr/bin:/bin). Yours is <dir>/bin/claude"},
		{check: "agent program", way: "the cell's own PATH leaves it out", cells: strings.Replace(claudeCells, "id = \"cc\"", "id = \"cc\"\nenv = { PATH = \"/usr/bin:/bin\" }", 1), bins: ok,
			want: "NOT READY", code: 1, says: "FAILED agent program: claude is not on the PATH that this trial gives the worker (/usr/bin:/bin). " +
				"Yours is <dir>/bin/claude: add PATH = \"<dir>/bin:/usr/bin:/bin\" in the env of this cell\n"},
		{check: "agent program", way: "the PATH of the trial lacks what it needs", cells: strings.Replace(claudeCells, "id = \"cc\"", "id = \"cc\"\nenv = { PATH = \"@DIR@/bin/only:/usr/bin:/bin\" }", 1),
			bins: with("only/claude", "#!/usr/bin/env no-such-node\n"), want: "NOT READY", code: 1,
			says: "FAILED agent program: <dir>/bin/only/claude is there and does not start with the PATH that this trial gives the worker (exit 127: "},
		{check: "agent program", way: "a setup may put it on the PATH of the trial", cells: strings.Replace(strings.Replace(claudeCells, "\"model-who\"", "\"/bin/echo\", \"me\"", 1), "id = \"cc\"", "id = \"cc\"\nenv = { PATH = \"/usr/bin:/bin\" }", 1),
			task: plainSetup, bins: ok, want: "NOT FULLY CHECKED", code: 4, says: "WARNING NOT CHECKED cc: agent program. It failed here (claude is not on the PATH"},
		{check: "agent program", way: "its version comes from another program", cells: strings.Replace(profileCells, "[[cells]]\nid = \"boxed\"\nharness = \"claude-code\"",
			"[adapters.odd]\nexecute = [\"sh\", \"-c\", \"true\"]\nversion = [\"task-who\"]\n[[cells]]\nid = \"boxed\"\nharness = \"odd\"", 1), bins: ok,
			want: "READY", says: "agent program in this environment: "},
		{check: "agent program", way: "no program for the wrapper", cells: "[runner]\nprefix = [\"no-such-wrapper\"]\ntype = \"wrapper\"\n" + claudeCells, bins: ok,
			want: "NOT READY", code: 1, says: "FAILED wrapper runner: no-such-wrapper is not on the PATH that starts it ("},
		{check: "agent program", way: "a setup may install the wrapper", cells: "[runner]\nprefix = [\"no-such-wrapper\"]\ntype = \"wrapper\"\n" + claudeCells, task: plainSetup, bins: ok,
			want: "NOT FULLY CHECKED", code: 4, says: "WARNING NOT CHECKED cc: wrapper runner. It failed here (no-such-wrapper is not on the PATH"},
		{check: "starting files", way: "a linked folder holds a link that leads nowhere", cells: claudeCells, task: "fixture_dir = \"fx\"\n", bins: ok,
			links: map[string]string{"fx/far": "../saved", "saved/run": "gone"}, want: "NOT READY", code: 1, says: "FAILED starting files: far/run is a link that leads nowhere\n"},
		{check: "starting files", way: "a link that leads nowhere", cells: claudeCells, task: "fixture_dir = \"fx\"\n", bins: ok, links: map[string]string{"fx/bin/run": "gone"},
			want: "NOT READY", code: 1, says: "FAILED starting files: bin/run is a link that leads nowhere\n"},
		{check: "agent program", way: "it is only where a runner puts the worker", cells: "[runner]\nprefix = [\"env\"]\ntype = \"wrapper\"\n[adapters.far]\nexecute = [\"far-agent\"]\n" +
			"[reporter]\nharness = \"claude-code\"\n[[cells]]\nid = \"f\"\nharness = \"far\"\n", bins: ok, want: "NOT FULLY CHECKED", code: 4,
			says: "WARNING NOT CHECKED f: agent program. Only the place where the worker runs can tell"},
		{check: "agent program", way: "no docker for the docker runner", cells: "[runner]\nimage = \"x:1\"\ntype = \"docker\"\n" + claudeCells, bins: with("docker", standInText("Cannot connect to the Docker daemon", 1)),
			want: "NOT READY", code: 1, says: "FAILED docker runner: Docker does not answer (exit 1): Cannot connect to the Docker daemon\n"},
		{check: "agent program", way: "the docker runner's image is not here", cells: "[runner]\nimage = \"x:1\"\ntype = \"docker\"\n" + claudeCells,
			bins: with("docker", "#!/bin/sh\n[ \"$1\" = ps ] && exit 0\necho 'Error: No such image: x:1' >&2; exit 1\n"), want: "NOT FULLY CHECKED", code: 4,
			says: "WARNING NOT CHECKED cc: agent program. Docker does not have the image x:1 yet: `ajx run` pulls it. Only the place"},
		{check: "agent program", way: "a version that the agent configuration refuses", cells: configured(profileCells), bins: with("claude", standInOK),
			want: "NOT READY", code: 1, says: "FAILED agent program: claude-code: profile controls require version 2.1.293 or newer in the same major\n"},
		{check: "agent program", way: "a skill above the workspaces", cells: configured(profileCells), bins: ok, files: map[string]string{".claude/skills/x/SKILL.md": "x"},
			want: "NOT READY", code: 1, says: "FAILED agent program: claude-code: workspace or ancestor contains a discovery/configuration source (workspace:.claude/skills)"},
		{check: "starting files", way: "a link to a file among them", cells: profileCells, task: "fixture_dir = \"fx\"\n", bins: ok, links: map[string]string{"fx/bin/run": "../tool.js"},
			files: map[string]string{"fx/tool.js": "x"}, want: "READY", says: "agent program in this environment: <dir>/bin/claude\n"},
		{check: "starting files", way: "a link that leads out", cells: profileCells, task: "fixture_dir = \"fx\"\n", bins: ok, links: map[string]string{"fx/bin/run": "../../task-prompt.md"},
			files: map[string]string{"fx/tool.js": "x"}, want: "NOT READY", code: 1,
			says: "FAILED starting files: environment fixtures must contain only regular files and directories; symlinks must lead to a file among them, and special files are not copied: bin/run\n"},
		{check: "chosen cells", way: "another cell is broken", cells: claudeCells + "\n[[cells]]\nid = \"other\"\nharness = \"codex\"\n", bins: ok, args: []string{"--cells", "cc"},
			want: "READY", says: "harness auth identity (model credentials): me@example.com\n"},
		// A step that does not say that it signs in is no reason to call a failed sign-in open.
		{check: "plain step", way: "model sign-in fails", cells: claudeCells, task: plainSetup, bins: with("model-who", standInSilent),
			want: "NOT READY", code: 1, says: "FAILED model identity check: exit 3\n", hint: "mine"},
		{check: "plain step", way: "task identity fails before a preflight", cells: claudeCells, task: taskWho + preflight,
			bins: with("task-who", standInSilent), want: "NOT READY", code: 1, says: "task identity (worker tool shell, ", hint: "task"},
		{check: "plain step", way: "the reporter's sign-in fails", cells: reporterOnlyCells, task: plainSetup, bins: with("model-who", standInSilent),
			want: "NOT READY", code: 1, says: "PROBLEMS: ['model identity check failed: exit 3']", hint: "mine"},
		{check: "plain step", way: "the saved sign-in is missing", cells: codexCells, task: plainSetup, bins: signedOut, want: "NOT READY", code: 1,
			says: "PROBLEMS: ['no codex login found at ", hint: "saved"},
		{check: "plain step", way: "a step makes another sign-in", cells: claudeCells, task: plainSetup + "signs_in = \"task\"\n",
			bins: with("model-who", standInSilent), want: "NOT READY", code: 1, says: "FAILED model identity check: exit 3\n", hint: "mine"},
		{check: "plain step", way: "a missing key is not a sign-in that a step makes", cells: strings.Replace(claudeCells, "identity_cmd", "required_env = [\"AJX_NOT_SET\"]\nidentity_cmd", 1),
			task: plainSetup, bins: ok, want: "NOT READY", code: 1, says: "PROBLEMS: ['auth mine has no value for AJX_NOT_SET, so "},
		{check: "plain step", way: "a host step signs the reporter in", cells: strings.Replace(profileCells, "harness = \"claude-code\"\n",
			"harness = \"claude-code\"\nauth = \"rep\"\n[auth.rep]\ntype = \"env\"\nidentity_cmd = [\"sh\", \"-c\", \"exit 3\"]\n", 1), task: plainSetup + "location = \"host\"\n",
			bins: ok, want: "NOT READY", code: 1, says: "PROBLEMS: ['model identity check failed: exit 3']\n", hint: "rep"},
		{check: "plain step", way: "a step in the environment does not sign the reporter in", cells: strings.Replace(profileCells, "harness = \"claude-code\"\n",
			"harness = \"claude-code\"\nauth = \"rep\"\n[auth.rep]\ntype = \"env\"\nidentity_cmd = [\"sh\", \"-c\", \"exit 3\"]\n", 1), task: plainSetup,
			bins: ok, want: "NOT READY", code: 1, says: "PROBLEMS: ['model identity check failed: exit 3']\n"},
		{check: "plain step", way: "the step names one sign-in, and another failed too", cells: claudeCells, task: taskWho + plainSetup + "signs_in = \"mine\"\n",
			bins: with("task-who", standInSilent), want: "NOT READY", code: 1, says: "task identity (worker tool shell, ", hint: "mine\", \"task"},
		{check: "plain step", way: "a clean cell shares the profile", cells: strings.Replace(codexCells, "config = \"user\"", "config = \"user\"\n[[cells]]\nid = \"clean\"\nharness = \"codex\"\nauth = \"saved\"", 1),
			task: plainSetup, bins: signedOut, want: "NOT READY", code: 1, says: "PROBLEMS: ['no codex login found at "},
		{check: "plain step", way: "the saved sign-in of a worker elsewhere is not looked for here", cells: behind(`["ssh", "h"]`, "") +
			strings.Replace(codexCells, "harness = \"codex\"\nauth = \"saved\"\n\n[auth", "harness = \"claude-code\"\n\n[auth", 1), task: plainSetup, bins: signedOut,
			want: "NOT FULLY CHECKED", code: 4, says: "WARNING NOT CHECKED cx: saved sign-in where the worker runs. Not on this machine (no codex login"},
		{check: "plain step", way: "a key that only the worker's place can have", cells: behind(`["ssh", "h"]`, "") +
			strings.Replace(strings.Replace(claudeCells, "identity_cmd", "required_env = [\"AJX_NOT_SET\"]\nidentity_cmd", 1), "auth = \"mine\"\n", "", 1),
			task: plainSetup, bins: ok, want: "NOT FULLY CHECKED", code: 4, says: "WARNING NOT CHECKED cc: variable AJX_NOT_SET where the worker runs. It has no value on this machine. "},
		{check: "copied sign-in", way: "it has ended, for a worker elsewhere", cells: docker + strings.Replace(copiedCells, "echo me", "exit 3; echo", 1),
			bins: with("docker", dockerIn), want: "NOT READY", code: 1, says: "FAILED model identity check: exit 3\n"},
		{check: "copied sign-in", way: "only the worker's place has the program that asks it", cells: docker +
			strings.Replace(copiedCells, "[\"sh\", \"-c\", \"test -f $CODEX_HOME/auth.json && echo me from $CODEX_HOME\"]", "[\"codex-far\"]", 1),
			bins: with("docker", dockerIn), want: "NOT FULLY CHECKED", code: 4, says: "WARNING NOT CHECKED cx: model sign-in where the worker runs. "},
		{check: "plain step", way: "the sign-in of a worker elsewhere is not asked here", cells: behind(`["ssh", "h"]`, "") +
			strings.Replace(claudeCells, "auth = \"mine\"\n", "", 1), task: plainSetup, bins: with("model-who", standInSilent),
			want: "NOT FULLY CHECKED", code: 4, says: "WARNING NOT CHECKED cc: model sign-in where the worker runs. "},
		// A clean codex cell gets a copy of the sign-in: it is asked where it lies now.
		{check: "copied sign-in", way: "it works", cells: copiedCells, task: taskWho, bins: codex, want: "READY",
			says: "harness auth identity (model credentials): me from <dir>/saved\n"},
		{check: "copied sign-in", way: "the task uses it too", cells: copiedCells, task: "identity_cmd = \"test -f ${CODEX_HOME:-@DIR@/saved}/auth.json && echo same\"\n" + plainSetup,
			bins: codex, want: "READY", says: "task identity (worker tool shell, "},
		{check: "copied sign-in", way: "it has ended", cells: strings.Replace(copiedCells, "echo me", "exit 3; echo", 1), task: setup, bins: codex, want: "NOT READY", code: 1,
			says: "FAILED model identity check: exit 3\n"},
		{check: "copied sign-in", way: "the task's account has nothing to do with it", cells: copiedCells, task: taskWho,
			bins: func() map[string]string { b := with("task-who", standInSilent); b["codex"] = codexIn; return b }(),
			want: "NOT READY", code: 1, says: "task identity (worker tool shell, "},
		{check: "wrapper prefix", way: "a preflight that passes here says nothing about the worker behind ssh", cells: behind(`["ssh", "h"]`, reporterOnlyCells),
			task: preflight, bins: ok, want: "NOT FULLY CHECKED", code: 4,
			says: "WARNING NOT CHECKED plain: preflight account where the worker runs. It passed on this machine, and the worker runs elsewhere."},
		{check: "wrapper prefix", way: "another user on this machine", cells: behind(`["sudo", "-u", "x"]`, reporterOnlyCells), task: preflight, bins: ok,
			want: "NOT FULLY CHECKED", code: 4, says: "WARNING NOT CHECKED plain: preflight account where the worker runs."},
		{check: "wrapper prefix", way: "a preflight that is about this machine", cells: behind(`["ssh", "h"]`, reporterOnlyCells), task: hosted, bins: ok,
			want: "NOT FULLY CHECKED", code: 4, says: "preflight access: ok\n"},
		{check: "wrapper prefix", way: "a preflight fails here: the run would stop", cells: behind(`["ssh", "h"]`, reporterOnlyCells), task: preflight,
			bins: with("pf-check", standInSilent), want: "NOT READY", code: 1, says: "preflight account: FAILED (exit 3)\n"},
		{check: "wrapper prefix", way: "nice stays here", cells: behind(`["nice"]`, reporterOnlyCells), task: preflight, bins: ok, want: "NOT FULLY CHECKED", code: 4,
			says: "preflight account: ok\n"},
		{check: "docker runner", way: "a preflight that passes here", cells: strings.Replace(reporterOnlyCells, "[adapters.plain]",
			"[runner]\ntype = \"docker\"\nimage = \"i\"\n\n[adapters.plain]", 1), task: preflight, bins: with("docker", dockerIn), want: "NOT FULLY CHECKED", code: 4,
			says: "WARNING NOT CHECKED plain: preflight account where the worker runs."},
		{check: "wrapper prefix", way: "what does not get through", cells: behind(`["ssh", "h"]`, claudeCells), task: "[env]\nAWS_PROFILE = \"sandbox\"\n", bins: ok,
			want: "NOT FULLY CHECKED", code: 4, says: "WARNING the worker does not get what ajx sets here: AWS_PROFILE ([env]), CLAUDE_CONFIG_DIR (config folder). ssh in"},
		{check: "wrapper prefix", way: "signed out here says nothing about the worker", cells: behind(`["ssh", "h"]`, claudeCells),
			bins: with("model-who", standInSilent), want: "NOT READY", code: 1,
			says: "WARNING NOT CHECKED cc: model sign-in where the worker runs. Only the place where the worker runs can answer"},
		{check: "wrapper prefix", way: "a program ajx does not know", cells: behind(`["my-box"]`, reporterOnlyCells), bins: with("my-box", standInOK), want: "NOT FULLY CHECKED", code: 4,
			says: "WARNING cell plain: ajx cannot tell whether runner.prefix (my-box ...) keeps the worker's arguments apart."},
		{check: "wrapper prefix", way: "env can give the worker another sign-in", cells: behind(`["env", "HOME=/x"]`, claudeCells), bins: with("model-who", standInSilent),
			want: "NOT READY", code: 1, says: "WARNING NOT CHECKED cc: model sign-in where the worker runs. "},
		{check: "wrapper prefix", way: "a sign-in without identity_cmd", cells: behind(`["ssh", "h"]`, ownCells("claude-code", "claude-subscription")), bins: ok,
			want: "NOT FULLY CHECKED", code: 4, says: "WARNING NOT CHECKED w: model sign-in where the worker runs. Only the place where the worker runs can answer"},
		{check: "wrapper prefix", way: "a sign-in without identity_cmd, for an agent ajx does not know", cells: behind(`["ssh", "h"]`, "[adapters.mine]\nexecute = [\"mine-agent\"]\n"+ownCells("mine", "rep")),
			bins: ok, want: "NOT FULLY CHECKED", code: 4, says: "WARNING NOT CHECKED w: model sign-in where the worker runs. "},
		{check: "copied sign-in", way: "it has ended, and the prefix may give a key", cells: behind(`["env", "CODEX_API_KEY=made-up"]`, ownCells("codex", "copied")), bins: signedOut,
			want: "NOT FULLY CHECKED", code: 4, says: "WARNING NOT CHECKED w: model sign-in where the worker runs. "},
		{check: "copied sign-in", way: "the caller's key does not reach docker", cells: docker + strings.Replace(ownCells("codex", "copied"), "/saved", "/no-codex", 1), env: []string{"CODEX_API_KEY=made-up"},
			bins: with("docker", dockerIn), want: "NOT READY", code: 1, says: "PROBLEMS: ['no codex login found at "},
		{check: "copied sign-in", way: "docker's own args may bring a key", cells: strings.Replace(docker, "\n", "\nargs = [\"-ie\", \"CODEX_API_KEY\"]\n", 1) + strings.Replace(ownCells("codex", "copied"), "/saved", "/no-codex", 1),
			bins: with("docker", dockerIn), want: "NOT FULLY CHECKED", code: 4, says: "WARNING NOT CHECKED w: saved sign-in where the worker runs. "},
		{check: "docker runner", way: "a key file of Google's is only here", cells: docker + "[auth.gcp]\ntype = \"env\"\nenv = { CLAUDE_CODE_USE_VERTEX = \"1\", GOOGLE_APPLICATION_CREDENTIALS = \"@DIR@/task-prompt.md\" }\n" + ownCells("claude-code", "gcp"),
			bins: with("docker", dockerIn), want: "NOT FULLY CHECKED", code: 4, says: "WARNING NOT CHECKED w: model sign-in where the worker runs. "},
		{check: "wrapper prefix", way: "an agent that names no sign-in", cells: behind(`["ssh", "h"]`, reporterOnlyCells), bins: ok,
			want: "NOT FULLY CHECKED", code: 4, says: "WARNING NOT CHECKED plain: model sign-in where the worker runs. "},
		{check: "copied sign-in", way: "a worker behind ssh does not get the copy", cells: behind(`["ssh", "h"]`, strings.Replace(copiedCells, "echo me", "exit 3; echo", 1)),
			bins: codex, want: "NOT FULLY CHECKED", code: 4, says: "WARNING NOT CHECKED cx: model sign-in where the worker runs. "},
		{check: "profile", way: "sign-in would fail, --offline", cells: profileCells, task: taskWho + preflight, bins: with("model-who", standInSilent),
			offline: true, want: "CONFIG OK, SIGN-IN NOT CHECKED", says: "SKIPPED (--offline) boxed: model identity\n"},
	}
	for _, text := range awsSignInFailures {
		way := "exit 255: " + strings.SplitN(text, ":", 2)[0]
		cases = append(cases,
			doctorCase{check: "model identity (aws, Bedrock)", way: way, cells: bedrockCells, env: bedrock,
				bins: with("aws", standInText(text, 255)), want: "NOT READY", code: 1},
			doctorCase{check: "model identity", way: way, cells: claudeCells,
				bins: with("model-who", standInText(text, 255)), want: "NOT READY", code: 1})
	}
	return cases
}

// runDoctorCase runs doctor for one case in a folder of its own. It reports
// through the error, so both CLIs can run at once.
func runDoctorCase(c doctorCase, which, dir string) (result, error) {
	bin := filepath.Join(dir, "bin")
	for _, d := range []string{bin, filepath.Join(dir, "a:b"), filepath.Join(dir, "ws"), filepath.Join(dir, "home"), filepath.Join(dir, "saved")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return result{}, err
		}
	}
	trial := strings.ReplaceAll(strings.ReplaceAll(doctorTrial, "@TASK@", c.task)+c.cells, "@DIR@", dir)
	files := map[string]string{"task-prompt.md": "say hello\n", "saved/auth.json": `{"tokens":{"id_token":"x"},"last_refresh":"` + time.Now().UTC().Format(time.RFC3339) + `"}`}
	if c.breakRoot {
		files["plain-file"] = "x"
		trial = strings.Replace(trial, dir+"/ws", dir+"/plain-file/ws", 1)
	}
	files["trial.toml"] = trial
	for name, text := range c.files {
		files[name] = text
	}
	for name, target := range c.links {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755); err != nil {
			return result{}, err
		}
		if err := os.Symlink(target, filepath.Join(dir, name)); err != nil {
			return result{}, err
		}
	}
	for name, text := range files {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755); err != nil {
			return result{}, err
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
			return result{}, err
		}
	}
	for name, script := range c.bins {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(bin, name)), 0o755); err != nil {
			return result{}, err
		}
		if err := os.WriteFile(filepath.Join(bin, name), []byte(script), 0o755); err != nil {
			return result{}, err
		}
	}
	args := append([]string{"doctor", filepath.Join(dir, "trial.toml")}, c.args...)
	if c.offline {
		args = append(args, "--offline")
	}
	var cmd *exec.Cmd
	if which == "py" {
		cmd = exec.Command(python, append([]string{"-I", filepath.Join(root, "skills", "ajx", "bin", "ajx")}, args...)...)
	} else {
		cmd = exec.Command(goBin, args...)
	}
	cmd.Dir = dir
	// Only this case's stand-ins and the system folders (without aws or an agent program).
	cmd.Env = append([]string{"HOME=" + filepath.Join(dir, "home"), "PATH=" + bin + ":" + testenv.SystemPath(), "COLUMNS=80",
		"CI=1", "LANG=C.UTF-8", "TMPDIR=" + os.TempDir(), "SHELL=/bin/sh", "NO_COLOR=1"}, c.env...)
	for i := range cmd.Env {
		cmd.Env[i] = strings.ReplaceAll(cmd.Env[i], "@DIR@", dir)
	}
	var out, errb strings.Builder
	cmd.Stdout, cmd.Stderr = &out, &errb
	err := cmd.Run()
	code := 0
	if ee, isExit := err.(*exec.ExitError); isExit {
		code = ee.ExitCode()
	} else if err != nil {
		return result{}, fmt.Errorf("%s %v: %w", which, args, err)
	}
	// The banner is shared; the line after it names the implementation.
	text := strings.TrimPrefix(out.String(), ajx.Logo+"v"+ajx.Version+"\n\n")
	if i := strings.Index(text, "\n"); i >= 0 {
		text = text[i+1:]
	}
	text = runnerRe.ReplaceAllString(text, "    runner=$1\n") // the two print its keys in another order
	return result{code, strings.ReplaceAll(text, dir, "<dir>"), errb.String()}, nil
}

// TestParityDoctorFailedChecks: for one setup both CLIs give one doctor
// verdict and one exit code, and neither says READY, or exits 0, when a check
// failed or could not run. One case per check and per way it can fail.
func TestParityDoctorFailedChecks(t *testing.T) {
	for _, c := range doctorCases() {
		c := c
		t.Run(c.check+"/"+c.way, func(t *testing.T) {
			t.Parallel()
			if c.slow && testing.Short() || c.minutes && os.Getenv("AJX_PARITY_SLOW") != "1" {
				t.Skip("waits for a fixed time limit")
			}
			// Not t.TempDir: its name carries the case's, and a trial path may not hold a comma.
			base, err := os.MkdirTemp("", "ajx-doctor-case-")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { os.RemoveAll(base) })
			if base, err = filepath.EvalSymlinks(base); err != nil { // macOS: the temporary folder sits behind a link
				t.Fatal(err)
			}
			pyDir, goDir := filepath.Join(base, "py"), filepath.Join(base, "go")
			var py result
			var pyErr error
			done := make(chan struct{})
			go func() { // both CLIs wait for the same time limit at once
				defer close(done)
				py, pyErr = runDoctorCase(c, "py", pyDir)
			}()
			gov, goErr := runDoctorCase(c, "go", goDir)
			<-done
			if pyErr != nil || goErr != nil {
				t.Fatalf("python: %v; go: %v", pyErr, goErr)
			}
			t.Logf("ROW | %s | %s | go: %s, exit %d | python: %s, exit %d |", c.check, c.way,
				verdict(gov.stdout), gov.code, verdict(py.stdout), py.code)
			for which, r := range map[string]result{"python": py, "go": gov} {
				if verdict(r.stdout) != c.want || r.code != c.code {
					t.Errorf("%s: verdict %q, exit %d; want %q, exit %d\n%s%s", which, verdict(r.stdout), r.code,
						c.want, c.code, r.stdout, r.stderr)
				}
				if !strings.Contains(r.stdout, c.ends) {
					t.Errorf("%s: no %q in\n%s", which, c.ends, r.stdout)
				}
				if hint := strings.Contains(r.stdout, "write `signs_in = "); hint != (c.hint != "") ||
					hint && !strings.Contains(r.stdout, "\""+c.hint+"\"") {
					t.Errorf("%s: want the way out %q in\n%s", which, c.hint, r.stdout)
				}
				if !strings.Contains(r.stdout, "\n    "+c.says) {
					t.Errorf("%s: no line %q in\n%s", which, c.says, r.stdout)
				}
			}
			same(t, "doctor: "+c.check+", "+c.way, py, gov, nil)
		})
	}
}
