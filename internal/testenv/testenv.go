// Package testenv gives a test binary its own environment, so a test's result
// does not depend on the shell that started it.
package testenv

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/royosherove/ajx/internal/agentconfig"
	_ "github.com/royosherove/ajx/internal/builtin" // the harness list Programs reads
	"github.com/royosherove/ajx/internal/plugin"
)

// drop lists what a developer's shell commonly carries and the product reads:
// cloud and agent sign-in, model choice, and shell start-up redirection.
var drop = []string{"AWS_", "ANTHROPIC_", "CLAUDE_", "OPENAI_", "CODEX_", "GEMINI_", "GOOGLE_", "KIRO_", "XDG_"}
var dropNames = []string{"BASH_ENV", "ENV", "ZDOTDIR", "AJX_TRIAL_DIR"} // the last is set by the product for its own hooks

// marks are the agent folders the discovery guard looks for above a workspace.
var marks = []string{".claude", ".codex", ".kiro", ".agents"}

// Main runs the package's tests inside Apply's environment, behind Guard.
// shortcut: a test binary that is killed, panics or times out leaves its
// ajx-test-* folder behind; clean up in a signal handler if that piles up.
func Main(m *testing.M) {
	restore, err := Apply()
	if err != nil {
		fmt.Fprintln(os.Stderr, "testenv:", err)
		os.Exit(1)
	}
	code := Guard()(m.Run())
	restore()
	os.Exit(code)
}

// GuardMain runs the package's tests behind Guard, in the caller's environment.
func GuardMain(m *testing.M) { os.Exit(Guard()(m.Run())) }

// guardEnv names the stand-ins' folder, so a test binary that starts itself
// again shares its parent's guard.
const guardEnv = "AJX_TEST_GUARD"

// Programs lists what the stand-ins cover: aws, and the program of every
// built-in harness that has one to probe. The list is the product's own, so a
// new harness is covered without a change here. A harness a test registers
// for itself is that test's fake and stays as it is.
func Programs() []string {
	seen := map[string]bool{"aws": true}
	for _, name := range plugin.Names("harness") {
		if plugin.Source("harness", name) != "builtin" {
			continue
		}
		h, err := plugin.NewHarness(name)
		if err != nil || len(h.Base().VersionArgv) == 0 { // a simulated harness: no agent program
			continue
		}
		seen[h.Base().VersionArgv[0]] = true
		if h.Base().BinaryName != "" {
			seen[h.Base().BinaryName] = true
		}
	}
	for _, name := range agentconfig.Programs() { // the capability check's own program names
		seen[name] = true
	}
	out := make([]string, 0, len(seen))
	for name := range seen {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// Guard puts a stand-in for each of Programs first on PATH, so no test can
// start the real one: a signed-in agent CLI on a developer's machine would
// otherwise make a live, paid call. A stand-in records the call and refuses
// it. The returned function removes the stand-ins and turns a passing exit
// code into a failing one when a test reached an agent's stand-in: a test
// that needs such a program brings a fake of its own, ahead on PATH.
func Guard() func(code int) int {
	noUpkeep()
	if dir := os.Getenv(guardEnv); dir != "" && standIns(dir) && ownedBy(dir, os.Getppid()) {
		_ = os.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
		return func(code int) int { return code } // the parent test binary checks
	}
	dir, err := os.MkdirTemp("", "ajx-test-guard-")
	if err != nil {
		panic(err)
	}
	// The empty reached-<program> file is what counts; the call's text is kept to show.
	script := "#!/bin/sh\n: >> \"${0%/*}/reached-${0##*/}\"\nprintf '%s %s\\n' \"${0##*/}\" \"$*\" >> \"${0%/*}/calls\"\n" +
		"echo \"ajx tests: real ${0##*/} blocked\" >&2\nexit 97\n"
	for _, name := range Programs() {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(script), 0o755); err != nil {
			panic(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "owner"), []byte(strconv.Itoa(os.Getpid())), 0o644); err != nil {
		panic(err)
	}
	_ = os.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	_ = os.Setenv(guardEnv, dir)
	_ = os.Setenv("XDG_STATE_HOME", filepath.Join(dir, "state")) // what ajx keeps of a project (spec/kept.go)
	return func(code int) int {
		reached := AgentCalls(dir)
		_ = os.RemoveAll(dir)
		if len(reached) == 0 {
			return code
		}
		fmt.Fprintf(os.Stderr, "testenv: a test tried to start an agent program from PATH (blocked):\n  %s\n"+
			"give that test a fake of its own, ahead on PATH\n", strings.Join(reached, "\n  "))
		if code == 0 {
			return 1
		}
		return code
	}
}

// noUpkeep: git cleans a repository up in the background after a commit. A test
// that compares or removes the folder then meets files that come and go, such
// as .git/objects/maintenance.lock. As variables, for a test can set GIT_CONFIG_GLOBAL.
func noUpkeep() {
	n, _ := strconv.Atoi(os.Getenv("GIT_CONFIG_COUNT"))
	for _, setting := range [][2]string{{"maintenance.auto", "false"}, {"gc.auto", "0"}} {
		_ = os.Setenv("GIT_CONFIG_KEY_"+strconv.Itoa(n), setting[0])
		_ = os.Setenv("GIT_CONFIG_VALUE_"+strconv.Itoa(n), setting[1])
		n++
	}
	_ = os.Setenv("GIT_CONFIG_COUNT", strconv.Itoa(n))
}

var systemPath struct {
	once  sync.Once
	value string
}

// SystemPath is the PATH for a test that sets its own: the system folders
// /usr/bin and /bin, without any of Programs. A test that wrote the folders
// themselves would start an agent CLI or aws installed there, past the guard.
func SystemPath() string {
	systemPath.once.Do(func() {
		if os.Getenv(guardEnv) == "" {
			panic("testenv.SystemPath: the test binary did not start behind Guard")
		}
		into := filepath.Join(os.Getenv(guardEnv), "system-"+strconv.Itoa(os.Getpid()))
		systemPath.value = without(Programs(), []string{"/usr/bin", "/bin"}, into)
	})
	return systemPath.value
}

// without returns dirs as a PATH when none of them holds one of programs;
// else it fills the folder into with links to everything else in them and
// returns that folder.
func without(programs, dirs []string, into string) string {
	skip := map[string]bool{}
	found := false
	for _, name := range programs {
		skip[name] = true
		for _, dir := range dirs {
			if _, err := os.Lstat(filepath.Join(dir, name)); err == nil {
				found = true
			}
		}
	}
	if !found {
		return strings.Join(dirs, string(os.PathListSeparator))
	}
	if err := os.MkdirAll(into, 0o755); err != nil {
		panic(err)
	}
	for _, dir := range dirs {
		entries, _ := os.ReadDir(dir)
		for _, entry := range entries {
			if !skip[entry.Name()] {
				_ = os.Symlink(filepath.Join(dir, entry.Name()), filepath.Join(into, entry.Name())) // the first folder wins
			}
		}
	}
	return into
}

// ownedBy reports whether the process pid made the guard in dir. Only the
// test process that started this one checks the calls for it: a folder left
// by a killed run, or named in the caller's shell, would swallow the failure.
func ownedBy(dir string, pid int) bool {
	data, err := os.ReadFile(filepath.Join(dir, "owner"))
	return err == nil && string(data) == strconv.Itoa(pid)
}

// standIns reports whether dir holds a stand-in for each of Programs: a
// folder named by a stale or foreign variable is not taken for a guard.
func standIns(dir string) bool {
	for _, name := range Programs() {
		if info, err := os.Stat(filepath.Join(dir, name)); err != nil || !info.Mode().IsRegular() {
			return false
		}
	}
	return true
}

// FakeVersions writes into dir a fake of each agent program in Programs that
// answers only `--version`, with a made-up one; any other call goes on to the
// Guard stand-in, which refuses it. For a test that lists the installed
// agents: put dir ahead on PATH.
func FakeVersions(dir string) error {
	script := "#!/bin/sh\nif [ \"$*\" = \"--version\" ]; then echo \"0.0.0 (ajx test fake)\"; exit 0; fi\n" +
		"exec \"$" + guardEnv + "/${0##*/}\" \"$@\"\n"
	for _, name := range Programs() {
		if name == "aws" {
			continue
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(script), 0o755); err != nil {
			return err
		}
	}
	return nil
}

// AgentCalls lists the calls the stand-ins in dir refused, aws aside: tests
// reach the aws stand-in on purpose to prove that it blocks. Whether a
// program was reached is read from its reached-<program> file, never from
// the text of the calls, which an argument can shape.
func AgentCalls(dir string) []string {
	entries, _ := os.ReadDir(dir) // sorted by name
	data, _ := os.ReadFile(filepath.Join(dir, "calls"))
	lines := strings.Split(strings.ToValidUTF8(string(data), "?"), "\n")
	var out []string
	for _, entry := range entries {
		name, mark := strings.CutPrefix(entry.Name(), "reached-")
		if !mark || name == "aws" {
			continue
		}
		shown := false
		for _, line := range lines {
			if line == name || strings.HasPrefix(line, name+" ") {
				out, shown = append(out, line), true
			}
		}
		if !shown {
			out = append(out, name)
		}
	}
	return out
}

// Apply removes the caller's cloud and agent variables and points HOME and
// TMPDIR at fresh folders that no agent settings sit above. The returned
// function removes the folders and puts the environment back.
func Apply() (func(), error) {
	saved := os.Environ()
	root := ""
	for _, candidate := range []string{os.TempDir(), "/tmp", "/var/tmp"} {
		if neutral(candidate) {
			root = candidate
			break
		}
	}
	if root == "" {
		return nil, fmt.Errorf("no temporary folder without agent settings above it; set TMPDIR to one")
	}
	base, err := os.MkdirTemp(root, "ajx-test-")
	if err != nil {
		return nil, err
	}
	restore := func() {
		_ = os.RemoveAll(base)
		os.Clearenv()
		for _, kv := range saved {
			if k, v, ok := strings.Cut(kv, "="); ok {
				_ = os.Setenv(k, v)
			}
		}
	}
	for _, kv := range saved {
		if name, _, _ := strings.Cut(kv, "="); dropped(name) {
			_ = os.Unsetenv(name)
		}
	}
	for name, dir := range map[string]string{"HOME": "home", "TMPDIR": "tmp"} {
		path := filepath.Join(base, dir)
		if err := os.Mkdir(path, 0o700); err != nil {
			restore()
			return nil, err
		}
		_ = os.Setenv(name, path)
	}
	return restore, nil
}

func dropped(name string) bool {
	for _, exact := range dropNames {
		if name == exact {
			return true
		}
	}
	for _, prefix := range drop {
		if strings.HasPrefix(name, prefix) {
			return true
		}
	}
	return false
}

// neutral reports whether dir exists and neither it nor a folder above it,
// after links are resolved, holds an agent folder.
func neutral(dir string) bool {
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return false
	}
	for {
		for _, mark := range marks {
			if _, err := os.Lstat(filepath.Join(real, mark)); err == nil {
				return false
			}
		}
		parent := filepath.Dir(real)
		if parent == real {
			return true
		}
		real = parent
	}
}
