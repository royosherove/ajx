package cli

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	ajx "github.com/royosherove/ajx"
	"github.com/royosherove/ajx/internal/update"
)

// releaseFolder writes what a public release serves for one version: the
// metadata `ajx update` reads and the package the installer unpacks. The
// "program" is a script that answers `version` like the real one.
func releaseFolder(t *testing.T, dir, version, commit, skillText string) {
	t.Helper()
	target := runtime.GOOS + "-" + runtime.GOARCH
	program := fmt.Sprintf("#!/bin/sh\nprintf '%%s\\n' '{\"implementation\": \"go\", \"build\": \"%s\", \"version\": \"%s\"}'\n", commit, version)
	manifest := fmt.Sprintf(`{"package_format": 1, "commit": %q, "version": %q}`+"\n", commit, version)
	files := []struct{ name, text string }{
		{"ajx", program}, {"skill/bin/ajx", program}, {"PACKAGE_FORMAT", "1\n"},
		{"BUILD_COMMIT", commit + "\n"}, {"build.json", manifest}, {"skill/SKILL.md", skillText},
		{"skill/prompts/p.md", "p\n"}, {"skill/schemas/s.json", "{}\n"}, {"skill/references/r.md", "r\n"},
		{"skill/assets/a.txt", "a\n"}, {"skill/examples/e.md", "e\n"},
	}
	var archive bytes.Buffer
	zipped := gzip.NewWriter(&archive)
	writer := tar.NewWriter(zipped)
	tree := t.TempDir()
	for _, file := range files {
		mode := int64(0o644)
		if strings.HasSuffix(file.name, "ajx") {
			mode = 0o755
		}
		header := &tar.Header{Name: "ajx-" + target + "/" + file.name, Mode: mode, Size: int64(len(file.text)), Typeflag: tar.TypeReg}
		if err := writer.WriteHeader(header); err != nil {
			t.Fatal(err)
		}
		writer.Write([]byte(file.text))
		if rest, ok := strings.CutPrefix(file.name, "skill/"); ok {
			os.MkdirAll(filepath.Dir(filepath.Join(tree, rest)), 0o755)
			os.WriteFile(filepath.Join(tree, rest), []byte(file.text), 0o644)
		}
	}
	writer.Close()
	zipped.Close()
	hash, err := update.SkillHash(os.DirFS(tree))
	if err != nil {
		t.Fatal(err)
	}
	metadata, _ := json.Marshal(update.Release{Schema: 1, Version: version, Commit: commit, SkillHash: hash})
	assets := map[string][]byte{
		"VERSION": []byte("v" + version + "\n"), "RELEASE.json": metadata,
		"ajx-" + target + ".tar.gz": archive.Bytes(),
	}
	var sums string
	for name, data := range assets {
		sums += fmt.Sprintf("%x  %s\n", sha256.Sum256(data), name)
	}
	assets["SHA256SUMS"] = []byte(sums)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, data := range assets {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// One installation taken through a CLI-only update and then a full one, against
// a localhost stand-in for the release server and the real installer.
func TestUpdateNoticesAnOlderProgramInsideTheSkill(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the installer needs a POSIX shell")
	}
	home := offline(t)
	oldCommit, newCommit := strings.Repeat("a", 40), strings.Repeat("b", 40)
	// Both releases ship the same instructions, as v1.2.0 to v1.2.2 did: only
	// the program changed. This test binary plays the newer CLI.
	releases := t.TempDir()
	releaseFolder(t, filepath.Join(releases, "v1.0.0"), "1.0.0", oldCommit, "# AJX\n")
	releaseFolder(t, filepath.Join(releases, "v"+ajx.Version), ajx.Version, newCommit, "# AJX\n")
	latest := "v" + ajx.Version
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := strings.Replace(r.URL.Path, "/latest/download/", "/download/"+latest+"/", 1)
		http.ServeFile(w, r, filepath.Join(releases, strings.TrimPrefix(path, "/download/")))
	}))
	defer server.Close()

	script := filepath.Join(t.TempDir(), "install.sh")
	if err := os.WriteFile(script, []byte(ajx.Installer), 0o600); err != nil {
		t.Fatal(err)
	}
	installs := 0
	install := func(version string, more ...string) error {
		installs++
		args := append([]string{script, "--package-dir", filepath.Join(releases, "v"+version), "--no-path"}, more...)
		command := exec.Command("/bin/bash", args...)
		command.Env = []string{"HOME=" + home, "PATH=/usr/bin:/bin", "TMPDIR=" + t.TempDir()}
		if output, err := command.CombinedOutput(); err != nil {
			return fmt.Errorf("%w: %s", err, output)
		}
		return nil
	}
	oldLatest, oldInstall, oldInteractive, oldBuild := latestRelease, installUpdate, interactive, Build
	t.Cleanup(func() {
		latestRelease, installUpdate, interactive, Build = oldLatest, oldInstall, oldInteractive, oldBuild
	})
	latestRelease = func() (update.Release, error) { return update.Latest(server.Client(), server.URL) }
	interactive = func() bool { return false }
	installUpdate = func(release update.Release, options updateInstallOptions, stdout, stderr io.Writer) error {
		more := []string{"--update", "--compact-summary"}
		if options.CLIOnly {
			more = append(more, "--no-skills")
		}
		return install(release.Version, more...)
	}
	root := filepath.Join(home, ".local/share/ajx")
	build := func(path string) string {
		t.Helper()
		output, err := exec.Command(path, "version", "--json").Output()
		var answer struct{ Build string }
		if err != nil || json.Unmarshal(output, &answer) != nil {
			t.Fatalf("%s: %v %s", path, err, output)
		}
		return answer.Build
	}
	skills := []string{".agents/skills/ajx/bin/ajx", ".claude/skills/ajx/bin/ajx", ".kiro/skills/ajx/bin/ajx"}
	programs := func(cli, skill string) {
		t.Helper()
		if got := build(filepath.Join(home, ".local/bin/ajx")); got != cli {
			t.Fatalf("CLI is build %s, want %s", got, cli)
		}
		for _, path := range skills {
			if got := build(filepath.Join(home, path)); got != skill {
				t.Fatalf("%s is build %s, want %s", path, got, skill)
			}
		}
	}
	status := func(args ...string) map[string]any {
		t.Helper()
		code, output, errors := run(t, append([]string{"update", "--json"}, args...)...)
		if code != 0 {
			t.Fatalf("%v: %d %s %s", args, code, output, errors)
		}
		return decode(t, output)
	}

	// An old release, then the documented CLI-only update to the new one.
	if err := install("1.0.0"); err != nil {
		t.Fatal(err)
	}
	Build = oldCommit
	code, output, errors := run(t, "update", "--cli-only")
	if code != 0 || installs != 2 || !strings.Contains(output, "its own ajx, the one agents run, is still 1.0.0") {
		t.Fatalf("CLI-only update: %d %d %s %s", code, installs, output, errors)
	}
	programs(newCommit, oldCommit)

	// The CLI on PATH is now the new build; the program agents run is not.
	Build = newCommit
	for _, flags := range [][]string{{"--check"}, {"--cli-only"}} {
		code, output, errors = run(t, append([]string{"update"}, flags...)...)
		if code != 0 || strings.Contains(output, "CLI and skill are up to date") || !strings.Contains(output, "1.0.0") || installs != 2 {
			t.Fatalf("%v hid the older skill program: %d %d %s %s", flags, code, installs, output, errors)
		}
	}
	doc := status("--check")
	state := doc["status"].(map[string]any)
	if state["cli_update_available"] != false || state["skill_update_available"] != true ||
		state["skill_cli_update_available"] != true || state["skill_cli_version"] != "1.0.0" ||
		state["skill_cli_build"] != oldCommit || !strings.Contains(doc["message"].(string), "1.0.0") {
		t.Fatalf("JSON check hid the older skill program: %v", doc)
	}
	if doc = status("--cli-only"); doc["updated"] != false || !strings.Contains(doc["message"].(string), "still 1.0.0") {
		t.Fatalf("CLI-only was not truthful: %v", doc)
	}
	// Asked from the skill's own (old) program: the same difference is named.
	Build = oldCommit
	if state = status("--check")["status"].(map[string]any); state["skill_cli_update_available"] != true {
		t.Fatalf("the skill's own program hid its age: %v", state)
	}
	Build = newCommit
	programs(newCommit, oldCommit)

	// A full update repairs it, in every agent folder.
	if doc = status("--yes"); doc["updated"] != true || installs != 3 {
		t.Fatalf("update did not repair the skill: %d %v", installs, doc)
	}
	programs(newCommit, newCommit)
	pointer, err := filepath.EvalSymlinks(filepath.Join(root, "current"))
	selected, err2 := filepath.EvalSymlinks(filepath.Join(root, "cli-current"))
	if err != nil || err2 != nil || pointer != selected {
		t.Fatalf("CLI and skill select different versions: %s %s %v %v", pointer, selected, err, err2)
	}

	// Nothing differs any more: every form says so and changes nothing.
	for _, flags := range [][]string{{"--check"}, {}, {"--with-skills"}, {"--cli-only"}, {"--yes"}} {
		code, output, errors = run(t, append([]string{"update"}, flags...)...)
		if code != 0 || installs != 3 || !strings.Contains(output, "AJX CLI and skill are up to date ("+ajx.Version+")") {
			t.Fatalf("%v changed a current installation: %d %d %s %s", flags, code, installs, output, errors)
		}
	}
	state = status("--check")["status"].(map[string]any)
	if state["skill_update_available"] != false || state["skill_cli_update_available"] != false ||
		state["skill_cli_version"] != ajx.Version {
		t.Fatalf("current installation: %v", state)
	}

	// An older release as "latest" (a withdrawn release) downgrades nothing.
	latest = "v1.0.0"
	if doc = status("--yes"); doc["updated"] != false || installs != 3 {
		t.Fatalf("downgraded: %d %v", installs, doc)
	}
}
