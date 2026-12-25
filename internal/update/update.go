// Package update checks public release assets without GitHub credentials.
package update

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/royosherove/ajx/internal/util"
)

const Releases = "https://github.com/royosherove/ajx/releases"

var versionRE = regexp.MustCompile(`^v?([0-9]+)\.([0-9]+)\.([0-9]+)$`)
var hashRE = regexp.MustCompile(`^[0-9a-f]{64}$`)
var commitRE = regexp.MustCompile(`^[0-9a-f]{40}$`)

type Release struct {
	Schema    int    `json:"schema"`
	Version   string `json:"version"`
	Commit    string `json:"commit"`
	SkillHash string `json:"skill_sha256"`
}

type Status struct {
	CurrentVersion string  `json:"current_version"`
	CurrentBuild   string  `json:"current_build"`
	Release        Release `json:"release"`
	CLIAvailable   bool    `json:"cli_update_available"`
	SkillAvailable bool    `json:"skill_update_available"`
	SkillInstalled bool    `json:"skill_installed"`
	CurrentSkill   string  `json:"current_skill_sha256"`
	Ahead          bool    `json:"newer_than_release"`
	// The skill carries its own copy of the CLI (skill/bin/ajx), the one agents
	// are told to run. A CLI-only update leaves it at its previous build.
	SkillCLIVersion   string `json:"skill_cli_version"`
	SkillCLIBuild     string `json:"skill_cli_build"`
	SkillCLIAvailable bool   `json:"skill_cli_update_available"`
}

func Client() *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = func(req *http.Request) (*url.URL, error) {
		name := "HTTPS_PROXY" // releases come over https; this one wins in ProxyFromEnvironment
		if os.Getenv(name) == "" {
			name = "https_proxy"
		}
		proxy, err := http.ProxyFromEnvironment(req)
		return util.ReadProxy(name, proxy, err)
	}
	return &http.Client{
		Transport: transport,
		Timeout:   30 * time.Second,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 10 || req.URL.Scheme != "https" {
				return fmt.Errorf("refusing an insecure or excessive release redirect")
			}
			return nil
		},
	}
}

// SkillHash covers the instructions, reports, schemas and examples independently
// of the CLI version, so a CLI-only update can leave an older skill in place.
// The skill's own program (bin/ajx) is not part of it: Inspect compares that
// by build.
func SkillHash(tree fs.FS) (string, error) {
	var paths []string
	for _, part := range []string{"SKILL.md", "prompts", "schemas", "references", "assets", "examples"} {
		err := fs.WalkDir(tree, part, func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.Type()&fs.ModeSymlink != 0 {
				return fmt.Errorf("unexpected symlink in managed skill: %s", path)
			}
			if !entry.IsDir() && !strings.Contains(path, "__pycache__") {
				paths = append(paths, path)
			}
			return nil
		})
		if err != nil {
			return "", err
		}
	}
	sort.Strings(paths)
	hash := sha256.New()
	for _, path := range paths {
		data, err := fs.ReadFile(tree, path)
		if err != nil {
			return "", err
		}
		digest := sha256.Sum256(data)
		hash.Write([]byte(path + "\x00"))
		hash.Write(digest[:])
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

func fetch(client *http.Client, url string) ([]byte, error) {
	response, err := client.Get(url)
	if err != nil {
		return nil, fmt.Errorf("could not check the AJX release: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("release asset unavailable (HTTP %d): %s", response.StatusCode, url)
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, 1<<20+1))
	if err != nil || len(data) > 1<<20 {
		return nil, fmt.Errorf("could not read release metadata safely")
	}
	return data, nil
}

func verify(sums, data []byte, name string) error {
	found := 0
	digest := sha256.Sum256(data)
	for _, line := range strings.Split(string(sums), "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 2 && fields[1] == name {
			found++
			if len(fields) != 2 || fields[0] != hex.EncodeToString(digest[:]) {
				return fmt.Errorf("release checksum mismatch for %s; nothing installed", name)
			}
		}
	}
	if found != 1 {
		return fmt.Errorf("missing or duplicate release checksum for %s", name)
	}
	return nil
}

func Latest(client *http.Client, base string) (Release, error) {
	var release Release
	version, err := fetch(client, base+"/latest/download/VERSION")
	if err != nil {
		return release, err
	}
	tag := strings.TrimSpace(string(version))
	if !strings.HasPrefix(tag, "v") || !versionRE.MatchString(tag) {
		return release, fmt.Errorf("invalid stable release version")
	}
	pinned := base + "/download/" + tag
	sums, err := fetch(client, pinned+"/SHA256SUMS")
	if err != nil {
		return release, err
	}
	if err := verify(sums, version, "VERSION"); err != nil {
		return release, err
	}
	data, err := fetch(client, pinned+"/RELEASE.json")
	if err != nil {
		return release, err
	}
	if err := verify(sums, data, "RELEASE.json"); err != nil {
		return release, err
	}
	if json.Unmarshal(data, &release) != nil || release.Schema != 1 ||
		release.Version != strings.TrimPrefix(tag, "v") ||
		!hashRE.MatchString(release.SkillHash) || !commitRE.MatchString(release.Commit) {
		return Release{}, fmt.Errorf("invalid release metadata; nothing installed")
	}
	return release, nil
}

func compareVersions(a, b string) (int, error) {
	left, right := versionRE.FindStringSubmatch(a), versionRE.FindStringSubmatch(b)
	if left == nil || right == nil {
		return 0, fmt.Errorf("cannot compare non-stable AJX versions")
	}
	for i := 1; i <= 3; i++ {
		x, ex := strconv.ParseUint(left[i], 10, 32)
		y, ey := strconv.ParseUint(right[i], 10, 32)
		if ex != nil || ey != nil {
			return 0, fmt.Errorf("invalid AJX version number")
		}
		if x < y {
			return -1, nil
		}
		if x > y {
			return 1, nil
		}
	}
	return 0, nil
}

func Inspect(release Release, current, build, home string) (Status, error) {
	state := Status{CurrentVersion: current, CurrentBuild: build, Release: release}
	comparison, err := compareVersions(current, release.Version)
	if err != nil {
		return state, err
	}
	state.Ahead = comparison > 0
	state.CLIAvailable = comparison < 0 || (comparison == 0 && build != release.Commit)
	skill := filepath.Join(home, ".local", "share", "ajx", "current", "skill")
	if _, err := os.Stat(skill); err == nil {
		state.SkillInstalled = true
		state.CurrentSkill, err = SkillHash(os.DirFS(skill))
		if err != nil {
			return state, fmt.Errorf("cannot inspect the installed skill: %w", err)
		}
	} else if !os.IsNotExist(err) {
		return state, err
	}
	if state.SkillInstalled {
		state.SkillCLIVersion, state.SkillCLIBuild = skillProgram(filepath.Dir(skill))
		// An unreadable build counts as different: a full update repairs it.
		// A skill program of a newer version than the release is not offered
		// a downgrade.
		newer := false
		if order, err := compareVersions(state.SkillCLIVersion, release.Version); err == nil {
			newer = order > 0
		}
		state.SkillCLIAvailable = !state.Ahead && !newer && state.SkillCLIBuild != release.Commit
	}
	state.SkillAvailable = !state.Ahead && (state.CurrentSkill != release.SkillHash || state.SkillCLIAvailable)
	return state, nil
}

// skillProgram reads which build the program inside an installed skill is. The
// installer checked BUILD_COMMIT against that program; build.json adds the
// version, and is trusted only when it names the same commit.
func skillProgram(folder string) (version, build string) {
	if data, err := readSmall(filepath.Join(folder, "BUILD_COMMIT")); err == nil {
		build = strings.TrimSpace(string(data))
	}
	if !commitRE.MatchString(build) {
		return "", ""
	}
	var manifest struct{ Commit, Version string }
	if data, err := readSmall(filepath.Join(folder, "build.json")); err == nil &&
		json.Unmarshal(data, &manifest) == nil && manifest.Commit == build &&
		versionRE.MatchString(manifest.Version) && !strings.HasPrefix(manifest.Version, "v") {
		version = manifest.Version
	}
	return version, build
}

func readSmall(path string) ([]byte, error) {
	// A regular file only: a pipe or device here must not hold the update.
	if info, err := os.Lstat(path); err != nil || !info.Mode().IsRegular() {
		return nil, fmt.Errorf("not a regular file: %s", path)
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	return io.ReadAll(io.LimitReader(file, 1<<16))
}
