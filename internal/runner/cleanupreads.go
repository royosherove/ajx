package runner

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"

	"github.com/royosherove/ajx/internal/plugin"
	"github.com/royosherove/ajx/internal/spec"
	"github.com/royosherove/ajx/internal/util"
)

// What a command reads that its text does not say: the scripts that it starts, and the
// variables that they or a tool look at. The same rules as cleanup_reads.py.

var (
	commandWord = regexp.MustCompile(`[\w./@-]+`)
	// the file that a tool reads when nobody names one
	toolFiles = map[string][]string{"make": {"GNUmakefile", "makefile", "Makefile"}, "npm": {"package.json"}, "pnpm": {"package.json"},
		"yarn": {"package.json"}, "bun": {"package.json"}, "just": {"justfile", ".justfile"}, "task": {"Taskfile.yml"}, "rake": {"Rakefile"}}
	scriptEnds = []string{"", ".sh", ".py", ".js", ".ts", ".rb", ".mk"}
	// a tool that reads variables of these names, whatever its command says
	toolReads = map[string][2]*regexp.Regexp{
		"docker":    {regexp.MustCompile(`^(?:COMPOSE|DOCKER)_`), saysDocker},
		"terraform": {regexp.MustCompile(`^(?:TF|TERRAGRUNT)_`), regexp.MustCompile(`\b(?:terraform|tofu|terragrunt)\b`)},
		"kube":      {regexp.MustCompile(`^(?:KUBECONFIG$|HELM_)`), regexp.MustCompile(`\b(?:kubectl|helm|kustomize)\b`)},
		"other":     {regexp.MustCompile(`^(?:PULUMI|ANSIBLE|VAGRANT)_`), regexp.MustCompile(`\b(?:pulumi|ansible[\w-]*|vagrant)\b`)},
	}
)

// textsOf are the commands and the text of each file in folder that they, or those
// files, name. shortcut: a name that is put together while it runs is not seen, and no
// more than 500 files of at most 8 MB are read.
func textsOf(folder string, commands ...string) []string {
	texts, dirs, seen := slices.Clone(commands), []string{folder}, map[string]bool{}
	look := func(name string) {
		for _, dir := range slices.Clone(dirs) {
			for _, end := range scriptEnds {
				path := filepath.Join(dir, name+end)
				if filepath.IsAbs(name) {
					path = filepath.Clean(name + end)
				}
				if seen[path] || len(seen) > 100_000 || path != folder && !strings.HasPrefix(path, folder+"/") || strings.HasSuffix(path, ".md") {
					continue
				}
				seen[path] = true
				if st, err := os.Stat(path); err == nil && st.IsDir() && !slices.Contains(dirs, path) && len(dirs) < 10 {
					dirs = append(dirs, path)
				} else if err == nil && st.Mode().IsRegular() && st.Size() <= 8<<20 && len(texts) < 500 {
					if text, err := os.ReadFile(path); err == nil {
						texts = append(texts, string(text))
						if dir := filepath.Dir(path); !slices.Contains(dirs, dir) && len(dirs) < 10 {
							dirs = append(dirs, dir)
						}
					}
				}
			}
		}
	}
	for i := 0; i < len(texts); i++ {
		if len(texts[i]) > 64<<10 { // a program or data: it is searched, and what it names is not read
			continue
		}
		for _, word := range util.Uniq(commandWord.FindAllString(texts[i], -1)) {
			look(word)
			look(filepath.Base(word)) // "$HERE/common.sh"
			look(strings.ReplaceAll(word, ".", "/"))
			for _, file := range toolFiles[word] {
				look(file)
			}
		}
	}
	return texts
}

// ledVariables are the person's variables that lead into the starting files, which the
// [[teardown]] commands or what they start can read. This ajx points them at the
// workspace; one before #224 gave them to the attempt as they are.
func (r *Run) ledVariables(ctx *plugin.Ctx) (names []string) {
	if r.EnvironmentProfile != nil {
		return nil
	}
	var texts []string
	for _, name := range spec.ShellLeadsBack(r.Spec, ctx.Workspace, util.ChildEnv(nil, ctx.UnsetEnv)) {
		if slices.Contains(shellsOwn, name) || !strings.Contains(ctx.CheckEnv[name], ctx.Workspace) { // else the trial sets it
			continue
		}
		if texts == nil {
			for _, cmd := range util.Maps(r.Spec["teardown"]) {
				texts = append(texts, util.S(cmd["run"]))
			}
			texts = textsOf(ctx.Workspace, texts...)
		}
		reads := []*regexp.Regexp{regexp.MustCompile(`(?:^|\W)` + regexp.QuoteMeta(name) + `(?:\W|$)`)}
		for _, tool := range toolReads {
			if tool[0].MatchString(name) {
				reads = append(reads, tool[1])
			}
		}
		if slices.ContainsFunc(reads, func(it *regexp.Regexp) bool { return slices.ContainsFunc(texts, it.MatchString) }) {
			names = append(names, name)
		}
	}
	return names
}

// noteOlderShell keeps which variables make the cleanup of an older ajx's attempt
// uncertain: a later command can run in a shell without them.
func (r *Run) noteOlderShell(ctx *plugin.Ctx) {
	if r.State["shell_led"] == true || r.State["shell_values"] != nil {
		return
	}
	if names := r.ledVariables(ctx); len(names) > 0 {
		r.State["shell_unsure"] = anyList(util.Uniq(append(util.Strings(r.State["shell_unsure"]), names...)))
	}
}

// olderShell says why the cleanup of an older ajx's attempt is not confirmed though its
// commands ended well; "" when nothing speaks against it.
func (r *Run) olderShell() string {
	names := strings.Join(util.Strings(r.State["shell_unsure"]), ", ")
	if names == "" {
		return ""
	}
	return fmt.Sprintf("an older ajx made this attempt and let its commands use %s as your shell has it, with a path into your own project. Now that path leads to the "+
		"workspace, so ajx cannot tell whether the cleanup found what the attempt had made. Look for it yourself (`docker compose ls` names projects; "+
		"one that you started can have the same name), remove what is the attempt's, and then repeat this with --cleaned-by-hand", names)
}

// leftBehind is composeLeft, and what an older ajx's attempt leaves unknown.
func (r *Run) leftBehind(ctx *plugin.Ctx) (left string, answered bool) {
	left, answered = r.composeLeft(ctx)
	if older := r.olderShell(); left == "" {
		left = older
	} else if older != "" {
		left += ". Also, " + older
	}
	return left, answered
}

// missedByContainer: the checks' answer depends on a container that the worker started
// and that cannot be asked truly any more. Two cases: a script of this check speaks of
// compose, which looks for another project in the saved folder; or the workspace was
// copied to another disk, and the container keeps the folder that is gone.
func (r *Run) missedByContainer(check M, ctx *plugin.Ctx) bool {
	home, docker, env := util.S(r.paths()["workspace"]), "", []string{}
	for name, value := range util.ChildEnv(ctx.CheckEnv, ctx.UnsetEnv) {
		if env = append(env, name+"="+value); name == "PATH" {
			docker = dockerIn(value)
		}
	}
	if docker == "" {
		return false
	}
	if text := util.S(check["run"]); text != "" && slices.ContainsFunc(textsOf(ctx.Workspace, text), saysCompose.MatchString) {
		lines, _ := askDocker(docker, env, composeContainers...)
		if own, others := ofHome(lines, []string{home}); own+len(others) > 0 {
			return true
		}
	}
	if !otherDisk(filepath.Dir(home), ctx.Workspace) {
		return false
	}
	ids, _ := askDocker(docker, env, "ps", "-aq")
	if len(ids) == 0 {
		return false
	}
	// One can go meanwhile: then docker answers for the others and fails.
	mounts, _ := askDocker(docker, env, append([]string{"inspect", "--format", `{{range .Mounts}}{{println .Source}}{{end}}`}, ids...)...)
	return slices.ContainsFunc(mounts, func(source string) bool { return within(strings.TrimPrefix(source, "/host_mnt"), home) })
}

func within(path, folder string) bool {
	return path == folder || strings.HasPrefix(path, folder+"/")
}

func otherDisk(a, b string) bool {
	var one, other syscall.Stat_t
	return syscall.Stat(a, &one) == nil && syscall.Stat(b, &other) == nil && one.Dev != other.Dev
}
