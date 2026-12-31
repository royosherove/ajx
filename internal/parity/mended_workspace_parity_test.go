package parity

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/royosherove/ajx/internal/util"
)

const inEnvironment = "environment = \"dev\"\nauth = \"none\"\n[environments.dev]\nbackend = \"local\"\n[auth.none]\ntype = \"env\"\nisolates_config = true\n"

func workspaceOf(dir string) string {
	return util.S(util.Get(readJSON(dir+"own/runs/a-r1/state.json"), "paths", "workspace"))
}

func editState(t *testing.T, dir string, edit func(state map[string]any)) {
	t.Helper()
	path := dir + "own/runs/a-r1/state.json"
	state := readJSON(path)
	edit(state)
	data, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	put(t, path, string(data))
}

// filesBelow are the names of all files below folder, but no folder names.
func filesBelow(folder string) string {
	names := []string{}
	_ = filepath.Walk(folder, func(path string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() {
			rel, _ := filepath.Rel(folder, path)
			names = append(names, rel)
		}
		return nil
	})
	sort.Strings(names)
	return strings.Join(names, " ")
}

// TestParityWhatThePersonChangedInAWaitingWorkspaceIsNotDeleted: a cleanup failed, so the
// workspace waits. What the person changes there and the reports leave out is moved beside it
// before the rest goes; what only a command of the trial changed is not. One CLI begins, the
// other goes on: they read each other's note.
func TestParityWhatThePersonChangedInAWaitingWorkspaceIsNotDeleted(t *testing.T) {
	const mend = "mended"
	cleanup := []string{"--runs", "a-r1", "--stages", "teardown,render"}
	for name, c := range map[string]struct {
		teardown, more string
		first          []string
		act            string // mended, or a file that is written
		then           [][]string
		aside          string
	}{
		"mended":                {act: mend, then: [][]string{cleanup}, aside: ".env .git/mine dist/note"},
		"by hand":               {act: mend, then: [][]string{append(cleanup[:4:4], "--cleaned-by-hand")}, aside: ".env .git/mine dist/note"},
		"in an environment":     {more: inEnvironment, act: mend, then: [][]string{{"--runs", "a-r1", "--stages", "teardown,release,render,archive"}}, aside: ".env .git/mine dist/note"},
		"plain runs between":    {act: mend, then: [][]string{{}, cleanup}, aside: ".env .git/mine dist/note"},
		"their own .gitignore":  {act: "theirs", then: [][]string{cleanup}, aside: ".env .gitignore"},
		"a new file only":       {act: "local.env", then: [][]string{cleanup}, aside: "local.env"},
		"untouched":             {then: [][]string{cleanup}},
		"looked at":             {act: ".git/index", then: [][]string{cleanup}},
		"a file that is kept":   {act: "a.txt", then: [][]string{cleanup}},
		"the cleanup writes":    {teardown: "echo x >> .env; echo x >> .git/log; echo x > dist/log; ", then: [][]string{cleanup}},
		"stage by stage":        {first: []string{"--stages", "prepare,execute"}, act: mend, then: [][]string{{}}, aside: ".env .git/mine dist/note"},
		"untouched by stage":    {first: []string{"--stages", "prepare,execute"}, then: [][]string{{"--stages", "verify,teardown"}, {"--stages", "archive,render"}}},
		"kept":                  {first: []string{"--keep-workspace"}, act: mend, then: [][]string{{}, {"--runs", "a-r1", "--stages", "archive,render"}}, aside: ".env .git/mine dist/note"},
		"kept, untouched":       {first: []string{"--keep-workspace"}, then: [][]string{{"--runs", "a-r1", "--stages", "archive,render"}}},
		"a read-only folder":    {act: "closed", then: [][]string{cleanup}, aside: "dist/ro/note"},
		"killed as it archived": {act: "killed", then: [][]string{{"--runs", "a-r1", "--stages", "teardown"}, {}}, aside: ".env .git/HEAD dist/b local.env"},
		"an older ajx began it": {act: "older", then: [][]string{cleanup}, aside: ".env .git/HEAD dist/b local.env"},
	} {
		for _, order := range [][2]string{{"py", "go"}, {"go", "py"}} {
			dir := printedTrial(t, "echo W=1 > .env; echo W=2 > local.env; rm local.env; mkdir -p dist .git; echo b > dist/b; echo ref > .git/HEAD", "true",
				c.teardown+"test -e HERE/online'''\nlocation = '''host", c.more)
			put(t, dir+"fixture/.gitignore", "*.env\n.env\ndist/\n")
			if c.first != nil {
				put(t, dir+"online", "")
			}
			first := runCLI(t, order[0], dir, append([]string{"run", "trial.toml", "--no-synthesis"}, c.first...)...)
			home := workspaceOf(dir)
			if c.first == nil {
				for _, said := range []string{first.stdout + first.stderr, runCLI(t, order[1], dir, "status", "trial.toml").stdout} {
					if c.more == "" && !regexp.MustCompile(`deleted then, but (those that you|what you) change or add .*first goe?s? to `+home+"-changed").MatchString(said) {
						t.Errorf("%s %v: no word before what becomes of the files\n%s", name, order, said)
					}
				}
			}
			switch c.act {
			case "":
			case mend:
				put(t, home+"/.env", "KEY=mine\n")
				put(t, home+"/.git/mine", "a commit\n")
				put(t, home+"/dist/note", "mine\n")
			case "theirs":
				put(t, home+"/.env", "KEY=mine\n")
				put(t, home+"/.gitignore", ".gitignore\n.env\ndist/\n")
			case "closed":
				put(t, home+"/dist/ro/note", "mine\n")
				if err := errors.Join(os.Chmod(home+"/dist/ro", 0o555), os.Chmod(home+"/dist", 0o555)); err != nil {
					t.Fatal(err)
				}
			case "older", "killed":
				put(t, home+"/local.env", "KEY=mine\n")
				editState(t, dir, func(state map[string]any) {
					delete(state, "workspace_seen")
					if c.act == "killed" {
						delete(state, "workspace_waits")
						util.Map(util.Map(state["stages"])["archive"])["status"] = "running"
					}
				})
			default:
				put(t, home+"/"+c.act, "KEY=mine\n")
			}
			if state := readFile(dir + "own/runs/a-r1/state.json"); strings.Contains(state, "KEY=mine") {
				t.Errorf("%s %v: a value is in state.json", name, order)
			}
			put(t, dir+"online", "")
			var last result
			for _, step := range c.then {
				last = runCLI(t, order[1], dir, append([]string{"run", "trial.toml", "--no-synthesis"}, step...)...)
			}
			got := filesBelow(home + "-changed")
			if made := strings.Replace(got+" ", ".gitignore ", "", 1); c.aside != "" && c.act != "theirs" && (made == got+" " || readFile(home+"-changed/.gitignore") != util.IgnoreAll) {
				t.Errorf("%s %v: git takes the files in %q", name, order, got)
			} else if c.act != "theirs" {
				got = strings.TrimSpace(made)
			}
			if c.act != "older" && c.act != "killed" { // the whole folder goes, with what lay beside the change
				got = strings.TrimSpace(strings.NewReplacer(".git/HEAD ", "", "dist/b ", "").Replace(got))
			}
			if util.Get(readJSON(dir+"own/runs/a-r1/state.json"), "stages", "archive", "status") != "done" || here(home) || got != c.aside {
				t.Errorf("%s %v: code %d, the workspace is there %v, kept %q, want %q\n%s%s", name, order, last.code, here(home), got, c.aside, last.stdout, last.stderr)
			}
			if saved := filesBelow(dir + "own/runs/a-r1/workspace"); strings.Contains(saved, ".env") || strings.Contains(saved, ".git/") || strings.Contains(saved, "dist") || !strings.Contains(saved, "a.txt") {
				t.Errorf("%s %v: in the reports: %s", name, order, saved)
			}
			if c.act == "closed" { // or the test's own folder cannot be removed
				if err := errors.Join(os.Chmod(home+"-changed/dist", 0o755), os.Chmod(home+"-changed/dist/ro", 0o755)); err != nil {
					t.Error(err)
				}
			}
			py, goes := runCLI(t, "py", dir, "status", "trial.toml"), runCLI(t, "go", dir, "status", "trial.toml")
			diff(t, name+", status", py.stdout, goes.stdout)
			if c.aside == "" {
				continue
			}
			if st, err := os.Stat(home + "-changed"); err != nil || st.Mode().Perm() != 0o700 {
				t.Errorf("%s %v: %v %v", name, order, st, err)
			}
			if goes.code != py.code || !strings.Contains(goes.stdout, "is in "+home+"-changed") || !strings.Contains(last.stderr+last.stdout, "It is now in "+home+"-changed") {
				t.Errorf("%s %v: %d %d\n%s\n%s", name, order, py.code, goes.code, goes.stdout, last.stderr)
			}
		}
	}
}

// TestParityTheWorkspaceStaysWhileACleanupThatLeftTheTrialIsOwed: the cleanup needs a file that git ignores, and failed.
// Then the [[teardown]] leaves the trial file. The printed command must not delete that file: once the block is back,
// the same command cleans up.
func TestParityTheWorkspaceStaysWhileACleanupThatLeftTheTrialIsOwed(t *testing.T) {
	for _, order := range [][2]string{{"py", "go"}, {"go", "py"}} {
		for name, more := range map[string]string{"plain": "", "in an environment": inEnvironment} {
			for _, other := range []string{"", "[[teardown]]\nrun = \"true\"\nlocation = \"host\"\n"} {
				dir := printedTrial(t, "echo id > .env", "true", "test -e HERE/online && cat .env >> HERE/cleaned'''\nlocation = '''host", more)
				put(t, dir+"fixture/.gitignore", ".env\n")
				runCLI(t, order[0], dir, "run", "trial.toml", "--no-synthesis")
				home, whole := workspaceOf(dir), readFile(dir+"trial.toml")
				before, rest, _ := strings.Cut(whole, "[[teardown]]")
				_, after, _ := strings.Cut(rest, "[[cells]]")
				put(t, dir+"trial.toml", before+other+"[[cells]]"+after)
				status := runCLI(t, order[1], dir, "status", "trial.toml").stdout
				stages := regexp.MustCompile("stay in .* --stages ([a-z,]+)").FindStringSubmatch(status)
				if stages == nil {
					t.Fatalf("%s %v: no command for the files\n%s", name, order, status)
				}
				again := []string{"run", "trial.toml", "--no-synthesis", "--runs", "a-r1", "--stages", stages[1]}
				if got := runCLI(t, order[1], dir, again...); got.code != 1 || readFile(home+"/.env") != "id\n" {
					t.Errorf("%s %v %q: code %d, the file that the owed cleanup needs is gone\n%s%s", name, order, other, got.code, got.stdout, got.stderr)
				}
				put(t, dir+"trial.toml", whole)
				put(t, dir+"online", "")
				if got := runCLI(t, order[1], dir, again...); readFile(dir+"cleaned") != "id\n" || here(home) {
					t.Errorf("%s %v %q: code %d, not cleaned up\n%s%s", name, order, other, got.code, got.stdout, got.stderr)
				}
			}
		}
	}
}

// TestParityAFailedRetryKeepsTheWorkspace: ajx said that the files stay until the teardown ended
// well. A retry that finds the container gone does not end well, so they stay, until the
// person says that the cleanup is done or gives it up.
func TestParityAFailedRetryKeepsTheWorkspace(t *testing.T) {
	const cleanup = "teardown,release,render,archive"
	for _, which := range []string{"py", "go"} {
		for _, end := range [][]string{{cleanup, "--cleaned-by-hand"}, {"release,render,archive"}} {
			dir := printedTrial(t, "echo W=1 > .env", "true", "false'''\nlocation = '''host", inEnvironment)
			put(t, dir+"fixture/.gitignore", ".env\n")
			run := func(args ...string) result {
				return runCLI(t, which, dir, append([]string{"run", "trial.toml", "--no-synthesis"}, args...)...)
			}
			run()
			home := workspaceOf(dir)
			run("--runs", "a-r1", "--stages", cleanup)
			editState(t, dir, func(state map[string]any) {
				state["workspace_promised"] = true // as after a deferred teardown
				state["environment_cleanup"] = map[string]any{"status": "removed", "confirmed": true, "teardown_repeatable": false}
			})
			for _, step := range [][]string{{"--runs", "a-r1", "--stages", cleanup}, {}} {
				if r := run(step...); r.code == 0 || !here(home+"/.env") || !strings.Contains(r.stdout+r.stderr, "stays at "+home) || !strings.Contains(r.stdout+r.stderr, "--cleaned-by-hand`") {
					t.Fatalf("%s %v: %d, .env is there %v\n%s", which, step, r.code, here(home+"/.env"), r.stdout+r.stderr)
				}
			}
			py, goes := runCLI(t, "py", dir, "status", "trial.toml").stdout, runCLI(t, "go", dir, "status", "trial.toml").stdout
			diff(t, "status", py, goes)
			if !strings.Contains(goes, "--stages "+cleanup+" --cleaned-by-hand`") {
				t.Error(goes)
			}
			run(append([]string{"--runs", "a-r1", "--stages"}, end...)...)
			if here(home) || here(home+"-changed") {
				t.Errorf("%s %v: %s is still there", which, end, home)
			}
		}
	}
}

// TestParityWhatThePersonChangedGoesOnlyIntoAFolderOfTheirs: a folder with the name that ajx takes
// for the changed files is there before it. Only one of the person's own that is closed to others
// is used; else the next name is, and `run` and `status` name that one.
func TestParityWhatThePersonChangedGoesOnlyIntoAFolderOfTheirs(t *testing.T) {
	for name, c := range map[string]struct {
		make func(at string) error
		end  string
		also string // an older ajx that was killed put a file there
	}{
		"open to others":                 {func(at string) error { return errors.Join(os.Mkdir(at, 0o700), os.Chmod(at, 0o755)) }, "-changed-1", ""},
		"open, an older ajx began there": {func(at string) error { return errors.Join(os.Mkdir(at, 0o700), os.Chmod(at, 0o755)) }, "-changed-1", "-changed"},
		"open to a group":                {func(at string) error { return errors.Join(os.Mkdir(at, 0o700), os.Chmod(at, 0o710)) }, "-changed-1", ""},
		"a link":                         {func(at string) error { return errors.Join(os.Mkdir(at+"-other", 0o700), os.Symlink(at+"-other", at)) }, "-changed-1", ""},
		"a link to nothing":              {func(at string) error { return os.Symlink(at+"-other", at) }, "-changed-1", ""},
		"two":                            {func(at string) error { return errors.Join(os.WriteFile(at, nil, 0o600), os.Symlink("/", at+"-1")) }, "-changed-2", ""},
		"closed": {func(at string) error {
			return errors.Join(os.Mkdir(at, 0o700), os.WriteFile(at+"/earlier", nil, 0o600))
		}, "-changed", ""},
	} {
		for _, order := range [][2]string{{"py", "go"}, {"go", "py"}} {
			dir := printedTrial(t, "echo W=1 > .env; mkdir .git", "true", "test -e HERE/online'''\nlocation = '''host", inEnvironment)
			put(t, dir+"fixture/.gitignore", "*.env\n")
			runCLI(t, order[0], dir, "run", "trial.toml", "--no-synthesis")
			home := workspaceOf(dir)
			put(t, home+"/.env", "KEY=mine\n")
			put(t, home+"/.git/mine", "a commit\n")
			put(t, dir+"online", "")
			if err := c.make(home + "-changed"); err != nil {
				t.Fatal(err)
			}
			named := home + c.end
			if c.also != "" {
				put(t, home+"/gone.env", "KEY=mine\n")
				runCLI(t, order[1], dir, "run", "trial.toml", "--no-synthesis", "--runs", "a-r1", "--stages", "normalize") // notes what changed
				if err := os.Rename(home+"/gone.env", home+c.also+"/gone.env"); err != nil {
					t.Fatal(err)
				}
				named = home + c.also + " and " + named
			}
			last := runCLI(t, order[1], dir, "run", "trial.toml", "--no-synthesis", "--runs", "a-r1", "--stages", "teardown,release,render,archive")
			if got := filesBelow(home + c.end); !strings.HasPrefix(got, ".env .git/mine") || here(home) {
				t.Errorf("%s %v: %s holds %q, the workspace is there %v\n%s", name, order, c.end, got, here(home), last.stdout+last.stderr)
			}
			if st, err := os.Stat(home + c.end); err != nil || st.Mode().Perm() != 0o700 {
				t.Errorf("%s %v: %v %v", name, order, st, err)
			}
			if c.end != "-changed" && (here(home+"-changed/.env") || filesBelow(home+"-changed-other") != "") {
				t.Errorf("%s %v: a file is in a folder that is not the person's alone", name, order)
			}
			py, goes := runCLI(t, "py", dir, "status", "trial.toml"), runCLI(t, "go", dir, "status", "trial.toml")
			diff(t, name+", status", py.stdout, goes.stdout)
			if !strings.Contains(goes.stdout, "is in "+named+"; keep") || !strings.Contains(last.stdout+last.stderr, "It is now in "+home+c.end+" and") {
				t.Errorf("%s %v: another folder is named\n%s\n%s", name, order, goes.stdout, last.stdout+last.stderr)
			}
		}
	}
}

// TestParityFilesOfThePersonAfterAKillInThePreflightAreKept: ajx is killed before the worker
// started. What the person then changes or adds in that workspace is still there after the next
// command, which says where.
func TestParityFilesOfThePersonAfterAKillInThePreflightAreKept(t *testing.T) {
	for name, more := range map[string]string{"none": "", "an environment": inEnvironment, "half a copy": inEnvironment, "linked": inEnvironment} {
		for _, order := range [][2]string{{"py", "go"}, {"go", "py"}} {
			dir := printedTrial(t, "true", "true", "true", more)
			put(t, dir+"trial.toml", strings.Replace(readFile(dir+"trial.toml"), "[[verify]]",
				"[[preflight]]\nrun = '''test -e "+dir+"online || { echo $$ > "+dir+"ready; exec sleep 60; }'''\n[[verify]]", 1))
			put(t, dir+"fixture/.gitignore", "*.env\n.env\ndist/\n")
			put(t, dir+"fixture/.env", "KEY=1\n")
			put(t, dir+"fixture/dist/b", "b\n")
			cmd := startCLI(t, order[0], dir, "run", "trial.toml", "--no-synthesis")
			appears(t, dir+"ready")
			for pidIn(dir+"ready") == 0 {
				time.Sleep(20 * time.Millisecond)
			}
			_, _, _ = cmd.Process.Kill(), cmd.Wait(), syscall.Kill(pidIn(dir+"ready"), syscall.SIGKILL)
			put(t, dir+"online", "")
			home := workspaceOf(dir)
			at, kept := home, home+"-changed"
			switch name {
			case "none":
				kept = home
			case "half a copy": // the kill came earlier
				at = util.S(util.Get(readJSON(dir+"own/runs/a-r1/state.json"), "paths", "cache_dir")) + "/.ajx-starting-files"
				if err := errors.Join(os.Rename(home, at), os.Mkdir(home, 0o700)); err != nil {
					t.Fatal(err)
				}
				kept = at
			}
			put(t, at+"/.env", "KEY=mine\n")
			put(t, at+"/local.env", "KEY=mine\n")
			next := []string{"run", "trial.toml", "--no-synthesis"}
			if name == "linked" { // a folder of the starting files is now the one in the workspace: the same, but there is only one
				if err := errors.Join(os.RemoveAll(dir+"fixture/dist"), os.Symlink(home+"/dist", dir+"fixture/dist")); err != nil {
					t.Fatal(err)
				}
				next = append(next, "--runs", "a-r1", "--stages", "teardown,release,render,archive") // a plain run refuses: the starting files changed
			}
			r := runCLI(t, order[1], dir, next...)
			said := r.stdout + r.stderr
			if readFile(kept+"/.env") != "KEY=mine\n" || readFile(kept+"/local.env") != "KEY=mine\n" || !strings.Contains(said, kept) {
				t.Errorf("%s %v: kept %q\n%s", name, order, filesBelow(kept), said)
			}
			if name == "linked" && readFile(kept+"/dist/b") != "b\n" {
				t.Errorf("%v: the only copy of dist is gone, kept %q\n%s", order, filesBelow(kept), said)
			}
			if saved := filesBelow(dir + "own/runs/a-r1/workspace"); strings.Contains(saved, ".env") {
				t.Errorf("%s %v: in the reports: %s", name, order, saved)
			}
		}
	}
}
