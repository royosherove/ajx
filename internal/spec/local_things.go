package spec

import (
	"cmp"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/royosherove/ajx/internal/util"
)

// What has one name on this machine whatever folder a command runs in: the local stack of a Supabase project_id, and a
// container or a volume that a script starts with `docker run`. A command of an attempt then works on the person's own one.
// ajx changes nothing, it tells before the start. (Python: local_things.py.)

const aDocker = `(?:(?:[\w./-]*/)?\b(?:docker|podman|nerdctl)|\$[({]?\w*(?i:docker|podman|container_)\w*[)}]?)["']?(?:[ \t]+(?:container|volume))?[ \t]+`

var (
	tomlTable   = regexp.MustCompile(`(?m)^[ \t]*\[`)
	tomlID      = regexp.MustCompile(`(?m)^[ \t]*["']?project_id["']?[ \t]*=[ \t]*("[^"\n]+"|'[^'\n]+')`)
	jsonID      = regexp.MustCompile(`"project_id"\s*:\s*("[^"\n]+")`)
	jsonComment = regexp.MustCompile(`(?m)^[ \t]*//[^\n]*`)
	ownStack    = regexp.MustCompile(`(?m)^[ \t]*\[experimental\.stack\][^\[]*?\n[ \t]*enabled[ \t]*=[ \t]*true|"stack"\s*:\s*\{[^{}]*"enabled"\s*:\s*true`)
	stackFile   = regexp.MustCompile(`(?:^|/)supabase/config\.(?:toml|jsonc?)$`)

	scriptFile   = regexp.MustCompile(`(?i)^(?-i:[^.A-Z]+)$|(?:^|\.|gnu)(?:make|just)file|\.(?:(?:ba|z|k|fi)?sh|mk|mak|just)$|^\.?(?:package|composer|deno|taskfile|mise)[^/]*\.(?:jsonc?|ya?ml|toml)$`)
	taskValue    = regexp.MustCompile(`(?m)^[ \t]+(\w+):[ \t]+([\w.-]+|"[^"\n]*"|'[^'\n]*')[ \t]*$`)
	braces       = regexp.MustCompile(`\{\{[ \t]*\.?(\w+)[ \t]*\}\}`)
	makeFile     = regexp.MustCompile(`(?i)makefile|\.(?:mk|mak)$`)
	hereText     = regexp.MustCompile(`([^<])<<-?[ \t]*["'\\]?[A-Za-z_]\w*["']?([^\n]*)\n(?:[^\n]*\n){0,200}?[ \t]*(?:[A-Z_]{3,}|eof|end|usage|help)[ \t]*(?:\n|$)`)
	dockerRun    = regexp.MustCompile(aDocker + `run[ \t]+`)
	notRun       = regexp.MustCompile(`(?i)(?:^|[^\w-])(?:echo|printf|print|cat|log\w*|info|warn\w*|err\w*|die|say|fail|usage|help|grep|ssh)\b[^;|&]*$|\bssh[ \t][^"']*["'][^"']*$`)
	leadsIn      = regexp.MustCompile(`^[\s@+-]*(?:(?:sudo(?:\s+-u\s+\S+)?|exec|eval|dotenv|npx|then|do|else|if|elif|while|until|!|time|nohup|command|env|run|retry|timeout|[\w-]+:|\w+=\S*|-\S+|\d+\w?)\s+)*$`)
	oneName      = regexp.MustCompile(`^\w[\w.-]*$`)
	theCommand   = regexp.MustCompile(`^(?:"(?:[^"\\]|\\.)*"|'[^']*'|[^;|&"'\n])*`)
	itsOwn       = regexp.MustCompile(`(?:(--name)|\B-[dit]*v|--volume)[= \t]+["']?(\w[\w.-]+)["']?(?:[ \t]|(:/?[^/\s]\S*)|$)|--mount[= \t]+\S*?(?:source|src)=["']?(\w[\w.-]+)`)
	saysDocker   = regexp.MustCompile(`(?i)docker|podman|nerdctl|container_`)
	hasCure      = regexp.MustCompile(`\$AJX-\}?["']?(\w[\w.-]+)`)
	aVolume      = regexp.MustCompile(`(?:\B-[dit]*v|--volume)[= \t]+["']?(?:\$\{[^{}]*\}|\$AJX-)?["']?\w[\w.-]+["']?:/?[^/\s]`)
	doneTo       = regexp.MustCompile(aDocker + `(?:exec(?:[ \t]+(?:-[dit]*[euw]|--(?:env|user|workdir|env-file|detach-keys))[ \t]+(?:"[^"\n]*"|'[^'\n]*'|\S+)|[ \t]+-\S+)*[ \t]+(\S+)|cp[ \t](?:[^\n;|&]*?[ \t])?["']?(\w[\w.-]*)["']?:|(?:ps|ls)[ \t][^\n;|&]*?name=["'\^/]*(\w[\w.-]*)|(?:rm|remove|stop|kill|start|restart|rename)[ \t]([^\n;|&(]*))`)
	eachOf       = regexp.MustCompile(`\bfor[ \t]+(\w+)[ \t]+in[ \t]+([^;\n()` + "`" + `]+?)[ \t]*(;|\n)`)
	aList        = regexp.MustCompile(`(?m)^([ \t]*(?:\w+[ \t]+)*\w+)=\(([^()]*)\)()`)
	aFunction    = regexp.MustCompile(`(?m)^[ \t]*(?:function[ \t]+([\w-]+)[ \t]*(?:\(\))?|([\w-]+)[ \t]*\(\))[ \t\n]*\{((?:[^\n]*\n){0,60}?[^\n]*)\}[ \t]*$`)
	argument     = regexp.MustCompile(`\s\$\{?[@*1-9]`)
	oneLine      = strings.NewReplacer(`"`, "", "'", "", "\n", " ")
	noCure       = regexp.MustCompile(`(^|[^$])\$\{AJX_RUN_TOKEN:\+\$AJX_RUN_TOKEN-\}`)
	usesStack    = regexp.MustCompile(`(?m)(?:^|[;&|(])[ \t]*(?:(?:npx|pnpm|yarn|bunx|sudo|exec|dlx)[ \t]+(?:-\S+[ \t]+)*)*supabase[ \t]+(?:-\S+[ \t]+)*(?:start\b|db[ \t]+reset\b|stop[ \t]+--no-backup[ \t]*(?:$|[;&|)]))`)
	renamesStack = regexp.MustCompile(`project_id`)
	stopsStack   = regexp.MustCompile(`\bsupabase[ \t][^;&|\n]*?\bstop\b[^;&|\n]*?(?:(--all)\b(?:[^=]|$)|--project-id[= \t]+["']?([\w.-]+))[^;&|\n]*`)
	aCache       = regexp.MustCompile(`(?i)cache|node_modules|\.m2|\.npm|cargo|pnpm|bundle|\.gradle|go/pkg|/nix`)
)

// supabaseID is the project_id at the top of a Supabase config, or "": none, so the folder's name is it, or a stack that each folder has of its own.
func supabaseID(text string) string {
	text = jsonComment.ReplaceAllString(text, "")
	if ownStack.MatchString(text) {
		return ""
	}
	if found := tomlID.FindStringSubmatch(tomlTable.Split(text, 2)[0]); found != nil {
		return strings.Trim(found[1], `"`) // one in ' stays so: the printed cure does not fit it
	}
	for _, at := range jsonID.FindAllStringSubmatchIndex(text, -1) { // a deeper one is another service's
		if strings.Count(text[:at[0]], "{")-strings.Count(text[:at[0]], "}") == 1 {
			return strings.Trim(text[at[2]:at[3]], `"`)
		}
	}
	return ""
}

// runsIn is what a script starts with `docker run` under a name of its own ("container x", "volume x"), also one that has the cure there
// ("container or volume x"), and what its other docker commands say. Not a container that is gone at its end (--rm) and has no volume, not a cache.
func runsIn(name, text string, chosen []string) (out []string, done string) {
	if !saysDocker.MatchString(text) {
		return nil, ""
	}
	if strings.Contains(strings.ToLower(name), "taskfile") {
		text = taskValue.ReplaceAllString(text, "$1=$2")
	}
	text = braces.ReplaceAllString(text, "$${$1}") // of just and Task
	make, text := makeFile.MatchString(name) || strings.Contains(strings.ToLower(name), "just"), strings.NewReplacer("\r\n", "\n", "\\\r\n", " ", "\\\n", " ", `\"`, `"`, "[@]}", "}", "[*]}", "}").Replace(text)
	for _, list := range []*regexp.Regexp{aList, eachOf} { // V=(a b) and for x in a b: x="a b"
		text = list.ReplaceAllStringFunc(text, func(all string) string {
			m := list.FindStringSubmatch(all)
			return " " + m[1] + `="` + oneLine.Replace(m[2]) + `"` + m[3]
		})
	}
	if makeFile.MatchString(name) { // make takes a single $ for its own: the cure is not there then
		text = noCure.ReplaceAllString(text, "$1")
	}
	if make {
		text = strings.ReplaceAll(text, "$$", "$")
	}
	text = lineComment.ReplaceAllString(hereText.ReplaceAllString(text, "$1$2\n"), "$1") // text for a person, or for another machine
	text, _ = withValues(text, make, func(name string) string {
		if name == "AJX_RUN_TOKEN" {
			return "$AJX"
		} else if slices.Contains(chosen, name) {
			return "$" // ajx or the trial sets it: no name of the script's own
		}
		return ""
	}, map[string]string{"DOCKER": "docker", "PODMAN": "podman"}) // whatever finds the program
	for _, m := range hasCure.FindAllStringSubmatch(text, -1) {
		out = append(out, "container or volume "+m[1])
	}
	lineTo := func(at int) string {
		before := text[max(0, at-1000):at]
		return before[strings.LastIndex(before, "\n")+1:]
	}
	for _, at := range doneTo.FindAllStringSubmatchIndex(text, -1) { // the container of an exec or cp, not what is done in it
		for i := 2; i < len(at) && !notRun.MatchString(lineTo(at[0])); i += 2 {
			if at[i] >= 0 {
				done += map[bool]string{true: "~", false: " "}[i == 6] + unquoted.Replace(text[at[i]:at[i+1]]) + "\n" // ~: docker looks for a part of a name
			}
		}
	}
	own := []string{"\x00"} // functions of the script that hand their arguments to docker
	for _, m := range aFunction.FindAllStringSubmatch(text, -1) {
		if slices.ContainsFunc(doneTo.FindAllStringSubmatch(m[3], -1), func(in []string) bool { return argument.MatchString(" " + unquoted.Replace(in[1]+" "+in[4])) }) {
			own = append(own, regexp.QuoteMeta(m[1]+m[2]))
		}
	}
	calls := regexp.MustCompile(`(?m)(?:^|[;&|{(]|\b(?:then|do|else|if))[ \t!]*(?:` + strings.Join(util.Uniq(own), "|") + `)[ \t]+([^\n;|&(]+)`)
	for _, call := range calls.FindAllStringSubmatch(text, -1) {
		done += " " + unquoted.Replace(call[1]) + "\n"
	}
	for _, at := range dockerRun.FindAllStringIndex(text, -1) {
		if before := lineTo(at[0]); notRun.MatchString(before) || !leadsIn.MatchString(before[strings.LastIndexAny(before, "|;&(){`\"'=")+1:]) {
			continue
		}
		command := theCommand.FindString(text[at[1]:min(len(text), at[1]+4000)])
		for _, m := range itsOwn.FindAllStringSubmatch(command, -1) { // two letters or more: one is a disk of Windows
			if volume := util.OrStr(m[4], m[2]); m[1] == "" && (m[4] != "" || m[3] != "") && !aCache.MatchString(m[0]) {
				out = append(out, "volume "+volume)
			} else if m[1] != "" && m[3] == "" && (!strings.Contains(command, "--rm") || aVolume.MatchString(command) && !aCache.MatchString(command)) {
				out = append(out, "container "+m[2])
			}
		}
	}
	return util.Uniq(out), done
}

// canHoldLocal reports whether localThings looks into this starting file.
func canHoldLocal(path string) bool {
	return stackFile.MatchString(path) || scriptFile.MatchString(path[strings.LastIndex(path, "/")+1:])
}

// stackSettled: setup gives the stack of the config at path, whose project_id is own, another name.
func stackSettled(setup, path, own string) bool {
	return regexp.MustCompile(`(?m)(?:^|[\s"']|\./)`+literal(path)).MatchString(setup) && strings.Contains(setup, "project_id") && (strings.Contains(setup, own) || strings.Contains(setup, ".*"))
}

// setupBefore is the text of the [[setup]] commands that count as a cure: all, or those above the first one that uses the
// person's own thing while no cure stands above it or in it.
func setupBefore(sp M, uses, cure *regexp.Regexp) (setup string) {
	for _, cmd := range util.Maps(sp["setup"]) {
		run := util.S(cmd["run"]) + "\n"
		if uses.MatchString(run) && !cure.MatchString(setup+run) {
			break
		}
		setup += run
	}
	return setup
}

// localThings is the line about them, or "". env: what the trial sets; texts: the starting files that can hold one, path and text.
func localThings(sp M, env map[string]string, texts [][2]string) string {
	chosen, setup, commands := append(util.SortedKeys(env), ComposeName, "AJX_RUN_TOKEN", "AJX_TRIAL_DIR"), setupBefore(sp, usesStack, renamesStack), ""
	for _, key := range []string{"preflight", "setup", "verify", "teardown"} {
		for _, cmd := range util.Maps(sp[key]) {
			commands += util.S(cmd["run"]) + "\n"
		}
	}
	id := ""
	var stacks, things, scripts, says []string
	starts, dones := map[string][]string{}, map[string]string{}
	slices.SortStableFunc(texts, func(a, b [2]string) int { return strings.Count(a[0], "/") - strings.Count(b[0], "/") }) // the project's own before those of examples and tests
	for _, one := range texts {
		path, text := one[0], one[1]
		if stackFile.MatchString(path) {
			own := supabaseID(text)
			settled := stackSettled(setup, path, own) || slices.ContainsFunc(chosen, func(name string) bool { return own == "env("+name+")" })
			if own != "" && !settled {
				stacks, id = append(stacks, path), cmp.Or(id, own)
			} else if until := holdsUntil(sp, path, own); own != "" && !strings.HasPrefix(own, "env(") && until != "" {
				says = append(says, until)
			}
			for _, m := range stopsStack.FindAllStringSubmatch(commands, -1) {
				if m[1] != "" || own != "" && m[2] == own {
					says = append(says, util.AsksFirst("`"+m[0]+"` in this trial stops your own local Supabase stack too, and --no-backup deletes its data. Write `supabase stop --no-backup --project-id ajx-$AJX_RUN_TOKEN`"))
					break
				}
			}
		} else {
			starts[path], dones[path] = runsIn(path[strings.LastIndex(path, "/")+1:], text, chosen)
		}
	}
	for _, thing := range util.Uniq(slices.Concat(slices.Collect(maps.Values(starts))...)) {
		name := thing[strings.LastIndex(thing, " ")+1:]
		used := regexp.MustCompile(`(?m)\s` + regexp.QuoteMeta(name) + `(?:[\s:$)>]|$)`)
		var uses, makes []string
		for path := range dones {
			part := func(said string) bool { return said != "" && said[0] == '~' && strings.Contains(name, said[1:]) }
			if used.MatchString(dones[path]) || slices.ContainsFunc(strings.Split(dones[path], "\n"), part) {
				uses = append(uses, path)
			}
			if slices.Contains(starts[path], thing) && !strings.HasPrefix(thing, "container or") {
				makes = append(makes, path)
			}
		}
		// A container that no docker command works on: the name is taken, and nothing happens. A volume is written into by its start.
		if len(uses) > 0 || strings.HasPrefix(thing, "volume ") {
			things, scripts = append(things, thing), slices.Concat(scripts, uses, makes)
		}
	}
	if len(stacks) > 0 {
		if !oneName.MatchString(id) {
			id = "<its project_id>"
		}
		says = append(says, util.AsksFirst(fmt.Sprintf("the local Supabase stack has one name in every folder (%s), so `supabase db reset` in an attempt empties your own local "+
			`database. Give each attempt another stack: a first [[setup]] of its own with run = 'sed -i.bak "/project_id/s/\"%s\"/\"ajx-$AJX_RUN_TOKEN\"/" %s' and a [[teardown]] `+
			"with run = 'supabase stop --no-backup --project-id ajx-$AJX_RUN_TOKEN'. If yours runs, type `supabase stop` before the run: that keeps its data",
			strings.Join(stacks[:min(3, len(stacks))], ", "), id, stacks[0])))
		if counts(sp, stacks[0]) != nil {
			says[len(says)-1] += ". Git counts that change of " + stacks[0] + " as work, and a check here asks git what changed. " + leaveOut(stacks[0])
		}
		if until := holdsUntil(sp, stacks[0], id); until != "" {
			says[len(says)-1] += ". But " + until
		}
	}
	if scripts = util.Uniq(scripts); len(things) > 0 {
		says = append(says, util.AsksFirst(fmt.Sprintf("docker commands in %s use one name in every folder (%s), so an attempt that runs them stops, replaces or changes your own. "+
			"Give each attempt another one, and keep yours: write ${AJX_RUN_TOKEN:+$AJX_RUN_TOKEN-} (in a Makefile $${AJX_RUN_TOKEN:+$$AJX_RUN_TOKEN-}) in front of the name, never in single quotes, in every file that has it, and remove what an attempt starts in a [[teardown]]. If yours runs, type `docker stop` for it before the run: else it keeps the port, and an attempt can reach it there. If each docker command there gets the name with that text, all is well",
			strings.Join(scripts[:min(6, len(scripts))], ", "), strings.Join(things[:min(4, len(things))], ", "))))
	}
	return strings.Join(says, ". Also, ")
}
