package parity

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// A codex that signs in as the real one of its version does, by its public
// source: before 0.35.0 with a saved sign-in, else OPENAI_API_KEY; from 0.44.0
// with CODEX_API_KEY, else a saved sign-in; between them with a saved one only.
// The address is OPENAI_BASE_URL before 0.119.0, and openai_base_url from
// 0.115.0; a provider in its folder comes before all that. It writes down which of the made-up values it used, and never one.
const codexByVersion = `#!/bin/sh
here=${0%/bin/*}; minor=$(cat "$here/version")
[ "$1" = --version ] && { echo "codex-cli 0.$minor.0"; exit 0; }
name() { case "$1" in "") echo none;; made-up-openai) echo openai;; made-up-codex) echo codex;; *) echo other;; esac; }
saved=; [ -e "${CODEX_HOME:-$HOME/.codex}/auth.json" ] && saved=saved
if [ "$minor" -lt 35 ]; then as=${saved:-$(name "$OPENAI_API_KEY")}
elif [ "$minor" -ge 44 ] && [ -n "$CODEX_API_KEY" ] && [ "$1" != login ]; then as=$(name "$CODEX_API_KEY")
else as=${saved:-none}; fi
if [ "$1" = login ]; then [ "$as" = none ] && { echo "Not logged in" >&2; exit 1; }; echo "Logged in" >&2; exit 0; fi
to=openai.com; [ "$minor" -lt 119 ] && to=${OPENAI_BASE_URL:-$to}
own=$(sed -n 's/^model_providers.ajx = .*base_url = "\([^"]*\)", env_key = "AJX_OPENAI_API_KEY".*/\1/p' "${CODEX_HOME:-$HOME/.codex}/config.toml" 2>/dev/null)
case " $* " in *" --ignore-user-config "*) own=;; esac
[ -n "$own" ] && { to=$own; if [ -n "$AJX_OPENAI_API_KEY" ]; then as=$(name "$AJX_OPENAI_API_KEY"); elif [ "$minor" -ge 80 ]; then as=none; fi; }
for a in "$@"; do case "$a" in *made-up-*) echo "A KEY ON THE COMMAND LINE" >> "$here/who";; openai_base_url=*) [ "$minor" -ge 115 ] && to=$(echo "${a#*=}" | tr -d '"');; esac
  [ "$prev" = --output-last-message ] && { response=$a; stage=$(basename "$a" .response.txt); }; prev=$a; done
cat > /dev/null
[ "$to" = https://api.openai.com/v1 ] && to=openai.com
echo "$as at $to" >> "$here/who"
[ "$as" = none ] && { echo "401 Unauthorized" >&2; exit 1; }
echo '{"type":"thread.started","thread_id":"th-1"}'
` + codexAnswers + `echo '{"type":"turn.completed","usage":{"input_tokens":1,"cached_input_tokens":0,"output_tokens":1}}'
`

// TestParityOpenAIKeyReachesCodex: with the auth type openai-api worker,
// narration and reporter sign in with the key that the trial names, or doctor
// says before the start that they will not. No other command gets the key under
// the second name, and no record holds a value.
func TestParityOpenAIKeyReachesCodex(t *testing.T) {
	secret := regexp.MustCompile(`made-up-(openai|pw)`)
	const profile = "[auth.a]\ntype = \"openai-api\"\nenv = { OPENAI_API_KEY = \"${OPENAI_API_KEY}\" }\n"
	for _, c := range []struct {
		name, version, auth, more, cell, says string
		saved                                 bool
		env                                   []string
		doctor                                int
		who                                   string // of every call; "" when no call may go out
		never                                 string // the cell that may not get the key
		run                                   string // what run says, where doctor has its own words for a missing variable
	}{
		{name: "today's Codex", version: "180", who: "openai at openai.com"},
		{name: "the first that reads it", version: "44", who: "openai at openai.com"},
		{name: "a person's own settings and a saved sign-in", version: "180", cell: "config = \"user\"\n", saved: true, who: "openai at openai.com"},
		{name: "the caller has both keys", version: "180", env: []string{"CODEX_API_KEY=made-up-codex"}, who: "openai at openai.com"},
		{name: "no table in the trial", version: "180", auth: "[auth.a]\ntype = \"openai-api\"\n", who: "openai at openai.com"},
		{name: "a CODEX_API_KEY of the profile's own", version: "180", auth: strings.Replace(profile, " }", ", CODEX_API_KEY = \"made-up-codex\" }", 1), who: "codex at openai.com"},
		{name: "a gateway", version: "180", auth: strings.Replace(profile, " }", ", OPENAI_BASE_URL = \"https://gateway.example/v1\" }", 1), who: "openai at https://gateway.example/v1"},
		{name: "the caller's gateway", version: "119", env: []string{"OPENAI_BASE_URL=https://gateway.example/v1"}, who: "openai at https://gateway.example/v1"},
		{name: "a gateway and an older Codex", version: "100", env: []string{"OPENAI_BASE_URL=https://gateway.example/v1"}, who: "openai at https://gateway.example/v1"},
		{name: "a password in the address", version: "180", env: []string{"OPENAI_BASE_URL=https://me:" + "made-up-pw" + "@gateway.example"}, doctor: 1, says: "OPENAI_BASE_URL is not a plain http address"},
		{name: "a local profile", version: "180", more: "[environments.here]\nbackend = \"local\"\n", cell: "environment = \"here\"\nenv = { PATH = \"@DIR@/bin:/usr/bin:/bin\" }\n", who: "openai at openai.com"},
		{name: "the caller's gateway and a local profile", version: "100", env: []string{"OPENAI_BASE_URL=https://gateway.example/v1"},
			more: "[environments.here]\nbackend = \"local\"\n", cell: "environment = \"here\"\nenv = { PATH = \"@DIR@/bin:/usr/bin:/bin\" }\n", who: "openai at https://gateway.example/v1"},
		{name: "a gateway in the trial's env", version: "180", more: "[env]\nOPENAI_BASE_URL = \"https://gateway.example/v1\"\n", doctor: 1, says: "the trial names an address that an OpenAI key can be for (OPENAI_BASE_URL"},
		{name: "a gateway in one cell's env", version: "180", cell: "env = { OPENAI_BASE_URL = \"https://gateway.example/v1\" }\n", doctor: 1, says: "reporter: the trial names an address that an OpenAI key can be for (OPENAI_BASE_URL"},
		{name: "a gateway that is empty", version: "180", auth: strings.Replace(profile, " }", ", OPENAI_BASE_URL = \"${NO_SUCH_GATEWAY}\" }", 1), doctor: 1, says: "OPENAI_BASE_URL is named but empty"},
		{name: "a gateway in the runner", version: "180", more: "[runner]\ntype = \"wrapper\"\nprefix = [\"env\", \"OPENAI_BASE_URL=https://gateway.example/v1\"]\n", doctor: 1,
			says: "the trial names an address that an OpenAI key can be for (OPENAI_BASE_URL"},
		{name: "an own command that is called codex", version: "180", env: []string{"OPENAI_BASE_URL=https://gateway.example/v1"},
			more: "[adapters.codex]\nexecute = [\"codex\", \"exec\", \"{prompt}\"]\nversion = [\"codex\", \"--version\"]\n", doctor: -1},
		{name: "a gateway beside an unset of the caller's", version: "180", env: []string{"OPENAI_BASE_URL=https://other.example"},
			auth: strings.Replace(profile, " }", ", OPENAI_BASE_URL = \"HTTPS://gateway.example/v1\" }\nunset = [\"OPENAI_BASE_URL\"]", 1), who: "openai at HTTPS://gateway.example/v1"},
		{name: "a gateway in another profile of the same key", version: "180", auth: strings.Replace(profile, " }", ", OPENAI_BASE_URL = \"https://gateway.example/v1\" }", 1) + "[auth.b]\ntype = \"openai-api\"\n",
			cell: "[[cells]]\nid = \"d\"\nharness = \"codex\"\nauth = \"b\"\n", doctor: 1, says: "auth b has none, so its key could go to the wrong place: write OPENAI_BASE_URL in the env of [auth.b]"},
		{name: "a gateway in a runner that repeats the profile's", version: "180", auth: strings.Replace(profile, " }", ", OPENAI_BASE_URL = \"https://gateway.example/v1\" }", 1),
			more: "[runner]\ntype = \"wrapper\"\nprefix = [\"env\", \"OPENAI_BASE_URL=https://gateway.example/v1\"]\n", doctor: 4, who: "openai at https://gateway.example/v1"},
		{name: "an own command with an address of its own", version: "180", more: "[adapters.own]\nexecute = [\"codex\", \"exec\", \"{prompt}\"]\nenv = { OPENAI_BASE_URL = \"https://gateway.example/v1\" }\n",
			cell: "[[cells]]\nid = \"d\"\nharness = \"own\"\nauth = \"a\"\n", doctor: 1, says: "the trial names an address that an OpenAI key can be for (OPENAI_BASE_URL"},
		{name: "an own command and an address of the profile", version: "180", auth: strings.Replace(profile, " }", ", OPENAI_BASE_URL = \"https://gateway.example/v1\" }", 1),
			more: "[adapters.own]\nexecute = [\"codex\", \"exec\", \"{prompt}\"]\n", cell: "[[cells]]\nid = \"d\"\nharness = \"own\"\nauth = \"a\"\n", doctor: -1, never: "d"},
		{name: "an address among the cell's args", version: "180", cell: "args = [\"-c\", \"openai_base_url=https://gateway.example/v1\"]\n", doctor: 1, says: "the trial names an address that an OpenAI key can be for (OPENAI_BASE_URL"},
		{name: "a provider among the cell's args", version: "180", cell: "config = \"user\"\nargs = [\"-c\", \"model_provider=corp\"]\n", doctor: 1, says: "the key of auth a could go to another address. Move them to args = [...] in [auth.a] (type = \"openai-api\")"},
		{name: "another auth type that brings the key", version: "180", auth: "[auth.a]\ntype = \"env\"\nenv = { CODEX_API_KEY = \"made-up-codex\" }\n", cell: "args = [\"-c\", \"model_provider=corp\"]\n", doctor: 1,
			says: "Move them to args = [...] in [auth.a] (type = \"env\")"},
		{name: "a provider among the profile's args", version: "180", cell: "config = \"user\"\n", auth: profile + "args = [\"-c\", \"model_provider=corp\"]\n", who: "openai at openai.com"},
		{name: "a cell and its profile name two", version: "180", auth: strings.Replace(profile, " }", ", OPENAI_BASE_URL = \"https://api.openai.com/v1\" }", 1),
			cell: "env = { OPENAI_BASE_URL = \"https://gateway.example/v1\" }\n", doctor: 1, says: "the trial names one OPENAI_BASE_URL for this agent, and auth a another"},
		{name: "one for all and another in the cell", version: "180", more: "[env]\nOPENAI_BASE_URL = \"https://api.openai.com/v1\"\n",
			cell: "env = { OPENAI_BASE_URL = \"https://gateway.example/v1\" }\n", doctor: 1, says: "reporter: the trial names an address that an OpenAI key can be for (OPENAI_BASE_URL"},
		{name: "one for the task and another in the profile", version: "180", auth: strings.Replace(profile, " }", ", OPENAI_BASE_URL = \"https://gateway.example/v1\" }", 1),
			more: "[env]\nOPENAI_BASE_URL = \"https://task.example/v1\"\n", doctor: -1, who: "openai at https://gateway.example/v1"},
		{name: "a caller's address beside a cell's", version: "180", env: []string{"OPENAI_BASE_URL=https://api.openai.com/v1"},
			cell: "env = { OPENAI_BASE_URL = \"https://gateway.example/v1\", A = \"-u\" }\n", doctor: 1, says: "reporter: the trial names an address that an OpenAI key can be for (OPENAI_BASE_URL"},
		{name: "a provider beside it", version: "180", auth: profile + "[auth.p]\ntype = \"codex-provider\"\nprovider = \"p\"\nconfig = ['model_providers.p.base_url=\"https://gateway.example/v1\"', 'model_providers.p.env_key=\"K\"']\n",
			doctor: 1, says: "the trial names an address that an OpenAI key can be for (OPENAI_BASE_URL"},
		{name: "another product's address and one that is taken away", version: "180", more: "[env]\nANTHROPIC_BASE_URL = \"https://other.example\"\n[runner]\ntype = \"wrapper\"\nprefix = [\"env\", \"-u\", \"OPENAI_BASE_URL\"]\n",
			doctor: 4, who: "openai at openai.com"},
		{name: "an unset of the caller's gateway", version: "180", env: []string{"OPENAI_BASE_URL=https://gateway.example/v1"}, auth: profile + "unset = [\"OPENAI_BASE_URL\"]\n", who: "openai at openai.com"},
		{name: "a blank key", version: "180", env: []string{"OPENAI_API_KEY=  "}, cell: "config = \"user\"\n", saved: true, doctor: 1, says: "auth a has no key", run: "auth a has no key, and Codex could use another sign-in: set OPENAI_API_KEY"},
		{name: "no key beside another of the caller's", version: "180", env: []string{"OPENAI_API_KEY=", "CODEX_API_KEY=made-up-codex"},
			auth: "[auth.a]\ntype = \"openai-api\"\nenv = { OPENAI_BASE_URL = \"https://gateway.example/v1\" }\n", doctor: 1, says: "missing env var OPENAI_API_KEY", run: "auth a has no key, and Codex could use another sign-in: set OPENAI_API_KEY"},
		{name: "no key under a name of the team, and a saved sign-in", version: "180", cell: "config = \"user\"\n", saved: true,
			auth: strings.Replace(profile, "${OPENAI_API_KEY}", "${TEAM_KEY}", 1), doctor: 1, says: "missing env var OPENAI_API_KEY", run: "auth a has no key, and Codex could use another sign-in: set TEAM_KEY"},
		{name: "a key of the profile's own that is empty", version: "180", doctor: 1, says: "env CODEX_API_KEY references ${NO_SUCH_KEY} which is empty", run: "auth a has no key, and Codex could use another sign-in: set NO_SUCH_KEY",
			auth: strings.Replace(profile, " }", ", OPENAI_BASE_URL = \"https://gateway.example/v1\", CODEX_API_KEY = \"${NO_SUCH_KEY}\" }\nunset = [\"CODEX_API_KEY\"]", 1)},
		{name: "a trial that takes the caller's key away", version: "180", doctor: 1, says: "auth a has no key", run: "Write OPENAI_API_KEY = \"${OPENAI_API_KEY}\" in the env of [auth.a]",
			auth: "[auth.a]\ntype = \"openai-api\"\nunset = [\"OPENAI_API_KEY\"]\n"},
		{name: "a cell that blanks the key beside another of the caller's", version: "180", env: []string{"CODEX_API_KEY=made-up-codex"}, auth: "[auth.a]\ntype = \"openai-api\"\n",
			cell: "env = { OPENAI_API_KEY = \"\" }\n", doctor: 1, says: "auth a has no key", run: "Write OPENAI_API_KEY = \"${OPENAI_API_KEY}\" in the env of [auth.a]"},
		{name: "an unset of the name that Codex reads", version: "180", cell: "config = \"user\"\n", saved: true, auth: profile + "unset = [\"CODEX_API_KEY\"]\n",
			doctor: 1, says: "`unset` takes CODEX_API_KEY away"},
		{name: "a name that only ends like an address", version: "180", more: "[env]\ndatabase_url = \"postgres://db\"\nknowledge_base_url = \"http://kb\"\n", who: "openai at openai.com"},
		{name: "an old Codex", version: "30", who: "openai at openai.com"},
		{name: "an old Codex that takes the saved sign-in first", version: "30", cell: "config = \"user\"\n", saved: true, doctor: 4, says: "takes a sign-in saved in your Codex folder before this key: update it"},
		{name: "a saved sign-in and a gateway", version: "30", cell: "config = \"user\"\n", saved: true, doctor: 1, says: "OPENAI_BASE_URL is not OpenAI's own address, and with config = \"user\" a Codex before 0.44.0 would send the sign-in saved in your Codex folder there",
			auth: strings.Replace(profile, " }", ", OPENAI_BASE_URL = \"https://gateway.example/v1\" }", 1)},
		{name: "a saved sign-in and the caller's gateway", version: "40", cell: "config = \"user\"\n", saved: true, env: []string{"OPENAI_BASE_URL=https://gateway.example/v1"},
			doctor: 1, says: "write config = \"clean\" in the cell, or write unset = [\"OPENAI_BASE_URL\"] in [auth.a]"},
		{name: "a gateway behind ssh", version: "180", auth: strings.Replace(profile, " }", ", OPENAI_BASE_URL = \"https://gateway.example/v1\" }", 1), more: "[runner]\ntype = \"wrapper\"\nprefix = [\"ssh\", \"user@host\", \"cd {workspace} &&\"]\n",
			doctor: 1, says: "OPENAI_BASE_URL is not OpenAI's own address, and ssh in runner.prefix may not pass the key on"},
		{name: "a gateway and a prefix that takes the Codex folder away", version: "180", auth: strings.Replace(profile, " }", ", OPENAI_BASE_URL = \"https://gateway.example/v1\" }", 1), more: "[runner]\ntype = \"wrapper\"\nprefix = [\"env\", \"-u\", \"CODEX_HOME\"]\n",
			doctor: 1, says: "OPENAI_BASE_URL is not OpenAI's own address, and env in runner.prefix may not pass the key on"},
		{name: "a gateway and a prefix that takes both away unseen", version: "180", saved: true, auth: strings.Replace(profile, " }", ", OPENAI_BASE_URL = \"https://gateway.example/v1\" }", 1),
			more: "[runner]\ntype = \"wrapper\"\nprefix = [\"env\", \"-uCODEX_HOME\", \"-uCODEX_API_KEY\"]\n", doctor: 4},
		{name: "a gateway and a prefix that brings another key", version: "180", auth: strings.Replace(profile, " }", ", OPENAI_BASE_URL = \"https://gateway.example/v1\" }", 1),
			more: "[runner]\ntype = \"wrapper\"\nprefix = [\"bash\", \"-c\", \". @DIR@/keys; exec \\\"$@\\\"\", \"bash\"]\n", doctor: 4, who: "openai at https://gateway.example/v1"},
		{name: "a prefix that drops the variables", version: "180", doctor: 4, says: "AJX_OPENAI_API_KEY (sign-in)",
			more: "[runner]\ntype = \"wrapper\"\nprefix = [\"env\", \"-i\", \"PATH=@DIR@/bin:/usr/bin:/bin\"]\n"},
		{name: "a prefix that brings another key and address", version: "100",
			more:   "[runner]\ntype = \"wrapper\"\nprefix = [\"bash\", \"-c\", \". @DIR@/keys; export OPENAI_BASE_URL=https://other.example; exec \\\"$@\\\"\", \"bash\"]\n",
			doctor: 1, says: "OPENAI_BASE_URL"},
		{name: "a prefix that brings another key and address unseen", version: "100",
			more: "[runner]\ntype = \"wrapper\"\nprefix = [\"bash\", \"-c\", \". @DIR@/keys2; exec \\\"$@\\\"\", \"bash\"]\n", doctor: 4, who: "openai at openai.com"},
		{name: "a gateway and a Codex that reads no key, behind a prefix", version: "40", auth: strings.Replace(profile, " }", ", OPENAI_BASE_URL = \"https://gateway.example/v1\" }", 1),
			more: "[runner]\ntype = \"wrapper\"\nprefix = [\"nice\"]\n", doctor: -1},
		{name: "a gateway and a prefix that passes all on", version: "180", auth: strings.Replace(profile, " }", ", OPENAI_BASE_URL = \"https://gateway.example/v1\" }", 1), more: "[runner]\ntype = \"wrapper\"\nprefix = [\"nice\", \"-n\", \"1\"]\n",
			doctor: 4, who: "openai at https://gateway.example/v1"},
		{name: "a person's own settings and OpenAI's own address", version: "180", cell: "config = \"user\"\n", saved: true, env: []string{"OPENAI_BASE_URL=https://api.openai.com/v1"},
			who: "openai at openai.com"},
		{name: "an old Codex and a key of the profile's own", version: "30", who: "codex at https://gateway.example/v1",
			auth: strings.Replace(profile, " }", ", OPENAI_BASE_URL = \"https://gateway.example/v1\", CODEX_API_KEY = \"made-up-codex\" }", 1)},
		{name: "a Codex that reads no key", version: "40", doctor: 1, says: "This Codex is older than 0.44.0, the first that reads CODEX_API_KEY: update it"},
		{name: "a plain key without the auth type", version: "180", auth: "[auth.a]\ntype = \"env\"\nenv = { OPENAI_API_KEY = \"${OPENAI_API_KEY}\" }\n", doctor: 1,
			says: "Codex does not read OPENAI_API_KEY by itself: use the auth type openai-api, and ajx gives it that key"},
	} {
		texts := map[string]string{}
		for _, which := range []string{"py", "go"} {
			t.Run(which+" "+c.name, func(t *testing.T) {
				dir := realpath(t.TempDir())
				at := func(name string) string { return filepath.Join(dir, name) }
				auth := c.auth
				if auth == "" {
					auth = profile
				}
				seen := `run = '[ -z "$CODEX_API_KEY" ] || [ "$CODEX_API_KEY" = made-up-codex ] || echo "a check got it" >> "$AJX_TRIAL_DIR/who"'` + "\n"
				files := map[string]string{"bin/codex": codexByVersion, "version": c.version, "task-prompt.md": "x\n", "keys": "export CODEX_API_KEY=made-up-codex OPENAI_API_KEY=made-up-codex\n",
					"keys2": "export CODEX_API_KEY=made-up-codex OPENAI_BASE_URL=https://other.example\n",
					"trial.toml": "[trial]\nid = \"t\"\nproduct = \"p\"\nworkspace_root = \"" + at("ws") + "\"\n[task]\nprompt_file = \"task-prompt.md\"\n" +
						"[reporter]\nharness = \"codex\"\nauth = \"a\"\n" + auth + strings.ReplaceAll(c.more, "@DIR@", dir) + "[[setup]]\n" + seen + "[[verify]]\n" + seen + "[[teardown]]\n" + seen +
						"[[cells]]\nid = \"c\"\nharness = \"codex\"\nauth = \"a\"\n" + strings.ReplaceAll(c.cell, "@DIR@", dir)}
				if c.saved {
					files["home/.codex/auth.json"] = "{}"
				}
				for name, text := range files {
					if err := os.MkdirAll(filepath.Dir(at(name)), 0o755); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(at(name), []byte(text), 0o755); err != nil {
						t.Fatal(err)
					}
				}
				ajx := func(command string) (int, string) {
					argv := []string{goBin}
					if which == "py" {
						argv = []string{python, "-I", filepath.Join(root, "skills", "ajx", "bin", "ajx")}
					}
					cmd := exec.Command(argv[0], append(argv[1:], command, at("trial.toml"))...)
					cmd.Env = append(append(env(), "HOME="+at("home"), "PATH="+at("bin")+":"+os.Getenv("PATH"), "OPENAI_API_KEY=made-up-openai"), c.env...)
					out, _ := cmd.CombinedOutput()
					return cmd.ProcessState.ExitCode(), string(out)
				}
				code, out := ajx("doctor")
				if c.doctor >= 0 && code != c.doctor || !strings.Contains(out, c.says) || secret.MatchString(out) {
					t.Errorf("doctor: exit %d, want %d and %q\n%s", code, c.doctor, c.says, out)
				}
				for _, line := range strings.Split(out, "\n") {
					if strings.Contains(line, "model credentials") || strings.Contains(line, "sign-in.") || strings.Contains(line, "PROBLEMS") {
						texts[which] += line + "\n"
					}
				}
				if c.never != "" { // its calls name no key
					ajx("run")
					raw, _ := os.ReadFile(at("ajx-reports/p/t/runs/" + c.never + "-r1/execute.stderr.txt"))
					if !strings.Contains(string(raw), "401") {
						t.Errorf("the key went to another command without its address: %s", raw)
					}
					return
				}
				if code, out = ajx("validate"); c.run != "" && code != 0 { // it does not ask for a key
					t.Errorf("validate: exit %d\n%s", code, out)
				}
				if c.who == "" { // whatever is wrong: no call takes the key to an address that the trial did not mean
					code, out = ajx("run")
					who, _ := os.ReadFile(at("who"))
					if regexp.MustCompile(`(saved|codex) at https`).Match(who) {
						t.Errorf("another sign-in went to the gateway: %q\n%s", who, out)
					}
					if strings.Contains(c.says, "OPENAI_BASE_URL") && strings.Contains(string(who), "openai at openai.com") {
						t.Errorf("the key went out without its address: %q\n%s", who, out)
					}
					if refused := c.doctor == 1 && strings.Contains(c.says, "OPENAI_BASE_URL") || strings.Contains(c.says, "is named but") || c.run != "" || strings.Contains(c.says, "takes CODEX_API_KEY"); refused && (code != 2 || len(who) > 0 || !strings.Contains(out, c.run)) {
						t.Errorf("run: exit %d, want 2 and no call: %q\n%s", code, who, out)
					}
					return
				}
				if code, out = ajx("run"); code != 0 {
					t.Errorf("run: exit %d\n%s", code, out)
				}
				who, _ := os.ReadFile(at("who"))
				if lines := strings.Split(strings.TrimSpace(string(who)), "\n"); len(lines) < 3 || strings.Trim(strings.ReplaceAll(string(who), c.who+"\n", ""), "\n") != "" {
					t.Errorf("calls: %q, want only %q\n%s", lines, c.who, out)
				}
				_ = filepath.WalkDir(at("ajx-reports"), func(path string, d os.DirEntry, err error) error {
					if data, _ := os.ReadFile(path); secret.Match(data) {
						t.Errorf("%s holds a value", path)
					}
					return nil
				})
			})
		}
		if texts["py"] != texts["go"] {
			t.Errorf("%s: other words\npy: %s\ngo: %s", c.name, texts["py"], texts["go"])
		}
	}
}

// TestParityChatGPTAccountPays: with a key or a token of the caller's in the
// shell, the ChatGPT account that the trial names, or the one that is saved,
// signs in for every call. Without a saved one the key goes on to work.
func TestParityChatGPTAccountPays(t *testing.T) {
	const work = "[auth.a]\ntype = \"codex-chatgpt\"\ncodex_home = \"~/.codex-work\"\n"
	for _, c := range []struct {
		name, auth, cell, more, env, file, who string
		doctor                                 int
		says                                   string // of doctor
	}{
		{name: "a named account", auth: work, file: ".codex-work", who: "saved", says: "CODEX_API_KEY in your shell is not used"},
		{name: "a named account and a token", auth: work, env: "CODEX_ACCESS_TOKEN=made-up-pw", file: ".codex-work", who: "saved", says: "CODEX_ACCESS_TOKEN in your shell is not used"},
		{name: "a named account with own settings", auth: work, cell: "config = \"user\"\n", file: ".codex-work", who: "saved", says: "CODEX_API_KEY in your shell is not used"},
		{name: "a named account behind a prefix", auth: work, more: "[runner]\ntype = \"wrapper\"\nprefix = [\"env\", \"X=y\"]\n", file: ".codex-work", who: "saved", doctor: -1},
		{name: "the person's own account", file: ".codex", who: "saved", says: "CODEX_API_KEY in your shell is not used"},
		{name: "only a key", who: "codex", says: "CODEX_API_KEY is set"},
		{name: "only a key and setup saves it as a sign-in", more: "[[setup]]\nrun = 'printenv CODEX_API_KEY | codex login; mkdir -p ~/.codex; printf \"{\\042OPENAI_API_KEY\\042: \\042x\\042}\" > ~/.codex/auth.json'\n", doctor: -1, who: "codex|saved"},
		{name: "a named account that nobody signed in", auth: work, file: ".codex", doctor: 1, says: "is not that account. Sign in with"},
		{name: "a key of the profile's own", auth: work + "env = { CODEX_API_KEY = \"${CODEX_API_KEY}\" }\n", file: ".codex-work", who: "codex", says: "CODEX_API_KEY is set"},
		{name: "the way out that is printed", auth: "[auth.a]\ntype = \"openai-api\"\nenv = { OPENAI_API_KEY = \"${CODEX_API_KEY}\" }\n", file: ".codex", who: "codex", says: "OPENAI_API_KEY is set"},
	} {
		for _, which := range []string{"py", "go"} {
			t.Run(which+" "+c.name, func(t *testing.T) {
				dir := realpath(t.TempDir())
				at := func(name string) string { return filepath.Join(dir, name) }
				use := ""
				if c.auth != "" {
					use = "auth = \"a\"\n"
				}
				kept := "" // a check still gets what the shell has
				if c.env == "" {
					kept = "[[verify]]\nrun = '[ \"$CODEX_API_KEY\" = made-up-codex ]'\n"
				}
				files := map[string]string{"bin/codex": codexByVersion, "version": "180", "task-prompt.md": "x\n",
					"trial.toml": "[trial]\nid = \"t\"\nproduct = \"p\"\nworkspace_root = \"" + at("ws") + "\"\n[task]\nprompt_file = \"task-prompt.md\"\n" +
						"[reporter]\nharness = \"codex\"\n" + use + c.auth + c.more + kept +
						"[[cells]]\nid = \"c\"\nharness = \"codex\"\n" + use + c.cell}
				if c.file != "" {
					files["home/"+c.file+"/auth.json"] = `{"tokens": {"id_token": "x"}}`
				}
				for name, text := range files {
					if err := os.MkdirAll(filepath.Dir(at(name)), 0o755); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(at(name), []byte(text), 0o755); err != nil {
						t.Fatal(err)
					}
				}
				ajx := func(command string) (int, string) {
					argv := []string{goBin}
					if which == "py" {
						argv = []string{python, "-I", filepath.Join(root, "skills", "ajx", "bin", "ajx")}
					}
					cmd := exec.Command(argv[0], append(argv[1:], command, at("trial.toml"))...)
					key := c.env
					if key == "" {
						key = "CODEX_API_KEY=made-up-codex"
					}
					cmd.Env = append(env(), "HOME="+at("home"), "PATH="+at("bin")+":"+os.Getenv("PATH"), key)
					out, _ := cmd.CombinedOutput()
					return cmd.ProcessState.ExitCode(), string(out)
				}
				want := c.doctor
				code, out := ajx("doctor")
				if c.doctor == 0 && c.file != "" && c.auth != "" == strings.Contains(c.auth, "chatgpt") {
					want = 4 // the made-up sign-in file has no date
				}
				if c.doctor >= 0 && code != want || !strings.Contains(out, c.says) {
					t.Errorf("doctor: exit %d, want %d and %q\n%s", code, want, c.says, out)
				}
				code, out = ajx("run")
				who, _ := os.ReadFile(at("who"))
				if c.who == "" {
					if code != 2 || len(who) > 0 {
						t.Errorf("run: exit %d, want 2 and no call: %q\n%s", code, who, out)
					}
				} else if calls := len(regexp.MustCompile("(?m)^("+c.who+") at openai.com$").FindAll(who, -1)); code != 0 || calls < 3 || calls != strings.Count(string(who), "\n") {
					t.Errorf("run: exit %d, calls %q, want only %q\n%s", code, who, c.who, out)
				}
				if c.name != "a named account" && c.name != "a named account with own settings" {
					return
				}
				// An attempt that an older ajx made, where the key paid: the change of the payer is said once at the start.
				const says = "WARNING from here on the ChatGPT account in "
				for _, command := range []string{"run", "report"} {
					if _, out = ajx(command); strings.Contains(out, says) {
						t.Errorf("%s says a change that is none:\n%s", command, out)
					}
				}
				file := at("ajx-reports/p/t/runs/c-r1/state.json")
				data, _ := os.ReadFile(file)
				if err := os.WriteFile(file, []byte(strings.ReplaceAll(string(data), "kept_from_agent", "x")), 0o644); err != nil {
					t.Fatal(err)
				}
				if _, out = ajx("run"); strings.Count(out, says) != 1 || !strings.Contains(out, "/home/.codex-work pays. Earlier calls of this trial (c-r1) got CODEX_API_KEY from your shell.") {
					t.Errorf("no word about the payer:\n%s", out)
				}
				if _, out = ajx("report"); strings.Contains(out, says) { // of one run it makes no call
					t.Errorf("report makes no call:\n%s", out)
				}
			})
		}
	}
}
