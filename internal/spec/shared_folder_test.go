package spec

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func laidOut(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for name, text := range files {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(root, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// The output folder can be the project's own reports/: what git tracks there is in the workspace, what ajx wrote is not, and the rest is named.
// Python: test_fixture_copy.py.
func TestTheFilesOfAFolderThatAjxWritesTo(t *testing.T) {
	repo := Resolve(t.TempDir())
	plan := func(trial, out string) string {
		return `{"trial_file": "` + repo + "/" + trial + `", "output_dir": "` + repo + "/" + out + `"}`
	}
	laidOut(t, repo, map[string]string{"a.txt": "a", "reports/template.html": "t", "reports/css/a.css": "c", "reports/note.md": "n", "reports/run.log": "[10:00:00] [a-r1] stage prepare: running", "reports/app.log": "[ci] stage one", "reports/index.earlier-2.html": "<small>Agent Journey Experience</small>", "reports/ci-summary.earlier-2.md": "## AJX: ✅ passed\nmine", "reports/ci-doctor.earlier.txt": "go 1.27.5 (ajx 1.2.3)\nmine", "reports/u/junit.xml": `<testsuite errors="0" name="ajx.x.runs">`, "reports/kept.md": "k",
		"reports/junit.xml": "<testsuites/>", "reports/ci-summary.md": "mine", "reports/ci-result.json": `{"decision": "passed","tool": {"name":"ajx"}}`, "reports/synthesis/a.md": "s", "reports/hw/synthesis/synthesize.tcl": "own", "reports/u/verify.json": `{"checks_with_auth_errors": "own"}`, "reports/synthesis/clusters.json": `{"reporter": {"timed_out": 1}}`, "reports/synthesis/synthesize.stderr.txt": "ajx",
		"reports/matrix-plan.json": plan("t/trial.toml", "reports"), "reports/matrix.md": "# AJX matrix: x\r\n\r\nTask prompt sha256 `", "reports/runs/a-r1/state.json": `{"stages": {"archive": {}}}`, "reports/runs/a-r1/report.html": "ajx", "reports/runs/b-r1/report.html": "<title>demo: product asks</title>",
		"reports/input-files.json": `{"recorded_at": "2026-12-28T00:00:00Z", "ajx_files": [], "files": {"fixture": {"reports/template.html": "x", "reports/css/a.css": "x", "reports/latest/a.css": "x", "reports/junit.xml": "x", "reports/synthesis/a.md": "x", "reports/hw/synthesis/synthesize.tcl": "x", "reports/u/verify.json": "x", "reports/kept.md": "x"}}}`, "reports/late.md": "a note on the first attempt",
		"reports/aside/a-r1-old/state.json": `{"stages": {"archive": {}}}`, "reports/aside/a-r1-old/report.html": "ajx", "reports/aside/a-r1-old/run.json": "{}", "reports/aside/a-r1-old/workspace/x": "ajx",
		"t4/trial.toml": "[trial]\noutput_dir = \"../results\"\n", "results/own.txt": "o", "results/notes-r1/.gitignore": "*.tmp", "results/notes-r1/x.txt": "x", "results/share/issue.md": "ajx", "results/replaced/a-r1-0a1b2c3d/verify.json": "ajx", "results/input-files.json": `{"recorded_at": "2026-12-28T00:00:00Z", "ajx_files": ["../results/share/issue.md"], "files": {}}`, "results/matrix-plan.json": plan("t4/trial.toml", "before"), "results/runs/a-r1/state.json": `{"stages": {"archive": {}}}`,
		"t/trial.toml": "", "t/ajx-reports/p/old/matrix-plan.json": plan("t/trial.toml", "t/ajx-reports/p/old"), "t/ajx-reports/mine.txt": "m",
		"shared/data.csv": "d", "shared/matrix-plan.json": plan("t2/trial.toml", "shared"), "shared/runs/a-r1/state.json": `{"stages": {"archive": {}}}`,
		"docs/moved/matrix-plan.json": plan("gone/trial.toml", "gone/ajx-reports/p/x"), "docs/moved/runs/a-r1/state.json": "{}",
		"docs/loose/matrix-plan.json": plan("gone/trial.toml", "gone/ajx-reports/p/y"),
		"t3/trial.toml":               "", "t3/ajx-reports/p/x/matrix-plan.json": plan("t2/trial.toml", "t2/ajx-reports/p/x")})
	for name, to := range map[string]string{"page.html": "reports/template.html", "last.html": "reports/runs/a-r1/report.html", "reports/latest": "css"} {
		if err := os.Symlink(to, filepath.Join(repo, name)); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chtimes(repo+"/reports/app.log", time.Unix(0, 0), time.Unix(0, 0)); err != nil { // else this command can be printing there
		t.Fatal(err)
	}
	for _, args := range []string{"init -q", "add -f .", "rm -q --cached -r reports/note.md reports/run.log reports/app.log reports/kept.md reports/ci-summary.md docs/loose"} {
		if out, err := exec.Command("git", append([]string{"-C", repo}, strings.Fields(args)...)...).CombinedOutput(); err != nil {
			t.Fatalf("%s: %s", args, out)
		}
	}
	sp := M{"path": repo + "/t/trial.toml", "task": M{"fixture_dir": repo}, "trial": M{"output_dir": repo + "/reports", "workspace_root": repo + "/../ws"}}
	leaveOut := FixtureLeavesOut(sp)
	for _, one := range []struct {
		path string
		want bool
	}{
		{"a.txt", false}, {"page.html", false}, {"last.html", true}, {"reports", false}, {"reports/template.html", false}, {"reports/css", false}, {"reports/latest", false}, {"reports/css/a.css", false},
		{"reports/note.md", true}, {"reports/index.earlier-2.html", true}, {"reports/ci-summary.earlier-2.md", true}, {"reports/ci-doctor.earlier.txt", true}, {"reports/u/junit.xml", true}, {"reports/kept.md", false}, {"reports/junit.xml", false}, {"reports/ci-summary.md", true}, {"reports/ci-result.json", true}, {"reports/synthesis", false}, {"reports/synthesis/a.md", false}, {"reports/hw/synthesis/synthesize.tcl", false}, {"reports/u/verify.json", false}, {"reports/synthesis/clusters.json", true}, {"reports/synthesis/synthesize.stderr.txt", true}, {"reports/matrix-plan.json", true}, {"reports/matrix.md", true}, {"reports/runs", true}, {"reports/runs/a-r1/state.json", true}, {"reports/runs/b-r1", true}, {"reports/late.md", true}, {"reports/aside", true}, {"results", false}, {"results/own.txt", false}, {"results/notes-r1", false}, {"results/notes-r1/x.txt", false}, {"results/share", true}, {"results/replaced", true}, {"results/runs", true}, // also when they are committed
		{"t/ajx-reports", true}, {"t/ajx-reports/mine.txt", true}, // the default folder: as before
		{"shared", false}, {"shared/data.csv", false}, {"shared/matrix-plan.json", true}, {"shared/runs", true},
		{"docs/moved", false}, {"docs/moved/runs/a-r1/state.json", false}, {"docs/loose", true}, {"t3/ajx-reports/p/x", true},
	} {
		if got := leaveOut(filepath.Join(repo, one.path)); got != one.want {
			t.Errorf("%s: left out %v, want %v", one.path, got, one.want)
		}
	}
	want := "where ajx writes or wrote reports, the workspace gets only those of your files that git tracked before the first attempt. Not in it: docs/loose/, reports/app.log, reports/ci-summary.md, reports/late.md, reports/note.md. " +
		"If the task or a check needs one, put it into another folder, or before the first attempt type `git add -f` for it" + onlyTracked
	if got := LeftOutNotes(sp); len(got) != 2 || got[0] != want || got[1] != "git tracks these reports of earlier attempts, so the workspace gets them and the worker can read them: docs/moved/. If it must not, move them out of "+repo {
		t.Errorf("%q", got)
	}
	laidOut(t, repo, map[string]string{"reports/input-files.json": `{"recorded_at": "2026-12-28T00:00:00Z", "ajx_files": [], "files": {"trial": {"task-prompt.md": "x"}, "fixture": null}}`})
	if FixtureLeavesOut(sp)(repo + "/reports/template.html") {
		t.Error("with too many files to write down, none is there")
	}
	look, err := LookAtProject(sp, false)
	if err != nil || look.marks["reports/template.html"] == "" || look.marks["reports/matrix.md"]+look.marks["reports/synthesis/clusters.json"] != "" || look.marks["reports/junit.xml"] == "" || look.marks["reports/synthesis/a.md"] == "" {
		t.Error("the look at the project takes a report for the person's file, or misses theirs", err)
	}
	plain := M{"path": repo + "/t/trial.toml", "task": M{"fixture_dir": repo + "/t"}, "trial": M{"output_dir": repo + "/t/ajx-reports/p/old", "workspace_root": repo + "/../ws"}}
	if got := LeftOutNotes(plain); len(got) != 0 { // the default folder
		t.Errorf("%q", got)
	}
}

// Python: test_cargo_folder.py.
func TestOneCargoFolderForAllProjectsIsTold(t *testing.T) {
	root := Resolve(t.TempDir())
	for _, name := range []string{"CARGO_TARGET_DIR", "CARGO_BUILD_TARGET_DIR", "CARGO_BUILD_BUILD_DIR"} {
		t.Setenv(name, "")
	}
	laidOut(t, root, map[string]string{"app/apps/desktop/src-tauri/Cargo.toml": "", "web/node_modules/x/Cargo.toml": ""})
	for _, one := range []struct {
		name, project, home, own string
		shell, trial             [2]string
		folder, cure             string
	}{
		{name: "nothing set"},
		{name: "shell", shell: [2]string{"CARGO_TARGET_DIR", root + "/all"}, folder: root + "/all (CARGO_TARGET_DIR)", cure: "CARGO_TARGET_DIR"},
		{name: "no Rust", project: "web", shell: [2]string{"CARGO_TARGET_DIR", root + "/all"}},
		{name: "the cure", shell: [2]string{"CARGO_TARGET_DIR", root + "/all"}, trial: [2]string{"CARGO_TARGET_DIR", "target"}},
		{name: "in the project", shell: [2]string{"CARGO_TARGET_DIR", root + "/app/target"}},
		{name: "settings", home: "target-dir = 'all'", folder: root + "/all (target-dir in " + root + "/ch/config.toml)", cure: "CARGO_TARGET_DIR"},
		{name: "settings, the cure", home: "target-dir = 'all'", trial: [2]string{"CARGO_TARGET_DIR", "target"}},
		{name: "build-dir", home: "build-dir = '/all'", trial: [2]string{"CARGO_TARGET_DIR", "target"}, folder: "/all (build-dir in " + root + "/ch/config.toml)", cure: "CARGO_BUILD_BUILD_DIR"},
		{name: "build-dir for each place", home: "target-dir = '/all'\nbuild-dir = '/all/{workspace-path-hash}'"},
		{name: "the project's own wins", home: "target-dir = '/all'", own: "target-dir = 'out'"},
		{name: "broken settings", home: "target-dir = "},
	} {
		t.Run(one.name, func(t *testing.T) {
			t.Setenv("CARGO_HOME", root+"/ch")
			laidOut(t, root, map[string]string{"ch/config.toml": "[build]\n" + one.home + "\n", "app/.cargo/config.toml": "[build]\n" + one.own + "\n"})
			if one.shell[0] != "" {
				t.Setenv(one.shell[0], one.shell[1])
			}
			sp := M{"path": root + "/t/trial.toml", "task": M{"fixture_dir": root + "/" + map[bool]string{true: "web", false: "app"}[one.project == "web"]},
				"trial": M{"output_dir": root + "/t/out", "workspace_root": root + "/ws"}, "env": M{}}
			if one.trial[0] != "" {
				sp["env"] = M{one.trial[0]: one.trial[1]}
			}
			said := strings.Join(CargoWarnings(sp, []PlanItem{{Cell: M{"id": "a"}, Rep: 1}}), "\n")
			if one.folder == "" && said != "" || !strings.Contains(said, one.folder) || one.cure != "" && !strings.Contains(said, "write "+one.cure+` = "target" under [env]`) {
				t.Errorf("%q", said)
			}
		})
	}
}
