package parity

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// nestedDemo is the layout `ajx init trials/demo --fixture .` writes, once per
// CLI: a repo that is the fixture of the trial inside it. settings replace the
// trial's workspace_root line.
func nestedDemo(t *testing.T, settings func(repo string) string) (base string, repos [2]string, dirs map[string]string) {
	t.Helper()
	base = t.TempDir()
	for i, which := range []string{"py", "go"} {
		repo := filepath.Join(base, which)
		repos[i] = repo
		trial := filepath.Join(repo, "trials", "demo")
		copyTree(t, example("console-demo"), trial)
		for name, text := range map[string]string{"src/a.txt": "a\n", "ajx-reports/mine.txt": "mine\n", "src/runs/mine.txt": "mine\n",
			"trials/demo/.ajx-console/server.json": "{}\n"} {
			if err := os.MkdirAll(filepath.Dir(filepath.Join(repo, name)), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(repo, name), []byte(text), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		data, err := os.ReadFile(filepath.Join(trial, "trial.toml"))
		if err != nil {
			t.Fatal(err)
		}
		text := strings.Replace(string(data), `workspace_root = "/tmp"`, settings(repo), 1)
		text = strings.Replace(text, `fixture_dir = "fixture"`, `fixture_dir = "../.."`, 1)
		if text == string(data) || !strings.Contains(text, `"../.."`) {
			t.Fatal("the demo trial has no workspace_root or fixture_dir line to replace")
		}
		if err := os.WriteFile(filepath.Join(trial, "trial.toml"), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		// A second trial of the same repo, with its own console state.
		other := filepath.Join(repo, "trials", "other")
		copyTree(t, trial, other)
		text = strings.Replace(text, `id = "console-demo"`, `id = "other"`, 1)
		if err := os.WriteFile(filepath.Join(other, "trial.toml"), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(other, ".ajx-console"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(other, ".ajx-console", "server.json"), []byte("{}\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return base, repos, marks("REPO", repos[0], repos[1])
}

const nestedOut = "trials/demo/ajx-reports/orders-cli/console-demo"

// TestParityTrialInsideItsFixture: with the trial inside its fixture, and
// with the workspace root inside it too, both CLIs give every attempt the
// person's files once: no report, no earlier workspace, no console state, and
// the person's own folders named ajx-reports and runs are still there.
func TestParityTrialInsideItsFixture(t *testing.T) {
	for _, c := range []struct {
		name     string
		settings func(repo string, repetitions string) string
	}{
		{"workspaces elsewhere", func(repo, n string) string {
			return `workspace_root = "` + repo + `-ws"` + "\nrepetitions = " + n
		}},
		{"workspace root inside the fixture", func(repo, n string) string { return "workspace_root = \"zwork\"\nrepetitions = " + n }},
	} {
		_, repos, dirs := nestedDemo(t, func(repo string) string { return c.settings(repo, "2") })
		var lists [2]string
		for round, n := range []string{"2", "3"} { // the second run adds an attempt beside the archived ones
			var results [2]result
			for i, which := range []string{"py", "go"} {
				trial := filepath.Join(repos[i], "trials", "demo", "trial.toml")
				if round == 1 {
					data, _ := os.ReadFile(trial)
					os.WriteFile(trial, []byte(strings.Replace(string(data), "repetitions = 2", "repetitions = "+n, 1)), 0o644)
				}
				// The other trial of this repo runs first: its reports are not this trial's starting files.
				if r := runCLI(t, which, repos[i], "run", filepath.Join(repos[i], "trials", "other", "trial.toml"), "--no-synthesis"); r.code != 0 {
					t.Fatalf("%s: %s other trial: exit %d\n%s", c.name, which, r.code, r.stderr)
				}
				results[i] = runCLI(t, which, repos[i], "run", trial, "--no-synthesis")
				if results[i].code != 0 {
					t.Fatalf("%s: %s run %d: exit %d\n%s", c.name, which, round+1, results[i].code, results[i].stderr)
				}
				var lines []string
				for _, name := range listFiles(t, filepath.Join(repos[i], nestedOut, "runs")) {
					if run, file, ok := strings.Cut(name, "/workspace/"); ok && !strings.Contains(file, "__pycache__") {
						lines = append(lines, run+": "+file)
						for _, own := range []string{"ajx-reports/orders-cli/", ".ajx-console/", "zwork/"} {
							if strings.Contains(file, own) {
								t.Errorf("%s: %s copied ajx's own %s into a workspace: %s", c.name, which, own, name)
							}
						}
					}
				}
				lists[i] = strings.Join(lines, "\n")
				for _, kept := range []string{"demo-r" + n + ": src/a.txt", "demo-r" + n + ": ajx-reports/mine.txt",
					"demo-r" + n + ": src/runs/mine.txt", "demo-r" + n + ": trials/demo/trial.toml", "demo-r" + n + ": trials/other/trial.toml"} {
					if !strings.Contains(lists[i]+"\n", kept+"\n") {
						t.Errorf("%s: %s run %d: the workspace lacks %s", c.name, which, round+1, kept)
					}
				}
			}
			same(t, c.name+": run", results[0], results[1], dirs)
			diff(t, c.name+": workspace files", lists[0], lists[1])
		}
	}
}

// TestParityExpectedPlanThatCannotBeChecked: a plan too large to fingerprint,
// and an empty id, let no run start, in the same words.
func TestParityExpectedPlanThatCannotBeChecked(t *testing.T) {
	_, repos, dirs := nestedDemo(t, func(repo string) string { return `workspace_root = "` + repo + `-ws"` })
	for _, step := range []string{"empty", "too large"} {
		var results [2]result
		for i, which := range []string{"py", "go"} {
			id := ""
			if step == "too large" {
				id = strings.Repeat("ab", 32)
				many := filepath.Join(repos[i], "src", "many")
				os.Mkdir(many, 0o755)
				for n := 0; n < 2001; n++ {
					os.WriteFile(filepath.Join(many, fmt.Sprint(n)), nil, 0o644)
				}
			}
			results[i] = runCLI(t, which, repos[i], "run", filepath.Join(repos[i], "trials", "demo", "trial.toml"), "--expect-plan", id, "--dry-run")
			if results[i].code != 2 {
				t.Errorf("%s: %s exit %d\n%s", step, which, results[i].code, results[i].stderr)
			}
		}
		same(t, step, results[0], results[1], dirs)
	}
}

// TestParityFixtureThatCannotBeCopied: a link that leads back to a folder that
// holds it, and a fixture that is the output folder or the workspace root, end
// at once, the same way in both CLIs, with the setting or the link named and
// nothing left behind.
func TestParityFixtureThatCannotBeCopied(t *testing.T) {
	loop := func(repo string) {
		for _, link := range [][2]string{{"packages/a/node_modules/b", "../../b"}, {"packages/b/node_modules/c", "../../c"},
			{"packages/c/node_modules/a", "../../a"}} {
			if err := os.MkdirAll(filepath.Dir(filepath.Join(repo, link[0])), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(link[1], filepath.Join(repo, link[0])); err != nil {
				t.Fatal(err)
			}
		}
	}
	elsewhere := func(repo string) string { return `workspace_root = "` + repo + `-ws"` }
	for _, c := range []struct {
		name     string
		settings func(repo string) string
		make     func(repo string)
		want     string
		quiet    bool // refused when the trial file is read: nothing on stdout
	}{
		{"linked packages", elsewhere, loop, "trial file error: task.fixture_dir has a link that leads back to a folder that holds it: " +
			"packages/a/node_modules/b/node_modules/c/node_modules/a in ", false},
		{"fixture is the output folder", func(repo string) string { return elsewhere(repo) + "\noutput_dir = \"../..\"" }, nil,
			"trial file error: task.fixture_dir and trial.output_dir are the same folder (", true},
		{"fixture is the workspace root", func(repo string) string { return `workspace_root = "../.."` }, nil,
			"trial file error: task.fixture_dir and trial.workspace_root are the same folder (", true},
	} {
		for _, args := range [][]string{{"validate"}, {"run", "--dry-run"}, {"run", "--no-synthesis"}, {"doctor", "--offline"}} {
			what := c.name + ": " + strings.Join(args, " ")
			_, repos, dirs := nestedDemo(t, c.settings)
			var results [2]result
			for i, which := range []string{"py", "go"} {
				if c.make != nil {
					c.make(repos[i])
				}
				files := func() string {
					var kept []string
					for _, name := range listFiles(t, repos[i]) {
						if !strings.Contains(name, "__pycache__") {
							kept = append(kept, name)
						}
					}
					return strings.Join(kept, "\n")
				}
				before := files()
				// The working folder is the trial folder, so a relative workspace_root is the fixture.
				results[i] = runCLI(t, which, filepath.Join(repos[i], "trials", "demo"), append([]string{args[0], "trial.toml"}, args[1:]...)...)
				r := results[i]
				if r.code != 2 || !strings.Contains(r.stderr, c.want) || (c.quiet && r.stdout != "") {
					t.Errorf("%s: %s exit %d\nstdout: %s\nstderr: %s", what, which, r.code, r.stdout, r.stderr)
				}
				diff(t, what+": "+which+" files after the refusal", before, files())
				if _, err := os.Stat(repos[i] + "-ws"); err == nil {
					t.Errorf("%s: %s made the workspace root", what, which)
				}
			}
			if !c.quiet {
				// validate and doctor print the trial's hash and their own runtime first; the refusal is what must agree.
				results[0].stdout, results[1].stdout = "", ""
			}
			same(t, what, results[0], results[1], dirs)
		}
	}
}
