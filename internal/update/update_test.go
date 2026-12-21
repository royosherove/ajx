package update

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"testing/fstest"
)

func TestLatestUsesPinnedAnonymousAssetsAndChecksums(t *testing.T) {
	release := Release{1, "1.2.3", strings.Repeat("a", 40), strings.Repeat("b", 64)}
	payload, _ := json.Marshal(release)
	version := []byte("v1.2.3\n")
	assets := map[string][]byte{
		"/latest/download/VERSION":      version,
		"/download/v1.2.3/RELEASE.json": payload,
		"/download/v1.2.3/SHA256SUMS": []byte(fmt.Sprintf("%x  VERSION\n%x  RELEASE.json\n",
			sha256.Sum256(version), sha256.Sum256(payload))),
	}
	var requests []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" {
			t.Error("release request carried credentials")
		}
		requests = append(requests, r.URL.Path)
		if value, ok := assets[r.URL.Path]; ok {
			w.Write(value)
		} else {
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	got, err := Latest(server.Client(), server.URL)
	if err != nil || got != release || len(requests) != 3 {
		t.Fatalf("release %v, requests %v, error %v", got, requests, err)
	}
	assets["/download/v1.2.3/RELEASE.json"] = []byte(`{"schema":1}`)
	if _, err := Latest(server.Client(), server.URL); err == nil || !strings.Contains(err.Error(), "checksum") {
		t.Fatalf("accepted corrupt metadata: %v", err)
	}
}

func TestInvalidAndMissingReleaseAssetsFailWithoutFallback(t *testing.T) {
	for _, version := range []string{"../../main", "v1.2.3-rc1", "v1.2.3/other"} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprintln(w, version)
		}))
		_, err := Latest(server.Client(), server.URL)
		server.Close()
		if err == nil {
			t.Fatalf("accepted %q", version)
		}
	}
	data := []byte("ok")
	sum := fmt.Sprintf("%x  VERSION\n", sha256.Sum256(data))
	if verify([]byte(sum+sum), data, "VERSION") == nil {
		t.Fatal("accepted duplicate checksum")
	}
	if verify(nil, data, "VERSION") == nil {
		t.Fatal("accepted missing checksum")
	}
}

func skill(t *testing.T, home string) string {
	t.Helper()
	root := filepath.Join(home, ".local/share/ajx/current/skill")
	for _, part := range []string{"prompts", "schemas", "references", "assets", "examples"} {
		if err := os.MkdirAll(filepath.Join(root, part), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "SKILL.md"), []byte("Use AJX"), 0o644); err != nil {
		t.Fatal(err)
	}
	program(t, home, "1.2.3", strings.Repeat("a", 40))
	return root
}

// program records which build the ajx inside the installed skill is, the way
// the installer's package does.
func program(t *testing.T, home, version, commit string) {
	t.Helper()
	folder := filepath.Join(home, ".local/share/ajx/current")
	for name, text := range map[string]string{
		"BUILD_COMMIT": commit + "\n",
		"build.json":   fmt.Sprintf(`{"commit": %q, "version": %q}`, commit, version),
	} {
		if err := os.WriteFile(filepath.Join(folder, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestInspectSeparatesCLIAndSkillAndNeverDowngrades(t *testing.T) {
	home := t.TempDir()
	path := skill(t, home)
	hash, err := SkillHash(os.DirFS(path))
	if err != nil {
		t.Fatal(err)
	}
	release := Release{1, "1.2.3", strings.Repeat("a", 40), hash}
	for _, tc := range []struct {
		version, build, skill string
		cli, changed, ahead   bool
	}{
		{"1.2.2", "old", hash, true, false, false},
		{"1.2.3", release.Commit, hash, false, false, false},
		{"1.2.3", release.Commit, strings.Repeat("b", 64), false, true, false},
		{"1.2.3", "other", hash, true, false, false},
		{"1.3.0", "newer", strings.Repeat("b", 64), false, false, true},
	} {
		release.SkillHash = tc.skill
		got, err := Inspect(release, tc.version, tc.build, home)
		if err != nil || got.CLIAvailable != tc.cli || got.SkillAvailable != tc.changed || got.Ahead != tc.ahead {
			t.Fatalf("%+v: %+v, %v", tc, got, err)
		}
	}
	got, err := Inspect(release, "1.2.3", release.Commit, t.TempDir())
	if err != nil || got.SkillInstalled || !got.SkillAvailable {
		t.Fatalf("missing skill: %+v %v", got, err)
	}
}

func TestInspectComparesTheProgramInsideTheSkill(t *testing.T) {
	home := t.TempDir()
	path := skill(t, home)
	hash, err := SkillHash(os.DirFS(path))
	if err != nil {
		t.Fatal(err)
	}
	commit, other := strings.Repeat("a", 40), strings.Repeat("c", 40)
	release := Release{1, "1.2.3", commit, hash}
	folder := filepath.Dir(path)
	for _, tc := range []struct {
		name                  string
		setup                 func()
		current, build        string
		version, skillBuild   string
		stale, offered, ahead bool
	}{
		{"same build", func() { program(t, home, "1.2.3", commit) }, "1.2.3", commit, "1.2.3", commit, false, false, false},
		{"older program after a CLI-only update", func() { program(t, home, "1.2.2", other) }, "1.2.3", commit, "1.2.2", other, true, true, false},
		{"older program, asked by that program", func() { program(t, home, "1.2.2", other) }, "1.2.2", other, "1.2.2", other, true, true, false},
		{"same version, other build", func() { program(t, home, "1.2.3", other) }, "1.2.3", commit, "1.2.3", other, true, true, false},
		{"newer program is never downgraded", func() { program(t, home, "1.3.0", other) }, "1.2.3", commit, "1.3.0", other, false, false, false},
		{"newer CLI is never downgraded", func() { program(t, home, "1.2.2", other) }, "1.3.0", "dev", "1.2.2", other, false, false, true},
		{"release before build.json", func() { program(t, home, "1.2.2", other); os.Remove(filepath.Join(folder, "build.json")) },
			"1.2.3", commit, "", other, true, true, false},
		{"build.json names another commit", func() {
			program(t, home, "1.2.2", other)
			os.WriteFile(filepath.Join(folder, "BUILD_COMMIT"), []byte(commit+"\n"), 0o644)
		}, "1.2.3", commit, "", commit, false, false, false},
		{"build.json is not JSON", func() {
			program(t, home, "1.2.2", other)
			os.WriteFile(filepath.Join(folder, "build.json"), []byte("{"), 0o644)
		}, "1.2.3", commit, "", other, true, true, false},
		{"no build record", func() { os.Remove(filepath.Join(folder, "BUILD_COMMIT")) }, "1.2.3", commit, "", "", true, true, false},
		{"build record is a folder", func() {
			os.Remove(filepath.Join(folder, "BUILD_COMMIT"))
			os.Mkdir(filepath.Join(folder, "BUILD_COMMIT"), 0o755)
		}, "1.2.3", commit, "", "", true, true, false},
		{"build record is a pipe", func() { // must not wait for a writer
			os.Remove(filepath.Join(folder, "BUILD_COMMIT"))
			if err := syscall.Mkfifo(filepath.Join(folder, "BUILD_COMMIT"), 0o644); err != nil {
				t.Fatal(err)
			}
		}, "1.2.3", commit, "", "", true, true, false},
		{"damaged build record", func() {
			os.Remove(filepath.Join(folder, "BUILD_COMMIT"))
			program(t, home, "1.2.3", commit)
			os.WriteFile(filepath.Join(folder, "BUILD_COMMIT"), []byte("not a commit\n"), 0o644)
		}, "1.2.3", commit, "", "", true, true, false},
	} {
		tc.setup()
		got, err := Inspect(release, tc.current, tc.build, home)
		if err != nil || got.SkillCLIVersion != tc.version || got.SkillCLIBuild != tc.skillBuild ||
			got.SkillCLIAvailable != tc.stale || got.SkillAvailable != tc.offered || got.Ahead != tc.ahead {
			t.Errorf("%s: %+v, %v", tc.name, got, err)
		}
	}
	// No managed skill: nothing to compare, and the skill itself is offered.
	got, err := Inspect(release, "1.2.3", commit, t.TempDir())
	if err != nil || got.SkillCLIAvailable || got.SkillCLIBuild != "" || !got.SkillAvailable {
		t.Fatalf("missing skill: %+v %v", got, err)
	}
}

func TestSkillHashIgnoresCLIAndDetectsInstructionChanges(t *testing.T) {
	tree := fstest.MapFS{
		"SKILL.md": {Data: []byte("Use AJX")},
		"prompts":  {Mode: os.ModeDir}, "schemas": {Mode: os.ModeDir},
		"references": {Mode: os.ModeDir}, "assets": {Mode: os.ModeDir},
		"examples": {Mode: os.ModeDir},
		"bin/ajx":  {Data: []byte("old binary")},
	}
	first, err := SkillHash(tree)
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.New()
	fileHash := sha256.Sum256([]byte("Use AJX"))
	digest.Write([]byte("SKILL.md\x00"))
	digest.Write(fileHash[:])
	if first != hex.EncodeToString(digest.Sum(nil)) {
		t.Fatal("unexpected hash format")
	}
	tree["bin/ajx"].Data = []byte("new binary")
	second, _ := SkillHash(tree)
	if first != second {
		t.Fatal("CLI changes affected skill content hash")
	}
	tree["SKILL.md"].Data = []byte("New instructions")
	second, _ = SkillHash(tree)
	if first == second {
		t.Fatal("missed changed skill")
	}
}
