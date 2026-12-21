package testenv

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
)

func TestApplyLeavesTheCallersShellBehind(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	hostileTmp := filepath.Join(home, "tmp")
	if err := os.MkdirAll(filepath.Join(home, ".claude"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(hostileTmp, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("TMPDIR", hostileTmp)
	for _, name := range []string{"AWS_REGION", "AWS_PROFILE", "CLAUDE_CODE_USE_BEDROCK", "ANTHROPIC_MODEL", "BASH_ENV", "AJX_TRIAL_DIR"} {
		t.Setenv(name, "synthetic")
	}
	t.Setenv("AJX_T_KEPT", "kept")
	if neutral(hostileTmp) {
		t.Fatal("a temporary folder under a home with agent settings was taken as neutral")
	}

	restore, err := Apply()
	if err != nil {
		t.Fatal(err)
	}
	tmp, newHome := os.TempDir(), os.Getenv("HOME")
	if !neutral(tmp) || !neutral(newHome) {
		t.Fatalf("agent settings sit above the test folders: TMPDIR=%s HOME=%s", tmp, newHome)
	}
	if within(tmp, newHome) || within(newHome, tmp) {
		t.Fatalf("HOME and TMPDIR must not hold each other: TMPDIR=%s HOME=%s", tmp, newHome)
	}
	for _, name := range []string{"AWS_REGION", "AWS_PROFILE", "CLAUDE_CODE_USE_BEDROCK", "ANTHROPIC_MODEL", "BASH_ENV", "AJX_TRIAL_DIR"} {
		if value, set := os.LookupEnv(name); set {
			t.Errorf("%s survived as %q", name, value)
		}
	}
	if os.Getenv("AJX_T_KEPT") != "kept" || os.Getenv("PATH") == "" {
		t.Error("unrelated variables were removed")
	}

	restore()
	if os.Getenv("TMPDIR") != hostileTmp || os.Getenv("AWS_REGION") != "synthetic" {
		t.Error("the caller's environment was not put back")
	}
	if _, err := os.Stat(filepath.Dir(tmp)); !os.IsNotExist(err) {
		t.Errorf("test folders were left behind: %v", err)
	}
}

func within(path, dir string) bool {
	rel, err := filepath.Rel(dir, path)
	return err == nil && rel != ".." && !filepath.IsAbs(rel) && (len(rel) < 3 || rel[:3] != "../")
}

func TestGuardRefusesAndReportsAnAgentProgram(t *testing.T) {
	t.Setenv("PATH", os.Getenv("PATH"))
	t.Setenv(guardEnv, t.TempDir()) // a folder without the stand-ins is not taken for a guard
	finish := Guard()
	dir := os.Getenv(guardEnv)
	for _, name := range Programs() {
		path, err := exec.LookPath(name)
		if err != nil || filepath.Dir(path) != dir {
			t.Errorf("%s resolves to %q, not to its stand-in in %s", name, path, dir)
		}
	}
	if Guard()(0) != 0 {
		t.Error("a test binary started by a test must share the guard, not judge it")
	}
	if out, err := exec.Command("aws", "sts", "get-caller-identity").CombinedOutput(); err == nil || !strings.Contains(string(out), "real aws blocked") {
		t.Errorf("aws was not refused: %s %v", out, err)
	}
	if got := AgentCalls(dir); len(got) != 0 {
		t.Errorf("an aws call was counted as an agent launch: %v", got)
	}
	if err := os.WriteFile(filepath.Join(dir, "synthetic-agent"), []byte("#!/bin/sh\necho \"$(basename \"$0\") $*\" >> \"$(dirname \"$0\")/calls\"\nexit 97\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := exec.Command("synthetic-agent", "-p", "hello").Run(); err == nil {
		t.Error("the stand-in ran as if it were the program")
	}
	if got := AgentCalls(dir); len(got) != 1 || got[0] != "synthetic-agent -p hello" {
		t.Errorf("recorded calls: %v", got)
	}
	// A test's own fake answers the version question; anything else still ends at the stand-in.
	own := t.TempDir()
	if err := FakeVersions(own); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", own+string(os.PathListSeparator)+os.Getenv("PATH"))
	agents := 0
	for _, name := range Programs() {
		if name == "aws" {
			continue
		}
		agents++
		if out, err := exec.Command(name, "--version").Output(); err != nil || !strings.Contains(string(out), "ajx test fake") {
			t.Errorf("%s --version from the test's own fake: %q %v", name, out, err)
		}
		if out, err := exec.Command(name, "-p", "hello").CombinedOutput(); err == nil || !strings.Contains(string(out), "real "+name+" blocked") {
			t.Errorf("%s -p was not refused: %s %v", name, out, err)
		}
	}
	if got := AgentCalls(dir); agents < 6 || len(got) != 1+agents {
		t.Errorf("%d agent programs, recorded calls: %v", agents, got)
	}
	if code := finish(0); code == 0 {
		t.Error("a run that reached an agent's stand-in passed")
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("the stand-ins were left behind: %v", err)
	}
}

// TestMain keeps this suite, too, from starting a real agent program.
func TestMain(m *testing.M) { GuardMain(m) }

// testFiles calls visit with the repo-relative folder and the path of every
// Go test file of the repo.
func testFiles(t *testing.T, visit func(rel, path string)) {
	t.Helper()
	_, file, _, _ := runtime.Caller(0)
	root := filepath.Clean(filepath.Join(filepath.Dir(file), "..", ".."))
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if name := d.Name(); path != root && (name == "vendor" || name == "skills" || strings.HasPrefix(name, ".")) {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasSuffix(path, "_test.go") {
			rel, _ := filepath.Rel(root, filepath.Dir(path))
			visit(filepath.ToSlash(rel), path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// guardsTestMain reports whether the file declares a TestMain whose code
// calls the guard: the words in a comment or a string do not count.
func guardsTestMain(t *testing.T, path string) bool {
	parsed, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, decl := range parsed.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Recv != nil || fn.Name.Name != "TestMain" || fn.Body == nil {
			continue
		}
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			name := ""
			switch fun := call.Fun.(type) {
			case *ast.SelectorExpr:
				if pkg, ok := fun.X.(*ast.Ident); ok && pkg.Name == "testenv" {
					name = fun.Sel.Name
				}
			case *ast.Ident:
				if parsed.Name.Name == "testenv" {
					name = fun.Name
				}
			}
			if name == "Main" || name == "GuardMain" || name == "Guard" {
				found = true
			}
			return true
		})
	}
	return found
}

// Every test package starts behind the guard, so a test added anywhere cannot
// start a real agent program.
func TestEveryTestPackageStartsBehindTheGuard(t *testing.T) {
	tests := map[string]bool{}
	guarded := map[string]bool{}
	testFiles(t, func(rel, path string) {
		tests[rel] = true
		if guardsTestMain(t, path) {
			guarded[rel] = true
		}
	})
	if len(tests) < 20 {
		t.Fatalf("found only %d test packages", len(tests))
	}
	for rel := range tests {
		if !guarded[rel] {
			t.Errorf("%s has tests but no TestMain that calls testenv.GuardMain (or Main, or Guard)", rel)
		}
	}
	// The words alone, in a comment, are not a guard.
	fake := filepath.Join(t.TempDir(), "x_test.go")
	if err := os.WriteFile(fake, []byte("package x\n\n// func TestMain(m *testing.M) { testenv.GuardMain(m) }\nfunc TestMain() { println(\"testenv.Guard()\") }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if guardsTestMain(t, fake) {
		t.Error("a comment and a string were taken for a guard")
	}
}

// A test that sets PATH to the system folders by name drops the stand-ins,
// and an agent CLI installed in those folders would run. Such a test takes
// SystemPath instead.
func TestNoTestSetsPathToTheSystemFoldersByName(t *testing.T) {
	// internal/plugin is below the guard's own imports; its tests start /bin/sh by its full path only.
	below := map[string]bool{"internal/plugin": true}
	literal := regexp.MustCompile(`(Setenv\("PATH",|"PATH=")[^\n]*"[^"\n]*/(usr/|usr/local/)?s?bin\b`)
	if !literal.MatchString(`t.Setenv("PATH", dir+":/usr/bin:/bin")`) || !literal.MatchString(`"PATH=" + bin + ":/usr/bin:/bin"`) ||
		literal.MatchString(`t.Setenv("PATH", testenv.SystemPath())`) {
		t.Fatal("the pattern does not tell the two apart")
	}
	testFiles(t, func(rel, path string) {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if rel == "internal/testenv" || below[rel] {
			return
		}
		for _, hit := range literal.FindAllString(string(data), -1) {
			t.Errorf("%s sets PATH to system folders by name; use testenv.SystemPath(): %s", path, hit)
		}
	})
}

func TestSystemPathLeavesOutTheAgentPrograms(t *testing.T) {
	bare, mixed, into := t.TempDir(), t.TempDir(), filepath.Join(t.TempDir(), "links")
	for _, file := range []string{filepath.Join(bare, "ls"), filepath.Join(mixed, "ls"), filepath.Join(mixed, "sh"), filepath.Join(mixed, "claude")} {
		if err := os.WriteFile(file, []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if got := without([]string{"claude"}, []string{bare}, into); got != bare {
		t.Errorf("folders without an agent program must stay as they are: %q", got)
	}
	if got := without([]string{"claude"}, []string{bare, mixed}, into); got != into {
		t.Fatalf("an agent program was left reachable: %q", got)
	}
	names, _ := os.ReadDir(into)
	if len(names) != 2 || names[0].Name() != "ls" || names[1].Name() != "sh" {
		t.Errorf("links: %v", names)
	}
	if target, _ := os.Readlink(filepath.Join(into, "ls")); target != filepath.Join(bare, "ls") {
		t.Errorf("the first folder must win: %q", target)
	}
	t.Setenv("PATH", SystemPath())
	for _, name := range Programs() {
		if path, err := exec.LookPath(name); err == nil {
			t.Errorf("%s is reachable on the system path: %s", name, path)
		}
	}
	if _, err := exec.LookPath("sh"); err != nil {
		t.Errorf("sh is gone from the system path: %v", err)
	}
}
