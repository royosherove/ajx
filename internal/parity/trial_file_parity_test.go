package parity

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/BurntSushi/toml"
)

// standInDocker: a "container" is the folder $FAKE_DOCKER. It writes down what
// docker create was asked for and lets the "worker" say which token it got.
const standInDocker = `#!/bin/sh
case "$1" in
image) exit 0 ;;
create) for a; do printf '%s\n' "$a"; done > "$HOME/docker-create.txt"
  echo "token=$AJX_RUN_TOKEN" > "$HOME/docker-token.txt"; printf '%064d\n' 7 ;;
start) echo worked ;;
container) # how the worker ended; after that it is gone
  [ "$4" = "{{json .State}}" ] && { echo '{"ExitCode":0,"StartedAt":"2026-01-01T00:00:00Z","FinishedAt":"2026-01-01T00:00:01Z"}'; exit 0; }
  echo "Error: No such container: x" >&2; exit 1 ;;
esac
`

// trialFile writes a trial with one quick cell and runs it in both CLIs, each
// in a folder of its own. Marks replace the folders in every answer.
type trialFile struct {
	dir, trial string
	dirs       map[string]string
}

func newTrialFile(t *testing.T, trialKeys, tables, cell string) trialFile {
	t.Helper()
	dir := realpath(t.TempDir())
	f := trialFile{dir, filepath.Join(dir, "trial.toml"), marks("DIR", dir)}
	os.WriteFile(filepath.Join(dir, "task-prompt.md"), []byte("x\n"), 0o644)
	f.write(`[trial]
id = "t"
product = "p"
workspace_root = "` + filepath.Join(dir, "ws") + `"
` + trialKeys + `
[task]
prompt_file = "task-prompt.md"
[adapters.quick]
execute = ["/bin/sh", "-c", "echo token=$AJX_RUN_TOKEN | tee token.txt"]
` + tables + `
[[cells]]
id = "s"
harness = "quick"
` + cell + "\n")
	return f
}

func (f trialFile) write(text string) { os.WriteFile(f.trial, []byte(text), 0o644) }
func (f trialFile) run() string       { return filepath.Join(f.dir, "ajx-reports", "p", "t", "runs", "s-r1") }
func (f trialFile) text() string      { data, _ := os.ReadFile(f.trial); return string(data) }

const shortRun = "prepare,execute,verify,teardown"

const lineEnds = `[env]
LINES = """
one
two"""
[[setup]]
run = "echo ERROR > log.txt; touch left.txt"
[[verify]]
run = """
! grep -q ERROR log.txt
"""
[[verify]]
name = "the variable"
run = """
test "$LINES" = "$(printf 'one\\ntwo')"
"""
[[teardown]]
run = """
rm left.txt
echo this command is longer than sixty characters, its name is cut
"""`

func TestParityWindowsLineEndsMeanTheSame(t *testing.T) {
	answers := map[string]string{}
	for _, which := range []string{"py", "go"} {
		for _, ends := range []string{"\n", "\r\n"} {
			f := newTrialFile(t, "", lineEnds, "")
			f.write(strings.ReplaceAll(f.text(), "\n", ends))
			res := runCLI(t, which, f.dir, "run", f.trial, "--stages", shortRun)
			answer := fmt.Sprintf("exit=%d", res.code)
			for _, file := range []string{"verify.json", "teardown.json"} {
				answer += "\n" + isoRe.ReplaceAllString(file+": "+canonJSON(readFile(filepath.Join(f.run(), file))), "[T]")
			}
			if strings.Contains(answer, `\r`) || !strings.Contains(answer, `"outcome": "partial"`) || strings.Contains(answer, `"exit_code": null`) {
				t.Errorf("%s with %q: %s", which, ends, answer)
			}
			answers[which+ends] = norm(answer, f.dirs)

			if ends == "\n" {
				continue
			}
			// A folder that an older Go CLI made: its commands kept the carriage returns.
			plan := filepath.Join(filepath.Dir(filepath.Dir(f.run())), "matrix-plan.json")
			text := readFile(plan)
			for _, now := range []string{`! grep -q ERROR log.txt\n`, `rm left.txt\necho this command is longer than sixty characters, its name is cut\n`} {
				old := strings.ReplaceAll(now, `\n`, `\r\n`)
				if strings.Count(text, now) == 0 {
					t.Fatalf("%s: no %q in the plan: %s", which, now, text)
				}
				text = strings.ReplaceAll(text, now, old)
			}
			text = strings.ReplaceAll(text, `"rm left.txt\necho this command is longer than sixty characters"`, `"rm left.txt\r\necho this command is longer than sixty character"`)
			if !strings.Contains(text, `sixty character"`) {
				t.Fatalf("%s: the cut name is not in the plan: %s", which, text)
			}
			os.WriteFile(plan, []byte(text), 0o644)
			digest := func(value string) string {
				h := hmac.New(sha256.New, []byte(strings.TrimSpace(readFile(filepath.Join(f.dir, ".ajx-console", "settings.key")))))
				h.Write([]byte("env\x00" + `{"LINES": "` + value + `"}`))
				return hex.EncodeToString(h.Sum(nil))
			}
			inputs := filepath.Join(filepath.Dir(plan), "input-files.json")
			if text = readFile(inputs); !strings.Contains(text, digest(`one\ntwo`)) {
				t.Fatalf("%s: the digest of [env] is not in %s", which, text)
			}
			os.WriteFile(inputs, []byte(strings.ReplaceAll(text, digest(`one\ntwo`), digest(`one\r\ntwo`))), 0o644)
			f.write(f.text() + "# a remark" + ends)
			if again := runCLI(t, which, f.dir, "run", f.trial, "--stages", "measure"); strings.Contains(again.stdout+again.stderr, "changed") || again.code != res.code {
				t.Errorf("%s with %q: a folder an older ajx made is refused: %+v", which, ends, again)
			}
			f.write(strings.Replace(f.text(), "! grep", "grep", 1))
			if again := runCLI(t, which, f.dir, "run", f.trial, "--stages", "verify"); !strings.Contains(again.stdout+again.stderr, "changed") {
				t.Errorf("%s with %q: a changed check is not noticed: %+v", which, ends, again)
			}
		}
	}
	diff(t, "Windows line ends, python", answers["py\n"], answers["py\r\n"])
	diff(t, "Windows line ends, go", answers["go\n"], answers["go\r\n"])
	diff(t, "the two CLIs", answers["py\n"], answers["go\n"])
}

func readFile(path string) string { data, _ := os.ReadFile(path); return string(data) }

func withDocker(t *testing.T) {
	t.Helper()
	docker := filepath.Join(fakeBin, "docker")
	before := readFile(docker)
	os.WriteFile(docker, []byte(standInDocker), 0o755)
	t.Cleanup(func() { os.WriteFile(docker, []byte(before), 0o755) })
}

func TestParityDockerMounts(t *testing.T) {
	withDocker(t)
	os.MkdirAll(filepath.Join(home, "in-home"), 0o755)
	for _, c := range []struct{ mount, source, refused string }{
		{"./data:/data", "DIR/data", ""},
		{"./data/:/data:ro", "DIR/data", ""},
		{".:/all", "DIR", ""},
		{"../beside:/data", "beside", ""},
		{"~/in-home:/h", "HOME/in-home", ""},
		{"DIR//data:/data", "DIR/data", ""},
		{"./file.txt:/f", "DIR/file.txt", ""},
		{"cache:/data", "cache", ""}, // a real volume keeps working
		{"data:/data", "", `write "./data:/data" for that one`},
		{"data/deep:/data", "", `write "./data/deep:/data"`},
		{"$HOME/x:/data", "", "write the path itself, or start it with ~/"},
		{"/data", "", "must read FOLDER:/PATH/IN/THE/CONTAINER"},
		{"./data:data", "", "must read FOLDER:/PATH/IN/THE/CONTAINER"},
		{"./gone:/data", "", "DIR/gone does not exist"},
	} {
		var answers []string
		for _, which := range []string{"py", "go"} {
			f := newTrialFile(t, "", "", "")
			os.MkdirAll(filepath.Join(f.dir, "data", "deep"), 0o755)
			os.WriteFile(filepath.Join(f.dir, "file.txt"), nil, 0o644)
			beside := filepath.Join(filepath.Dir(f.dir), "beside")
			os.MkdirAll(beside, 0o755)
			fill := strings.NewReplacer("DIR", f.dir, "HOME", home, "beside", beside)
			mount := strings.ReplaceAll(c.mount, "DIR", f.dir)
			f.write(f.text() + "runner = { type = \"docker\", image = \"i\", mounts = [\"" + mount + "\"] }\n")
			os.Remove(filepath.Join(home, "docker-create.txt"))
			doctor := runCLI(t, which, f.dir, "doctor", f.trial, "--offline")
			res := runCLI(t, which, f.dir, "run", f.trial, "--stages", shortRun)
			created := readFile(filepath.Join(home, "docker-create.txt"))
			if c.refused != "" {
				want := strings.ReplaceAll(c.refused, "DIR", f.dir)
				_, err := os.Stat(f.run())
				if res.code != 2 || !strings.Contains(res.stderr, want) || created != "" || err == nil {
					t.Errorf("%s %s: not refused with %q: %+v\n%s", which, c.mount, want, res, created)
				}
				if doctor.code != 1 || !strings.Contains(doctor.stdout, want) {
					t.Errorf("%s %s: doctor does not say %q: %+v", which, c.mount, want, doctor)
				}
			} else {
				_, target, _ := strings.Cut(mount, ":")
				if want := "-v\n" + fill.Replace(c.source) + ":" + target + "\n"; !strings.Contains(created, want) {
					t.Errorf("%s %s: docker did not get %q:\n%s\n%+v", which, c.mount, want, created, res)
				}
				if volume := strings.Contains(doctor.stdout, "the docker volume cache, no folder of yours"); volume != (c.source == "cache") {
					t.Errorf("%s %s: doctor: %s", which, c.mount, doctor.stdout)
				}
			}
			var said []string
			for _, line := range strings.Split(doctor.stdout+res.stderr, "\n") {
				if strings.Contains(line, "mount") && !strings.Contains(line, "runner=docker") {
					said = append(said, line)
				}
			}
			answers = append(answers, norm(strings.Join(said, "\n"), f.dirs))
		}
		diff(t, "mount "+c.mount, answers[0], answers[1])
	}
}

// A folder that [[setup]] makes is no fault; one that it does not make stops the worker.
func TestParityDockerMountFromSetup(t *testing.T) {
	withDocker(t)
	for _, which := range []string{"py", "go"} {
		for _, name := range []string{"data", "other"} {
			f := newTrialFile(t, "", "[[setup]]\nrun = 'mkdir \"$AJX_TRIAL_DIR/"+name+"\"'\n",
				`runner = { type = "docker", image = "i", mounts = ["./data:/data"] }`)
			doctor := runCLI(t, which, f.dir, "doctor", f.trial, "--offline")
			os.Remove(filepath.Join(home, "docker-create.txt"))
			runCLI(t, which, f.dir, "run", f.trial, "--stages", shortRun)
			state := readFile(filepath.Join(f.run(), "state.json"))
			started := readFile(filepath.Join(home, "docker-create.txt")) != ""
			if !strings.Contains(doctor.stdout, "NOT CHECKED s: mounts") || strings.Contains(doctor.stdout, "PROBLEMS") {
				t.Errorf("%s: doctor: %s", which, doctor.stdout)
			}
			if started != (name == "data") || strings.Contains(state, "data does not exist") == started {
				t.Errorf("%s, setup makes %s: started %v\n%s", which, name, started, state)
			}
		}
	}
}

func TestParityDroppedSettings(t *testing.T) {
	withDocker(t)
	for _, c := range []struct{ trialKeys, cell, want string }{
		{"", `runner = { type = "docker", image = "i", network = "none" }`, `write args = ["--network", "none"]`},
		{"", `runner = { type = "docker", image = "i", read_only = true }`, `write args = ["--read-only"]`},
		{"", `runner = { type = "docker", image = "i", user = "1000", memory = "64m" }`, `write args = ["--memory", "64m"]`},
		{"", `runner = { type = "docker", image = "i", env = { A = "b" } }`, "the worker's variables go into [env]"},
		{"", `runner = { type = "docker", image = "i", mounts = "./data:/data" }`, "mounts must be a list of strings"},
		{"", `runner = { type = "docker", image = "i", args = "--init" }`, "args must be a list of strings"},
		{"", `runner = "docker"`, "needs image"},
		{"", `runner = { image = "i" }`, `write type = "docker"`},
		{"", `enviroment = "e"`, "cell has no setting enviroment"},
		{"", `Environments = "e"`, "cell has no setting Environments"},
		{`enviroment = "e"`, "", "[trial] has no setting enviroment"},
		{"", `enviornment = "e"`, "cell has no setting enviornment"},
		{`runner = { type = "docker", image = "i" }`, "", "write a [runner] table, or runner in the cell"},
		{`runer = "docker"`, "", "write a [runner] table, or runner in the cell"},
		{"", `runner = { prefix = ["sudo", "-u", "x"] }`, `runner has prefix but no type`},
		{"", `runner = { mounts = ["./x:/x"] }`, `runner has mounts but no type`},
		{"", `runner = { type = "docker", image = "i", init = "true" }`, `write args = ["--init"]`},
		{"", `rnuner = { type = "docker", image = "i" }`, "cell has no setting rnuner"},
		{"", `environemnt = "e"`, "cell has no setting environemnt"},
		{"", "[runer]\ntype = \"docker\"", "write [runner]"},
	} {
		var res [2][3]result
		var dirs [2]map[string]string
		for i, which := range []string{"py", "go"} {
			f := newTrialFile(t, c.trialKeys, "", "")
			dirs[i] = f.dirs
			plain := f.text()
			f.write(plain + c.cell + "\n")
			for j, args := range [][]string{{"validate"}, {"run"}, {"doctor", "--offline"}} {
				res[i][j] = runCLI(t, which, f.dir, append([]string{args[0], f.trial}, args[1:]...)...)
				if r := res[i][j]; !strings.Contains(r.stdout+r.stderr, c.want) || r.code != []int{2, 2, 1}[j] {
					t.Errorf("%s %s with %s%s: %+v", which, args[0], c.trialKeys, c.cell, r)
				}
			}
			if _, err := os.Stat(filepath.Join(f.dir, "ajx-reports")); err == nil {
				t.Errorf("%s: a refused run left an output folder", which)
			}
		}
		for j := range 2 {
			res[0][j].stdout, res[1][j].stdout = norm(res[0][j].stdout, dirs[0]), norm(res[1][j].stdout, dirs[1])
			res[0][j].stderr, res[1][j].stderr = norm(res[0][j].stderr, dirs[0]), norm(res[1][j].stderr, dirs[1])
			same(t, "refusal of "+c.trialKeys+c.cell, res[0][j], res[1][j], nil)
		}
	}
}

func TestParityRunTokenReachesTheWorker(t *testing.T) {
	withDocker(t)
	const teardown = "[[teardown]]\nrun = 'echo \"token=$AJX_RUN_TOKEN\"'\n[[teardown]]\nrun = 'echo plain'\n"
	for _, which := range []string{"py", "go"} {
		for _, cell := range []string{"", `runner = { type = "docker", image = "i" }`} {
			f := newTrialFile(t, "", "[[setup]]\nrun = 'echo \"token=$AJX_RUN_TOKEN\" > setup.txt'\n"+
				"[[verify]]\nrun = 'cat setup.txt'\n"+teardown, cell)
			runCLI(t, which, f.dir, "run", f.trial, "--stages", shortRun)
			state := readJSON(filepath.Join(f.run(), "state.json"))
			token, _ := state["run_token"].(string)
			worker := readFile(filepath.Join(f.run(), "execute.raw.jsonl"))
			if cell != "" {
				worker = readFile(filepath.Join(home, "docker-token.txt"))
			}
			for name, text := range map[string]string{"worker": worker, "verify": readFile(filepath.Join(f.run(), "verify.json")),
				"teardown": readFile(filepath.Join(f.run(), "teardown.json"))} {
				if token == "" || !strings.Contains(text, "token="+token) {
					t.Errorf("%s %s: the %s has not the token %q: %s", which, cell, name, token, text)
				}
			}
		}
		// No token on record: nothing may delete by it, and the cleanup does not count as done.
		f := newTrialFile(t, "", teardown, "")
		runCLI(t, which, f.dir, "run", f.trial, "--stages", "prepare,execute,verify,teardown")
		path := filepath.Join(f.run(), "state.json")
		token, _ := readJSON(path)["run_token"].(string)
		os.WriteFile(path, []byte(strings.Replace(readFile(path), `"run_token": "`+token+`"`, `"run_token": ""`, 1)), 0o644)
		runCLI(t, which, f.dir, "run", f.trial, "--stages", "teardown")
		text := readFile(filepath.Join(f.run(), "teardown.json"))
		if !strings.Contains(text, "no run token on record") || strings.Contains(text, "token=") && strings.Contains(text, `"stdout": "token=`) ||
			!strings.Contains(text, `"stdout": "plain`) || !strings.Contains(readFile(path), `"status": "failed"`) {
			t.Errorf("%s without a token: %s\n%s", which, text, readFile(path))
		}
	}
}

func TestParityRunTokenWarningForAWrapper(t *testing.T) {
	const teardown = "[[teardown]]\nrun = 'echo $AJX_RUN_TOKEN'\n"
	for _, c := range []struct {
		tables, prefix string
		warned         bool
	}{
		{teardown, `["ssh", "me@host", "cd {workspace} &&"]`, true},
		{"", `["ssh", "me@host", "cd {workspace} &&"]`, false},
		{teardown, `["ssh", "me@host", "cd {workspace} && env AJX_RUN_TOKEN={run_token}"]`, false},
	} {
		var out [2]string
		for i, which := range []string{"py", "go"} {
			f := newTrialFile(t, "", c.tables, `runner = { type = "wrapper", prefix = `+c.prefix+" }")
			res := runCLI(t, which, f.dir, "validate", f.trial)
			for _, line := range strings.Split(res.stdout, "\n") {
				if strings.Contains(line, "AJX_RUN_TOKEN") {
					out[i] += norm(line, f.dirs) + "\n"
				}
			}
			if res.code != 0 || (out[i] != "") != c.warned {
				t.Errorf("%s %s: %+v", which, c.prefix, res)
			}
		}
		diff(t, "wrapper warning", out[0], out[1])
	}
}

// A folder that setup made and teardown removed: the worker still tells its
// journey, and docker is not asked for the folder that is gone.
func TestParityDockerMountGoneBeforeTheJourney(t *testing.T) {
	withDocker(t)
	for _, which := range []string{"py", "go"} {
		f := newTrialFile(t, "", "[[setup]]\nrun = 'mkdir \"$AJX_TRIAL_DIR/data\"'\n[[teardown]]\nrun = 'rmdir \"$AJX_TRIAL_DIR/data\"'\n",
			`runner = { type = "docker", image = "i", mounts = ["./data:/data"] }`)
		f.write(strings.Replace(f.text(), "[[setup]]", "resume = [\"/bin/sh\", \"-c\", \"echo journey {session_id}\"]\n[[setup]]", 1))
		f.write(strings.Replace(f.text(), `tee token.txt"]`, `tee token.txt", "{session_id}"]`, 1))
		run := func(stages string) string {
			os.Remove(filepath.Join(home, "docker-create.txt"))
			runCLI(t, which, f.dir, "run", f.trial, "--stages", stages)
			return readFile(filepath.Join(home, "docker-create.txt"))
		}
		if created := run(shortRun); !strings.Contains(created, ":/data") {
			t.Fatalf("%s: the worker did not get the folder: %s", which, created)
		}
		created := run("normalize,narrate")
		if state := readFile(filepath.Join(f.run(), "state.json")); !strings.Contains(created, "journey") || strings.Contains(created, ":/data") || strings.Contains(state, "does not exist") {
			t.Errorf("%s: the journey: %s\n%s", which, created, state)
		}
	}
}

// The attempts of an older ajx did not see ./data, so new ones do not join them.
func TestParityOlderAttemptsWithoutTheMountedFolder(t *testing.T) {
	withDocker(t)
	for _, which := range []string{"py", "go"} {
		f := newTrialFile(t, "", "", `runner = { type = "docker", image = "i", mounts = ["./data:/data"] }`)
		os.Mkdir(filepath.Join(f.dir, "data"), 0o755)
		runCLI(t, which, f.dir, "run", f.trial, "--stages", shortRun)
		again := func() result { return runCLI(t, which, f.dir, "run", f.trial, "--stages", "verify") }
		if res := again(); strings.Contains(res.stderr, "trial file error") {
			t.Errorf("%s: refused its own folder: %+v", which, res)
		}
		plan := filepath.Join(filepath.Dir(filepath.Dir(f.run())), "matrix-plan.json")
		text := readFile(plan)
		older := regexp.MustCompile(`,\s*"mounts": "beside trial.toml"|"mounts": "beside trial.toml",`).ReplaceAllString(text, "")
		if older == text {
			t.Fatalf("%s: the plan does not say what the mounts mean: %s", which, text)
		}
		os.WriteFile(plan, []byte(older), 0o644)
		state := filepath.Join(f.run(), "state.json") // an older ajx kept no settings with the attempt
		os.WriteFile(state, []byte(strings.Replace(readFile(state), `"cell_contract"`, `"-"`, 1)), 0o644)
		if res := again(); res.code != 2 || !strings.Contains(res.stderr, "an older ajx did not give docker the folders") {
			t.Errorf("%s: joined the attempts of an older ajx: %+v", which, res)
		}
		// A damaged record is refused by itself, not by a crash.
		os.WriteFile(filepath.Join(f.run(), "state.json"), nil, 0o644)
		if res := again(); strings.Contains(res.stderr, "Traceback") {
			t.Errorf("%s: %+v", which, res)
		}
	}
}

// Python rebuilds what an older Go CLI read from a file with Windows line ends
// (its records hold that): the decoder's own answer for the same bytes.
func TestParityTheOlderReadingOfWindowsLineEnds(t *testing.T) {
	for _, text := range []string{
		"a = \"\"\"\none\ntwo\"\"\"\n", "a = '''\none\ntwo\n'''\nb = 1\n", "a = '''one\ntwo'''\n", "a = \"\"\"\n\n\"\"\"\n",
		"a = \"\"\"one \\\n   two\nthree\"\"\"\n", "a = '''one \\\n   two'''\n", "a = \"\"\"one\\\\\ntwo\"\"\"\n",
		"a = [\"\"\"\none\n\"\"\",\n  \"x\\ny\"]\nb = \"x\\r\\ny\"\n", "[t]\nq = \"\"\"say \"\"hi\"\"\ntwo\"\"\"\"\"\n",
		"a = 1 # \"\"\"\nb = '''\n# not a comment\n[x]\n'''\n", "a = \"x\\ny\"\n",
		"a = '''\npython3 - <<E\n\"\"\"doc\"\"\"\nE\ntrue\n'''\n", "a = \"\"\"one \\\n\n  two\n\"\"\"\n", "a = \"\"\"one \\  \n  two\nthree\"\"\"\n",
		"a = \"\"\"\"\ntwo\"\"\"\n", "a = \"\"\"one \"\"\\\n\"\" two\nthree\"\"\"\n", "a = \"\"\"\\uE000\ntwo\"\"\"\n",
	} {
		windows := strings.ReplaceAll(text, "\n", "\r\n")
		var old map[string]any
		if _, err := toml.Decode(windows, &old); err != nil {
			t.Fatal(err)
		}
		want, _ := json.Marshal(old)
		cmd := exec.Command(python, "-I", "-c", `import json, sys
sys.path.insert(0, sys.argv[1])
from ajx import spec
print(json.dumps(spec._older_raw(sys.argv[2])))`, filepath.Join(root, "skills", "ajx", "lib"), windows)
		out, err := cmd.CombinedOutput()
		if err != nil || canonJSON(string(out)) != canonJSON(string(want)) {
			t.Errorf("%q: %v\npython %s\ngo     %s", windows, err, out, want)
		}
	}
}

// An attempt that an older ajx began with a setting that is refused today is
// cleaned up by a plain rerun once its setup ran; before that nothing starts.
func TestParityABegunAttemptIsCleanedUpAndNotStarted(t *testing.T) {
	for _, which := range []string{"py", "go"} {
		for _, inSetup := range []bool{true, false} { // killed in setup; or prepared, so its worker would start
			f := newTrialFile(t, "", "[[setup]]\nrun = 'true'\n[[teardown]]\nrun = 'echo x >> \"$AJX_TRIAL_DIR/torn\"'\n", "")
			good := f.text()
			runCLI(t, which, f.dir, "run", f.trial, "--stages", "prepare")
			path := filepath.Join(f.run(), "state.json")
			state := readJSON(path)
			state["stages"].(map[string]any)["prepare"].(map[string]any)["status"] = "running" // killed in setup
			if !inSetup {                                                                      // killed in preflight: the attempt would be prepared again, so it is refused before that
				state["setup_started"] = false // as prepare writes it; without the key it would be an attempt of v1.2.3
			}
			data, _ := json.Marshal(state)
			os.WriteFile(path, data, 0o644)
			f.write(good + "enviroment = \"e\"\n")
			res := runCLI(t, which, f.dir, "run", f.trial, "--stages", shortRun)
			torn := readFile(filepath.Join(f.dir, "torn")) != ""
			if torn != inSetup || !inSetup && res.code != 2 || readFile(filepath.Join(f.run(), "execute.raw.jsonl")) != "" ||
				!inSetup && !strings.Contains(res.stderr, "cell has no setting enviroment") {
				t.Errorf("%s: %+v\n%s", which, res, readFile(path))
			}
			if !inSetup { // corrected, it runs
				f.write(good)
				runCLI(t, which, f.dir, "run", f.trial)
				if readFile(filepath.Join(f.run(), "execute.raw.jsonl")) == "" {
					t.Errorf("%s: the corrected trial does not start: %s", which, readFile(path))
				}
			}
		}
	}
}
