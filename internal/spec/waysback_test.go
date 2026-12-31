package spec

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/royosherove/ajx/internal/util"
)

// The cases are shared with the Python suite (test_waysback.py).
func TestStartingFilesThatLeadBackAreNamed(t *testing.T) {
	data, err := os.ReadFile("../../skills/ajx/tests/fixtures/waysback.json")
	if err != nil {
		t.Fatal(err)
	}
	var shared struct {
		Cases []struct {
			Name      string
			Files     map[string]string
			Aged      []string
			Setup     []string
			Old       []string
			Links     map[string]string
			Active    bool
			Around    map[string]string
			Env       map[string]string
			Verify    []string
			Preflight []string
			Git       []string // what git tracks
			Cells     json.RawMessage
			Expect    []struct {
				File         string
				Own, Note    string
				Stops, Cured bool
				Early, Calm  bool
				Words        []string
			}
		}
	}
	if err := json.Unmarshal(data, &shared); err != nil {
		t.Fatal(err)
	}
	for _, c := range shared.Cases {
		t.Run(c.Name, func(t *testing.T) {
			root := Resolve(t.TempDir())
			fill := strings.NewReplacer("@P@", root+"/proj", "@OLD@", root+"/old", "@FAR@", root+"/far", "@ROOT@", root, "@J@", strings.ReplaceAll(root+"/proj", "/", `\/`), "@PID@", strconv.Itoa(os.Getpid())).Replace
			write := func(path, text string) {
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				mode := os.FileMode(0o644)
				if strings.HasPrefix(text, "#!") {
					mode = 0o755
				}
				if err := os.WriteFile(path, []byte(fill(text)), mode); err != nil {
					t.Fatal(err)
				}
			}
			for name, text := range c.Files {
				write(filepath.Join(root, "proj", name), text)
				write(filepath.Join(root, "ws", name), text)
			}
			for _, name := range c.Aged {
				if err := os.Chtimes(filepath.Join(root, "proj", name), time.Unix(1e9, 0), time.Unix(1e9, 0)); err != nil {
					t.Fatal(err)
				}
			}
			for _, name := range c.Old {
				write(filepath.Join(root, "old", name), c.Files[name])
			}
			for _, dir := range []string{"old", "far", "proj/lib", "proj/src"} {
				if err := os.MkdirAll(filepath.Join(root, dir), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			for name, text := range c.Around {
				write(filepath.Join(root, name), text)
			}
			if c.Git != nil {
				for _, args := range [][]string{{"init", "-q"}, append([]string{"add", "-f"}, c.Git...)} {
					if out, err := exec.Command("git", append([]string{"-C", root + "/proj"}, args...)...).CombinedOutput(); err != nil {
						t.Fatalf("%v: %s", err, out)
					}
				}
			}
			env := map[string]string{"VIRTUAL_ENV": "", "CONDA_PREFIX": "", "UV_PROJECT_ENVIRONMENT": "", "PYTHONNOUSERSITE": "", "PATH": "", "HOME": "/nowhere"}
			maps.Copy(env, c.Env)
			for name, value := range env {
				t.Setenv(name, fill(value))
			}
			if c.Active {
				write(filepath.Join(root, "far/venv/pyvenv.cfg"), "")
				write(filepath.Join(root, "far/venv/lib/python3.13/site-packages/a.pth"), "@P@/src\n")
				t.Setenv("VIRTUAL_ENV", root+"/far/venv")
			}
			for name, to := range c.Links {
				if err := os.MkdirAll(filepath.Dir(filepath.Join(root, name)), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(fill(to), filepath.Join(root, name)); err != nil {
					t.Fatal(err)
				}
			}
			setup := []any{}
			for _, run := range c.Setup {
				setup = append(setup, M{"run": fill(run)})
			}
			verify := []any{}
			for _, run := range c.Verify {
				verify = append(verify, M{"name": "c", "type": "shell", "run": fill(run)})
			}
			preflight := []any{}
			for _, run := range c.Preflight {
				preflight = append(preflight, M{"run": fill(run)})
			}
			cells := []any{}
			if c.Cells != nil {
				if err := json.Unmarshal([]byte(fill(string(c.Cells))), &cells); err != nil {
					t.Fatal(err)
				}
			}
			sp := M{"path": root + "/trial/trial.toml", "task": M{"fixture_dir": root + "/proj"}, "setup": setup, "verify": verify, "preflight": preflight, "cells": cells,
				"environments": M{"box": M{"backend": "container"}, "here": M{"backend": "local"}},
				"trial":        M{"output_dir": root + "/trial/ajx-reports", "workspace_root": root + "/all"}}
			found := StartingFiles(sp)
			if len(found) != len(c.Expect) {
				t.Fatalf("found %+v", found)
			}
			ws := root + "/ws"
			if _, err := OwnCopy(sp, ws, false); err != nil {
				t.Fatal(err)
			}
			first := LeadsBack(sp, ws, "setup")
			back := LeadsBack(sp, ws, "worker")
			stops := false
			for i, want := range c.Expect {
				if found[i].File != fill(want.File) || found[i].Stops != want.Stops || found[i].Cured != want.Cured || found[i].Early != want.Early || found[i].Calm != want.Calm {
					t.Errorf("found %+v, want %+v", found[i], want)
				}
				for _, words := range want.Words {
					if !strings.Contains(found[i].Text, fill(words)) {
						t.Errorf("%q is not in %q", fill(words), found[i].Text)
					}
				}
				stops = stops || want.Stops
				named := want.File + " in the workspace"
				if want.Own != "" {
					var left []string
					_ = filepath.WalkDir(filepath.Join(ws, want.Own), func(path string, d os.DirEntry, err error) error {
						if err == nil && !d.IsDir() {
							left = append(left, strings.TrimPrefix(path, ws+"/"))
						}
						return nil
					})
					if named = want.Own + " in the workspace is empty: "; want.Note == "" { // the tool makes it again by itself
						named = ""
					}
					if strings.Join(left, " ") != want.Note {
						t.Errorf("the copy of %s holds %q, not %q", want.Own, left, want.Note)
					}
					if err := os.RemoveAll(filepath.Join(ws, want.Own)); err != nil {
						t.Fatal(err)
					}
				}
				if strings.Contains("; "+first, "; "+want.File+" in") != want.Early {
					t.Errorf("before the setup: %q, want %+v", first, want)
				}
				if want.Stops && !strings.Contains(back, named) {
					t.Errorf("the workspace's %s is not named: %q", want.File, back)
				}
				if again := LeadsBack(sp, ws, "worker"); want.Own != "" && strings.Contains(again, want.Own+" in") {
					t.Errorf("%s is gone, and still named: %q", want.Own, again)
				}
			}
			if !stops && back != "" {
				t.Errorf("the workspace is refused: %s", back)
			}
		})
	}
}

// Debug information and the name of a source file in a trace say nothing, that of a script does. A pickle of Python 3.12 has a path in parts.
func TestACompiledProgramThatNamesTheFolderIsNamed(t *testing.T) {
	if _, err := exec.LookPath("cc"); err != nil {
		t.Skip("no C compiler")
	}
	root := Resolve(t.TempDir())
	write := func(name, text string) {
		t.Helper()
		if err := errors.Join(os.MkdirAll(filepath.Dir(filepath.Join(root, name)), 0o755), os.WriteFile(filepath.Join(root, name), []byte(text), 0o644)); err != nil {
			t.Fatal(err)
		}
	}
	sp := M{"path": root + "/trial/trial.toml", "task": M{"fixture_dir": root + "/proj"}, "trial": M{"output_dir": root + "/trial/ajx-reports", "workspace_root": root + "/all"}}
	write("proj/pathlib.pkl", "\x80\x04\x8c\x07pathlib\x8c\x09PosixPath("+strings.ReplaceAll(root[1:]+"/proj", "/", "\x94\x8c\x04")+"\x94")
	write("proj/t.c", "extern const char *at; const char *at = DATA; int main(void) { return !at; }\n")
	for _, c := range []struct{ flags, setup, says string }{
		{"-DDATA=__FILE__", "", ""}, {`-DDATA='"'$PWD'/run.py"'`, "", `run = "rm -f t.o test": the tool then makes that anew`}, {`-DDATA='"'$PWD'/golden/a.txt"'`, "rm -f t.o test", ""}, {`-DDATA='"'$PWD'/golden/a.txt"'`, "rm -f t.o", "test names"},
	} {
		cmd := exec.Command("sh", "-c", `cc -g `+c.flags+` -c "$PWD/t.c" -o t.o && cc -g t.o -o test && rm -rf test.dSYM`)
		cmd.Dir = root + "/proj"
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatal(err, string(out))
		}
		sp["setup"] = []any{M{"run": c.setup}}
		found := StartingFileWarnings(sp)
		if len(found) == 1 && c.says == "" && strings.Contains(found[0], "starting files: pathlib.pkl names "+root+"/proj in full") {
			continue
		}
		if len(found) != 1 || c.says == "" || !strings.Contains(strings.Replace(found[0], "pathlib.pkl and test name", "test names", 1), c.says) {
			t.Errorf("%+v: %q", c, found)
		}
	}
}

// A library that no build file makes is not in the command that removes. Rust puts two texts together: the folder and data/x.txt, data.txt and the name of a source.
func TestALibraryThatNothingMakesIsNotRemoved(t *testing.T) {
	if _, err := exec.LookPath("cc"); err != nil {
		t.Skip("no C compiler")
	}
	root := Resolve(t.TempDir())
	sp := M{"path": root + "/trial/trial.toml", "task": M{"fixture_dir": root + "/proj"}, "trial": M{"output_dir": root + "/trial/ajx-reports", "workspace_root": root + "/all"}}
	for _, c := range []struct{ command, says string }{
		{`mkdir -p proj/lib proj/data && echo 'const char *a(void) { return ROOT; }' > a.c && cc -shared -fPIC -DROOT='"'$PWD'/projdata/x.txt"' a.c -o proj/lib/libfoo.so && echo 'app: ; cc a.c -Llib -lfoo' > proj/Makefile`, "in full, and so does each copy: what uses that path works in your folder, not in the workspace, and may change or delete files there. Right work can then fail, and broken work can pass. Let a first [[setup]]"},
		{"echo 'lib/libfoo.so: ; cc -o $@' > proj/Makefile", `run = "rm -f lib/libfoo.so"`}, {"mkdir projdata", ""}, {`rm -r projdata proj/data && cc -shared -fPIC -DROOT='"'$PWD'/proj-data/x.txt"' a.c -o proj/lib/libfoo.so`, ""},
		{`echo > proj/data.txt && cc -shared -fPIC -DROOT='"'$PWD'/proj/data.txt{}/rustc/0123456789012345678901234567890123456789/x.rs"' a.c -o proj/lib/libfoo.so`, `run = "rm -f lib/libfoo.so"`},
		{`mkdir -p proj/app/src && echo > proj/app/src/m.rs && cc -shared -fPIC -DROOT='"'$PWD'/proj/app/new.txtxsrc/m.rs"' a.c -o proj/lib/libfoo.so`, `run = "rm -f lib/libfoo.so"`},
		{`cc -shared -fPIC -DROOT='"'$PWD'/proj/gone/src/x.rs"' a.c -o proj/lib/libfoo.so`, ""},
	} {
		cmd := exec.Command("sh", "-c", c.command)
		cmd.Dir = root
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatal(err, string(out))
		}
		if found := StartingFileWarnings(sp); len(found) != min(1, len(c.says)) || c.says != "" && !strings.Contains(found[0], c.says) {
			t.Errorf("%s: %q", c.command, found)
		}
	}
}

// All of every large file is looked into, also where two of the pieces that are read meet.
func TestAPathAnywhereInALargeFileIsNamed(t *testing.T) {
	root := Resolve(t.TempDir())
	if err := os.Mkdir(root+"/proj", 0o755); err != nil {
		t.Fatal(err)
	}
	sp := M{"path": root + "/trial/trial.toml", "task": M{"fixture_dir": root + "/proj"}, "trial": M{"output_dir": root + "/trial/ajx-reports", "workspace_root": root + "/all"}}
	put := func(name, text string, at int64) {
		t.Helper()
		f, err := os.Create(root + "/proj/" + name)
		if err == nil {
			_, err = f.WriteAt([]byte(text), at)
			err = errors.Join(err, f.Truncate(40<<20), f.Close())
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	for i := range 8 {
		put(fmt.Sprintf("a%d.npy", i), "", 0)
	}
	for _, at := range []int{20 << 20, 4<<20 - 5, 4 << 20, 4<<20 + 1, 4<<20 - len(root+"/proj")} {
		put("warehouse.duckdb", "\x00"+root+"/proj2/x\x00", int64(at))
		if found := StartingFileWarnings(sp); len(found) != 0 {
			t.Errorf("%d: %q", at, found)
		}
		put("warehouse.duckdb", "\x00"+root+"/proj/x\x00", int64(at))
		if found := StartingFileWarnings(sp); len(found) != 1 || !strings.Contains(found[0], "warehouse.duckdb names ") {
			t.Errorf("%d: %q", at, found)
		}
	}
}

// Each Go program has the names of its sources; it matters when one of them asks for its place.
func TestAGoProgramThatLooksBesideItsSourceIsNamed(t *testing.T) {
	root := Resolve(t.TempDir())
	sp := M{"path": root + "/trial/trial.toml", "task": M{"fixture_dir": root + "/proj"}, "trial": M{"output_dir": root + "/trial/ajx-reports", "workspace_root": root + "/all"}}
	if err := errors.Join(os.MkdirAll(root+"/proj/bin", 0o755), os.WriteFile(root+"/proj/go.mod", []byte("module e.com/tool\n\ngo 1.21\n"), 0o644)); err != nil {
		t.Fatal(err)
	}
	for i, asks := range []string{"runtime.Caller(1)", "filepath.Base(at)", ""} {
		says := i / 2
		cmd := exec.Command("go", "build", "-o", "bin/tool")
		text := "package main\n\nimport (\n\"path/filepath\"\n\"runtime\"\n)\n\nfunc main() { _, at, _, _ := runtime.Caller(0); println(filepath.Dir(at)) }\n"
		if asks != "" {
			text = strings.Replace(strings.Replace(text, "runtime.Caller(0)", strings.Replace(asks, "filepath.Base(at)", "runtime.Caller(0)", 1), 1), "filepath.Dir(at)", "filepath.Base(at)", 1)
		}
		cmd.Dir = root + "/proj"
		if err := os.WriteFile(root+"/proj/main.go", []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		cmd.Env = append(os.Environ(), "GOFLAGS=")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatal(err, string(out))
		}
		if found := StartingFileWarnings(sp); len(found) != says || says == 1 && !strings.Contains(found[0], `run = "rm -f bin/tool"`) {
			t.Errorf("%q: %q", asks, found)
		}
	}
}

// One that git tracks stays in the copy, for git there would call it deleted. Taken out of git as ajx says, it is left out.
func TestAGradleCacheThatGitTracksIsNamed(t *testing.T) {
	root := Resolve(t.TempDir())
	cache := filepath.Join(root, "proj/a b/.gradle/configuration-cache")
	if err := os.MkdirAll(cache, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cache, "work.bin"), []byte(root), 0o644); err != nil {
		t.Fatal(err)
	}
	sp := M{"path": root + "/trial/trial.toml", "task": M{"fixture_dir": root + "/proj"}, "trial": M{"output_dir": root + "/trial/ajx-reports", "workspace_root": root + "/all"}}
	for _, step := range []struct {
		command string
		says    int
	}{{"git init -q && git add -f .", 1}, {"git -C 'a b/.gradle' rm -r -f --cached -- configuration-cache", 0}, {"cd 'a b' && mv .gradle/configuration-cache ../gc && ln -s ../../gc .gradle/configuration-cache && git add -f .", 1}, {"git -C 'a b/.gradle' rm -r -f --cached -- configuration-cache", 0}} {
		cmd := exec.Command("sh", "-c", step.command)
		cmd.Dir = root + "/proj"
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatal(err, string(out))
		}
		found := StartingFiles(sp)
		if len(found) != step.says || step.says == 1 && !strings.Contains(found[0].Text, "`git -C 'a b/.gradle' rm -r -f --cached -- configuration-cache`") {
			t.Errorf("%s: %v", step.command, found)
		}
		if FixtureLeavesOut(sp)(cache) != (step.says == 0) {
			t.Errorf("%s: left out %v", step.command, step.says == 1)
		}
	}
}

// Nothing leads back once a [[setup]] command set the build folder up in the workspace, also when that is inside the project.
func TestABuildFolderMadeInTheWorkspaceIsItsOwn(t *testing.T) {
	root := Resolve(t.TempDir())
	ws := root + "/proj/.ws/1"
	if err := os.MkdirAll(ws+"/build", 0o755); err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string]string{"build/CMakeCache.txt": "CMAKE_CACHEFILE_DIR:INTERNAL=" + ws + "/build\nCMAKE_HOME_DIRECTORY:INTERNAL=" + ws + "\n",
		"go.mod": "replace e/lib => " + ws + "/lib\n"} {
		if err := os.WriteFile(filepath.Join(ws, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if why := LeadsBack(util.M{"task": util.M{"fixture_dir": root + "/proj"}}, ws, "worker"); why != "" {
		t.Error(why)
	}
}

// What main printed as cures until now stands in people's own [[setup]]: it goes on working, word for word.
func TestTheSetupsThatAjxPrintedBeforeGoOnWorking(t *testing.T) {
	data, err := os.ReadFile("../../skills/ajx/tests/fixtures/waysback.json")
	if err != nil {
		t.Fatal(err)
	}
	var shared struct {
		Setups []struct {
			Files map[string]string
			Run   string
			Stops bool
			Said  bool
		}
		Tools map[string]string
	}
	if err := json.Unmarshal(data, &shared); err != nil {
		t.Fatal(err)
	}
	if len(shared.Setups) != 12 {
		t.Fatalf("%d setups", len(shared.Setups))
	}
	for _, c := range shared.Setups {
		t.Run(c.Run, func(t *testing.T) {
			root := Resolve(t.TempDir())
			write := func(path, text string, mode os.FileMode) {
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(strings.ReplaceAll(text, "@P@", root+"/proj")), mode); err != nil {
					t.Fatal(err)
				}
			}
			for name, text := range shared.Tools {
				write(filepath.Join(root, "tools", name), text, 0o755)
			}
			for _, tree := range []string{"proj", "ws"} {
				write(filepath.Join(root, tree, "configure"), shared.Tools["configure"], 0o755)
				for name, text := range c.Files {
					write(filepath.Join(root, tree, name), text, 0o644)
				}
			}
			sp := M{"path": root + "/t/trial.toml", "task": M{"fixture_dir": root + "/proj"}, "setup": []any{M{"run": c.Run}},
				"trial": M{"output_dir": root + "/t/out", "workspace_root": root + "/all"}}
			found := StartingFiles(sp)
			if len(found) != 1 || !found[0].Stops || found[0].Cured == (c.Stops || c.Said) {
				t.Fatalf("found %+v", found)
			}
			if _, err := OwnCopy(sp, root+"/ws", true); err != nil {
				t.Fatal(err)
			}
			if LeadsBack(sp, root+"/ws", "worker") == "" {
				t.Error("nothing stops the start without the setup")
			}
			t.Setenv("PATH", root+"/tools:"+os.Getenv("PATH"))
			cmd := exec.Command("sh", "-c", c.Run)
			cmd.Dir = root + "/ws"
			if out, err := cmd.CombinedOutput(); err != nil && !c.Stops {
				t.Fatalf("%v %s", err, out)
			}
			if why := LeadsBack(sp, root+"/ws", "worker"); (why != "") != c.Stops {
				t.Errorf("after the setup: %q", why)
			}
		})
	}
}

// The path that a workspace had before it was archived leads nowhere; the rest of the folder it lay in is not its own. A
// name that is not UTF-8 is no crash.
func TestAnArchivedWorkspaceDoesNotLeadToWhereItWas(t *testing.T) {
	root := Resolve(t.TempDir())
	sp := M{"path": root + "/t/trial.toml", "task": M{"fixture_dir": root + "/proj"}, "setup": []any{}, "trial": M{"output_dir": root + "/t/out", "workspace_root": root + "/proj/ws"}}
	for name, place := range map[string]string{"archived/a": "ws/1", "archived/b": "ws/lib", "proj/n\xff": ""} {
		dir := filepath.Join(root, name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Skip(err) // a Mac takes no such name
		}
		text := "CMAKE_CACHEFILE_DIR:INTERNAL=" + filepath.Join(root, "proj", place, "b") + "\nCMAKE_HOME_DIRECTORY:INTERNAL=" + filepath.Join(root, "proj", place) + "\n"
		if err := os.WriteFile(filepath.Join(dir, "CMakeCache.txt"), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(root+"/proj/ws/lib", 0o755); err != nil {
		t.Fatal(err)
	}
	if why := LeadsBack(sp, root+"/archived/a", "teardown", root+"/proj/ws/1"); why != "" {
		t.Error(why)
	}
	if why := LeadsBack(sp, root+"/archived/b", "teardown", root+"/proj/ws/1"); why == "" {
		t.Error("a folder beside the workspace is taken for it")
	}
	if found := StartingFiles(sp); len(found) != 1 {
		t.Errorf("found %+v", found)
	}
}

// It can be the person's own: a fixture that was taken from a server that runs.
func TestANoteOfAServerThatRunsIsNamed(t *testing.T) {
	root := Resolve(t.TempDir())
	if err := errors.Join(os.MkdirAll(root+"/proj/tests", 0o755), os.Mkdir(root+"/proj/run", 0o755)); err != nil {
		t.Fatal(err)
	}
	server := exec.Command("sleep", "60")
	server.Dir = root + "/proj"
	if err := server.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = server.Process.Kill(); _ = server.Wait() }()
	pid := strconv.Itoa(server.Process.Pid)
	sp := M{"path": root + "/trial/trial.toml", "task": M{"fixture_dir": root + "/proj"}, "trial": M{"output_dir": root + "/trial/ajx-reports", "workspace_root": root + "/all"}}
	for name, text := range map[string]string{"run/api": pid + "\n", "run/web": pid, "run/state": "pid " + pid + "\n", "tests/status.json": `{"pid": ` + pid + `, "port": 5000}`} {
		if err := os.WriteFile(root+"/proj/"+name, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	const start = "starting files: the number of a process of yours that runs now is in "
	want := []string{start + "tests/status.json (" + pid + "). The copy starts without that, so that a stop in a workspace does not end yours. " +
		"If you need such a file as it is, stop what runs before you start ajx, or commit it (`git add -f` when git ignores it): then a stop script that reads it in a workspace ends yours",
		start + "run/api, run/state and run/web (" + pid + " in the first). The copy has it too. If that is a note of your servers, a stop script that reads it in a workspace ends them: " +
			`add a first [[setup]] of its own with run = "rm -f run/api run/state run/web", or stop them before you start ajx`}
	if said := StartingFileWarnings(sp); !slices.Equal(said, want) {
		t.Fatalf("%q", said)
	}
	sp["setup"] = []any{M{"run": "rm -f run/api run/state run/web"}}
	if said := StartingFileWarnings(sp); len(said) != 1 {
		t.Fatalf("%q", said)
	}
	for run, want := range map[string]int{"./stop.sh && npm ci": 2, "make stop": 2, "npm ci": 1, "echo no stop": 1, "docker compose stop": 1, "docker stop db": 1, "cat stopwords.txt > w": 1, "npm run stop": 2, "bash -e bin/stop": 2, "./stop.sh; rm -f run/api run/state run/web": 2, "cat run/* | xargs -r kill; rm -rf run": 2, "rm -rf run; ./stop.sh": 1} {
		sp["setup"] = []any{M{"run": run}, M{"run": "rm -f run/api run/state run/web"}}
		if said := StartingFileWarnings(sp); len(said) != want {
			t.Errorf("%s first: %q", run, said)
		}
	}
	sp["setup"] = []any{M{"run": "rm -f run/api run/state run/web"}, M{"run": "./stop.sh"}}
	if said := StartingFileWarnings(sp); len(said) != 1 {
		t.Errorf("%q", said)
	}
	// Nothing but the word tells in the first; a repository's own folder stays as it is.
	many := strings.Repeat("1 ", 41)
	err := errors.Join(os.Remove(root+"/proj/run/state"), os.Remove(root+"/proj/tests/status.json"), os.MkdirAll(root+"/proj/bare/objects", 0o755), os.Mkdir(root+"/proj/bare/refs", 0o755),
		os.WriteFile(root+"/proj/run/mixed", []byte("api_pid="+pid+"\nweb "+pid+"\n"+many+"\n"), 0o644),
		os.WriteFile(root+"/proj/bare/HEAD", nil, 0o644), os.WriteFile(root+"/proj/bare/.pids", []byte(pid+"\n"), 0o644))
	if said := StartingFileWarnings(sp); err != nil || len(said) != 1 || !strings.Contains(said[0], "is in bare/.pids and run/mixed (") || !strings.Contains(said[0], "The copy has it too.") {
		t.Fatalf("%v %q", err, said)
	}
}

// `kill -- -$(cat .pids)`: who began the group has ended, and a server that watches its files starts its child anew.
func TestAProcessGroupIsKnownByItsOldestProcess(t *testing.T) {
	dir := Resolve(t.TempDir())
	begin := exec.Command("sh", "-c", "sleep 60 > /dev/null 2>&1 & echo $! $$")
	begin.Dir, begin.SysProcAttr = dir, &syscall.SysProcAttr{Setpgid: true}
	out, err := begin.Output()
	var first, group int
	if _, scan := fmt.Sscan(string(out), &first, &group); err != nil || scan != nil {
		t.Fatal(err, scan)
	}
	defer func() { _ = syscall.Kill(first, syscall.SIGKILL) }()
	time.Sleep(1100 * time.Millisecond) // start times have whole seconds
	child := exec.Command("sleep", "60")
	child.Dir, child.SysProcAttr = dir, &syscall.SysProcAttr{Setpgid: true, Pgid: group}
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = child.Process.Kill(); _ = child.Wait() }()
	if now := workingIn(dir); !maps.Equal(now, map[int]int{first: first, child.Process.Pid: child.Process.Pid, group: first}) {
		t.Fatal(first, group, now)
	}
}
