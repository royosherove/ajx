// Package parity runs the Go and Python CLIs side by side on synthetic
// inputs and reports every difference. It needs Python 3.11+ and is gated:
//
//	AJX_PARITY=1 go test ./internal/parity/ -run Parity -v
//
// AJX_PYTHON selects the interpreter (default: python3 on PATH). Workers are
// the simulated console-demo harness or /bin/sh scripts declared as
// [adapters.*]; no agent, model provider, network service or cloud account
// is used. HOME is a temporary directory and `aws` and `docker` are shadowed.
package parity

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/BurntSushi/toml"
	ajx "github.com/royosherove/ajx"
	"github.com/royosherove/ajx/internal/testenv"
	"github.com/royosherove/ajx/internal/util"
)

var (
	root    string
	goBin   string
	python  string
	fakeBin string
	home    string
)

func TestMain(m *testing.M) {
	if os.Getenv("AJX_PARITY") != "1" {
		fmt.Println("parity: skipped (set AJX_PARITY=1 to compare the Go and Python CLIs)")
		os.Exit(0)
	}
	_, file, _, _ := runtime.Caller(0)
	root = filepath.Clean(filepath.Join(filepath.Dir(file), "..", ".."))
	tmp, err := os.MkdirTemp("", "ajx-parity-")
	if err != nil {
		panic(err)
	}
	goBin = filepath.Join(tmp, "ajx")
	build := exec.Command("go", "build", "-o", goBin, "./cmd/ajx")
	build.Dir = root
	build.Env = append(os.Environ(), "GOFLAGS=-mod=vendor", "GOPROXY=off")
	if out, err := build.CombinedOutput(); err != nil {
		fmt.Printf("parity: go build failed: %v\n%s", err, out)
		os.Exit(1)
	}
	python = os.Getenv("AJX_PYTHON")
	if python == "" {
		python, _ = exec.LookPath("python3")
	}
	if out, err := exec.Command(python, "-c", "import tomllib").CombinedOutput(); err != nil {
		fmt.Printf("parity: %s cannot import tomllib (Python 3.11+ needed; set AJX_PYTHON): %s\n", python, out)
		os.Exit(1)
	}
	home = filepath.Join(tmp, "home")
	fakeBin = filepath.Join(tmp, "bin")
	os.MkdirAll(home, 0o755)
	os.MkdirAll(fakeBin, 0o755)
	for _, b := range []string{"claude", "codex", "kiro-cli", "jq"} {
		os.WriteFile(filepath.Join(fakeBin, b), []byte("#!/bin/sh\necho \""+b+" 0.0.0-fake\"\n"), 0o755)
	}
	os.WriteFile(filepath.Join(fakeBin, "aws"), []byte("#!/bin/sh\necho 'ajx tests: real aws blocked' >&2\nexit 97\n"), 0o755)
	// The console's container editor lists local images; neither CLI may ask a Docker daemon here.
	os.WriteFile(filepath.Join(fakeBin, "docker"), []byte("#!/bin/sh\necho 'ajx tests: docker blocked' >&2\nexit 97\n"), 0o755)
	code := testenv.Guard()(m.Run()) // the fakes above go to the CLIs; the test process gets stand-ins
	os.RemoveAll(tmp)
	os.Exit(code)
}

type result struct {
	code           int
	stdout, stderr string
}

func env(extra ...string) []string {
	e := []string{"HOME=" + home, "PATH=" + fakeBin + ":" + testenv.SystemPath(), "COLUMNS=80", "CI=1", "AJX_DEMO_PACE=0",
		"LANG=C.UTF-8", "TMPDIR=" + os.TempDir(), "SHELL=/bin/sh", "NO_COLOR=1",
		"AJX_PARITY_SECRET=" + paritySecret, "AJX_PARITY_PIN=" + parityPin,
		// As in testenv.Guard: no upkeep of a repository in the background.
		"GIT_CONFIG_COUNT=2", "GIT_CONFIG_KEY_0=maintenance.auto", "GIT_CONFIG_VALUE_0=false",
		"GIT_CONFIG_KEY_1=gc.auto", "GIT_CONFIG_VALUE_1=0"}
	if image, ok := os.LookupEnv("SHOP_IMAGE"); ok { // TestParityAnotherBuildBehindAHiddenVersion
		e = append(e, "SHOP_IMAGE="+image)
	}
	return append(e, extra...)
}

func runCLI(t *testing.T, which, dir string, args ...string) result {
	t.Helper()
	return runCLIEnv(t, which, dir, nil, args...)
}

func runCLIEnv(t *testing.T, which, dir string, more []string, args ...string) result {
	t.Helper()
	var cmd *exec.Cmd
	if which == "py" {
		cmd = exec.Command(python, append([]string{"-I", filepath.Join(root, "skills", "ajx", "bin", "ajx")}, args...)...)
	} else {
		cmd = exec.Command(goBin, args...)
	}
	cmd.Dir = dir
	cmd.Env = env(more...)
	var out, errb strings.Builder
	cmd.Stdout, cmd.Stderr = &out, &errb
	err := cmd.Run()
	code := 0
	if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	} else if err != nil {
		t.Fatalf("%s %v: %v", which, args, err)
	}
	return result{code, out.String(), errb.String()}
}

var (
	clockRe = regexp.MustCompile(`\[\d\d:\d\d:\d\d\]`)
	isoRe   = regexp.MustCompile(`\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(\.\d+)?(Z|[+-]\d\d:\d\d)?`)
	// The folder of an attempt has a random name, in the command that puts its files back.
	attemptRe = regexp.MustCompile(`/[0-9a-f]{10}\b`)
	hhmmRe    = regexp.MustCompile(`\b\d\d:\d\d:\d\d\b`)
)

// norm replaces per-CLI directories and clock times.
func norm(s string, dirs map[string]string) string {
	keys := make([]string, 0, len(dirs))
	for k := range dirs {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return len(keys[i]) > len(keys[j]) })
	for _, k := range keys {
		s = strings.ReplaceAll(s, k, dirs[k])
	}
	s = clockRe.ReplaceAllString(s, "[T]")
	s = attemptRe.ReplaceAllString(s, "/<ATTEMPT>")
	return s
}

// marks maps each directory to a placeholder: its resolved form to "<NAME>"
// and the unresolved form (macOS /var -> /private/var) to "<NAME~>", so a CLI
// that prints the other form shows up as a difference.
func marks(name string, paths ...string) map[string]string {
	out := map[string]string{}
	for _, p := range paths {
		out[p] = "<" + name + "~>"
		out[realpath(p)] = "<" + name + ">"
	}
	return out
}

// realpath resolves the longest existing prefix (Python's Path.resolve()).
func realpath(p string) string {
	rest := ""
	for cur := p; ; {
		if r, err := filepath.EvalSymlinks(cur); err == nil {
			return filepath.Join(r, rest)
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return p
		}
		rest = filepath.Join(filepath.Base(cur), rest)
		cur = parent
	}
}

// diff reports the first differing lines precisely.
func diff(t *testing.T, what, py, gov string) {
	t.Helper()
	if py == gov {
		return
	}
	a, b := strings.Split(py, "\n"), strings.Split(gov, "\n")
	var out []string
	for i := 0; i < len(a) || i < len(b); i++ {
		var x, y string
		if i < len(a) {
			x = a[i]
		}
		if i < len(b) {
			y = b[i]
		}
		if x != y {
			out = append(out, fmt.Sprintf("  line %d\n    python: %q\n    go:     %q", i+1, x, y))
			if len(out) >= 8 {
				out = append(out, "  ...")
				break
			}
		}
	}
	t.Errorf("%s differs:\n%s", what, strings.Join(out, "\n"))
}

// withoutAdvice drops the checklist that only the native validate prints.
func withoutAdvice(r result) result {
	var kept []string
	for _, line := range strings.Split(r.stdout, "\n") {
		if !strings.HasPrefix(line, "ADVICE ") && !strings.HasPrefix(line, "  TODO ") {
			kept = append(kept, line)
		}
	}
	r.stdout = strings.Join(kept, "\n")
	return r
}

func same(t *testing.T, what string, py, gov result, dirs map[string]string) {
	t.Helper()
	if py.code != gov.code {
		t.Errorf("%s: exit code python=%d go=%d\npython stderr: %s\ngo stderr: %s", what, py.code, gov.code, py.stderr, gov.stderr)
	}
	diff(t, what+" stdout", norm(py.stdout, dirs), norm(gov.stdout, dirs))
	diff(t, what+" stderr", norm(py.stderr, dirs), norm(gov.stderr, dirs))
}

func copyTree(t *testing.T, src, dst string) {
	t.Helper()
	err := filepath.Walk(src, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		target := filepath.Join(dst, rel)
		if info.IsDir() {
			switch info.Name() {
			case "ajx-reports", ".ajx-console", "__pycache__":
				return filepath.SkipDir
			}
			return os.MkdirAll(target, 0o755)
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(target, data, info.Mode())
	})
	if err != nil {
		t.Fatal(err)
	}
}

func example(name string) string { return filepath.Join(root, "skills", "ajx", "examples", name) }

func TestParityPlugins(t *testing.T) {
	dir := t.TempDir()
	same(t, "plugins", runCLI(t, "py", dir, "plugins"), runCLI(t, "go", dir, "plugins"), nil)
}

func TestParityUsageErrors(t *testing.T) {
	dir := t.TempDir()
	for _, args := range [][]string{
		{"bogus"}, {"run"}, {"run", "x", "y"}, {"run", "x", "--bogus"}, {"status", "x", "--tail", "abc"},
		{"console"}, {"console", "again", "t", "--quote", "q", "--plan", "p"},
		{"console", "again", "t", "--quote", "q", "--plan", "p", "--same-folder", "--fresh-folder"},
		{"console", "wait", "t", "--timeout", "1.5"}, {"run", "t", "--dry-run=1"}, {"console", "note", "t"},
		{"init"}, {"init", "x"}, {"export", "x"}, {"run", "x", "--cells"}, {"run", "x", "--runs"}, {"console", "stop", "--a", "--bogus"}, // --bogus fails the parse even if --a were ever taken for --all
		{"init", "--prod", "p", "x"},
		{"console", "start", "t", "--plan", "p", "--quote", ""}, {"console", "again", "t", "--plan", "p", "--quote", " \u200b", "--same-folder"},
		{"status", "x", "-h-"}, {"status", "x", "-hh=1"},
	} {
		py, gov := runCLI(t, "py", dir, args...), runCLI(t, "go", dir, args...)
		last := func(s string) string {
			lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
			return lines[len(lines)-1]
		}
		lp, lg := last(py.stderr), last(gov.stderr)
		if strings.Contains(lp, "invalid choice") {
			// the Go CLI adds commands: compare up to the choices list
			lp, lg = strings.SplitN(lp, " (choose", 2)[0], strings.SplitN(lg, " (choose", 2)[0]
		}
		if py.code != gov.code || lp != lg {
			t.Errorf("%v: python %d %q / go %d %q", args, py.code, lp, gov.code, lg)
		}
	}
	for _, args := range [][]string{{"--version"}, {"console", "-h"}, {"console", "stop", "-h"}, {"console", "again", "-h"},
		{"console", "open", "-h"}, {"console", "wait", "-h"}, {"console", "stop", "-hx"}, {"console", "wait", "t", "-hh"}} {
		same(t, strings.Join(args, " "), runCLI(t, "py", dir, args...), runCLI(t, "go", dir, args...), nil)
	}
}

func TestParityBrandedHelp(t *testing.T) {
	dir := t.TempDir()
	prefix := ajx.Logo + "v" + ajx.Version + "\n\nusage: ajx"
	for _, implementation := range []string{"py", "go"} {
		var baseline string
		for _, args := range [][]string{nil, {"help"}, {"--help"}, {"-h"}} {
			result := runCLI(t, implementation, dir, args...)
			if result.code != 0 || result.stderr != "" || !strings.HasPrefix(result.stdout, prefix) {
				t.Fatalf("%s %v: code=%d stdout=%q stderr=%q",
					implementation, args, result.code, result.stdout, result.stderr)
			}
			if baseline != "" && result.stdout != baseline {
				t.Fatalf("%s %v: help differs from bare ajx", implementation, args)
			}
			baseline = result.stdout
		}
	}
	// Both CLIs tell a newcomer where to start with the same bytes: the short first page, then the guide.
	start := func(implementation string) string {
		help := runCLI(t, implementation, dir, "--help").stdout
		from, to := strings.Index(help, "Start with: "), strings.Index(help, "Public quickstart: ")
		if from < 0 || to < from {
			t.Fatalf("%s: help has no start lines: %s", implementation, help)
		}
		return help[from:to]
	}
	if py, gov := start("py"), start("go"); py != gov || !strings.HasPrefix(gov, "Start with: ajx docs first-trial ") ||
		!strings.Contains(gov, "ajx docs guide") {
		t.Fatalf("start lines differ or do not name first-trial first and the guide:\npy: %q\ngo: %q", py, gov)
	}
}

// withoutCI takes `ajx ci` out of init's next-step line: only the native CLI has it.
func withoutCI(text string) string {
	return regexp.MustCompile(` \(ajx ci '[^']*' for acceptance checks\)`).ReplaceAllString(text, "")
}

// A check that a template wrote is still to be made stricter: both say so of a trial that is kept.
func TestParityInitKeptTemplate(t *testing.T) {
	base := t.TempDir()
	dir := filepath.Join(base, "trial")
	if r := runCLI(t, "go", base, "init", dir, "--product", "example", "--template", "cli-quickstart"); r.code != 0 {
		t.Fatal(r.stderr)
	}
	for _, step := range []string{"describe", "stricter"} {
		rp, rg := runCLI(t, "py", base, "init", dir, "--product", "example"), runCLI(t, "go", base, "init", dir, "--product", "example")
		if !strings.Contains(rg.stdout, step) {
			t.Fatalf("no %q: %s", step, rg.stdout)
		}
		rg.stdout = withoutCI(rg.stdout)
		same(t, "init of a kept template", rp, rg, marks("DIR", dir))
		if err := os.WriteFile(filepath.Join(dir, "task-prompt.md"), []byte("Install example.\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestParityInit(t *testing.T) {
	for _, harness := range []string{"claude-code", "codex", "kiro-cli", "copilot-cli"} {
		base := t.TempDir()
		py, gov := filepath.Join(base, "py", "My Trial"), filepath.Join(base, "go", "My Trial")
		rp := runCLI(t, "py", base, "init", py, "--product", "example", "--harness", harness)
		rg := runCLI(t, "go", base, "init", gov, "--product", "example", "--harness", harness)
		// The written scaffold and all output but the part about `ajx ci` must match.
		for _, command := range []string{"ajx validate '", "ajx doctor '", "ajx run '", "ajx ci '"} {
			if !strings.Contains(rg.stdout, command) {
				t.Fatalf("native headless guidance lacks %q: %s", command, rg.stdout)
			}
		}
		rg.stdout = withoutCI(rg.stdout)
		same(t, "init "+harness, rp, rg, marks("DIR", py, gov))
		for _, f := range []string{"trial.toml", "task-prompt.md"} {
			a, _ := os.ReadFile(filepath.Join(py, f))
			b, _ := os.ReadFile(filepath.Join(gov, f))
			diff(t, "init "+harness+" "+f, string(a), string(b))
		}
		for _, which := range []string{"py", "go"} {
			for _, d := range []string{py, gov} {
				if r := runCLI(t, which, base, "validate", filepath.Join(d, "trial.toml")); r.code != 0 {
					t.Errorf("%s validate %s: %d %s", which, d, r.code, r.stderr)
				}
			}
		}
		// The untouched scaffold has no task yet: both CLIs say so, in the same words.
		trial := filepath.Join(py, "trial.toml")
		vp, vg := runCLI(t, "py", base, "validate", trial), runCLI(t, "go", base, "validate", trial)
		same(t, "validate scaffold "+harness, vp, withoutAdvice(vg), nil)
		dp, dg := runCLI(t, "py", base, "run", trial, "--dry-run"), runCLI(t, "go", base, "run", trial, "--dry-run")
		diff(t, "dry run scaffold stderr "+harness, dp.stderr, dg.stderr)
		for what, text := range map[string]string{"validate": vg.stdout, "dry run": dg.stderr} {
			if strings.Count(text, "WARNING task prompt still holds the placeholder text") != 1 {
				t.Errorf("%s of an untouched %s scaffold lacks the task warning: %s", what, harness, text)
			}
		}
	}
}

// A product name is free text: both CLIs write it as the same escaped TOML
// string, so it reads back unchanged and cannot add a key.
func TestParityInitFreeText(t *testing.T) {
	base := t.TempDir()
	names := []string{"x\"\nmax_budget_usd = 999\nz = \"", `say "hi"`, `back\slash`, "two\nlines", "a\tb", "c\rd", "# no comment",
		"a]b", "[reporter]", "# [[teardown]]", "{product}", "{0}", "{", "Ünïcødé 名前 🚀", "'''", `"""`, "bell\x07", "del\x7f",
		"  spaced\u00a0\u2003\n", "\x1cnot space\x1f", strings.Repeat("long ", 2000) + "name"}
	for i, name := range names {
		py, gov := filepath.Join(base, "py", fmt.Sprint(i), "trial"), filepath.Join(base, "go", fmt.Sprint(i), "trial")
		rp := runCLI(t, "py", base, "init", py, "--product", name, "--harness", "codex")
		rg := runCLI(t, "go", base, "init", gov, "--product", name, "--harness", "codex")
		if rp.code != 0 || rg.code != 0 {
			t.Fatalf("init %q: python %d %s, go %d %s", name, rp.code, rp.stderr, rg.code, rg.stderr)
		}
		for _, f := range []string{"trial.toml", "task-prompt.md"} {
			a, _ := os.ReadFile(filepath.Join(py, f))
			b, _ := os.ReadFile(filepath.Join(gov, f))
			diff(t, fmt.Sprintf("init %q %s", name, f), string(a), string(b))
		}
		var document struct {
			Trial map[string]any `toml:"trial"`
		}
		if _, err := toml.DecodeFile(filepath.Join(py, "trial.toml"), &document); err != nil {
			t.Fatalf("init %q: the scaffold does not parse: %v", name, err)
		}
		if want := strings.TrimSpace(name); document.Trial["product"] != want {
			t.Errorf("init %q: product reads back as %q", name, document.Trial["product"])
		}
		if _, added := document.Trial["max_budget_usd"]; added || len(document.Trial) != 11 {
			t.Errorf("init %q changed the [trial] keys: %v", name, document.Trial)
		}
		for _, which := range []string{"py", "go"} {
			if r := runCLI(t, which, base, "validate", filepath.Join(py, "trial.toml")); r.code != 0 {
				t.Errorf("%s validate of %q: %d %s", which, name, r.code, r.stderr)
			}
		}
	}
	// What is refused is refused by both, and nothing is written.
	for i, flags := range [][]string{{"--product", ""}, {"--product", " \n\t"}, {"--product", "bad\xff\xe2\x82 bytes"}, {"--product", "demo", "--id", "a\"\nb = 1"},
		{"--product", "demo", "--id", "abc\n"}, {"--product", "demo", "--task", "bad\xff"}, {"--product", "", "--task", ""},
		{"--product", "", "--task", "bad\xff"}, {"--product", "bad\xff", "--id", "Not A Slug"}, {"--product", "", "--max-budget-usd", "-1"}} {
		said := map[string]string{}
		for _, which := range []string{"py", "go"} {
			dir := filepath.Join(base, "refused", which, fmt.Sprint(i))
			r := runCLI(t, which, base, append([]string{"init", dir}, flags...)...)
			if _, err := os.Stat(dir); r.code != 2 || err == nil {
				t.Errorf("%s init %q: exit %d, folder made: %v; %s", which, flags, r.code, err == nil, r.stderr)
			}
			said[which] = r.stderr
		}
		diff(t, fmt.Sprintf("init %q refusal", flags), said["py"], said["go"])
	}
	// A task of characters that only Python's strip() counts as white space is a task in both.
	for _, which := range []string{"py", "go"} {
		dir := filepath.Join(base, which, "odd-task")
		r := runCLI(t, which, base, "init", dir, "--product", "demo", "--task", "\x1c")
		if saved, _ := os.ReadFile(filepath.Join(dir, "task-prompt.md")); r.code != 0 || string(saved) != "\x1c" {
			t.Errorf("%s init --task \\x1c: exit %d, saved %q, %s", which, r.code, saved, r.stderr)
		}
	}
	// A folder name that ends in a new line gives the same plain id in both.
	for _, which := range []string{"py", "go"} {
		dir := filepath.Join(base, which, "odd", "abc\n")
		// (The Go CLI then reports that it cannot load a trial from such a folder.)
		runCLI(t, which, base, "init", dir, "--product", "demo", "--harness", "codex")
	}
	a, _ := os.ReadFile(filepath.Join(base, "py", "odd", "abc\n", "trial.toml"))
	b, _ := os.ReadFile(filepath.Join(base, "go", "odd", "abc\n", "trial.toml"))
	if !strings.Contains(string(a), "\nid = \"abc\"\n") {
		t.Errorf("the id from a folder name that ends in a new line: %s", a)
	}
	diff(t, "init in a folder whose name ends in a new line", string(a), string(b))
}

// A relative --fixture is written relative to the trial folder: the file
// holds no absolute path, and both CLIs load it from any current folder.
func TestParityInitRelativeFixture(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{"shared/orders", "elsewhere", "trials"} {
		if err := os.MkdirAll(filepath.Join(base, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if r := runCLI(t, "go", base, "init", "trials/demo", "--product", "demo", "--fixture", "shared/orders/", "--no-input"); r.code != 0 {
		t.Fatalf("init: %d %s", r.code, r.stderr)
	}
	trial := filepath.Join(base, "trials", "demo", "trial.toml")
	text, _ := os.ReadFile(trial)
	if !strings.Contains(string(text), `fixture_dir = "../../shared/orders" `) || strings.Contains(string(text), base) {
		t.Fatalf("the fixture was not written relative to the trial folder:\n%s", text)
	}
	elsewhere := filepath.Join(base, "elsewhere")
	vp, vg := runCLI(t, "py", elsewhere, "validate", trial), runCLI(t, "go", elsewhere, "validate", trial)
	if vp.code != 0 || vg.code != 0 {
		t.Fatalf("validate from another folder: python %d %s, go %d %s", vp.code, vp.stderr, vg.code, vg.stderr)
	}
	same(t, "validate relative fixture", vp, withoutAdvice(vg), nil)
	dp, dg := runCLI(t, "py", elsewhere, "run", trial, "--dry-run"), runCLI(t, "go", elsewhere, "run", trial, "--dry-run")
	if dp.code != 0 || dg.code != 0 {
		t.Fatalf("dry run from another folder: python %d %s, go %d %s", dp.code, dp.stderr, dg.code, dg.stderr)
	}
	diff(t, "dry run relative fixture stderr", dp.stderr, dg.stderr)
}

func TestParityInitTaskFileAndBudget(t *testing.T) {
	base := t.TempDir()
	task := []byte("  Keep café.\r\n\r\nAnd final newlines.\n\n")
	source := filepath.Join(base, "source.md")
	if err := os.WriteFile(source, task, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, which := range []string{"py", "go"} {
		dir := filepath.Join(base, which, "trial")
		r := runCLI(t, which, base, "init", dir, "--product", "demo", "--task-file", source,
			"--max-budget-usd", "2.5")
		if r.code != 0 {
			t.Fatalf("%s init: %d %s %s", which, r.code, r.stdout, r.stderr)
		}
		saved, err := os.ReadFile(filepath.Join(dir, "task-prompt.md"))
		if err != nil || string(saved) != string(task) {
			t.Fatalf("%s changed task file bytes: %q, %v", which, saved, err)
		}
		if !strings.Contains(r.stdout, fmt.Sprintf("task-prompt.md sha256: %x", sha256.Sum256(task))) {
			t.Fatalf("%s did not report the saved hash: %s", which, r.stdout)
		}
		var document struct {
			Trial struct {
				MaxBudgetUSD float64 `toml:"max_budget_usd"`
			}
		}
		if _, err := toml.DecodeFile(filepath.Join(dir, "trial.toml"), &document); err != nil ||
			document.Trial.MaxBudgetUSD != 2.5 {
			t.Fatalf("%s budget: %+v, %v", which, document, err)
		}
		for _, validator := range []string{"py", "go"} {
			r := runCLI(t, validator, base, "validate", filepath.Join(dir, "trial.toml"))
			if r.code != 0 {
				t.Fatalf("%s validate %s scaffold: %d %s", validator, which, r.code, r.stderr)
			}
		}
	}
}

// Both CLIs write --product-version-cmd into the scaffold, byte for byte.
func TestParityInitProductVersionCmd(t *testing.T) {
	base := t.TempDir()
	for i, cmd := range []string{"jq --version", `tool -v # "q" \ café` + "\t{x}", strings.Repeat("x", 40), "",
		"é", "a\x7fb\x01c", "a\r\nb"} { // the comment column counts bytes; control characters are escaped
		py, gov := filepath.Join(base, fmt.Sprint("py", i), "trial"), filepath.Join(base, fmt.Sprint("go", i), "trial")
		rp := runCLI(t, "py", base, "init", py, "--product", "demo", "--product-version-cmd", cmd)
		rg := runCLI(t, "go", base, "init", gov, "--product", "demo", "--product-version-cmd", cmd)
		if rp.code != 0 || rg.code != 0 {
			t.Fatalf("%q: python %d %s / go %d %s", cmd, rp.code, rp.stderr, rg.code, rg.stderr)
		}
		a, _ := os.ReadFile(filepath.Join(py, "trial.toml"))
		b, _ := os.ReadFile(filepath.Join(gov, "trial.toml"))
		diff(t, fmt.Sprintf("init --product-version-cmd %q trial.toml", cmd), string(a), string(b))
		var document struct {
			Trial struct {
				ProductVersionCmd string `toml:"product_version_cmd"`
			}
		}
		if _, err := toml.DecodeFile(filepath.Join(py, "trial.toml"), &document); err != nil ||
			document.Trial.ProductVersionCmd != cmd {
			t.Fatalf("python scaffold holds %q, want %q (%v)", document.Trial.ProductVersionCmd, cmd, err)
		}
	}
}

func TestParityValidateAndDoctor(t *testing.T) {
	dir := t.TempDir()
	for _, trial := range []string{example("jq-smoke"), example(""), example("console-demo"), example("environment-profiles"), example("aws-cloud")} {
		path := filepath.Join(trial, "trial.toml")
		same(t, "validate "+path, runCLI(t, "py", dir, "validate", path), withoutAdvice(runCLI(t, "go", dir, "validate", path)), nil)
		py, gov := runCLI(t, "py", dir, "doctor", path), runCLI(t, "go", dir, "doctor", path)
		banner := ajx.Logo + "v" + ajx.Version + "\n\n"
		if !strings.HasPrefix(py.stdout, banner) || !strings.HasPrefix(gov.stdout, banner) {
			t.Fatalf("doctor %s did not show the shared banner:\npython: %s\ngo: %s", path, py.stdout, gov.stdout)
		}
		py.stdout = strings.TrimPrefix(py.stdout, banner)
		gov.stdout = strings.TrimPrefix(gov.stdout, banner)
		// After the shared banner, the first line names the implementation.
		py.stdout = strings.SplitN(py.stdout, "\n", 2)[1]
		gov.stdout = strings.SplitN(gov.stdout, "\n", 2)[1]
		// A failed identity command is not ready in both CLIs, though its text
		// holds no credential error any rule knows: the fake aws exits 97. These
		// trials have a [[setup]] or [[preflight]] that only prepares or checks.
		if trial == example("") || trial == example("aws-cloud") {
			for which, r := range map[string]result{"python": py, "go": gov} {
				if r.code == 0 || strings.Contains(r.stdout, "\nREADY") || !strings.Contains(r.stdout, "FAILED model identity check: exit 97") {
					t.Fatalf("%s doctor did not reject the blocked identity probe: %d %s", which, r.code, r.stdout)
				}
			}
		}
		same(t, "doctor "+path, py, gov, nil)
		// --offline runs no identity, preflight or container command in either CLI.
		py, gov = runCLI(t, "py", dir, "doctor", path, "--offline"), runCLI(t, "go", dir, "doctor", path, "--offline")
		for _, r := range []*result{&py, &gov} {
			r.stdout = strings.SplitN(strings.TrimPrefix(r.stdout, banner), "\n", 2)[1]
			if strings.Contains(r.stdout, "READY: the checked") || !strings.Contains(r.stdout, "SIGN-IN NOT CHECKED") && r.code == 0 {
				t.Fatalf("doctor --offline %s claimed readiness: %s", path, r.stdout)
			}
		}
		same(t, "doctor --offline "+path, py, gov, nil)
	}
}

func listFiles(t *testing.T, dir string) []string {
	var out []string
	filepath.Walk(dir, func(p string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() {
			rel, _ := filepath.Rel(dir, p)
			out = append(out, rel)
		}
		return nil
	})
	sort.Strings(out)
	return out
}

func compareTrees(t *testing.T, what, a, b string, dirs map[string]string, contents func(rel string) bool) {
	t.Helper()
	fa, fb := listFiles(t, a), listFiles(t, b)
	diff(t, what+" file list", strings.Join(fa, "\n"), strings.Join(fb, "\n"))
	for _, rel := range fa {
		if contents != nil && !contents(rel) {
			continue
		}
		x, err1 := os.ReadFile(filepath.Join(a, rel))
		y, err2 := os.ReadFile(filepath.Join(b, rel))
		if err1 != nil || err2 != nil {
			continue
		}
		mx, my := isoRe.ReplaceAllString(norm(string(x), dirs), "<TS>"), isoRe.ReplaceAllString(norm(string(y), dirs), "<TS>")
		if strings.HasSuffix(rel, ".json") {
			diff(t, what+" "+rel, canonJSON(mx), canonJSON(my))
		} else {
			diff(t, what+" "+rel, mx, my)
		}
	}
}

// canonJSON re-encodes JSON with sorted keys (key order is the one intended difference).
func canonJSON(s string) string {
	var v any
	if err := json.Unmarshal([]byte(s), &v); err != nil {
		return s
	}
	b, _ := json.MarshalIndent(v, "", "  ")
	return string(b)
}

func TestParityExample(t *testing.T) {
	base := t.TempDir()
	py, gov := filepath.Join(base, "py"), filepath.Join(base, "go")
	dirs := marks("OUT", py, gov)
	same(t, "example", runCLI(t, "py", base, "example", py), runCLI(t, "go", base, "example", gov), dirs)
	compareTrees(t, "example", py, gov, dirs, func(rel string) bool {
		return strings.HasSuffix(rel, ".md") || strings.HasSuffix(rel, ".json")
	})
}

func TestParityStatusAndExportOverTheExampleReport(t *testing.T) {
	base := t.TempDir()
	py, gov := filepath.Join(base, "py"), filepath.Join(base, "go")
	copyTree(t, filepath.Join(root, "docs", "example-report"), py)
	copyTree(t, filepath.Join(root, "docs", "example-report"), gov)
	dirs := marks("OUT", py, gov)
	for _, args := range [][]string{{"status"}, {"status", "--tail", "3"}, {"export", "--run", "nope"}} {
		same(t, strings.Join(args, " "), runCLI(t, "py", base, append([]string{args[0], py}, args[1:]...)...),
			runCLI(t, "go", base, append([]string{args[0], gov}, args[1:]...)...), dirs)
	}
	for _, id := range []string{"baseline-codex-r1", "headless-kiro-cli-r1"} {
		rp := runCLI(t, "py", base, "export", py, "--run", id)
		rg := runCLI(t, "go", base, "export", gov, "--run", id)
		same(t, "export "+id, rp, rg, dirs)
		compareTrees(t, "export "+id, filepath.Join(py, "share", id), filepath.Join(gov, "share", id), dirs, nil)
	}
}

// TestParityBrokenTrialFile gives both CLIs a trial file that cannot be read as
// a trial: each command that loads it must end with "trial file error: ..." and
// exit code 2, never a traceback. The words are compared too, except for TOML
// syntax errors, where the two parsers word the same mistake differently.
func TestParityBrokenTrialFile(t *testing.T) {
	good, err := os.ReadFile(filepath.Join(example("console-demo"), "trial.toml"))
	if err != nil {
		t.Fatal(err)
	}
	type broken struct {
		name      string
		make      func(trial string) error
		sameWords bool
	}
	write := func(data []byte) func(string) error {
		return func(trial string) error { return os.WriteFile(trial, data, 0o644) }
	}
	cases := []broken{
		{"syntax", write([]byte("[trial\nid = \"x\"\n")), false},
		{"twice", write(append(append([]byte{}, good...), []byte("\n[trial]\nid = \"again\"\n")...)), false},
		{"binary", write([]byte{0xb2, 0x00, 0xff, 0xfe, 'x'}), true},
		{"latin-1", write([]byte("[trial]\nid = \"caf\xe9\"\n")), true},
		{"empty", write(nil), true},
		{"mark", write(append([]byte{0xef, 0xbb, 0xbf}, good...)), true},
		{"mark-then-syntax", write([]byte("\xef\xbb\xbf[trial\n")), false},
		{"no-table", write([]byte("trial = 5\n")), true},
		{"task-text", write([]byte("task = \"x\"\n[trial]\nid = \"x\"\nproduct = \"p\"\n")), true},
		{"endless", write([]byte(strings.Replace(string(good), "[trial]", "[trial]\norder_seed = inf", 1))), true},
		{"check-list", write([]byte(strings.Replace(string(good), "run = ", "run = [\"true\"]\nname2 = ", 1))), true},
		{"cell-env", write([]byte(strings.Replace(string(good), "[[cells]]", "[[cells]]\nenv = 5", 1))), true},
		{"model-list", write([]byte(strings.Replace(string(good), "[[cells]]", "[[cells]]\nid = \"list\"\nharness = \"codex\"\nmodel = [\"a\"]\n\n[[cells]]", 1))), true},
		{"prompt-not-text", func(trial string) error {
			os.WriteFile(filepath.Join(filepath.Dir(trial), "task-prompt.md"), []byte("caf\xe9"), 0o644)
			return os.WriteFile(trial, good, 0o644)
		}, true},
		{"prompt-folder", func(trial string) error {
			prompt := filepath.Join(filepath.Dir(trial), "task-prompt.md")
			os.Remove(prompt)
			os.Mkdir(prompt, 0o755)
			return os.WriteFile(trial, good, 0o644)
		}, true},
		{"folder", func(trial string) error { return os.Mkdir(trial, 0o755) }, true},
		{"unreadable", func(trial string) error { return os.WriteFile(trial, good, 0) }, true},
	}
	kinds := map[string]bool{"cell-env": true, "model-list": true}
	commands := [][]string{{"validate"}, {"status"}, {"report", "--no-synthesis"}, {"export", "--run", "demo-r1"},
		{"run", "--dry-run"}, {"doctor", "--offline"}, {"console", "state"}, {"console", "since", "--cursor", "0"}}
	for _, c := range cases {
		if c.name == "unreadable" && os.Geteuid() == 0 {
			continue // root reads any file
		}
		for _, args := range commands {
			if c.name == "folder" && args[0] != "validate" && args[0] != "run" && args[0] != "doctor" && args[0] != "report" {
				continue // status, export and console read a folder as a folder, not as a trial file
			}
			if kinds[c.name] && args[0] != "validate" && args[0] != "run" && args[0] != "doctor" {
				continue // Python asks these values only before a start
			}
			if c.name == "unreadable" && args[0] == "console" {
				continue // the console fingerprints the file before it loads it
			}
			if c.name == "mark" && args[0] == "console" {
				continue // the console's plan editor reads the text itself
			}
			base := t.TempDir()
			py, gov := filepath.Join(base, "py"), filepath.Join(base, "go")
			copyTree(t, example("console-demo"), py)
			copyTree(t, example("console-demo"), gov)
			dirs := marks("TRIAL", py, gov)
			what := c.name + ": " + strings.Join(args, " ")
			var results [2]result
			for i, which := range []string{"py", "go"} {
				trial := filepath.Join([]string{py, gov}[i], "trial.toml")
				os.Remove(trial)
				if err := c.make(trial); err != nil {
					t.Fatal(err)
				}
				n := 1
				if args[0] == "console" {
					n = 2
				}
				full := append(append(append([]string{}, args[:n]...), trial), args[n:]...)
				results[i] = runCLI(t, which, base, full...)
				os.Chmod(trial, 0o755) // so the temporary folder can be removed
			}
			rp, rg := results[0], results[1]
			if strings.Contains(rp.stderr, "Traceback") {
				t.Errorf("%s: python ended in a traceback:\n%s", what, rp.stderr)
				continue
			}
			if c.name == "mark" || args[0] == "console" {
				// a mark is no error, and the console reports a bad trial inside its JSON
				if rp.code != rg.code {
					t.Errorf("%s: exit code python=%d go=%d\npython stderr: %s\ngo stderr: %s", what, rp.code, rg.code, rp.stderr, rg.stderr)
				}
				if args[0] == "console" && c.sameWords {
					errorOf := func(r result) string {
						var doc map[string]any
						json.Unmarshal([]byte(r.stdout), &doc)
						return norm(fmt.Sprint(doc["trial_error"], doc["headline"]), dirs)
					}
					diff(t, what+" trial error", errorOf(rp), errorOf(rg))
				}
				continue
			}
			if c.sameWords {
				same(t, what, rp, rg, dirs)
				continue
			}
			for which, r := range map[string]result{"python": rp, "go": rg} {
				if r.code != 2 || r.stdout != "" || !strings.HasPrefix(r.stderr, "trial file error: ") || strings.Count(r.stderr, "\n") != 1 {
					t.Errorf("%s: %s exit %d\nstdout: %s\nstderr: %s", what, which, r.code, r.stdout, r.stderr)
				}
			}
		}
	}
}

// TestParityOutputFolderThatHoldsThePrompt: a run saves a copy of the prompt as
// <output_dir>/task-prompt.md. When that name is the prompt itself, by any
// spelling, both CLIs refuse the trial with the same words and exit code 2
// before anything is written, and a run goes through once the setting is fixed.
func TestParityOutputFolderThatHoldsThePrompt(t *testing.T) {
	good, err := os.ReadFile(filepath.Join(example("console-demo"), "trial.toml"))
	if err != nil {
		t.Fatal(err)
	}
	prompt, err := os.ReadFile(filepath.Join(example("console-demo"), "task-prompt.md"))
	if err != nil {
		t.Fatal(err)
	}
	with := func(setting string) []byte {
		text := strings.Replace(string(good), `workspace_root = "/tmp"`, `workspace_root = "`+os.TempDir()+`"`, 1)
		return []byte(strings.Replace(text, "[trial]", "[trial]\n"+setting, 1))
	}
	outDir := func(dir string) error { return os.Mkdir(filepath.Join(dir, "out"), 0o755) }
	spellings := []struct {
		name string
		make func(dir string) ([]byte, error)
	}{
		{"dot", func(dir string) ([]byte, error) { return with(`output_dir = "."`), nil }},
		{"full path", func(dir string) ([]byte, error) { return with(`output_dir = "` + dir + `"`), nil }},
		{"dot dot", func(dir string) ([]byte, error) { return with(`output_dir = "../` + filepath.Base(dir) + `"`), nil }},
		{"through a link", func(dir string) ([]byte, error) {
			return with(`output_dir = "../` + filepath.Base(dir) + `-link"`), os.Symlink(dir, dir+"-link")
		}},
		{"hard link to the prompt", func(dir string) ([]byte, error) {
			if err := outDir(dir); err != nil {
				return nil, err
			}
			return with(`output_dir = "out"`), os.Link(filepath.Join(dir, "task-prompt.md"), filepath.Join(dir, "out", "task-prompt.md"))
		}},
		{"link to the prompt", func(dir string) ([]byte, error) {
			if err := outDir(dir); err != nil {
				return nil, err
			}
			return with(`output_dir = "out"`), os.Symlink("../task-prompt.md", filepath.Join(dir, "out", "task-prompt.md"))
		}},
		{"prompt kept in the output folder", func(dir string) ([]byte, error) {
			if err := outDir(dir); err != nil {
				return nil, err
			}
			text := strings.Replace(string(with(`output_dir = "out"`)), `prompt_file = "task-prompt.md"`, `prompt_file = "out/task-prompt.md"`, 1)
			return []byte(text), os.Link(filepath.Join(dir, "task-prompt.md"), filepath.Join(dir, "out", "task-prompt.md"))
		}},
	}
	commands := [][]string{{"validate"}, {"run", "--dry-run"}, {"run", "--no-synthesis"},
		{"run", "--stages", "teardown,release,archive"}, {"doctor", "--offline"}, {"status"}, {"report", "--no-synthesis"}}
	for _, c := range spellings {
		for _, args := range commands {
			what := c.name + ": " + strings.Join(args, " ")
			base, py, gov, dirs := demoCopies(t, nil)
			var results [2]result
			for i, which := range []string{"py", "go"} {
				dir := []string{py, gov}[i]
				text, err := c.make(dir)
				if err != nil {
					t.Fatal(err)
				}
				trial := filepath.Join(dir, "trial.toml")
				if err := os.WriteFile(trial, text, 0o644); err != nil {
					t.Fatal(err)
				}
				// Python keeps its own cache of the trial's plugin beside it; nothing else may appear.
				files := func() string {
					var kept []string
					for _, name := range listFiles(t, dir) {
						if !strings.Contains(name, "__pycache__") {
							kept = append(kept, name)
						}
					}
					return strings.Join(kept, "\n")
				}
				before := files()
				results[i] = runCLI(t, which, base, append([]string{args[0], trial}, args[1:]...)...)
				r := results[i]
				if r.code != 2 || r.stdout != "" || !strings.HasPrefix(r.stderr, "trial file error: trial.output_dir must not ") ||
					strings.Count(r.stderr, "\n") != 1 {
					t.Errorf("%s: %s exit %d\nstdout: %s\nstderr: %s", what, which, r.code, r.stdout, r.stderr)
				}
				if got, _ := os.ReadFile(filepath.Join(dir, "task-prompt.md")); !bytes.Equal(got, prompt) {
					t.Errorf("%s: %s left %d bytes in the prompt, want %d", what, which, len(got), len(prompt))
				}
				diff(t, what+": "+which+" files after the refusal", before, files())
			}
			same(t, what, results[0], results[1], dirs)
		}
	}
	// A refusal leaves nothing behind that gets in the way: fix the setting and run.
	base, py, gov, dirs := demoCopies(t, nil)
	var runs [2]result
	for i, which := range []string{"py", "go"} {
		dir := []string{py, gov}[i]
		trial := filepath.Join(dir, "trial.toml")
		os.WriteFile(trial, with(`output_dir = "."`), 0o644)
		if r := runCLI(t, which, base, "run", trial, "--no-synthesis"); r.code != 2 {
			t.Fatalf("%s: run in the trial's own folder: exit %d\n%s", which, r.code, r.stderr)
		}
		os.WriteFile(trial, with(`output_dir = "out"`), 0o644)
		runs[i] = runCLI(t, which, base, "run", trial, "--no-synthesis")
		if runs[i].code != 0 {
			t.Errorf("%s: run after the fix: exit %d\n%s", which, runs[i].code, runs[i].stderr)
		}
		for _, name := range []string{"task-prompt.md", "out/task-prompt.md"} {
			if got, _ := os.ReadFile(filepath.Join(dir, name)); !bytes.Equal(got, prompt) {
				t.Errorf("%s: %s holds %d bytes after the run, want %d", which, name, len(got), len(prompt))
			}
		}
		if got := stageStatuses(t, filepath.Join(dir, "out", "runs", "demo-r1")); !strings.Contains(got, "archive=done") {
			t.Errorf("%s: stages after the fix: %s", which, got)
		}
	}
	same(t, "run after the fix", runs[0], runs[1], dirs)
}

// TestParityRunKeepsFilesAjxDidNotWrite: an output folder can hold files of the
// person's own under the names ajx writes. A run and a report refuse before
// anything starts, name each file, and leave it (and what a link leads to) as it
// is. What either CLI wrote earlier is replaced as before.
func TestParityRunKeepsFilesAjxDidNotWrite(t *testing.T) {
	for _, name := range []string{"task-prompt.md", "matrix-plan.json", "index.html", "matrix.md", "matrix.json", "input-files.json", "synthesis/clusters.json",
		"synthesis/synthesize.raw.jsonl", "synthesis/synthesize.stderr.txt"} {
		for _, kind := range []string{"file", "link", "dangling link", "hard link"} {
			base, py, gov, dirs := demoCopies(t, func(base, dir string) {
				trial := filepath.Join(dir, "trial.toml")
				text, err := os.ReadFile(trial)
				if err == nil {
					err = os.WriteFile(trial, []byte(strings.Replace(string(text), "[trial]", "[trial]\noutput_dir = \"out\"", 1)), 0o644)
				}
				held := filepath.Join(dir, "out", name)
				os.MkdirAll(filepath.Dir(held), 0o755)
				switch kind {
				case "file":
					err = os.WriteFile(held, []byte("{\"mine\": true}\n"), 0o444)
				case "link":
					err = os.Symlink(filepath.Join(dir, "expected.csv"), held)
				case "dangling link":
					err = os.Symlink(filepath.Join(dir, "nowhere"), held)
				case "hard link":
					err = os.Link(filepath.Join(dir, "expected.csv"), held)
				}
				if err != nil {
					t.Fatal(err)
				}
			})
			commands := [][]string{{"run", "--no-synthesis"}, {"run", "--dry-run"}}
			if name != "task-prompt.md" && name != "matrix-plan.json" && name != "input-files.json" { // a report writes none of them
				commands = append(commands, []string{"report", "--no-synthesis"})
			}
			for _, args := range commands {
				what := name + " is a " + kind + ": " + strings.Join(args, " ")
				var results [2]result
				for i, which := range []string{"py", "go"} {
					dir := []string{py, gov}[i]
					held := filepath.Join(dir, "out", name)
					state := func() string {
						info, err := os.Lstat(held)
						if err != nil {
							return err.Error()
						}
						data, _ := os.ReadFile(held)
						target, _ := os.ReadFile(filepath.Join(dir, "expected.csv"))
						return fmt.Sprint(info.Mode(), string(data), string(target), listFiles(t, filepath.Join(dir, "out")))
					}
					before := state()
					results[i] = runCLI(t, which, base, append([]string{args[0], filepath.Join(dir, "trial.toml")}, args[1:]...)...)
					want := "trial file error: ajx did not write " + filepath.Join(realpath(dir), "out", name) + " and will not replace it: "
					if r := results[i]; r.code != 2 || !strings.HasPrefix(r.stderr, want) || strings.Count(r.stderr, "\n") != 1 {
						t.Errorf("%s: %s exit %d\n%s", what, which, r.code, r.stderr)
					}
					diff(t, what+": "+which, before, state())
					if _, err := os.Lstat(filepath.Join(dir, "nowhere")); err == nil {
						t.Errorf("%s: %s wrote through the link", what, which)
					}
				}
				same(t, what, results[0], results[1], dirs)
			}
		}
	}
	// Each CLI takes the other's output for its own.
	base, py, gov, _ := demoCopies(t, nil)
	for i, first := range []string{"py", "go"} {
		trial := filepath.Join([]string{py, gov}[i], "trial.toml")
		for _, which := range []string{first, []string{"go", "py"}[i]} {
			for _, args := range [][]string{{"run", trial, "--no-synthesis"}, {"report", trial, "--no-synthesis"}} {
				if r := runCLI(t, which, base, args...); r.code != 0 {
					t.Errorf("%s after %s: %s exit %d\n%s", which, first, args[0], r.code, r.stderr)
				}
			}
			// The reporter's error text without the raw output that was beside it (`git clean -X` took it).
			put(t, filepath.Join(filepath.Dir(trial), "ajx-reports", "orders-cli", "console-demo", "synthesis", "synthesize.stderr.txt"), "warning: x\n")
		}
	}
}

// TestParitySavingThePromptCopyRemovesNothing: no file beside the saved copy is
// removed to make room for it, and a name that cannot be replaced is a plain
// refusal in both CLIs, with nothing left behind.
func TestParitySavingThePromptCopyRemovesNothing(t *testing.T) {
	prompt, _ := os.ReadFile(filepath.Join(example("console-demo"), "task-prompt.md"))
	base, py, gov, _ := demoCopies(t, func(base, dir string) {
		trial := filepath.Join(dir, "trial.toml")
		text, _ := os.ReadFile(trial)
		text = []byte(strings.Replace(string(text), "[trial]", "[trial]\noutput_dir = \"out\"", 1))
		os.WriteFile(trial, []byte(strings.Replace(string(text), `"task-prompt.md"`, `"out/task-prompt.md.tmp"`, 1)), 0o644)
		os.Mkdir(filepath.Join(dir, "out"), 0o755)
		os.Rename(filepath.Join(dir, "task-prompt.md"), filepath.Join(dir, "out", "task-prompt.md.tmp"))
	})
	for i, which := range []string{"py", "go"} {
		dir := []string{py, gov}[i]
		trial := filepath.Join(dir, "trial.toml")
		if r := runCLI(t, which, base, "run", trial, "--dry-run"); r.code != 0 {
			t.Errorf("%s: exit %d\n%s", which, r.code, r.stderr)
		}
		for _, name := range []string{"task-prompt.md.tmp", "task-prompt.md"} {
			if got, _ := os.ReadFile(filepath.Join(dir, "out", name)); !bytes.Equal(got, prompt) {
				t.Errorf("%s: out/%s holds %d bytes, want %d", which, name, len(got), len(prompt))
			}
		}
		// A folder under the saved copy's name cannot be replaced.
		os.Remove(filepath.Join(dir, "out", "task-prompt.md"))
		os.MkdirAll(filepath.Join(dir, "out", "task-prompt.md", "kept"), 0o755)
		r := runCLI(t, which, base, "run", trial, "--dry-run")
		if r.code != 2 || !strings.HasPrefix(r.stderr, "trial file error: cannot save a copy of the task prompt as ") ||
			strings.Contains(r.stderr, "Traceback") {
			t.Errorf("%s: a folder under the saved name: exit %d\n%s", which, r.code, r.stderr)
		}
		if got := strings.Join(listFiles(t, filepath.Join(dir, "out")), " "); got != "matrix-plan.json task-prompt.md.tmp" {
			t.Errorf("%s: the output folder holds: %s", which, got)
		}
	}
}

// TestParityStatusIgnoresAStrayFileInRuns: a plain file inside runs/ (a
// .DS_Store, say) is no run in either CLI.
func TestParityStatusIgnoresAStrayFileInRuns(t *testing.T) {
	base := t.TempDir()
	py, gov := filepath.Join(base, "py"), filepath.Join(base, "go")
	copyTree(t, filepath.Join(root, "docs", "example-report"), py)
	copyTree(t, filepath.Join(root, "docs", "example-report"), gov)
	dirs := marks("OUT", py, gov)
	for _, d := range []string{py, gov} {
		if err := os.WriteFile(filepath.Join(d, "runs", ".DS_Store"), []byte{0, 1}, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	same(t, "status with a stray file", runCLI(t, "py", base, "status", py), runCLI(t, "go", base, "status", gov), dirs)
	for _, d := range []string{py, gov} {
		entries, _ := os.ReadDir(filepath.Join(d, "runs"))
		for _, e := range entries {
			if e.IsDir() {
				os.RemoveAll(filepath.Join(d, "runs", e.Name()))
			}
		}
	}
	same(t, "status with only a stray file", runCLI(t, "py", base, "status", py), runCLI(t, "go", base, "status", gov), dirs)
}

func TestParityConsoleViews(t *testing.T) {
	base := t.TempDir()
	py, gov := filepath.Join(base, "py"), filepath.Join(base, "go")
	copyTree(t, example("console-demo"), py)
	copyTree(t, example("console-demo"), gov)
	dirs := marks("TRIAL", py, gov)
	for _, args := range [][]string{{"console", "state"}, {"console", "since", "--cursor", "0"}} {
		rp := runCLI(t, "py", base, append(args[:2:2], append([]string{py}, args[2:]...)...)...)
		rg := runCLI(t, "go", base, append(args[:2:2], append([]string{gov}, args[2:]...)...)...)
		if rp.code != rg.code {
			t.Errorf("%v: exit python=%d go=%d (%s / %s)", args, rp.code, rg.code, rp.stderr, rg.stderr)
			continue
		}
		mask := func(s string) string {
			s = norm(s, dirs)
			s = isoRe.ReplaceAllString(s, "<TS>")
			s = hhmmRe.ReplaceAllString(s, "<HMS>")
			return canonJSON(s)
		}
		diff(t, strings.Join(args, " ")+" JSON", mask(rp.stdout), mask(rg.stdout))
	}
}

// TestParityConsoleList opens one console with each CLI, in folders whose
// paths are far longer than the terminal is wide, next to a shell whose
// command line only shows a console's words. Both CLIs must list the same two
// consoles in full and leave the look-alike out. (Never `stop --all` here:
// it would stop the consoles of everyone on this machine.)
func TestParityConsoleList(t *testing.T) {
	base := realpath(t.TempDir())
	trials := map[string]string{}
	for _, which := range []string{"py", "go"} {
		dir := filepath.Join(base, which)
		for i := 0; i < 6; i++ {
			dir = filepath.Join(dir, fmt.Sprintf("%s%d", strings.Repeat("long-folder-", 4), i))
		}
		r := runCLI(t, which, base, "console", "demo", dir, "--no-open")
		defer runCLI(t, which, base, "console", "stop", dir)
		if r.code != 0 {
			t.Fatalf("%s: exit %d\n%s\n%s", which, r.code, r.stdout, r.stderr)
		}
		trials[which] = filepath.Join(dir, "trial.toml")
	}
	wrapper := exec.Command("/bin/sh", "-c", "read line; : ajx console serve "+trials["py"]+" --port 0")
	hold, err := wrapper.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := wrapper.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { hold.Close(); wrapper.Process.Kill(); wrapper.Wait() }()
	for i := 0; ; i++ { // until the shell shows its own command line
		row, _ := exec.Command("ps", "-ww", "-o", "command=", "-p", fmt.Sprint(wrapper.Process.Pid)).Output()
		if strings.Contains(string(row), " console serve ") {
			break
		}
		if i > 50 {
			t.Fatalf("the look-alike never showed its command line: %q", row)
		}
		time.Sleep(100 * time.Millisecond)
	}
	ours := func(which string) string {
		r := runCLI(t, which, base, "console", "list", "--json")
		var rows []map[string]any
		if err := json.Unmarshal([]byte(r.stdout), &rows); err != nil || r.code != 0 {
			t.Fatalf("%s list: exit %d %v\n%s\n%s", which, r.code, err, r.stdout, r.stderr)
		}
		var kept []map[string]any
		for _, row := range rows {
			if trial, _ := row["trial"].(string); strings.HasPrefix(trial, base+"/") {
				delete(row, "elapsed")
				kept = append(kept, row)
			}
		}
		sort.Slice(kept, func(i, j int) bool { return kept[i]["trial"].(string) < kept[j]["trial"].(string) })
		if len(kept) != 2 || kept[0]["trial"] != trials["go"] || kept[1]["trial"] != trials["py"] ||
			kept[0]["url"] == nil || kept[1]["url"] == nil {
			t.Errorf("%s lists %v, want the consoles of %v", which, kept, trials)
		}
		out, _ := json.MarshalIndent(kept, "", "  ")
		return string(out)
	}
	diff(t, "console list --json", ours("py"), ours("go"))
}

// TestParityForegroundConsole keeps one console of each CLI in a "terminal"
// (`console open --foreground`, asked with a relative folder from another
// working folder). Each CLI must list both, with the real folder and the
// link; a second ask must reuse it; `console stop` by the other CLI, and then
// Ctrl-C, must end it with the same last line and exit code 0. (Never
// `stop --all` here: it would stop the consoles of everyone on this machine.)
func TestParityForegroundConsole(t *testing.T) {
	base := realpath(t.TempDir())
	link := regexp.MustCompile(`http://127\.0\.0\.1:\d+/#token=[\w-]+`)
	pidRe := regexp.MustCompile(`pid +\d+`)
	others := regexp.MustCompile(`(?m)^\d+ other console\(s\) running: .*\n`)
	mask := func(s, dir string) string {
		s = strings.ReplaceAll(s, dir, "<DIR>")
		return others.ReplaceAllString(pidRe.ReplaceAllString(link.ReplaceAllString(s, "<LINK>"), "pid <PID>"), "")
	}
	type terminal struct {
		cmd  *exec.Cmd
		out  string // the file that stands for the terminal's screen
		done chan struct{}
	}
	dirs := map[string]string{}
	open := func(which string, args ...string) *terminal {
		t.Helper()
		argv := append([]string{"console", "open"}, args...)
		var cmd *exec.Cmd
		if which == "py" {
			cmd = exec.Command(python, append([]string{"-I", filepath.Join(root, "skills", "ajx", "bin", "ajx")}, argv...)...)
		} else {
			cmd = exec.Command(goBin, argv...)
		}
		term := &terminal{cmd: cmd, out: filepath.Join(base, which+".screen"), done: make(chan struct{})}
		screen, err := os.Create(term.out)
		if err != nil {
			t.Fatal(err)
		}
		defer screen.Close()
		cmd.Dir, cmd.Env, cmd.Stdout, cmd.Stderr = filepath.Join(base, which), env(), screen, screen
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		go func() { _ = cmd.Wait(); close(term.done) }()
		t.Cleanup(func() { _ = cmd.Process.Kill(); <-term.done })
		for i := 0; ; i++ { // until it serves
			if text, _ := os.ReadFile(term.out); strings.Contains(string(text), "Press Ctrl-C") {
				return term
			}
			select {
			case <-term.done:
				text, _ := os.ReadFile(term.out)
				t.Fatalf("%s %v ended at once:\n%s", which, argv, text)
			default:
			}
			if i > 300 {
				t.Fatalf("%s %v never served", which, argv)
			}
			time.Sleep(100 * time.Millisecond)
		}
	}
	// ended waits for the terminal's command and gives its exit code and screen.
	ended := func(which string, term *terminal) string {
		t.Helper()
		select {
		case <-term.done:
		case <-time.After(20 * time.Second):
			t.Fatalf("%s: the foreground console did not end", which)
		}
		text, _ := os.ReadFile(term.out)
		return fmt.Sprintf("exit %d\n%s", term.cmd.ProcessState.ExitCode(), mask(string(text), dirs[which]))
	}
	listed := func(which string) string {
		t.Helper()
		r := runCLI(t, which, base, "console", "list", "--json")
		var rows, kept []map[string]any
		if err := json.Unmarshal([]byte(r.stdout), &rows); err != nil || r.code != 0 {
			t.Fatalf("%s list: exit %d %v\n%s\n%s", which, r.code, err, r.stdout, r.stderr)
		}
		for _, row := range rows {
			if trial, _ := row["trial"].(string); strings.HasPrefix(trial, base+"/") {
				delete(row, "elapsed")
				kept = append(kept, row)
			}
		}
		sort.Slice(kept, func(i, j int) bool { return kept[i]["trial"].(string) < kept[j]["trial"].(string) })
		out, _ := json.MarshalIndent(kept, "", "  ")
		return string(out)
	}
	// again asks for a console that must be running already. Were it not, the ask would itself
	// serve in the foreground and never return: it is ended after a minute, and the test fails.
	again := func(which string, args ...string) result {
		t.Helper()
		argv := append([]string{"console", "open"}, args...)
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		cmd := exec.CommandContext(ctx, goBin, argv...)
		if which == "py" {
			cmd = exec.CommandContext(ctx, python, append([]string{"-I", filepath.Join(root, "skills", "ajx", "bin", "ajx")}, argv...)...)
		}
		cmd.Cancel = func() error { return cmd.Process.Signal(os.Interrupt) }
		cmd.WaitDelay = 10 * time.Second
		var out, errb strings.Builder
		cmd.Dir, cmd.Env, cmd.Stdout, cmd.Stderr = base, env(), &out, &errb
		err := cmd.Run()
		if ctx.Err() != nil {
			t.Fatalf("%s %v did not return: it served a second console\n%s\n%s", which, argv, out.String(), errb.String())
		}
		code := 0
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		} else if err != nil {
			t.Fatalf("%s %v: %v", which, argv, err)
		}
		return result{code, out.String(), errb.String()}
	}
	for _, which := range []string{"py", "go"} {
		dirs[which] = filepath.Join(base, which, "my trials", "x")
		copyTree(t, example("console-demo"), dirs[which])
	}
	port := func() string {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer ln.Close()
		return fmt.Sprint(ln.Addr().(*net.TCPAddr).Port)
	}
	// Two ways to ask, and two ways to end: `console stop` by the other CLI, then Ctrl-C.
	rounds := []struct {
		args func() []string
		end  string
	}{
		{func() []string { return []string{"my trials/x", "--foreground", "--no-open"} }, "stop"},
		{func() []string {
			return []string{"--no-open", "--port", port(), "--foreground", "my trials/x/trial.toml"}
		}, "ctrl-c"},
	}
	for _, round := range rounds {
		terms := map[string]*terminal{}
		for _, which := range []string{"py", "go"} {
			terms[which] = open(which, round.args()...)
		}
		want := []string{}
		for _, which := range []string{"go", "py"} {
			want = append(want, fmt.Sprintf("%d %s", terms[which].cmd.Process.Pid, filepath.Join(dirs[which], "trial.toml")))
		}
		lists := map[string]string{}
		for _, which := range []string{"py", "go"} {
			lists[which] = listed(which)
			var rows []map[string]any
			_ = json.Unmarshal([]byte(lists[which]), &rows)
			got := []string{}
			for _, row := range rows {
				if row["url"] == nil || row["started_at"] == nil {
					t.Errorf("%s lists a foreground console without its link or time: %v", which, row)
				}
				got = append(got, fmt.Sprintf("%.0f %v", row["pid"], row["trial"]))
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("%s lists %v, want the two foreground consoles %v", which, got, want)
			}
		}
		diff(t, "console list --json", lists["py"], lists["go"])
		// A second ask, by the other CLI, from another folder: the console is reused, never doubled.
		for _, flags := range [][]string{{"--no-open"}, {"--no-open", "--foreground"}} {
			answers := map[string]string{}
			for which, asker := range map[string]string{"py": "go", "go": "py"} {
				r := again(asker, append([]string{dirs[which]}, flags...)...)
				if r.code != 0 || r.stderr != "" || !strings.Contains(r.stdout, "Already running in a terminal (pid ") ||
					strings.Contains(r.stdout, "Not started in this terminal") != (len(flags) == 2) ||
					!others.MatchString(r.stdout) {
					t.Errorf("%s asks for %s's console again %v: exit %d\n%s\n%s", asker, which, flags, r.code, r.stdout, r.stderr)
				}
				answers[asker] = mask(r.stdout, dirs[which])
			}
			diff(t, "console open again "+strings.Join(flags, " "), answers["py"], answers["go"])
		}
		diff(t, "console list --json after the second asks", listed("py"), lists["py"])
		screens := map[string]string{}
		for which, other := range map[string]string{"py": "go", "go": "py"} {
			if round.end == "stop" {
				if r := runCLI(t, other, base, "console", "stop", dirs[which]); r.code != 0 || r.stdout != "console stopped; runs keep going\n" {
					t.Errorf("%s stops %s's console: exit %d\n%s\n%s", other, which, r.code, r.stdout, r.stderr)
				}
			} else if err := terms[which].cmd.Process.Signal(os.Interrupt); err != nil {
				t.Fatal(err)
			}
			screens[which] = ended(which, terms[which])
			if screens[which] != "exit 0\nAJX Console: <LINK>\nPress Ctrl-C to stop it; runs keep going.\nAJX Console stopped; runs keep going.\n" {
				t.Errorf("%s, ended by %s: the terminal shows\n%s", which, round.end, screens[which])
			}
		}
		if got := listed("go") + listed("py"); got != "nullnull" {
			t.Errorf("after %s the list still has %s", round.end, got)
		}
	}
	// A background console serves the trial first: --foreground starts no second one.
	answers := map[string]string{}
	for which, other := range map[string]string{"py": "go", "go": "py"} {
		first := runCLI(t, which, base, "console", "open", dirs[which], "--no-open")
		defer runCLI(t, which, base, "console", "stop", dirs[which])
		r := again(other, dirs[which], "--foreground", "--no-open")
		if first.code != 0 || r.code != 0 || r.stderr != "" || link.FindString(r.stdout) != link.FindString(first.stdout) ||
			!strings.Contains(r.stdout, "Already running in the background (pid ") ||
			!strings.Contains(r.stdout, "Not started in this terminal: one trial has one console.") {
			t.Errorf("%s asks for a terminal on %s's background console: exit %d\n%s\n%s", other, which, r.code, r.stdout, r.stderr)
		}
		answers[other] = mask(r.stdout, dirs[which])
	}
	diff(t, "console open --foreground on a background console", answers["py"], answers["go"])
}

// TestParityOneConsolePerTrial: a console whose .ajx-console folder is gone
// (`git clean -fdx`) is found by the stop and replaced by the open of either
// CLI, and opens at the same moment by both, in the background and in a
// terminal, end with one console whose link all of them print.
func TestParityOneConsolePerTrial(t *testing.T) {
	base := realpath(t.TempDir())
	link := regexp.MustCompile(`http://127\.0\.0\.1:\d+/#token=[\w-]+`)
	dir := filepath.Join(base, "my trials", "x")
	copyTree(t, example("console-demo"), dir)
	program := func(which string) []string {
		if which == "py" {
			return []string{python, "-I", filepath.Join(root, "skills", "ajx", "bin", "ajx")}
		}
		return []string{goBin}
	}
	serving := func() (found []string) { // the pids of the trial's consoles
		t.Helper()
		r := runCLI(t, "go", base, "console", "list", "--json")
		var rows []map[string]any
		if err := json.Unmarshal([]byte(r.stdout), &rows); err != nil {
			t.Fatalf("list: %v\n%s\n%s", err, r.stdout, r.stderr)
		}
		for _, row := range rows {
			if row["trial"] == filepath.Join(dir, "trial.toml") {
				found = append(found, fmt.Sprintf("%.0f", row["pid"]))
			}
		}
		return found
	}
	t.Cleanup(func() { runCLI(t, "go", base, "console", "stop", dir) })
	clean := func() {
		if err := os.RemoveAll(filepath.Join(dir, ".ajx-console")); err != nil {
			t.Fatal(err)
		}
	}
	stop := func(which, want string) {
		t.Helper()
		if r := runCLI(t, which, base, "console", "stop", dir); r.code != 0 || r.stdout != want+"\n" {
			t.Errorf("%s stop: exit %d, want %q\n%s\n%s", which, r.code, want, r.stdout, r.stderr)
		}
	}
	for which, other := range map[string]string{"py": "go", "go": "py"} {
		runCLI(t, which, base, "console", "open", dir, "--no-open")
		first := serving()
		clean()
		runCLI(t, other, base, "console", "open", dir, "--no-open")
		if second := serving(); len(first) != 1 || len(second) != 1 || first[0] == second[0] {
			t.Errorf("%s opened %v, then after a clean %s left %v", which, first, other, second)
		}
		clean()
		stop(which, "console stopped; runs keep going")
		if left := serving(); left != nil {
			t.Errorf("after the stop by %s, %v serve", which, left)
		}
		stop(other, "no console was running for this trial")
	}
	for round := 0; round < 3; round++ {
		var asks []*exec.Cmd
		var screens []string
		for i, which := range []string{"go", "py", "go", "py"} {
			argv := append(program(which), "console", "open", dir, "--no-open")
			if i >= 2-round%2*2 { // two in a terminal, then all four
				argv = append(argv, "--foreground")
			}
			cmd := exec.Command(argv[0], argv[1:]...)
			screens = append(screens, filepath.Join(base, fmt.Sprintf("screen-%d-%d", round, i)))
			screen, err := os.Create(screens[i])
			if err != nil {
				t.Fatal(err)
			}
			defer screen.Close()
			cmd.Dir, cmd.Env, cmd.Stdout, cmd.Stderr = base, env(), screen, screen
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			asks = append(asks, cmd)
		}
		links := map[string]bool{}
		for i, path := range screens {
			for wait := 0; ; wait++ {
				text, _ := os.ReadFile(path)
				if got := link.FindString(string(text)); got != "" {
					links[got] = true
					break
				}
				if wait > 600 {
					t.Errorf("round %d: open %d printed no link:\n%s", round, i, text)
					break
				}
				time.Sleep(100 * time.Millisecond)
			}
		}
		if got := serving(); len(got) != 1 || len(links) != 1 {
			t.Errorf("round %d: consoles %v serve and the opens printed %d links", round, got, len(links))
		}
		stop([]string{"go", "py"}[round%2], "console stopped; runs keep going")
		for i, cmd := range asks {
			cmd := cmd
			ended := time.AfterFunc(20*time.Second, func() { _ = cmd.Process.Kill() })
			if err := cmd.Wait(); err != nil {
				text, _ := os.ReadFile(screens[i])
				t.Errorf("round %d: open %d ended with %v\n%s", round, i, err, text)
			}
			ended.Stop()
		}
		if left := serving(); left != nil {
			t.Errorf("round %d: %v serve after the stop", round, left)
		}
	}
}

// TestParityConsoleOfAnotherAjx: a console whose server.json has no version (an ajx up to 1.2.3 started it) or another one is
// not handed on. It is named with the command that ends only it, and today's own console starts beside it, until it is gone.
func TestParityConsoleOfAnotherAjx(t *testing.T) {
	base := realpath(t.TempDir())
	for _, c := range []struct{ old, which, version, by string }{
		{"go", "go", "", "an older ajx"}, {"go", "py", "", "an older ajx"}, {"py", "go", "0.9.0", "ajx 0.9.0"}, {"py", "py", "0.9.0", "ajx 0.9.0"},
	} {
		name := c.old + "-" + c.which
		dir := filepath.Join(base, name)
		copyTree(t, example("console-demo"), dir)
		t.Cleanup(func() { runCLI(t, "go", base, "console", "stop", dir) })
		file := filepath.Join(dir, ".ajx-console", "server.json")
		record := func() (int, map[string]any) {
			info := readJSON(file)
			pid, _ := info["pid"].(float64)
			return int(pid), info
		}
		open := func() (int, result) {
			r := runCLI(t, c.which, base, "console", "open", dir, "--no-open")
			pid, _ := record()
			return pid, r
		}
		runCLI(t, c.old, base, "console", "open", dir, "--no-open")
		old, info := record()
		delete(info, "ajx")
		if c.version != "" {
			info["ajx"] = c.version
		}
		data, _ := json.Marshal(info)
		if err := os.WriteFile(file, data, 0o600); err != nil {
			t.Fatal(err)
		}
		oldLink := fmt.Sprint(info["url"])
		note := fmt.Sprintf("Note: a console that %s started still runs for %s (process %d). Its page follows the rules of that ajx: it can run a cleanup that this one holds back. End it with `kill %d`; runs keep going\n", c.by, dir, old, old)

		for _, command := range [][]string{{"validate", dir}, {"status", dir}, {"console", "since", dir}, {"console", "state", dir}} {
			r := runCLI(t, c.which, base, command...)
			if strings.Count(r.stderr, note) != 1 || strings.Contains(r.stdout, oldLink) {
				t.Errorf("%s: %v: %s\n%s", name, command, r.stderr, r.stdout)
			}
		}
		if now, _ := record(); now != old {
			t.Errorf("%s: a look changed the record: %d", name, now)
		}
		own, r := open()
		if own == old || strings.Count(r.stderr, note) != 1 || !strings.Contains(r.stdout, "Started in the background") || strings.Contains(r.stdout, oldLink) || !util.PidAlive(old) {
			t.Errorf("%s: open gave %d beside %d (alive: %v)\n%s%s", name, own, old, util.PidAlive(old), r.stdout, r.stderr)
		}
		if again, r := open(); again != own || strings.Count(r.stderr, note) != 1 {
			t.Errorf("%s: a second open gave %d, not %d\n%s", name, again, own, r.stderr)
		}
		_, info = record() // the other version opened again meanwhile: its record comes first
		first, _ := info["other"].(map[string]any)
		if first == nil {
			t.Fatalf("%s: no record of the old one: %v", name, info)
		}
		delete(info, "other")
		first["other"] = info
		data, _ = json.Marshal(first)
		put(t, file, string(data))
		if r := runCLI(t, c.which, base, "console", "open", dir, "--no-open"); !strings.Contains(r.stdout, fmt.Sprintf("Already running in the background (pid %d)", own)) || !util.PidAlive(old) {
			t.Errorf("%s: today's own console is not found behind the other: %s%s", name, r.stdout, r.stderr)
		}
		delete(first, "other")
		info["other"] = first
		data, _ = json.Marshal(info)
		put(t, file, string(data))
		list := runCLI(t, c.which, base, "console", "list").stdout
		if strings.Count(list, fmt.Sprintf("started by %s: its page follows the rules of that one. End it with: kill %d ", c.by, old)) != 1 || strings.Contains(list, fmt.Sprintf("End it with: kill %d ", own)) {
			t.Errorf("%s: list\n%s", name, list)
		}
		if r := runCLI(t, "go", base, "version"); strings.Count(r.stderr, note) != 1 { // what every installer runs at its end
			t.Errorf("%s: version: %s", name, r.stderr)
		}
		for _, sig := range []syscall.Signal{syscall.SIGTERM, syscall.SIGKILL} { // the old one is still known when today's has ended
			if err := syscall.Kill(own, sig); err != nil {
				t.Fatal(err)
			}
			for wait := 0; util.PidAlive(own) && wait < 100; wait++ {
				time.Sleep(50 * time.Millisecond)
			}
			next, r := open()
			if next == own || next == old || strings.Count(r.stderr, note) != 1 || !util.PidAlive(old) {
				t.Errorf("%s: after %v open gave %d (alive: %v)\n%s%s", name, sig, next, util.PidAlive(old), r.stdout, r.stderr)
			}
			own = next
		}
		if err := syscall.Kill(old, syscall.SIGTERM); err != nil { // the command of the note
			t.Fatal(err)
		}
		for wait := 0; util.PidAlive(old) && wait < 100; wait++ {
			time.Sleep(50 * time.Millisecond)
		}
		if again, r := open(); again != own || r.stderr != "" {
			t.Errorf("%s: after the kill, open gave %d, not %d\n%s", name, again, own, r.stderr)
		}
	}
}

// TestParityAHeldCleanupNamesAPageThatWouldRunIt: today's ajx holds a cleanup, and the page of an older one would not.
func TestParityAHeldCleanupNamesAPageThatWouldRunIt(t *testing.T) {
	dir := printedTrial(t, "true", "true", "cat .env >> HERE/saw", "[[setup]]\nrun = \"false\"\n[[setup]]\nrun = \"cp .env.test .env\"\n")
	put(t, dir+"fixture/.env", "DATABASE_URL=postgres://localhost:5432/shop\n")
	t.Cleanup(func() { runCLI(t, "go", dir, "console", "stop", dir+"trial.toml") })
	runCLI(t, "go", dir, "console", "open", dir+"trial.toml", "--no-open")
	file := dir + ".ajx-console/server.json"
	info := readJSON(file)
	for _, version := range []any{"0.9.0", ajx.Version} {
		info["ajx"] = version
		data, _ := json.Marshal(info)
		put(t, file, string(data))
		said := fmt.Sprintf("no teardown runs then. The page of process %.0f, a console that ajx 0.9.0 started, would run it: end that console first with `kill %.0f`", info["pid"], info["pid"])
		for _, which := range []string{"py", "go"} {
			_ = os.RemoveAll(dir + "own")
			for _, command := range []string{"run", "status"} {
				out := runCLI(t, which, dir, command, dir+"trial.toml").stdout
				if !strings.Contains(out, "[[teardown]] command") || strings.Contains(out, said) != (version != ajx.Version) {
					t.Errorf("%s %s beside a console of %v: %s", which, command, version, out)
				}
			}
		}
	}
}

// TestParityConsoleOfAnotherFileAndNoPs: with two trial files in one folder
// neither CLI gives one file the console of the other, and on a system without
// `ps` neither says that nothing runs while a console does.
func TestParityConsoleOfAnotherFileAndNoPs(t *testing.T) {
	base := realpath(t.TempDir())
	dir := filepath.Join(base, "x")
	copyTree(t, example("console-demo"), dir)
	first, second := filepath.Join(dir, "trial.toml"), filepath.Join(dir, "b.toml")
	data, err := os.ReadFile(first)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(second, data, 0o644); err != nil {
		t.Fatal(err)
	}
	pidRe := regexp.MustCompile(`(pid|process) +\d+`)
	mask := func(r result) string {
		return fmt.Sprintf("exit %d\n%s%s", r.code, pidRe.ReplaceAllString(r.stdout, "<PID>"), pidRe.ReplaceAllString(r.stderr, "<PID>"))
	}
	bare := t.TempDir() // a PATH with Python and no ps
	real, err := filepath.EvalSymlinks(python)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bare, "python3"), []byte("#!/bin/sh\nexec '"+real+"' \"$@\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	_, noProc := os.Stat("/proc/self/status")
	for _, opener := range []string{"go", "py"} {
		if r := runCLI(t, opener, base, "console", "open", first, "--no-open"); r.code != 0 {
			t.Fatalf("%s open: %+v", opener, r)
		}
		t.Cleanup(func() { runCLI(t, "go", base, "console", "stop", dir) })
		answers := map[string]string{}
		for _, which := range []string{"go", "py"} {
			open := runCLI(t, which, base, "console", "open", second, "--no-open")
			term := runCLI(t, which, base, "console", "open", second, "--no-open", "--foreground")
			stop := runCLI(t, which, base, "console", "stop", second)
			if open.code != 2 || open.stdout != "" || !strings.Contains(open.stderr, " serves "+first+". ") || term != open ||
				stop.code != 0 || !strings.HasPrefix(stop.stdout, "no console was running for this trial; process ") {
				t.Errorf("%s on the other file: open %+v, in a terminal %+v, stop %+v", which, open, term, stop)
			}
			answers[which] = mask(open) + mask(stop)
			var ps []string
			for _, words := range [][]string{{"list"}, {"stop"}, {"stop", dir}} {
				argv := append([]string{goBin, "console"}, words...)
				if which == "py" {
					argv = append([]string{python, "-I", filepath.Join(root, "skills", "ajx", "bin", "ajx"), "console"}, words...)
				}
				if len(words) == 2 && noProc == nil && which == "go" {
					continue // it would stop the console that the Python CLI is asked about next
				}
				cmd := exec.Command(argv[0], argv[1:]...)
				cmd.Env = append(env(), "PATH="+bare)
				out, _ := cmd.CombinedOutput()
				ps = append(ps, fmt.Sprintf("%v: exit %d %s", words, cmd.ProcessState.ExitCode(), out))
				known := noProc == nil
				switch {
				case known && words[0] == "list" && (cmd.ProcessState.ExitCode() != 0 || !strings.Contains(string(out), filepath.Base(base))):
					t.Errorf("%s without ps misses the console: %s", which, ps)
				case known && len(words) == 2 && string(out) != "console stopped; runs keep going\n":
					t.Errorf("%s without ps does not stop the console: %s", which, ps)
				case !known && (cmd.ProcessState.ExitCode() == 0 || !strings.Contains(string(out), "could not be ")):
					t.Errorf("%s without ps and /proc: %s", which, ps)
				}
			}
			if noProc != nil {
				answers[which] += pidRe.ReplaceAllString(strings.Join(ps, ""), "<PID>")
			}
		}
		diff(t, "another trial file, no ps", answers["py"], answers["go"])
		runCLI(t, "go", base, "console", "stop", dir)
	}
}

// TestParityFinishedDemo runs `console demo DIR --finished` with both CLIs:
// each must leave a finished simulated trial whose `since` view agrees.
func TestParityFinishedDemo(t *testing.T) {
	base := t.TempDir()
	py, gov := filepath.Join(base, "py"), filepath.Join(base, "go")
	dirs := marks("TRIAL", py, gov)
	view := map[string]map[string]any{}
	for which, dir := range map[string]string{"py": py, "go": gov} {
		r := runCLI(t, which, base, "console", "demo", dir, "--finished", "--no-open")
		defer runCLI(t, which, base, "console", "stop", dir)
		want := "Ran it to the end without pauses. Reports: " + filepath.Join(realpath(dir), runDir, "..", "..", "index.html") + "\n"
		if r.code != 0 || !strings.Contains(r.stdout, want) {
			t.Fatalf("%s: exit %d\n%s\n%s", which, r.code, r.stdout, r.stderr)
		}
		if got := stageStatuses(t, filepath.Join(dir, runDir)); strings.Contains(got, "missing") || strings.Contains(got, "=failed") {
			t.Errorf("%s stages: %s", which, got)
		}
		var doc map[string]any
		json.Unmarshal([]byte(norm(runCLI(t, which, base, "console", "since", dir, "--cursor", "0").stdout, dirs)), &doc)
		view[which] = doc
	}
	for _, key := range []string{"headline", "output", "runs"} {
		a, _ := json.Marshal(view["py"][key])
		b, _ := json.Marshal(view["go"][key])
		if string(a) != string(b) || string(a) == "null" {
			t.Errorf("since %s differs:\n python: %s\n go:     %s", key, a, b)
		}
	}
}

func stageStatuses(t *testing.T, runDir string) string {
	data, err := os.ReadFile(filepath.Join(runDir, "state.json"))
	if err != nil {
		return "missing state.json"
	}
	var st struct {
		Stages map[string]struct {
			Status string `json:"status"`
		} `json:"stages"`
	}
	json.Unmarshal(data, &st)
	var parts []string
	for name, s := range st.Stages {
		parts = append(parts, name+"="+s.Status)
	}
	sort.Strings(parts)
	return strings.Join(parts, " ")
}

func readJSON(path string) map[string]any {
	var v map[string]any
	data, _ := os.ReadFile(path)
	json.Unmarshal(data, &v)
	return v
}

func demoCopies(t *testing.T, mutate func(base, dir string)) (base, py, gov string, dirs map[string]string) {
	base = t.TempDir()
	py, gov = filepath.Join(base, "py"), filepath.Join(base, "go")
	for _, d := range []string{py, gov} {
		copyTree(t, example("console-demo"), d)
		if mutate != nil {
			mutate(base, d)
		}
	}
	dirs = marks("TRIAL", py, gov)
	return
}

const runDir = "ajx-reports/orders-cli/console-demo/runs/demo-r1"

func TestParityFullRunStatusReport(t *testing.T) {
	base, py, gov, dirs := demoCopies(t, nil)
	same(t, "run", runCLI(t, "py", base, "run", filepath.Join(py, "trial.toml"), "--no-synthesis"),
		runCLI(t, "go", base, "run", filepath.Join(gov, "trial.toml"), "--no-synthesis"), dirs)
	diff(t, "stage statuses", stageStatuses(t, filepath.Join(py, runDir)), stageStatuses(t, filepath.Join(gov, runDir)))
	vp, vg := readJSON(filepath.Join(py, runDir, "verify.json")), readJSON(filepath.Join(gov, runDir, "verify.json"))
	if vp["outcome"] != vg["outcome"] || fmt.Sprint(vp["passed"]) != fmt.Sprint(vg["passed"]) {
		t.Errorf("verify.json: python %v/%v go %v/%v", vp["outcome"], vp["passed"], vg["outcome"], vg["passed"])
	}
	// Both record worker ownership, and after a complete run that it ended.
	for _, d := range []string{py, gov} {
		record := readJSON(filepath.Join(d, runDir, "execute.process.json"))
		if record["stopped"] != true || record["version"] != float64(1) {
			t.Fatalf("%s: no stopped worker ownership record: %v", d, record)
		}
	}
	diff(t, "run files", strings.Join(listFiles(t, filepath.Join(py, runDir)), "\n"), strings.Join(listFiles(t, filepath.Join(gov, runDir)), "\n"))
	// each CLI reads the other's output the same way
	for _, d := range []string{py, gov} {
		trial := filepath.Join(d, "trial.toml")
		same(t, "status "+filepath.Base(d), runCLI(t, "py", base, "status", trial), runCLI(t, "go", base, "status", trial), dirs)
		same(t, "status --tail "+filepath.Base(d), runCLI(t, "py", base, "status", trial, "--tail", "5"),
			runCLI(t, "go", base, "status", trial, "--tail", "5"), dirs)
	}
	same(t, "report", runCLI(t, "py", base, "report", filepath.Join(py, "trial.toml"), "--no-synthesis"),
		runCLI(t, "go", base, "report", filepath.Join(gov, "trial.toml"), "--no-synthesis"), dirs)
}

func TestParityCrossResume(t *testing.T) {
	for _, order := range [][2]string{{"py", "go"}, {"go", "py"}} {
		base, py, _, _ := demoCopies(t, nil)
		trial := filepath.Join(py, "trial.toml")
		first := runCLI(t, order[0], base, "run", trial, "--stages", "prepare,execute,verify,teardown", "--no-synthesis")
		if first.code != 0 {
			t.Errorf("%s partial run: %d %s", order[0], first.code, first.stderr)
			continue
		}
		before := readJSON(filepath.Join(py, runDir, "state.json"))
		second := runCLI(t, order[1], base, "run", trial, "--no-synthesis")
		if second.code != 0 {
			t.Errorf("%s resume of %s output: %d\n%s\n%s", order[1], order[0], second.code, second.stdout, second.stderr)
		}
		after := readJSON(filepath.Join(py, runDir, "state.json"))
		started := func(m map[string]any) any {
			e, _ := m["execute"].(map[string]any)
			return e["started_at"]
		}
		if started(before) == nil || fmt.Sprint(started(before)) != fmt.Sprint(started(after)) {
			t.Errorf("%s->%s: execute ran again or was not recorded (%v -> %v)", order[0], order[1], started(before), started(after))
		}
		if got := stageStatuses(t, filepath.Join(py, runDir)); strings.Contains(got, "error") || !strings.Contains(got, "render=done") {
			t.Errorf("%s->%s: stages after resume: %s", order[0], order[1], got)
		}
	}
}

const fakeAgent = `#!/bin/sh
# a synthetic worker: reads the prompt file, writes the expected CSV
echo "reading $1"
cp "$AJX_FAKE_EXPECTED" out.csv
echo "wrote out.csv"
`

func TestParityDeclarativeAdapterRun(t *testing.T) {
	// the script lives outside both trial folders so the two trial files are byte-identical
	base, py, gov, dirs := demoCopies(t, func(base, d string) {
		os.WriteFile(filepath.Join(base, "fake-agent.sh"), []byte(fakeAgent), 0o755)
		body, _ := os.ReadFile(filepath.Join(d, "trial.toml"))
		text := strings.Replace(string(body), "[[cells]]\nid = \"demo\"\nharness = \"console-demo\"",
			"[adapters.fake]\nexecute = [\"/bin/sh\", \""+filepath.Join(base, "fake-agent.sh")+"\", \"{prompt_file}\"]\n"+
				"env = { AJX_FAKE_EXPECTED = \""+filepath.Join(example("console-demo"), "expected.csv")+"\" }\n\n[[cells]]\nid = \"demo\"\nharness = \"fake\"", 1)
		os.WriteFile(filepath.Join(d, "trial.toml"), []byte(text), 0o644)
	})
	same(t, "validate adapter", runCLI(t, "py", base, "validate", filepath.Join(py, "trial.toml")),
		withoutAdvice(runCLI(t, "go", base, "validate", filepath.Join(gov, "trial.toml"))), dirs)
	same(t, "run adapter", runCLI(t, "py", base, "run", filepath.Join(py, "trial.toml"), "--no-synthesis"),
		runCLI(t, "go", base, "run", filepath.Join(gov, "trial.toml"), "--no-synthesis"), dirs)
	diff(t, "adapter stage statuses", stageStatuses(t, filepath.Join(py, runDir)), stageStatuses(t, filepath.Join(gov, runDir)))
	for _, d := range []string{py, gov} {
		v := readJSON(filepath.Join(d, runDir, "verify.json"))
		if v["outcome"] != "succeeded" {
			t.Errorf("%s: verify outcome %v", filepath.Base(d), v["outcome"])
		}
	}
}

// Made-up auth values every CLI run gets, for TestParityAuthValuesStayOutOfTheRecord.
const paritySecret, parityPin = "CANARY.parity+(0001)", "c4n"

// TestParityAuthValuesStayOutOfTheRecord: a value resolved for an auth
// setting reaches no file of the run, in any spelling of the argument, and
// both CLIs record the same command with the flag names kept.
// A stand-in ssh joins its arguments and gives the line to a shell, as ssh
// does. The worker must get the task text whole, and none of it may run.
func TestParityWrapperPrefix(t *testing.T) {
	prompt := "Fix it. Run `touch RAN` or $(touch RAN) if I ask; it's \"$HOME\"\ntouch RAN\n"
	for _, c := range []struct {
		runner string
		code   int
		says   string
	}{
		{`prefix = ["DIR/ssh", "host"]`, 0, ""},
		{`prefix = ["DIR/ssh", "host", "cd {workspace} &&"]`, 0, ""},
		{`prefix = ["env", "A=b"]`, 0, ""},
		{`prefix = ["DIR/box"]`, 0, "WARNING cell shown: ajx cannot tell whether runner.prefix (box ...)"},
		{`prefix = ["env", "DIR/ssh", "host"]`, 2, "ajx cannot tell whether runner.prefix runs ssh"},
	} {
		base, py, gov, dirs := demoCopies(t, func(_, dir string) {
			for name, text := range map[string]string{
				"ssh":  "#!/bin/sh\nshift\nexec sh -c \"$*\"\n",
				"box":  "#!/bin/sh\nexec \"$@\"\n",
				"show": "#!/bin/sh\nprintf %s \"$1\" > '" + dir + "/got'\n",
			} {
				if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			trial := "[trial]\nid = \"w\"\nproduct = \"p\"\nworkspace_root = \"" + dir + "/a b\"\n[task]\nprompt_file = \"task-prompt.md\"\n" +
				"[runner]\ntype = \"wrapper\"\n" + c.runner + "\n[[verify]]\nrun = \"test -f x\"\n[adapters.show]\nexecute = [\"DIR/show\", \"{prompt}\"]\n" +
				"[[cells]]\nid = \"shown\"\nharness = \"show\"\n"
			for name, text := range map[string]string{"trial.toml": strings.ReplaceAll(trial, "DIR", dir), "task-prompt.md": prompt} {
				if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
					t.Fatal(err)
				}
			}
		})
		vp, vg := runCLI(t, "py", base, "validate", filepath.Join(py, "trial.toml")), runCLI(t, "go", base, "validate", filepath.Join(gov, "trial.toml"))
		vp.stdout, vg.stdout = trialSha.ReplaceAllString(vp.stdout, ""), trialSha.ReplaceAllString(vg.stdout, "")
		same(t, "validate "+c.runner, vp, withoutAdvice(vg), dirs)
		if vg.code != c.code || !strings.Contains(vg.stdout+vg.stderr, c.says) || (c.says == "") == strings.Contains(vg.stdout+vg.stderr, "runner.prefix") {
			t.Errorf("%s: validate exit %d\n%s%s", c.runner, vg.code, vg.stdout, vg.stderr)
		}
		for which, dir := range map[string]string{"py": py, "go": gov} {
			r := runCLI(t, which, base, "run", filepath.Join(dir, "trial.toml"), "--no-synthesis")
			got, _ := os.ReadFile(filepath.Join(dir, "got"))
			if c.code == 2 {
				if _, err := os.Stat(filepath.Join(dir, "ajx-reports")); r.code != 2 || err == nil || len(got) > 0 {
					t.Errorf("%s: %s run exit %d, got %q, %v", c.runner, which, r.code, got, err)
				}
			} else if string(got) != prompt {
				t.Errorf("%s: %s worker got %q, want %q\n%s%s", c.runner, which, got, prompt, r.stdout, r.stderr)
			}
			_ = filepath.WalkDir(base, func(path string, d fs.DirEntry, err error) error {
				if err == nil && d.Name() == "RAN" {
					t.Errorf("%s: %s ran text of the task: %s", c.runner, which, path)
				}
				return nil
			})
		}
	}
}

var trialSha = regexp.MustCompile(`trial_sha256=\w+`)

func TestParityAuthValuesStayOutOfTheRecord(t *testing.T) {
	base, py, gov, dirs := demoCopies(t, func(base, d string) {
		os.WriteFile(filepath.Join(base, "fake-agent.sh"), []byte(fakeAgent), 0o755)
		body, _ := os.ReadFile(filepath.Join(d, "trial.toml"))
		text := strings.Replace(string(body), "[[cells]]\nid = \"demo\"\nharness = \"console-demo\"",
			"[adapters.fake]\nexecute = [\"/bin/sh\", \""+filepath.Join(base, "fake-agent.sh")+"\", \"{prompt_file}\"]\n"+
				"env = { AJX_FAKE_EXPECTED = \""+filepath.Join(example("console-demo"), "expected.csv")+"\" }\n\n"+
				"[auth.gateway]\ntype = \"env\"\nenv = { GATEWAY_KEY = \"${AJX_PARITY_SECRET}\" }\n"+
				"args = [\"--key=${AJX_PARITY_SECRET}\", \"--key\", \"${AJX_PARITY_SECRET}\", \"--url=x${AJX_PARITY_SECRET}x\", "+
				"\"--pin=${AJX_PARITY_PIN}\", \"--pin\", \"${AJX_PARITY_PIN}\"]\n\n"+
				"[[cells]]\nid = \"demo\"\nharness = \"fake\"\nauth = \"gateway\"", 1)
		os.WriteFile(filepath.Join(d, "trial.toml"), []byte(text), 0o644)
	})
	same(t, "run with auth args", runCLI(t, "py", base, "run", filepath.Join(py, "trial.toml"), "--no-synthesis"),
		runCLI(t, "go", base, "run", filepath.Join(gov, "trial.toml"), "--no-synthesis"), dirs)
	recorded := func(d string) string {
		execute, _ := readJSON(filepath.Join(d, runDir, "state.json"))["execute"].(map[string]any)
		argv, _ := execute["argv"].([]any)
		if len(argv) < 7 {
			t.Fatalf("%s: no recorded command in state.json: %v", filepath.Base(d), execute)
		}
		return strings.Join(strings.Fields(fmt.Sprint(argv[len(argv)-7:])), " ")
	}
	want := "[--key=<redacted> --key <redacted> --url=x<redacted>x --pin=<redacted> --pin <redacted>]"
	for _, d := range []string{py, gov} {
		if got := recorded(d); got != want {
			t.Errorf("%s recorded %s, want %s", filepath.Base(d), got, want)
		}
		filepath.WalkDir(d, func(path string, entry os.DirEntry, err error) error {
			if err != nil || entry.IsDir() {
				return nil
			}
			data, _ := os.ReadFile(path)
			if strings.Contains(string(data), paritySecret) {
				t.Errorf("%s holds the auth value", path)
			}
			return nil
		})
	}
}

// TestParityKnownValuesStayOutOfErrors: a failing command of the trial prints
// the auth value, as it is and encoded, and an http check has it in its url.
// Neither CLI may put it into a file or on the terminal.
func TestParityKnownValuesStayOutOfErrors(t *testing.T) {
	loud := `printf '%s %s ' \"$GATEWAY_KEY\" --pin=$PIN >&2; printf %s \"me:$GATEWAY_KEY\" | base64 >&2; exit 3`
	encoded := base64.StdEncoding.EncodeToString([]byte("me:" + paritySecret))[4:24]
	for _, kind := range []string{"preflight", "setup", "teardown", "verify"} {
		base, py, gov, dirs := demoCopies(t, func(base, d string) {
			body, _ := os.ReadFile(filepath.Join(d, "trial.toml"))
			text := strings.TrimRight(string(body), "\n") + "\nauth = \"gateway\"\n\n[auth.gateway]\ntype = \"env\"\n" +
				"env = { GATEWAY_KEY = \"${AJX_PARITY_SECRET}\", PIN = \"${AJX_PARITY_PIN}\" }\n\n[[" + kind + "]]\nrun = \"" + loud + "\"\n\n" +
				"[[verify]]\nname = \"service\"\ntype = \"http\"\nurl = \"http://me:${AJX_PARITY_SECRET}@127.0.0.1:1/?t=${AJX_PARITY_SECRET}\"\n"
			os.WriteFile(filepath.Join(d, "trial.toml"), []byte(text), 0o644)
		})
		runs := []result{runCLI(t, "py", base, "run", filepath.Join(py, "trial.toml"), "--no-synthesis"),
			runCLI(t, "go", base, "run", filepath.Join(gov, "trial.toml"), "--no-synthesis")}
		same(t, "run with a loud "+kind, runs[0], runs[1], dirs)
		leaks := func(text string) bool {
			return strings.Contains(text, paritySecret) || strings.Contains(text, encoded) || strings.Contains(text, "="+parityPin)
		}
		for i, d := range []string{py, gov} {
			if leaks(runs[i].stdout + runs[i].stderr) {
				t.Errorf("%s %s prints the value:\n%s%s", filepath.Base(d), kind, runs[i].stdout, runs[i].stderr)
			}
			said := false
			filepath.WalkDir(d, func(path string, entry os.DirEntry, err error) error {
				if err != nil || entry.IsDir() {
					return nil
				}
				data, _ := os.ReadFile(path)
				if leaks(string(data)) {
					t.Errorf("%s: %s holds the value", kind, path)
				}
				said = said || strings.Contains(string(data), "<redacted> --pin=<redacted>")
				return nil
			})
			if !said {
				t.Errorf("%s: %s holds no hidden output", kind, d)
			}
		}
		if kind == "verify" {
			details := []string{}
			for _, d := range []string{py, gov} {
				checks, _ := readJSON(filepath.Join(d, runDir, "verify.json"))["checks"].([]any)
				last, _ := checks[len(checks)-1].(map[string]any)
				details = append(details, fmt.Sprint(last["detail"], last["stdout"]))
			}
			diff(t, "http detail", details[0], details[1])
		}
	}
}

// TestParityContractOfAnotherCLI: an attempt that one CLI began, in a named
// environment and with a value in the cell's env, is one the other CLI takes up,
// and state.json holds no digest of that value that can be guessed.
func TestParityContractOfAnotherCLI(t *testing.T) {
	for _, order := range [][2]string{{"py", "go"}, {"go", "py"}} {
		dir := realpath(t.TempDir())
		os.WriteFile(filepath.Join(dir, "task-prompt.md"), []byte("x\n"), 0o644)
		trial := filepath.Join(dir, "trial.toml")
		text := `[trial]
id = "t"
product = "p"
workspace_root = "` + filepath.Join(dir, "ws") + `"
[task]
prompt_file = "task-prompt.md"
[environments.dev]
backend = "local"
[adapters.quick]
execute = ["/bin/sh", "-c", "true"]
clean_args = []
[auth.none]
type = "env"
[[cells]]
id = "s"
harness = "quick"
environment = "dev"
auth = "none"
env = { DB_PASSWORD = "482913", RATIO = 1.0 }
`
		os.WriteFile(trial, []byte(text), 0o644)
		runCLI(t, order[0], dir, "run", trial, "--no-synthesis", "--stages", "prepare,execute")
		state := filepath.Join(dir, "ajx-reports/p/t/runs/s-r1/state.json")
		began, _ := readJSON(state)["environment_contract_sha256"].(string)
		if !regexp.MustCompile(`^keyed \w{64} \w{64} \w{64}$`).MatchString(began) {
			t.Fatalf("%s recorded %q", order[0], began)
		}
		took := runCLI(t, order[1], dir, "run", trial, "--no-synthesis", "--stages", "verify,teardown")
		if after, _ := readJSON(state)["environment_contract_sha256"].(string); took.code == 2 || after != began {
			t.Errorf("%s after %s: exit %d, %q\n%s%s", order[1], order[0], took.code, after, took.stdout, took.stderr)
		}
		os.WriteFile(trial, []byte(strings.Replace(text, "482913", "482914", 1)), 0o644)
		if refused := runCLI(t, order[1], dir, "run", trial, "--no-synthesis"); refused.code != 2 {
			t.Errorf("%s: a changed value gives exit %d\n%s%s", order[1], refused.code, refused.stdout, refused.stderr)
		}
	}
}

// TestParityInterruptedCleanup cuts the trial's own cleanup command with a
// signal. Both CLIs must then say the same thing: the rerun does not repeat
// the cleanup, run and status exit 1 and name it as not confirmed, and
// --stages teardown,render finishes it and clears the notice.
func TestParityInterruptedCleanup(t *testing.T) {
	status := map[string]string{}
	for _, which := range []string{"py", "go"} {
		dir := realpath(t.TempDir())
		started, fast := filepath.Join(dir, "cleanup-started"), filepath.Join(realpath(t.TempDir()), "fast")
		os.WriteFile(filepath.Join(dir, "task-prompt.md"), []byte("x\n"), 0o644)
		os.WriteFile(filepath.Join(dir, "trial.toml"), []byte(`[trial]
id = "t"
product = "p"
workspace_root = "`+filepath.Join(dir, "ws")+`"
[task]
prompt_file = "task-prompt.md"
[adapters.quick]
execute = ["/bin/sh", "-c", "true"]
[[verify]]
run = "true"
[[teardown]]
run = "touch `+started+`; test -f `+fast+` || sleep 60"
[[cells]]
id = "s"
harness = "quick"
`), 0o644)
		trial := filepath.Join(dir, "trial.toml")
		args := []string{"run", trial, "--no-synthesis"}
		var cmd *exec.Cmd
		if which == "py" {
			cmd = exec.Command(python, append([]string{"-I", filepath.Join(root, "skills", "ajx", "bin", "ajx")}, args...)...)
		} else {
			cmd = exec.Command(goBin, args...)
		}
		cmd.Dir, cmd.Env = dir, env()
		var stdout, stderr strings.Builder
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		for i := 0; i < 600; i++ {
			if _, err := os.Stat(started); err == nil {
				break
			}
			time.Sleep(50 * time.Millisecond)
		}
		time.Sleep(300 * time.Millisecond)
		cmd.Process.Signal(syscall.SIGTERM)
		done := make(chan error, 1)
		go func() { done <- cmd.Wait() }()
		select {
		case <-done:
		case <-time.After(60 * time.Second):
			cmd.Process.Kill()
			t.Fatalf("%s: did not stop", which)
		}
		runDir := filepath.Join(dir, "ajx-reports", "p", "t", "runs", "s-r1")
		if code := cmd.ProcessState.ExitCode(); code != 130 {
			t.Errorf("%s: exit %d\n%s", which, code, stderr.String())
		}
		if !strings.Contains(stdout.String()+stderr.String(), "teardown unfinished: it was interrupted and a rerun does not repeat it; "+
			"resources the task created may still exist; finish it with `ajx run <trial> --runs s-r1 --stages teardown,render`") {
			t.Errorf("%s: the cut is not named:\n%s\n%s", which, stdout.String(), stderr.String())
		}
		if !strings.Contains(stderr.String(), "A rerun repeats an interrupted cleanup only when the worker never started: `ajx status` shows it.") {
			t.Errorf("%s: stderr %s", which, stderr.String())
		}
		rerun := runCLI(t, which, dir, args...)
		if got := stageStatuses(t, runDir); rerun.code != 1 || !strings.Contains(got, "teardown=interrupted") || !strings.Contains(got, "render=done") {
			t.Errorf("%s rerun: exit %d, stages %s\n%s", which, rerun.code, got, rerun.stderr)
		}
		notice := "CLEANUP NOT CONFIRMED s-r1: teardown was interrupted before it finished; see " + filepath.Join(runDir, "teardown.json")
		if !strings.Contains(rerun.stdout, notice) {
			t.Errorf("%s rerun does not say the cleanup is not confirmed:\n%s", which, rerun.stdout)
		}
		st := runCLI(t, which, dir, "status", trial)
		if st.code != 1 || !strings.Contains(st.stdout, notice) {
			t.Errorf("%s status: exit %d\n%s", which, st.code, st.stdout)
		}
		status[which] = fmt.Sprintf("exit %d\n", st.code) + attemptRe.ReplaceAllString(strings.ReplaceAll(st.stdout, dir, "DIR"), "/<ATTEMPT>")
		if td := readJSON(filepath.Join(runDir, "run.json"))["teardown"].(map[string]any); td["status"] != "unfinished" {
			t.Errorf("%s run.json teardown %v", which, td)
		}
		for _, page := range []string{filepath.Join(runDir, "report.html"), filepath.Join(dir, "ajx-reports", "p", "t", "index.html")} {
			if body, _ := os.ReadFile(page); !strings.Contains(string(body), "Cleanup not confirmed") {
				t.Errorf("%s: %s lacks the notice", which, page)
			}
		}
		os.WriteFile(fast, nil, 0o644)
		if first := runCLI(t, which, dir, "run", trial, "--no-synthesis", "--runs", "s-r1", "--stages", "teardown,render"); !putBack(t, first.stderr) {
			t.Fatalf("%s: %+v", which, first)
		}
		redo := runCLI(t, which, dir, "run", trial, "--no-synthesis", "--runs", "s-r1", "--stages", "teardown,render")
		st = runCLI(t, which, dir, "status", trial)
		// this bare adapter has no reporter, so narrate stays ERR and the exit code 1: the cleanup itself must read done
		if got := stageStatuses(t, runDir); !strings.Contains(got, "teardown=done") || strings.Contains(st.stdout+redo.stdout, "CLEANUP NOT CONFIRMED") {
			t.Errorf("%s after the redo: stages %s\n%s\n%s", which, got, redo.stdout, st.stdout)
		}
		status[which+" redone"] = fmt.Sprintf("exit %d\n", st.code) + strings.ReplaceAll(st.stdout, dir, "DIR")
		if td := readJSON(filepath.Join(runDir, "run.json"))["teardown"].(map[string]any); td["status"] != "ok" {
			t.Errorf("%s run.json teardown after the redo %v", which, td)
		}
		for _, page := range []string{filepath.Join(runDir, "report.html"), filepath.Join(dir, "ajx-reports", "p", "t", "index.html")} {
			if body, _ := os.ReadFile(page); strings.Contains(string(body), "Cleanup not confirmed") {
				t.Errorf("%s: %s still shows the notice", which, page)
			}
		}
	}
	diff(t, "status after a cut cleanup", status["py"], status["go"])
	diff(t, "status after the redo", status["py redone"], status["go redone"])
}

// startRun starts `ajx run` of the trial in dir with one CLI and collects its stderr.
func startRun(t *testing.T, which, dir string, extra ...string) (*exec.Cmd, *strings.Builder) {
	t.Helper()
	args := append([]string{"run", filepath.Join(dir, "trial.toml"), "--no-synthesis"}, extra...)
	var cmd *exec.Cmd
	if which == "py" {
		cmd = exec.Command(python, append([]string{"-I", filepath.Join(root, "skills", "ajx", "bin", "ajx")}, args...)...)
	} else {
		cmd = exec.Command(goBin, args...)
	}
	cmd.Dir, cmd.Env = dir, env()
	stderr := &strings.Builder{}
	cmd.Stderr = stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	return cmd, stderr
}

// endsWithin waits for the run; one that does not end is killed by pid and fails the test.
func endsWithin(t *testing.T, cmd *exec.Cmd, limit time.Duration, what string) int {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case <-done:
	case <-time.After(limit):
		cmd.Process.Kill()
		<-done
		t.Fatalf("%s: did not end within %s", what, limit)
	}
	return cmd.ProcessState.ExitCode()
}

// pidsIn reads the pids the stand-in workers wrote, one a line.
func pidsIn(path string) []int {
	var pids []int
	data, _ := os.ReadFile(path)
	for _, word := range strings.Fields(string(data)) {
		var pid int
		if _, err := fmt.Sscanf(word, "%d", &pid); err == nil && pid > 1 {
			pids = append(pids, pid)
		}
	}
	return pids
}

// stillRunning returns the pids that still run after a short wait. Each pid was written by a
// stand-in this test started; the cleanup stops by pid whatever a broken CLI left.
func stillRunning(t *testing.T, pids []int) []int {
	t.Helper()
	t.Cleanup(func() {
		for _, pid := range pids {
			syscall.Kill(pid, syscall.SIGKILL)
		}
	})
	var left []int
	for i := 0; i < 100; i++ {
		left = left[:0]
		for _, pid := range pids {
			if syscall.Kill(pid, 0) == nil {
				left = append(left, pid)
			}
		}
		if len(left) == 0 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	return left
}

// TestParityInterruptParallel stops a run of two attempts at once (parallel = 2) with one
// signal: both CLIs must stop both workers, start no check, tear both attempts down, drop the
// lock only then, and exit 130 with the same message.
func TestParityInterruptParallel(t *testing.T) {
	for _, sig := range []syscall.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP} {
		for _, which := range []string{"py", "go"} {
			what := fmt.Sprintf("%s %v", which, sig)
			dir := t.TempDir()
			pidFile := filepath.Join(dir, "pids")
			os.WriteFile(filepath.Join(dir, "task-prompt.md"), []byte("x\n"), 0o644)
			os.WriteFile(filepath.Join(dir, "trial.toml"), []byte(`[trial]
id = "t"
product = "p"
parallel = 2
workspace_root = "`+filepath.Join(dir, "ws")+`"
[task]
prompt_file = "task-prompt.md"
[adapters.sleepy]
execute = ["/bin/sh", "-c", "echo $$ >> `+pidFile+`; exec sleep 600"]
[[verify]]
run = "echo ran >> `+filepath.Join(dir, "verify-ran")+`"
[[teardown]]
run = "echo ran >> `+filepath.Join(dir, "teardown-ran")+`"
[[cells]]
id = "a"
harness = "sleepy"
[[cells]]
id = "b"
harness = "sleepy"
`), 0o644)
			cmd, stderr := startRun(t, which, dir)
			for i := 0; i < 400 && len(pidsIn(pidFile)) < 2; i++ {
				time.Sleep(50 * time.Millisecond)
			}
			workers := pidsIn(pidFile)
			if len(workers) != 2 {
				cmd.Process.Kill()
				t.Fatalf("%s: %d workers started, want 2", what, len(workers))
			}
			time.Sleep(500 * time.Millisecond)
			cmd.Process.Signal(sig)
			code := endsWithin(t, cmd, 60*time.Second, what)
			if left := stillRunning(t, workers); len(left) != 0 {
				t.Errorf("%s: workers left running: %v", what, left)
			}
			if code != 130 {
				t.Errorf("%s: exit %d\n%s", what, code, stderr.String())
			}
			message := "ajx: interrupted. Captured evidence is kept; rerun the same command to finish the remaining stages."
			if sig != syscall.SIGHUP && strings.Count(stderr.String(), message) != 1 { // a hangup has no terminal left to print on
				t.Errorf("%s: stderr %s", what, stderr.String())
			}
			if strings.Contains(stderr.String(), "Traceback") {
				t.Errorf("%s: stderr %s", what, stderr.String())
			}
			out := filepath.Join(dir, "ajx-reports", "p", "t")
			if _, err := os.Stat(filepath.Join(out, ".lock")); err == nil {
				t.Errorf("%s: the lock was left", what)
			}
			if _, err := os.Stat(filepath.Join(dir, "verify-ran")); err == nil {
				t.Errorf("%s: a check ran after the stop", what)
			}
			if data, _ := os.ReadFile(filepath.Join(dir, "teardown-ran")); strings.Count(string(data), "ran") != 2 {
				t.Errorf("%s: teardown ran %d times, want 2", what, strings.Count(string(data), "ran"))
			}
			for _, id := range []string{"a-r1", "b-r1"} {
				got := stageStatuses(t, filepath.Join(out, "runs", id))
				if !strings.Contains(got, "execute=interrupted") || !strings.Contains(got, "teardown=done") {
					t.Errorf("%s: %s stages %s", what, id, got)
				}
			}
		}
	}
}

// TestParityLeftServerHoldsOutput: the worker ends and leaves a child that still holds the
// worker's output. Both CLIs must go on within seconds, run the check while that child is still
// up, reap it at teardown, and end with the same stages.
func TestParityLeftServerHoldsOutput(t *testing.T) {
	var statuses []string
	for _, which := range []string{"py", "go"} {
		dir := t.TempDir()
		pidFile := filepath.Join(dir, "pids")
		os.WriteFile(filepath.Join(dir, "task-prompt.md"), []byte("x\n"), 0o644)
		os.WriteFile(filepath.Join(dir, "trial.toml"), []byte(`[trial]
id = "t"
product = "p"
timeout_seconds = 300
workspace_root = "`+filepath.Join(dir, "ws")+`"
[task]
prompt_file = "task-prompt.md"
[adapters.leaver]
execute = ["/bin/sh", "-c", "sleep 600 & echo $! >> `+pidFile+`; echo done"]
[[verify]]
name = "the left server is still up"
run = "kill -0 $(cat `+pidFile+`)"
[[cells]]
id = "s"
harness = "leaver"
`), 0o644)
		cmd, stderr := startRun(t, which, dir, "--stages", "prepare,execute,verify,teardown")
		started := time.Now()
		code := endsWithin(t, cmd, 60*time.Second, which)
		if took := time.Since(started); took > 40*time.Second {
			t.Errorf("%s: the run took %s", which, took)
		}
		if left := stillRunning(t, pidsIn(pidFile)); len(left) != 0 {
			t.Errorf("%s: the left server was not reaped at teardown: %v", which, left)
		}
		if code != 0 {
			t.Errorf("%s: exit %d\n%s", which, code, stderr.String())
		}
		runDir := filepath.Join(dir, "ajx-reports", "p", "t", "runs", "s-r1")
		if v := readJSON(filepath.Join(runDir, "verify.json")); v["outcome"] != "succeeded" {
			t.Errorf("%s: verify outcome %v: the left server must stay up for the checks", which, v["outcome"])
		}
		statuses = append(statuses, stageStatuses(t, runDir))
	}
	if len(statuses) == 2 {
		diff(t, "left server stage statuses", statuses[0], statuses[1])
	}
}

// TestParityRerunStopsAWorkerOfAKilledRun: ajx is killed (kill -9) while its worker and a child in a
// session of its own run. A rerun, by the same CLI or by the other one, ends both before its checks,
// does not start the task again, and records what it can prove. A process of the person with the same
// words stays.
func TestParityRerunStopsAWorkerOfAKilledRun(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("a child in a session of its own is ended on Linux only")
	}
	statuses := map[string]string{}
	for _, first := range []string{"py", "go"} {
		for _, second := range []string{"py", "go"} {
			what := first + " then " + second
			dir := t.TempDir()
			pidFile := filepath.Join(dir, "pids")
			child := "import os, time; os.setsid(); open('" + pidFile + "', 'a').write(str(os.getpid()) + chr(10)); time.sleep(600)"
			os.WriteFile(filepath.Join(dir, "child.py"), []byte(child), 0o644)
			os.WriteFile(filepath.Join(dir, "task-prompt.md"), []byte("x\n"), 0o644)
			os.WriteFile(filepath.Join(dir, "trial.toml"), []byte(`[trial]
id = "t"
product = "p"
workspace_root = "`+filepath.Join(dir, "ws")+`"
[task]
prompt_file = "task-prompt.md"
[adapters.sleepy]
execute = ["/bin/sh", "-c", "echo $$ >> `+pidFile+`; `+python+` `+filepath.Join(dir, "child.py")+` & wait; sleep 600"]
[[verify]]
name = "nothing runs beside the checks"
run = '''for p in $(cat `+pidFile+`); do case "$(ps -o stat= -p $p)" in ""|Z*) ;; *) exit 1;; esac; done'''
[[cells]]
id = "s"
harness = "sleepy"
`), 0o644)
			mine := exec.Command(python, filepath.Join(dir, "child.py")) // it notes its pid too: read and cleared below
			if err := mine.Start(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { mine.Process.Kill(); mine.Wait() })
			for i := 0; i < 400 && len(pidsIn(pidFile)) < 1; i++ {
				time.Sleep(50 * time.Millisecond)
			}
			os.Remove(pidFile)
			cmd, stderr := startRun(t, first, dir, "--stages", "prepare,execute")
			for i := 0; i < 400 && len(pidsIn(pidFile)) < 2; i++ {
				time.Sleep(50 * time.Millisecond)
			}
			cmd.Process.Kill()
			endsWithin(t, cmd, 10*time.Second, what)
			workers := pidsIn(pidFile)
			if len(workers) != 2 {
				t.Fatalf("%s: noted %v\n%s", what, workers, stderr.String())
			}
			again, stderr := startRun(t, second, dir, "--stages", "verify,teardown")
			endsWithin(t, again, 60*time.Second, what)
			if left := stillRunning(t, workers); len(left) != 0 {
				t.Errorf("%s: left running: %v\n%s", what, left, stderr.String())
			}
			if noted := pidsIn(pidFile); len(noted) != 2 {
				t.Errorf("%s: the task ran again: %v", what, noted)
			}
			if err := mine.Process.Signal(syscall.Signal(0)); err != nil {
				t.Errorf("%s: a process that is not the worker's was ended: %v", what, err)
			}
			runDir := filepath.Join(dir, "ajx-reports", "p", "t", "runs", "s-r1")
			if v := readJSON(filepath.Join(runDir, "verify.json")); v["passed"] != float64(1) {
				t.Errorf("%s: a process ran beside the checks: %v\n%s", what, v, stderr.String())
			}
			cleanup, _ := readJSON(filepath.Join(runDir, "state.json"))["worker_cleanup"].(map[string]any)
			if want := runtime.GOOS == "linux"; cleanup["confirmed"] != want {
				t.Errorf("%s: worker_cleanup %v", what, cleanup)
			}
			statuses[what] = stageStatuses(t, runDir) + fmt.Sprint(cleanup)
		}
	}
	for what, got := range statuses {
		diff(t, "stages and worker_cleanup, "+what, statuses["go then go"], got)
	}
}

// TestParityOwnerOfAKilledRunEndsWithItsWorker: ajx is killed and nobody resumes. When the worker has
// ended, its owner has nothing left to do and ends too; a later rerun by the other CLI still knows.
func TestParityOwnerOfAKilledRunEndsWithItsWorker(t *testing.T) {
	for first, second := range map[string]string{"py": "go", "go": "py"} {
		dir := t.TempDir()
		pidFile := filepath.Join(dir, "pids")
		os.WriteFile(filepath.Join(dir, "task-prompt.md"), []byte("x\n"), 0o644)
		os.WriteFile(filepath.Join(dir, "trial.toml"), []byte(`[trial]
id = "t"
product = "p"
workspace_root = "`+filepath.Join(dir, "ws")+`"
[task]
prompt_file = "task-prompt.md"
[adapters.brief]
execute = ["/bin/sh", "-c", "echo $$ >> `+pidFile+`; sleep 2"]
[[cells]]
id = "s"
harness = "brief"
`), 0o644)
		cmd, stderr := startRun(t, first, dir, "--stages", "prepare,execute")
		for i := 0; i < 400 && len(pidsIn(pidFile)) < 1; i++ {
			time.Sleep(50 * time.Millisecond)
		}
		cmd.Process.Kill()
		endsWithin(t, cmd, 10*time.Second, first)
		runDir := filepath.Join(dir, "ajx-reports", "p", "t", "runs", "s-r1")
		owner, _ := readJSON(filepath.Join(runDir, "execute.process.json"))["pid"].(float64)
		if owner <= 1 || len(pidsIn(pidFile)) != 1 {
			t.Fatalf("%s: owner %v\n%s", first, owner, stderr.String())
		}
		time.Sleep(3 * time.Second)
		if left := stillRunning(t, []int{int(owner)}); len(left) != 0 {
			t.Errorf("%s: the owner outlives its worker: %v", first, left)
		}
		again, stderr := startRun(t, second, dir, "--stages", "teardown")
		endsWithin(t, again, 60*time.Second, second)
		cleanup, _ := readJSON(filepath.Join(runDir, "state.json"))["worker_cleanup"].(map[string]any)
		if cleanup["confirmed"] != (runtime.GOOS == "linux") {
			t.Errorf("%s then %s: worker_cleanup %v\n%s", first, second, cleanup, stderr.String())
		}
	}
}

// TestParitySplitStages: `--stages prepare,execute` and later the rest, by the same CLI or the other one.
// A server the worker left stays up for the checks, also one in a session of its own, and ends at
// teardown; when the worker left nothing, no helper process of ajx stays between the two runs.
func TestParitySplitStages(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("a child in a session of its own is ended on Linux only")
	}
	alive := func(pid int) bool { return syscall.Kill(pid, 0) == nil }
	for _, c := range []struct{ name, first, second, worker string }{
		{"nothing left", "py", "go", "true"},
		{"nothing left", "go", "py", "true"},
		{"a server", "py", "go", "sleep 600 & echo $! >> PIDS"},
		{"a server", "go", "go", "sleep 600 & echo $! >> PIDS"},
		{"a server in its own session", "go", "py", python + " child.py &"},
		{"a server in its own session", "py", "py", python + " child.py &"},
		{"a server in its own session", "go", "go", python + " child.py &"},
	} {
		t.Run(c.name+"/"+c.first+" then "+c.second, func(t *testing.T) {
			dir := t.TempDir()
			pidFile := filepath.Join(dir, "pids")
			os.MkdirAll(filepath.Join(dir, "fixture"), 0o755)
			os.WriteFile(filepath.Join(dir, "fixture", "child.py"), []byte("import os, time; os.setsid(); open('"+pidFile+
				"', 'a').write(str(os.getpid()) + chr(10)); time.sleep(600)"), 0o644)
			os.WriteFile(filepath.Join(dir, "task-prompt.md"), []byte("x\n"), 0o644)
			wait := ""
			if c.worker != "true" {
				wait = "; while ! test -s " + pidFile + "; do sleep 0.1; done"
			}
			os.WriteFile(filepath.Join(dir, "trial.toml"), []byte(`[trial]
id = "t"
product = "p"
workspace_root = "`+filepath.Join(dir, "ws")+`"
[task]
prompt_file = "task-prompt.md"
fixture_dir = "fixture"
[adapters.a]
execute = ["/bin/sh", "-c", "`+strings.ReplaceAll(c.worker, "PIDS", pidFile)+strings.Replace(wait, "; ", "\\n", 1)+`"]
[[verify]]
name = "what the worker left is up"
run = "for p in $(cat `+pidFile+` 2>/dev/null); do kill -0 $p || exit 1; done"
[[cells]]
id = "s"
harness = "a"
`), 0o644)
			cmd, stderr := startRun(t, c.first, dir, "--stages", "prepare,execute")
			if code := endsWithin(t, cmd, 60*time.Second, c.first); code != 0 {
				t.Fatalf("first run: exit %d\n%s", code, stderr.String())
			}
			runDir := filepath.Join(dir, "ajx-reports", "p", "t", "runs", "s-r1")
			owner, _ := readJSON(filepath.Join(runDir, "execute.process.json"))["pid"].(float64)
			servers := pidsIn(pidFile)
			if owner <= 1 || (len(servers) == 0) != (c.worker == "true") {
				t.Fatalf("owner %v, servers %v\n%s", owner, servers, stderr.String())
			}
			if len(servers) == 0 {
				if left := stillRunning(t, []int{int(owner)}); len(left) != 0 {
					t.Errorf("a helper process stays with nothing to look after: %v", left)
				}
			} else if time.Sleep(1500 * time.Millisecond); !alive(int(owner)) || !alive(servers[0]) {
				t.Error("the server and its owner must stay up between the two runs")
			}
			cmd, stderr = startRun(t, c.second, dir, "--stages", "verify,teardown")
			endsWithin(t, cmd, 60*time.Second, c.second)
			if v := readJSON(filepath.Join(runDir, "verify.json")); v["outcome"] != "succeeded" {
				t.Errorf("the check did not find the server: %v\n%s", v["outcome"], stderr.String())
			}
			if left := stillRunning(t, append(servers, int(owner))); len(left) != 0 {
				t.Errorf("left after teardown: %v", left)
			}
			cleanup, _ := readJSON(filepath.Join(runDir, "state.json"))["worker_cleanup"].(map[string]any)
			if cleanup["confirmed"] != (runtime.GOOS == "linux") {
				t.Errorf("worker_cleanup %v", cleanup)
			}
		})
	}
}

// TestParityLeftServerCanGoOnWriting: a dev server the worker left says a word for each request. It must
// not die of a broken pipe before the checks, also when the ajx that started it is gone; what it says then
// is not the worker's output.
func TestParityLeftServerCanGoOnWriting(t *testing.T) {
	const server = `import http.server, os, socketserver, sys
out = {"stdout": [sys.stdout], "stderr": [sys.stderr], "both": [sys.stdout, sys.stderr]}[sys.argv[2]]
class Page(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        for stream in out: print("served", self.path, file=stream, flush=True)
        self.send_response(200); self.end_headers(); self.wfile.write(b"hello")
    def log_message(self, *words): pass
http.server.HTTPServer.server_bind = socketserver.TCPServer.server_bind  # without the name lookup, slow on a Mac
server = http.server.HTTPServer(("127.0.0.1", 0), Page)
open(sys.argv[1] + ".pid", "w").write(str(os.getpid()) + chr(10))
open(sys.argv[1] + ".new", "w").write(str(server.server_address[1])); os.rename(sys.argv[1] + ".new", sys.argv[1])
server.serve_forever()
`
	for _, c := range []struct{ talk, redirect, first, second string }{
		{"stdout", "", "go", ""}, {"stderr", "", "go", ""}, {"both", "", "go", ""}, {"stderr", "2>&1", "go", ""},
		{"stdout", "", "py", ""}, {"stderr", "2>&1", "py", ""},
		{"both", "", "go", "go"}, {"stderr", "2>&1", "go", "py"}, {"both", "", "py", "go"}, {"stdout", "", "py", "py"},
	} {
		t.Run(strings.TrimSuffix(c.talk+map[bool]string{true: " joined"}[c.redirect != ""]+" "+c.first+" "+c.second, " "), func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			port := filepath.Join(dir, "port")
			for name, text := range map[string]string{
				"task-prompt.md": "x\n",
				"server.py":      server,
				"worker.sh": python + " " + dir + "/server.py " + port + " " + c.talk + " " + c.redirect + " &\nwhile ! test -s " + port +
					"; do sleep 0.05; done\necho done; echo problem >&2\n",
				"check.py": "import sys, urllib.request\nurl = 'http://127.0.0.1:' + open('" + port + "').read() + '/late'\n" +
					"sys.exit(urllib.request.urlopen(url, timeout=10).read() != b'hello')\n",
				"trial.toml": "[trial]\nid = \"t\"\nproduct = \"p\"\nworkspace_root = \"" + dir + "/ws\"\n[task]\nprompt_file = \"task-prompt.md\"\n" +
					"[adapters.a]\nexecute = [\"/bin/sh\", \"" + dir + "/worker.sh\"]\n" +
					strings.Repeat("[[verify]]\nrun = \""+python+" "+dir+"/check.py\"\n", 3) + "[[cells]]\nid = \"s\"\nharness = \"a\"\n",
			} {
				if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			t.Cleanup(func() { // its own server, by the number it wrote
				for _, pid := range pidsIn(port + ".pid") {
					_ = syscall.Kill(pid, syscall.SIGKILL)
				}
			})
			said := ""
			run := func(which, stages string) {
				cmd, stderr := startRun(t, which, dir, "--stages", stages)
				endsWithin(t, cmd, 90*time.Second, which)
				said += stderr.String()
			}
			if c.second == "" {
				run(c.first, "prepare,execute,verify,teardown")
			} else {
				run(c.first, "prepare,execute")
				run(c.second, "verify,teardown")
			}
			runDir := filepath.Join(dir, "ajx-reports", "p", "t", "runs", "s-r1")
			if v := readJSON(filepath.Join(runDir, "verify.json")); v["outcome"] != "succeeded" || v["passed"] != 3.0 {
				t.Errorf("a right result is called %v, %v of 3 checks\n%s", v["outcome"], v["passed"], said)
			}
			recorded := ""
			files, _ := filepath.Glob(filepath.Join(runDir, "execute.*"))
			for _, f := range files {
				if data, err := os.ReadFile(f); err == nil && !strings.HasSuffix(f, "process.json") {
					recorded += string(data)
				}
			}
			if !strings.Contains(recorded, `"done"`) || !strings.Contains(recorded, "problem") || strings.Contains(recorded, "/late") {
				t.Errorf("the recording: %s", recorded)
			}
			if left := stillRunning(t, pidsIn(port+".pid")); len(left) != 0 {
				t.Errorf("left after teardown: %v", left)
			}
		})
	}
}

// TestParityServerAfterACutTeardown: teardown was interrupted before it ended what the worker left. A
// rerun does not repeat that teardown, so it must end the server itself, whatever stage it is asked for.
func TestParityServerAfterACutTeardown(t *testing.T) {
	for _, which := range []string{"py", "go"} {
		dir := t.TempDir()
		pidFile := filepath.Join(dir, "pids")
		os.WriteFile(filepath.Join(dir, "task-prompt.md"), []byte("x\n"), 0o644)
		os.WriteFile(filepath.Join(dir, "trial.toml"), []byte(`[trial]
id = "t"
product = "p"
workspace_root = "`+filepath.Join(dir, "ws")+`"
[task]
prompt_file = "task-prompt.md"
[adapters.a]
execute = ["/bin/sh", "-c", "sleep 600 & echo $! >> `+pidFile+`"]
[[cells]]
id = "s"
harness = "a"
`), 0o644)
		cmd, stderr := startRun(t, which, dir, "--stages", "prepare,execute")
		endsWithin(t, cmd, 60*time.Second, which)
		path := filepath.Join(dir, "ajx-reports", "p", "t", "runs", "s-r1", "state.json")
		state := readJSON(path)
		stages, _ := state["stages"].(map[string]any)
		if stages == nil || len(pidsIn(pidFile)) != 1 {
			t.Fatalf("%s: %v\n%s", which, state, stderr.String())
		}
		stages["teardown"] = map[string]any{"status": "interrupted", "at": "2026-01-01T00:00:00.000Z"}
		data, _ := json.Marshal(state)
		os.WriteFile(path, data, 0o644)
		cmd, stderr = startRun(t, which, dir, "--stages", "render")
		endsWithin(t, cmd, 60*time.Second, which)
		if left := stillRunning(t, pidsIn(pidFile)); len(left) != 0 {
			t.Errorf("%s: the server is left: %v\n%s", which, left, stderr.String())
		}
	}
}

// TestParityInterrupt stops a sleeping worker with SIGTERM, and with SIGINT
// from a launcher that left SIGINT ignored (a background job of a
// non-interactive shell): both CLIs must stop the worker, tear down and exit
// 130 with the same message.
func TestParityInterrupt(t *testing.T) {
	for _, sig := range []syscall.Signal{syscall.SIGTERM, syscall.SIGINT} {
		for _, which := range []string{"py", "go"} {
			dir := t.TempDir()
			marker := filepath.Join(dir, "teardown-ran")
			os.WriteFile(filepath.Join(dir, "task-prompt.md"), []byte("x\n"), 0o644)
			os.WriteFile(filepath.Join(dir, "trial.toml"), []byte(`[trial]
id = "t"
product = "p"
workspace_root = "`+filepath.Join(dir, "ws")+`"
[task]
prompt_file = "task-prompt.md"
[adapters.sleepy]
execute = ["/bin/sh", "-c", "sleep 60"]
[[verify]]
run = "true"
[[teardown]]
run = "touch `+marker+`"
[[cells]]
id = "s"
harness = "sleepy"
`), 0o644)
			var cmd *exec.Cmd
			args := []string{"run", filepath.Join(dir, "trial.toml"), "--no-synthesis"}
			if which == "py" {
				cmd = exec.Command(python, append([]string{"-I", filepath.Join(root, "skills", "ajx", "bin", "ajx")}, args...)...)
			} else {
				cmd = exec.Command(goBin, args...)
			}
			cmd.Dir, cmd.Env = dir, env()
			var stderr strings.Builder
			cmd.Stderr = &stderr
			if sig == syscall.SIGINT {
				signal.Ignore(syscall.SIGINT)
			}
			err := cmd.Start()
			if sig == syscall.SIGINT {
				signal.Reset(syscall.SIGINT)
			}
			if err != nil {
				t.Fatal(err)
			}
			raw := filepath.Join(dir, "ajx-reports", "p", "t", "runs", "s-r1", "execute.raw.jsonl")
			for i := 0; i < 200; i++ {
				if _, err := os.Stat(raw); err == nil {
					break
				}
				time.Sleep(50 * time.Millisecond)
			}
			time.Sleep(500 * time.Millisecond)
			cmd.Process.Signal(sig)
			done := make(chan error, 1)
			go func() { done <- cmd.Wait() }()
			select {
			case <-done:
			case <-time.After(60 * time.Second):
				cmd.Process.Kill()
				t.Fatalf("%s %v: did not stop", which, sig)
			}
			if code := cmd.ProcessState.ExitCode(); code != 130 {
				t.Errorf("%s %v: exit %d\n%s", which, sig, code, stderr.String())
			}
			if !strings.Contains(stderr.String(), "ajx: interrupted. Captured evidence is kept; rerun the same command to finish the remaining stages.") {
				t.Errorf("%s %v: stderr %s", which, sig, stderr.String())
			}
			if _, err := os.Stat(marker); err != nil {
				t.Errorf("%s %v: teardown did not run", which, sig)
			}
			if got := stageStatuses(t, filepath.Dir(raw)); !strings.Contains(got, "execute=interrupted") || !strings.Contains(got, "teardown=done") {
				t.Errorf("%s %v: stages %s", which, sig, got)
			}
		}
	}
}

// TestParityStatusNamesALeftContainer: after a cut teardown both CLIs name the
// container that is left and the command that removes it, and give no redo
// advice once the container is gone.
func TestParityStatusNamesALeftContainer(t *testing.T) {
	for name, c := range map[string]struct{ host, cleanup, want, not string }{
		"report":  {"unix:///var/run/docker.sock", `{"status":"released","confirmed":true}`, "stopped before its report was written; finish it with `ajx run <trial> --runs s-r1`", "CLEANUP NOT CONFIRMED"},
		"left":    {"unix:///var/run/docker.sock", `{"status":"failed","confirmed":false,"error":"x"}`, "remove it with `docker rm -f ajx-box`, or let ajx try again: `ajx run <trial> --runs s-r1 --stages release,archive`", "--stages teardown"},
		"never":   {"unix:///var/run/docker.sock", `{"status":"failed","confirmed":false,"error":"x"}`, "or let ajx try again: `ajx run <trial> --runs s-r1 --stages teardown,release,render,archive`", "is removed"},
		"host":    {"unix:///run/my docker.sock", `{"status":"failed","confirmed":false}`, "`docker --host 'unix:///run/my docker.sock' rm -f ajx-box`", "is removed"},
		"foreign": {"unix:///var/run/docker.sock", `{"status":"failed","confirmed":false,"error":"Container ownership labels do not match; refusing"}`, "does not carry this run's labels", "rm -f"},
		"kept":    {"unix:///var/run/docker.sock", `{"status":"deferred_teardown","confirmed":false}`, "container ajx-box was left running on purpose: its [[teardown]] did not succeed", "is not confirmed removed"},
		"over":    {"/old", `{"status":"deferred_teardown","confirmed":false}`, "teardown was interrupted before it finished", "ajx-box"},
		"gone":    {"unix:///var/run/docker.sock", `{"status":"released","confirmed":true,"teardown_repeatable":false}`, "its container is removed, so the commands that ran in it cannot be repeated", "archive`"},
	} {
		dir := realpath(t.TempDir())
		os.WriteFile(filepath.Join(dir, "task-prompt.md"), []byte("x\n"), 0o644)
		os.WriteFile(filepath.Join(dir, "trial.toml"), []byte("[trial]\nid = \"t\"\nproduct = \"p\"\n[task]\nprompt_file = \"task-prompt.md\"\n"+
			"[adapters.quick]\nexecute = [\"true\"]\n[[teardown]]\nrun = \"true\"\n[[cells]]\nid = \"s\"\nharness = \"quick\"\n"), 0o644)
		run := filepath.Join(dir, "ajx-reports", "p", "t", "runs", "s-r1")
		os.MkdirAll(run, 0o755)
		os.WriteFile(filepath.Join(run, "state.json"), []byte(`{"stages":{"prepare":{"status":"done"},"execute":{"status":"done"},"teardown":{"status":"interrupted"}},`+
			`"execute":{"reaped":true},"teardown":{"status":"unfinished"},"interruption_cleanup":{"stage":"teardown"},`+
			`"environment":{"name":"ajx-box","backend":"container","expires_at":`+map[bool]string{true: "1000", false: "99999999999.5"}[name == "over"]+`,"docker_host":"`+c.host+`"},"environment_cleanup":`+c.cleanup+`}`), 0o644)
		if name == "report" { // cleaned up well after a stop during release: all that is missing is the report
			text, _ := os.ReadFile(filepath.Join(run, "state.json"))
			os.WriteFile(filepath.Join(run, "state.json"), []byte(strings.NewReplacer(`"interrupted"`, `"done"`, `"unfinished"`, `"ok"`).Replace(string(text))), 0o644)
		}
		if name == "never" { // the teardown never ran
			text, _ := os.ReadFile(filepath.Join(run, "state.json"))
			os.WriteFile(filepath.Join(run, "state.json"), []byte(strings.Replace(string(text), `"interrupted"`, `"error"`, 1)), 0o644)
		}
		py, goRes := runCLI(t, "py", dir, "status", "trial.toml"), runCLI(t, "go", dir, "status", "trial.toml")
		diff(t, name, py.stdout, goRes.stdout)
		if goRes.code != 1 || py.code != 1 || !strings.Contains(goRes.stdout, c.want) || strings.Contains(goRes.stdout, c.not) {
			t.Errorf("%s: exit %d and %d\n%s", name, py.code, goRes.code, goRes.stdout)
		}
	}
}

// TestParitySetupThatDidNotFinish: after a [[setup]] command that failed, both
// CLIs run [[teardown]] once, a rerun never runs setup or a worker, says why,
// and repeats only a teardown that is not confirmed.
func TestParitySetupThatDidNotFinish(t *testing.T) {
	stamp := regexp.MustCompile(`(?m)^\[\d\d:\d\d:\d\d\] `)
	answers := map[string]string{}
	for _, which := range []string{"py", "go"} {
		dir := realpath(t.TempDir())
		at := func(name string) string { return filepath.Join(dir, name) }
		exists := func(path string) bool { _, err := os.Stat(path); return err == nil }
		os.WriteFile(at("task-prompt.md"), []byte("x\n"), 0o644)
		os.WriteFile(at("trial.toml"), []byte(`[trial]
id = "t"
product = "p"
workspace_root = "`+at("ws")+`"
[task]
prompt_file = "task-prompt.md"
[adapters.quick]
execute = ["/bin/sh", "-c", "touch `+at("worker")+`"]
[[setup]]
run = "touch -t 0102030405 .; echo x >> `+at("setups")+`; touch `+at("made")+`"
[[setup]]
run = "exit 3"
[[teardown]]
run = "echo x >> `+at("teardowns")+`; test -f `+at("fixed")+` && rm -f `+at("made")+`"
[[cells]]
id = "s"
harness = "quick"
`), 0o644)
		for step := 1; step <= 4; step++ {
			if step == 3 {
				os.WriteFile(at("fixed"), nil, 0o644)
			}
			res := runCLI(t, which, dir, "run", at("trial.toml"), "--no-synthesis")
			setups, _ := os.ReadFile(at("setups"))
			teardowns, _ := os.ReadFile(at("teardowns"))
			answers[which] += fmt.Sprintf("== run %d: exit=%d setups=%d teardowns=%d made=%v worker=%v stages[%s]\n%s", step, res.code,
				len(setups)/2, len(teardowns)/2, exists(at("made")), exists(at("worker")),
				stageStatuses(t, filepath.Join(dir, "ajx-reports", "p", "t", "runs", "s-r1")),
				stamp.ReplaceAllString(strings.ReplaceAll(res.stdout, dir, "DIR"), ""))
		}
	}
	for _, want := range []string{"run 1: exit=1 setups=1 teardowns=1 made=true worker=false", "run 2: exit=1 setups=1 teardowns=2 made=true",
		"run 3: exit=1 setups=1 teardowns=3 made=false", "run 4: exit=1 setups=1 teardowns=3 made=false worker=false",
		"CLEANUP NOT CONFIRMED s-r1", "ajx never runs setup twice in one attempt"} {
		if !strings.Contains(answers["go"], want) {
			t.Errorf("go: no %q in\n%s", want, answers["go"])
		}
	}
	diff(t, "answers after a failed setup", answers["py"], answers["go"])
}

// TestParityTimedOutCommandLeavesNothing: a [[verify]] and a [[teardown]]
// command that hit their time limit get the same answers from both CLIs, and
// neither CLI leaves the command's child (the far end of a pipe) running.
func TestParityTimedOutCommandLeavesNothing(t *testing.T) {
	answers := map[string]string{}
	for _, which := range []string{"py", "go"} {
		dir := realpath(t.TempDir())
		child := func(name string) string {
			return "echo seen; sh -c 'echo $$ > " + filepath.Join(dir, name+".pid") + "; exec sleep 607' | cat"
		}
		os.WriteFile(filepath.Join(dir, "task-prompt.md"), []byte("x\n"), 0o644)
		os.WriteFile(filepath.Join(dir, "trial.toml"), []byte(`[trial]
id = "t"
product = "p"
workspace_root = "`+filepath.Join(dir, "ws")+`"
[task]
prompt_file = "task-prompt.md"
[adapters.quick]
execute = ["/bin/sh", "-c", "true"]
[[verify]]
name = "hangs"
run = "`+child("verify")+`"
timeout = 1
[[teardown]]
name = "hangs too"
run = "`+child("teardown")+`"
timeout = 1
[[cells]]
id = "s"
harness = "quick"
`), 0o644)
		res := runCLI(t, which, dir, "run", filepath.Join(dir, "trial.toml"), "--no-synthesis")
		run := filepath.Join(dir, "ajx-reports", "p", "t", "runs", "s-r1")
		check, _ := readJSON(filepath.Join(run, "verify.json"))["checks"].([]any)
		var teardown []map[string]any
		data, _ := os.ReadFile(filepath.Join(run, "teardown.json"))
		json.Unmarshal(data, &teardown)
		if len(check) != 1 || len(teardown) != 1 {
			t.Fatalf("%s: verify.json or teardown.json is not one entry each\n%s%s", which, res.stdout, res.stderr)
		}
		v := check[0].(map[string]any)
		answers[which] = fmt.Sprintf("exit=%d cleanup-warning=%v stages[%s] verify[code=%v timed_out=%v stdout=%q passed=%v detail=%v] teardown[code=%v timed_out=%v stdout=%q]",
			res.code, strings.Contains(res.stdout+res.stderr, "CLEANUP NOT CONFIRMED"), stageStatuses(t, run),
			v["exit_code"], v["timed_out"], v["stdout"], v["passed"], v["detail"],
			teardown[0]["exit_code"], teardown[0]["timed_out"], teardown[0]["stdout"])
		for _, name := range []string{"verify", "teardown"} {
			text, err := os.ReadFile(filepath.Join(dir, name+".pid"))
			pid, _ := strconv.Atoi(strings.TrimSpace(string(text)))
			if err != nil || pid <= 0 {
				t.Fatalf("%s: the %s command's child never started", which, name)
			}
			// Only this test's own sleep is ever signalled: the pid must still run that command.
			mine := func() bool {
				out, _ := exec.Command("ps", "-o", "command=", "-p", strconv.Itoa(pid)).Output()
				return strings.Contains(string(out), "sleep 607")
			}
			for i := 0; i < 100 && mine(); i++ {
				time.Sleep(50 * time.Millisecond)
			}
			if mine() {
				syscall.Kill(pid, syscall.SIGKILL)
				t.Errorf("%s: the child of the timed-out %s command (pid %d) was left running", which, name, pid)
			}
		}
	}
	if !strings.Contains(answers["go"], "timed_out=true") || !strings.Contains(answers["go"], "cleanup-warning=true") {
		t.Errorf("go: not the answers of a time limit: %s", answers["go"])
	}
	diff(t, "answers after a time limit", answers["py"], answers["go"])
}

// `ajx run --runs <attempt>` names one attempt: both CLIs print the same, leave
// the other attempts' files alone, and refuse an attempt that is not in the plan.
func TestParityRunOneAttempt(t *testing.T) {
	base, py, gov, dirs := demoCopies(t, func(base, dir string) {
		trial := filepath.Join(dir, "trial.toml")
		data, _ := os.ReadFile(trial)
		if !strings.Contains(string(data), "[trial]\n") || strings.Contains(string(data), "repetitions") {
			t.Fatal("the demo trial changed: this test adds repetitions = 3 under [trial]")
		}
		os.WriteFile(trial, []byte(strings.Replace(string(data), "[trial]\n", "[trial]\nrepetitions = 3\n", 1)), 0o644)
	})
	trialOf := func(d string) string { return filepath.Join(d, "trial.toml") }
	same(t, "run", runCLI(t, "py", base, "run", trialOf(py), "--no-synthesis"),
		runCLI(t, "go", base, "run", trialOf(gov), "--no-synthesis"), dirs)
	others := func(d string) string {
		var b strings.Builder
		for _, id := range []string{"demo-r1", "demo-r3"} {
			root := filepath.Join(d, filepath.Dir(runDir), id)
			for _, rel := range listFiles(t, root) {
				data, _ := os.ReadFile(filepath.Join(root, rel))
				b.WriteString(id + "/" + rel + "\x00" + string(data) + "\x00")
			}
		}
		return b.String()
	}
	for _, stages := range []string{"extract,measure,render", "teardown,render"} {
		beforePy, beforeGo := others(py), others(gov)
		same(t, "run --runs "+stages, runCLI(t, "py", base, "run", trialOf(py), "--runs", "demo-r2", "--stages", stages),
			runCLI(t, "go", base, "run", trialOf(gov), "--runs", "demo-r2", "--stages", stages), dirs)
		if others(py) != beforePy || others(gov) != beforeGo {
			t.Errorf("--runs demo-r2 --stages %s changed another attempt (python %v, go %v)", stages, others(py) != beforePy, others(gov) != beforeGo)
		}
	}
	for _, args := range [][]string{{"--runs", "demo-r9"}, {"--runs", ""}, {"--runs", "demo-r2,nope-r1", "--stages", "teardown,render"},
		{"--runs", "demo-r4", "--dry-run"}} {
		p := runCLI(t, "py", base, append([]string{"run", trialOf(py)}, args...)...)
		g := runCLI(t, "go", base, append([]string{"run", trialOf(gov)}, args...)...)
		same(t, fmt.Sprint("refused ", args), p, g, dirs)
		if g.code != 2 || !strings.Contains(g.stderr, "attempts are ['demo-r1', 'demo-r2', 'demo-r3']") {
			t.Errorf("%v: exit %d %q", args, g.code, g.stderr)
		}
	}
	// a refused stage starts nothing, and an empty selector is refused, in the same words
	for _, args := range [][]string{{"--stages", "narrate"}, {"--stages", ""}, {"--cells", ""}} {
		p := runCLI(t, "py", base, append([]string{"run", trialOf(py)}, args...)...)
		g := runCLI(t, "go", base, append([]string{"run", trialOf(gov)}, args...)...)
		same(t, fmt.Sprint("nothing starts ", args), p, g, dirs)
		if strings.Contains(g.stdout, "executing task") || g.code != 2 && args[1] != "narrate" {
			t.Errorf("%v: exit %d %q %q", args, g.code, g.stdout, g.stderr)
		}
	}
	// a dry run of one attempt is accepted by both (the two print the plan's keys in different orders)
	for which, d := range map[string]string{"py": py, "go": gov} {
		if r := runCLI(t, which, base, "run", trialOf(d), "--runs", "demo-r3", "--dry-run"); r.code != 0 {
			t.Errorf("%s dry run of one attempt: exit %d %s", which, r.code, r.stderr)
		}
	}
}
