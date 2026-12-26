package spec

import (
	"cmp"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/royosherove/ajx/internal/util"
)

// What has one name on this machine whatever folder a command runs in: the local stack of a Supabase project_id, and a
// container or a volume that a script starts with `docker run`. A command of an attempt then works on the person's own one.
// ajx changes nothing, it tells before the start. (Python: local_things.py.)

const aDocker = `(?:(?:[\w./-]*/)?\b(?:docker|podman|nerdctl)|\$[({]?\w*(?i:docker|podman|container_)\w*[)}]?)["']?(?:[ \t]+container)?[ \t]+`

var (
	tomlTable   = regexp.MustCompile(`(?m)^[ \t]*\[`)
	tomlID      = regexp.MustCompile(`(?m)^[ \t]*["']?project_id["']?[ \t]*=[ \t]*("[^"\n]+"|'[^'\n]+')`)
	jsonID      = regexp.MustCompile(`"project_id"\s*:\s*("[^"\n]+")`)
	jsonComment = regexp.MustCompile(`(?m)^[ \t]*//[^\n]*`)
	ownStack    = regexp.MustCompile(`(?m)^[ \t]*\[experimental\.stack\][^\[]*?\n[ \t]*enabled[ \t]*=[ \t]*true|"stack"\s*:\s*\{[^{}]*"enabled"\s*:\s*true`)
	stackFile   = regexp.MustCompile(`(?:^|/)supabase/config\.(?:toml|jsonc?)$`)

	scriptFile = regexp.MustCompile(`(?i)^(?-i:[^.A-Z]+)$|(?:^|\.)(?:make|just)file|\.(?:(?:ba|z|k|fi)?sh|mk|mak|just)$|^\.?(?:package|composer|deno|taskfile|mise)[^/]*\.(?:jsonc?|ya?ml|toml)$`)
	taskFile   = regexp.MustCompile(`(?i)^\.?taskfile`)
	taskValue  = regexp.MustCompile(`(?m)^[ \t]+(\w+):[ \t]+([\w.-]+|"[^"\n]*"|'[^'\n]*')[ \t]*$`)
	braces     = regexp.MustCompile(`\{\{[ \t]*\.?(\w+)[ \t]*\}\}`)
	makeFile   = regexp.MustCompile(`(?i)makefile|\.(?:mk|mak)$`)
	hereText   = regexp.MustCompile(`[^<]<<-?[ \t]*["'\\]?[A-Za-z_]\w*[^\n]*\n(?:[^\n]*\n){0,200}?[ \t]*(?:[A-Z_]{3,}|eof|end|usage|help)[ \t]*(?:\n|$)`)
	dockerRun  = regexp.MustCompile(aDocker + `run[ \t]+`)
	notRun     = regexp.MustCompile(`(?i)(?:^|[^\w-])(?:echo|printf|print|cat|log\w*|info|warn\w*|err\w*|die|say|fail|usage|help|grep|ssh)\b[^;|&]*$`)
	leadsIn    = regexp.MustCompile(`^[\s@+-]*(?:(?:sudo(?:\s+-u\s+\S+)?|exec|eval|dotenv|npx|then|do|else|if|elif|while|until|!|time|nohup|command|env|run|retry|timeout|cmds?:|run:|\w+=\S*|-\S+|\d+\w?)\s+)*$`)
	oneName    = regexp.MustCompile(`^\w[\w.-]*$`)
	theCommand = regexp.MustCompile(`^(?:"(?:[^"\\]|\\.)*"|'[^']*'|[^;|&"'\n])*`)
	itsOwn     = regexp.MustCompile(`(?:(--name)|\B-[dit]*v|--volume)[= \t]+["']?(\w[\w.-]+)["']?(?:[ \t]|(:\S*)|$)|--mount[= \t]+\S*?(?:source|src)=(\w[\w.-]+)`)
	doneTo     = regexp.MustCompile(aDocker + `(?:rm|remove|stop|kill|start|restart|exec|cp|rename)[ \t][^\n;|&]*`)
	aCache     = regexp.MustCompile(`(?i)cache|node_modules|\.m2|\.npm|\.cargo|\.gradle|go/pkg|/nix`)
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

// runsIn is what a script starts with `docker run` under a name of its own: "container x" or "volume x". Not a container that is gone at its
// end (--rm) or that no other docker command of the script works on, for there the name is taken and nothing happens; not a cache.
func runsIn(name, text string, chosen []string) (out []string) {
	if !strings.Contains(text, "run") {
		return nil
	}
	if taskFile.MatchString(name) {
		text = taskValue.ReplaceAllString(text, "$1=$2")
	}
	text = braces.ReplaceAllString(text, "$${$1}") // of just and Task
	make, text := makeFile.MatchString(name) || strings.Contains(strings.ToLower(name), "just"), strings.NewReplacer("\r\n", "\n", "\\\r\n", " ", "\\\n", " ", `\"`, `"`).Replace(text)
	if make {
		text = strings.ReplaceAll(text, "$$", "$")
	}
	text = lineComment.ReplaceAllString(hereText.ReplaceAllString(text, "\n"), "$1") // text for a person, or for another machine
	text, _ = withValues(text, make, func(name string) string {
		if slices.Contains(chosen, name) {
			return "$" // ajx or the trial sets it: no name of the script's own
		}
		return ""
	}, nil)
	done := strings.Join(doneTo.FindAllString(text, -1), "\n")
	for _, at := range dockerRun.FindAllStringIndex(text, -1) {
		before := text[max(0, at[0]-1000):at[0]]
		before = before[strings.LastIndex(before, "\n")+1:]
		if notRun.MatchString(before) || !leadsIn.MatchString(before[strings.LastIndexAny(before, "|;&(){`\"'=")+1:]) {
			continue
		}
		command := theCommand.FindString(text[at[1]:min(len(text), at[1]+4000)])
		for _, m := range itsOwn.FindAllStringSubmatch(command, -1) { // two letters or more: one is a disk of Windows
			if volume := util.OrStr(m[4], m[2]); m[1] == "" && (m[4] != "" || m[3] != "") && !aCache.MatchString(m[0]) {
				out = append(out, "volume "+volume)
			} else if m[1] != "" && m[3] == "" && !strings.Contains(command, "--rm") && regexp.MustCompile(`(?m)[\s"']`+regexp.QuoteMeta(m[2])+`(?:[\s"':]|$)`).MatchString(done) {
				out = append(out, "container "+m[2])
			}
		}
	}
	return util.Uniq(out)
}

// canHoldLocal reports whether localThings looks into this starting file.
func canHoldLocal(path string) bool {
	return stackFile.MatchString(path) || scriptFile.MatchString(path[strings.LastIndex(path, "/")+1:])
}

// localThings is the line about them, or "". env: what the trial sets; texts: the starting files that can hold one, path and text.
func localThings(sp M, env map[string]string, texts [][2]string) string {
	chosen, setup := append(util.SortedKeys(env), ComposeName, "AJX_RUN_TOKEN", "AJX_TRIAL_DIR"), ""
	for _, cmd := range util.Maps(sp["setup"]) {
		setup += util.S(cmd["run"]) + "\n"
	}
	var stacks, things, scripts, says []string
	id, some := "", map[bool]bool{} // in a Makefile, or not
	for _, one := range texts {
		path, text := one[0], one[1]
		if stackFile.MatchString(path) {
			own := supabaseID(text)
			settled := regexp.MustCompile(`(?m)(?:^|[\s"']|\./)`+regexp.QuoteMeta(path)).MatchString(setup) && strings.Contains(setup, "project_id") && (strings.Contains(setup, own) || strings.Contains(setup, ".*")) || slices.ContainsFunc(chosen, func(name string) bool { return own == "env("+name+")" })
			if own != "" && !settled {
				stacks, id = append(stacks, path), cmp.Or(id, own)
			}
		} else if runs := runsIn(path[strings.LastIndex(path, "/")+1:], text, chosen); len(runs) > 0 {
			things, scripts = append(things, runs...), append(scripts, path)
			some[makeFile.MatchString(path)] = true
		}
	}
	if len(stacks) > 0 {
		if !oneName.MatchString(id) {
			id = "<its project_id>"
		}
		says = append(says, fmt.Sprintf("the local Supabase stack has one name in every folder (%s), so `supabase db reset` in an attempt empties your own local "+
			`database. Give each attempt another stack: a first [[setup]] with run = 'sed -i.bak "/project_id/s/\"%s\"/\"ajx-$AJX_RUN_TOKEN\"/" %s' and a [[teardown]] `+
			"with run = 'supabase stop --no-backup --project-id ajx-$AJX_RUN_TOKEN'. If yours runs, type `supabase stop` before the run: that keeps its data",
			strings.Join(stacks[:min(3, len(stacks))], ", "), id, stacks[0]))
	}
	if things = util.Uniq(things); len(things) > 0 {
		write := "${AJX_RUN_TOKEN:+$AJX_RUN_TOKEN-}"
		if len(some) == 2 {
			write += " (in a Makefile " + strings.ReplaceAll(write, "$", "$$") + ")"
		} else if some[true] {
			write = strings.ReplaceAll(write, "$", "$$")
		}
		says = append(says, fmt.Sprintf("docker run in %s gives one name in every folder (%s), so an attempt that runs that stops, replaces or changes your own. "+
			"Give each attempt another one, and keep yours: write %s in front of the name wherever it stands there, and remove what an attempt starts in a [[teardown]]. If yours runs, type `docker stop` for it before the run: else it keeps the port, and an attempt can reach it there",
			strings.Join(scripts[:min(3, len(scripts))], ", "), strings.Join(things[:min(4, len(things))], ", "), write))
	}
	return strings.Join(says, ". Also, ")
}
