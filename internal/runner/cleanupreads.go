package runner

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/royosherove/ajx/internal/plugin"
	"github.com/royosherove/ajx/internal/spec"
	"github.com/royosherove/ajx/internal/util"
)

// What a command reads that its text does not say: a script that it starts, and the
// variables that this or a tool looks at. The same rules as cleanup_reads.py.

var (
	between = regexp.MustCompile("[;&|\\n(){}`]+")
	before  = regexp.MustCompile(`^\s*(?:(?:!|if|then|elif|else|while|until|do|sudo|exec|command|time|nohup|xargs)(?:\s+-\S+)*\s+|[A-Za-z_]\w*=\S*\s+)*`)
	setOnly = regexp.MustCompile(`^[A-Za-z_]\w*=\S*$`)
	// Commands that start no file of the workspace.
	plainCommands = strings.Fields("docker podman nerdctl rm rmdir mkdir mv cp echo printf true false : test [ [[ kill sleep touch cat head tail wc ls cd pwd stat cmp diff " +
		"grep egrep fgrep sed cut tr sort uniq jq curl wget aws gcloud az gh exit set export unset for case esac fi done")
	// Tools that read variables of these names, whatever their command says.
	toolReads = [][2]*regexp.Regexp{
		{regexp.MustCompile(`^COMPOSE_`), saysCompose},
		{regexp.MustCompile(`^DOCKER_`), saysDocker},
		{regexp.MustCompile(`^(?:TF|TERRAGRUNT)_`), regexp.MustCompile(`\b(?:terraform|tofu|terragrunt)\b`)},
		{regexp.MustCompile(`^(?:KUBECONFIG$|HELM_)`), regexp.MustCompile(`\b(?:kubectl|helm|kustomize)\b`)},
		{regexp.MustCompile(`^(?:PULUMI|ANSIBLE|VAGRANT)_`), regexp.MustCompile(`\b(?:pulumi|ansible|vagrant)\b`)},
	}
	reachesOut = regexp.MustCompile(`\b(?:docker|podman|nerdctl|devcontainer|compose|curl|wget|localhost|127\.0\.0\.1)\b|\[::1\]`)
)

// startsFiles: a command can start or read a script of the workspace.
func startsFiles(command string) bool {
	for _, part := range between.Split(command, -1) {
		words := strings.Fields(before.ReplaceAllString(part, ""))
		if len(words) > 0 && !setOnly.MatchString(words[0]) && !slices.Contains(plainCommands, words[0]) {
			return true
		}
	}
	return false
}

// speaks: one of the commands speaks of it, or one can start a script of the workspace and
// a file there speaks of it. Which script is not looked for: tools find theirs in too many
// ways. shortcut: files over 8 MB, node_modules, .git, *.md and .envrc are not read.
func speaks(folder string, commands []string, it *regexp.Regexp) (found bool) {
	if slices.ContainsFunc(commands, it.MatchString) {
		return true
	}
	if !slices.ContainsFunc(commands, startsFiles) {
		return false
	}
	files := 0
	_ = filepath.WalkDir(folder, func(path string, d fs.DirEntry, err error) error {
		switch name := filepath.Base(path); {
		case err != nil:
			return nil
		case d.IsDir() && (name == ".git" || name == "node_modules"):
			return filepath.SkipDir
		case !d.Type().IsRegular() || strings.HasSuffix(name, ".md") || name == ".envrc":
			return nil
		}
		if st, err := d.Info(); err != nil || st.Size() > 8<<20 {
			return nil
		}
		if files++; files > 20_000 { // too many to look at: it cannot be ruled out
			found = true
			return filepath.SkipAll
		}
		if data, err := os.ReadFile(path); err == nil && it.Match(data) {
			found = true
			return filepath.SkipAll
		}
		return nil
	})
	return found
}

func runsOf(cmds []M) (texts []string) {
	for _, cmd := range cmds {
		texts = append(texts, util.S(cmd["run"]))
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
	commands := runsOf(util.Maps(r.Spec["teardown"]))
	for _, name := range spec.ShellLeadsBack(r.Spec, ctx.Workspace, util.ChildEnv(nil, ctx.UnsetEnv)) {
		if slices.Contains(shellsOwn, name) || !strings.Contains(ctx.CheckEnv[name], ctx.Workspace) { // else the trial sets it
			continue
		}
		reads := speaks(ctx.Workspace, commands, regexp.MustCompile(`(?:^|\W)`+regexp.QuoteMeta(name)+`(?:\W|$)`))
		for _, tool := range toolReads {
			reads = reads || tool[0].MatchString(name) && speaks(ctx.Workspace, commands, tool[1])
		}
		if reads {
			names = append(names, name)
		}
	}
	return names
}

// byOlder: the attempt was prepared by an ajx that let its commands use the person's
// variables as they are.
func (r *Run) byOlder() bool { return r.State["shell_led"] != true && r.State["shell_values"] == nil }

// noteOlderShell keeps what makes the cleanup of an older ajx's attempt uncertain: a later
// command can run in a shell without the variables.
func (r *Run) noteOlderShell(ctx *plugin.Ctx) {
	if !r.byOlder() {
		return
	}
	if names := r.ledVariables(ctx); len(names) > 0 {
		r.State["shell_unsure"] = anyList(util.Uniq(append(util.Strings(r.State["shell_unsure"]), names...)))
	}
	r.noteOlderContainers(ctx)
}

// noteOlderContainers keeps the containers that docker compose made in the person's own
// project folder while the commands of an older ajx's attempt ran: a variable such as
// COMPOSE_FILE led there, perhaps one that this shell does not have.
func (r *Run) noteOlderContainers(ctx *plugin.Ctx) {
	fixture := util.S(util.Get(r.Spec, "task", "fixture_dir"))
	if !r.byOlder() || r.EnvironmentProfile != nil || fixture == "" {
		return
	}
	var times []string
	for _, stage := range []string{"execute", "verify"} {
		times = append(times, util.S(util.Get(r.stages(), stage, "at")))
	}
	if r.done("prepare") {
		times = append(times, util.S(util.Get(r.stages(), "prepare", "at")))
	}
	for _, name := range []string{"preflight.json", "setup.json"} {
		ran, _ := ReadJSON(filepath.Join(r.RunDir, name), nil)
		for _, cmd := range util.Maps(ran) {
			times = append(times, util.S(cmd["started_at"]), util.S(cmd["stopped_at"]))
		}
	}
	times = slices.DeleteFunc(times, func(at string) bool { return at == "" })
	docker, env := r.dockerOf(ctx)
	if len(times) == 0 || docker == "" {
		return
	}
	folders := []string{spec.Resolve(fixture), filepath.Clean(fixture)}
	lines, _ := askDocker(docker, env, "ps", "-a", "--filter", "label="+composeProject, "--format",
		`{{.ID}} {{.CreatedAt}}|{{.Label "`+composeProject+`"}}|{{.Label "`+composeProject+`.working_dir"}}`)
	known := util.MapOr(r.State["older_containers"])
	for _, line := range lines {
		part := strings.SplitN(line, "|", 3)
		words := strings.Fields(part[0])
		if len(part) != 3 || len(words) < 4 || within(part[2], ctx.Workspace) || !slices.ContainsFunc(folders, func(at string) bool { return within(part[2], at) }) {
			continue
		}
		made, err := time.Parse("2006-01-02 15:04:05 -0700", strings.Join(words[1:4], " "))
		if err != nil {
			continue
		}
		at := made.UTC().Format("2006-01-02T15:04:05.000Z")
		early, late := util.SecondsBetween(at, slices.Min(times)), util.SecondsBetween(slices.Max(times), at)
		if early != nil && late != nil && *early < 2 && *late < 2 { // docker gives whole seconds
			known[words[0]] = part[1]
		}
	}
	if len(known) > 0 {
		r.State["older_containers"] = known
	}
}

func (r *Run) dockerOf(ctx *plugin.Ctx) (docker string, env []string) {
	vars := util.ChildEnv(ctx.CheckEnv, ctx.UnsetEnv)
	for name, value := range vars {
		env = append(env, name+"="+value)
	}
	return dockerIn(vars["PATH"]), env
}

// olderShell says why the cleanup of an older ajx's attempt is not confirmed though its
// commands ended well; "" when nothing speaks against it.
func (r *Run) olderShell(ctx *plugin.Ctx) string {
	var why []string
	if names := util.Strings(r.State["shell_unsure"]); len(names) > 0 {
		why = append(why, fmt.Sprintf("an older ajx made this attempt and let its commands use %s as your shell has it, with a path into your own project. Now that path leads to the "+
			"workspace, so ajx cannot tell whether the cleanup found what the attempt had made. Look for it yourself (`docker compose ls -a` names projects; "+
			"one that you started can have the same name), remove what is the attempt's, and then repeat this with --cleaned-by-hand", strings.Join(names, ", ")))
	}
	if made := util.Map(r.State["older_containers"]); len(made) > 0 {
		var projects []string
		docker, env := r.dockerOf(ctx)
		ids, answered := []string(nil), false
		if docker != "" {
			ids, answered = askDocker(docker, env, "ps", "-aq")
		}
		for _, id := range util.SortedKeys(made) {
			if !answered || slices.Contains(ids, id) {
				projects = append(projects, util.S(made[id]))
			}
		}
		if slices.Sort(projects); len(projects) > 0 {
			why = append(why, "docker compose made containers in your own project folder while an older ajx ran this attempt, of the project "+strings.Join(slices.Compact(projects), ", ")+
				". ajx cannot tell whether they are the attempt's or yours. Remove what is the attempt's, and then run the teardown again; or keep what is yours and repeat this with --cleaned-by-hand")
		}
	}
	return strings.Join(why, ". Also, ")
}

// leftBehind is composeLeft, and what an older ajx's attempt leaves unknown.
func (r *Run) leftBehind(ctx *plugin.Ctx) (left string, answered bool) {
	left, answered = r.composeLeft(ctx)
	if older := r.olderShell(ctx); left == "" {
		left = older
	} else if older != "" {
		left += ". Also, " + older
	}
	return left, answered
}

// missedByContainer: the check depends on a container that the worker started and that
// cannot be asked truly any more. It speaks of compose, which looks for another project in
// the saved folder, and docker still has the attempt's; or it asks a container, and that one
// has the workspace that was copied to another disk and is gone, or one that is closed now.
func (r *Run) missedByContainer(check M, ctx *plugin.Ctx) bool {
	docker, env := r.dockerOf(ctx)
	if docker == "" || r.dockerSilent {
		return false
	}
	home, commands := util.S(r.paths()["workspace"]), []string{util.S(check["run"])}
	if speaks(ctx.Workspace, commands, saysCompose) {
		lines, answered := askDocker(docker, env, composeContainers...)
		if r.dockerSilent = !answered; r.dockerSilent { // it is not waited for at each check
			return false
		}
		if own, others := ofHome(lines, []string{home}); own+len(others) > 0 {
			return true
		}
	}
	st, err := os.Stat(ctx.Workspace)
	closed := err == nil && st.Mode().Perm()&0o077 == 0 && util.Int(r.State["workspace_mode"], 0) != 0
	if closed && speaks(ctx.Workspace, commands, asksContainer) {
		return true
	}
	if !closed && !otherDisk(filepath.Dir(home), ctx.Workspace) || check["type"] != "http" && !speaks(ctx.Workspace, commands, reachesOut) {
		return false
	}
	ids, answered := askDocker(docker, env, "ps", "-aq")
	if r.dockerSilent = !answered; len(ids) == 0 {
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
