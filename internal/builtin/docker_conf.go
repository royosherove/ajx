package builtin

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"syscall"

	"github.com/royosherove/ajx/internal/plugin"
	"github.com/royosherove/ajx/internal/util"
)

// The docker runner's own settings. skills/ajx/lib/ajx/builtin/generic.py has the same rules and words.

var dockerKeys = []string{"type", "image", "mounts", "args", "local_transcripts"}

// dockerFlags are docker options people write as a [runner] key.
var dockerFlags = []string{"network", "user", "memory", "cpus", "platform", "hostname", "entrypoint", "gpus"}

// dockerSwitches are the ones that take no value.
var dockerSwitches = []string{"read_only", "privileged", "init"}

var (
	volumeName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]+$`)
	hostPath   = regexp.MustCompile(`^(~|\.\.?)?(/|$)`)
)

// DockerProblems says what docker would not get from a [runner] table with
// type = "docker", or would read as something else than it says. base is the
// folder of trial.toml.
func DockerProblems(conf M, base string) []string {
	var out []string
	for _, key := range util.SortedKeys(conf) {
		if util.Contains(dockerKeys, key) {
			continue
		}
		hint := `docker's own options go into args, as in args = ["--network", "none"]`
		value, isText := conf[key].(string)
		switch {
		case key == "env":
			hint = "the worker's variables go into [env], or into env of the cell"
		case key == "volumes" || key == "mount" || key == "volume":
			hint = `folders go into mounts = ["./data:/data"]`
		case util.Contains(dockerSwitches, key):
			hint = fmt.Sprintf(`write args = ["--%s"]`, strings.ReplaceAll(key, "_", "-"))
		case isText && util.Contains(dockerFlags, key):
			hint = fmt.Sprintf(`write args = ["--%s", "%s"]`, strings.ReplaceAll(key, "_", "-"), value)
		}
		out = append(out, fmt.Sprintf("the docker runner has no setting %s, so docker would not get it: %s", key, hint))
	}
	if image, ok := conf["image"].(string); !ok || strings.TrimSpace(image) == "" {
		out = append(out, "the docker runner needs image, the name of the image to start")
	}
	if _, ok := stringList(conf["args"]); !ok {
		out = append(out, `the docker runner's args must be a list of strings, as in args = ["--network", "none"]`)
	}
	mounts, ok := stringList(conf["mounts"])
	if !ok {
		return append(out, `the docker runner's mounts must be a list of strings, as in mounts = ["./data:/data"]`)
	}
	for _, m := range mounts {
		if _, _, err := mountSource(m, base); err != nil {
			out = append(out, err.Error())
		}
	}
	return out
}

func stringList(v any) ([]string, bool) {
	if v == nil {
		return nil, true
	}
	list, ok := v.([]any)
	var out []string
	for _, x := range list {
		s, isText := x.(string)
		ok = ok && isText
		out = append(out, s)
	}
	return out, ok
}

// mountSource is what docker gets for the left part of a mount, read as docker
// compose reads it: ./x and ../x are beside trial.toml, ~ is the home folder,
// a bare name is a docker volume. path is "" for a volume.
func mountSource(m, base string) (source, path string, err error) {
	parts := strings.Split(m, ":")
	if len(parts) < 2 || len(parts) > 3 || util.Contains(parts, "") || !strings.HasPrefix(parts[1], "/") {
		return "", "", fmt.Errorf(`the mount "%s" must read FOLDER:/PATH/IN/THE/CONTAINER, with :ro after it for a read-only one`, m)
	}
	source = parts[0]
	if hostPath.MatchString(source) {
		if strings.HasPrefix(source, "~") && util.Home() == "" {
			return "", "", fmt.Errorf(`the mount "%s" needs the home folder, and HOME is not set`, m)
		}
		if source = expandUser(source); !strings.HasPrefix(source, "/") {
			source = base + "/" + source
		}
		source = filepath.Clean(source)
		return source, source, nil
	}
	_, statErr := os.Lstat(filepath.Join(base, source))
	if volumeName.MatchString(source) && statErr != nil {
		return source, "", nil
	}
	if volumeName.MatchString(source) {
		return "", "", fmt.Errorf(`the mount "%s" names a docker volume, and %s is also beside trial.toml: write "./%s" for that one, `+
			`or args = ["-v", "%s"] for the volume`, m, source, m, m)
	}
	if strings.ContainsAny(source[:1], "$~") {
		return "", "", fmt.Errorf(`the mount "%s" starts with something ajx does not fill in: write the path itself, or start it with ~/`, m)
	}
	return "", "", fmt.Errorf(`the mount "%s" names neither a docker volume nor a path that ajx reads: write "./%s" for a path beside `+
		"trial.toml, or start it with ~/ or /", m, m)
}

// MissingMounts are the mounts whose folder is not there. docker would make an
// empty one in its place, owned by root.
func MissingMounts(conf M, base string) []string {
	var out []string
	for m, path := range missingMounts(conf, base) {
		out = append(out, fmt.Sprintf(`the mount "%s": %s does not exist (a path that only docker knows goes into args = ["-v", "%s"])`, m, path, m))
	}
	sort.Strings(out)
	return out
}

// missingMounts is the path of each mount that is not there.
func missingMounts(conf M, base string) map[string]string {
	out := map[string]string{}
	mounts, _ := stringList(conf["mounts"])
	for _, m := range mounts {
		_, path, err := mountSource(m, base)
		if err != nil || path == "" {
			continue
		}
		if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
			out[m] = path
		}
	}
	return out
}

// MountsBeside reports a mount of a folder named from trial.toml (./x, ../x).
// An older ajx gave docker something else for it.
func MountsBeside(conf M) bool {
	mounts, _ := stringList(conf["mounts"])
	for _, m := range mounts {
		if strings.HasPrefix(m, ".") {
			return true
		}
	}
	return false
}

// MountLines say what each mount is on this machine: a path, or a docker volume.
func MountLines(conf M, base string) []string {
	var out []string
	mounts, _ := stringList(conf["mounts"])
	for _, m := range mounts {
		source, path, err := mountSource(m, base)
		switch {
		case err != nil:
		case path == "":
			out = append(out, fmt.Sprintf(`mount "%s": the docker volume %s, no folder of yours`, m, source))
		default:
			out = append(out, fmt.Sprintf(`mount "%s": %s`, m, path))
		}
	}
	return out
}

func trialDir(ctx *plugin.Ctx) string {
	if path := util.Str(util.Get(ctx.Spec, "path")); path != "" {
		return filepath.Dir(path)
	}
	return ctx.Workspace
}
