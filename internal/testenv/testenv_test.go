package testenv

import (
	"go/ast"
	"go/build"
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
	// A test binary started by this one shares the guard; any other process makes its own.
	if !ownedBy(dir, os.Getpid()) || ownedBy(dir, os.Getppid()) {
		t.Error("the guard does not name this process as the one that made it")
	}
	stale := t.TempDir() // what a killed run leaves: the stand-ins and its own pid
	for _, name := range append(Programs(), "owner") {
		if err := os.WriteFile(filepath.Join(stale, name), []byte("-1"), 0o755); err != nil { // no process has this pid
			t.Fatal(err)
		}
	}
	if standIns(stale) && ownedBy(stale, os.Getppid()) {
		t.Error("a folder left by another run was taken for this run's guard")
	}
	if out, err := exec.Command("aws", "sts", "get-caller-identity").CombinedOutput(); err == nil || !strings.Contains(string(out), "real aws blocked") {
		t.Errorf("aws was not refused: %s %v", out, err)
	}
	_ = exec.Command("aws", "ssm", "put-parameter", "--value", "line one\nclaude -p on a line of its own").Run()
	if got := AgentCalls(dir); len(got) != 0 {
		t.Errorf("an aws call was counted as an agent launch: %v", got)
	}
	// What counts is the mark a stand-in leaves, not the text of a call.
	if err := os.WriteFile(filepath.Join(dir, "reached-synthetic-agent"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if got := AgentCalls(dir); len(got) != 1 || got[0] != "synthetic-agent" {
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
	// one line for each agent, the mark above, and the aws argument's line that reads like a claude call
	if got := AgentCalls(dir); agents < 6 || len(got) != 2+agents {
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

// guardsTestMain reports whether the file declares a TestMain that runs the
// tests through the guard, on every system: the words in a comment or a
// string, a file left out by a build rule, and a guard whose result is
// dropped do not count.
func guardsTestMain(t *testing.T, path string) bool {
	parsed, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, goos := range []string{"linux", "darwin", "windows"} {
		system := build.Default
		system.GOOS, system.BuildTags, system.CgoEnabled = goos, nil, false
		if match, err := system.MatchFile(filepath.Dir(path), filepath.Base(path)); err != nil || !match {
			return false
		}
	}
	guard := func(fun ast.Expr) string {
		switch fun := fun.(type) {
		case *ast.SelectorExpr:
			if pkg, ok := fun.X.(*ast.Ident); ok && pkg.Name == "testenv" {
				return fun.Sel.Name
			}
		case *ast.Ident:
			if parsed.Name.Name == "testenv" {
				return fun.Name
			}
		}
		return ""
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
			if name := guard(call.Fun); name == "Main" || name == "GuardMain" {
				found = true
			}
			// Guard returns the function that judges the run: it must be called too.
			if inner, ok := call.Fun.(*ast.CallExpr); ok && guard(inner.Fun) == "Guard" {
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
	for name, body := range map[string]string{
		"the words in a comment and a string": "package x\n\n// func TestMain(m *testing.M) { testenv.GuardMain(m) }\nfunc TestMain() { println(\"testenv.Guard()\") }\n",
		"a file left out by a build rule":     "//go:build windows\n\npackage x\n\nfunc TestMain(m *testing.M) { testenv.GuardMain(m) }\n",
		"a guard whose result is dropped":     "package x\n\nfunc TestMain(m *testing.M) { testenv.Guard(); os.Exit(m.Run()) }\n",
	} {
		fake := filepath.Join(t.TempDir(), "x_test.go")
		if err := os.WriteFile(fake, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		if guardsTestMain(t, fake) {
			t.Errorf("%s was taken for a guard", name)
		}
	}
	good := filepath.Join(t.TempDir(), "x_test.go")
	if err := os.WriteFile(good, []byte("package x\n\nfunc TestMain(m *testing.M) { code := testenv.Guard()(m.Run()); os.Exit(code) }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if !guardsTestMain(t, good) {
		t.Error("a TestMain that runs the tests through Guard was not seen")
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

// The mark alone decides: a folder name that reads as a pattern, or a record
// of calls that cannot be read, must not hide a reached agent program.
func TestAgentCallsNeedsOnlyTheMark(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "t[b]c")
	if err := os.MkdirAll(filepath.Join(dir, "calls"), 0o755); err != nil { // a folder: reading it fails
		t.Fatal(err)
	}
	for _, name := range []string{"reached-aws", "reached-kiro-cli-chat"} {
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if got := AgentCalls(dir); len(got) != 1 || got[0] != "kiro-cli-chat" {
		t.Errorf("reached: %v", got)
	}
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
