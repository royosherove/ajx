package spec

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/royosherove/ajx/internal/util"
)

// What a [[verify]], [[setup]], [[preflight]] or [[teardown]] command cannot
// tell: a failure that the shell passes over, and a program that is not there.
// The Python CLI's shellchecks.py is the same rule.
//
// shortcut: this reads the everyday shapes, not the whole shell grammar. What
// it does not understand (`case`, `$?`, a quoted text with a command inside)
// gets no warning. Use a real parser when those must be judged too.
var (
	// saysNothing: their failure says nothing about the work. They show, wait, set or tidy up.
	saysNothing = strings.Fields("echo printf cd pwd export set unset local readonly declare typeset trap ulimit umask shift : true sleep wait kill pkill rm rmdir " +
		"cat ls head tail tee date env exit return break continue find du df ps stat . source exec read less wc clear")
	// prepares: in a check these only prepare. When one fails, what follows it fails too.
	prepares   = strings.Fields("mkdir touch mv cp ln chmod chown sed awk sort tar unzip gunzip")
	installers = strings.Fields("npm pnpm yarn bun pip pip3 uv poetry pipx gem bundle brew apt apt-get apk dnf yum composer go cargo docker podman docker-compose git " +
		"python python3 corepack playwright")
	installs = strings.Fields("install ci i add sync restore update venv fetch mod get up down rm stop kill logs pull ps init create start clone checkout " +
		"commit config log show enable switch stash branch")
	gitSays     = regexp.MustCompile(`(?:^| )(?:--exit-code|--quiet|-q|--error-unmatch|--check|grep|merge-base|show-ref|cat-file)(?: |$)`)
	silentTests = []string{"test", "[", "[[", "cmp", "diff", "grep"} // they answer with their exit code alone
	passesOn    = []string{"tee", "cat", "head", "tail", "sort", "sed", "awk", "tr", "cut", "uniq", "wc", "less", "nl", "column"}
	// realPrograms are those of saysNothing that are no part of the shell.
	realPrograms = strings.Fields("sleep kill pkill rm rmdir cat ls head tail tee date env find du df ps stat less wc clear")
	shellsOwn    = strings.Fields("test [ [[ command type hash alias eval jobs fg bg getopts false times builtin let popd pushd shopt then else fi do done esac time " +
		"for case select function in ! if elif while until")

	hereDoc      = regexp.MustCompile("(?:^|[^<])<<-?[ \\t]*['\"\\\\]?([A-Za-z_][A-Za-z0-9_]*)")
	shellFunc    = regexp.MustCompile(`(?:^|[;\n])[ \t]*(?:function[ \t]+)?([A-Za-z_][A-Za-z0-9_-]*)[ \t]*\([ \t]*\)[ \t\n]*\{[^}]*\}`)
	unreadable   = regexp.MustCompile(`\$\?|PIPESTATUS|;;|[A-Za-z0-9_-][ \t]*\([ \t]*\)[ \t\n]*[{(]|\btrap\b[^\n]*\bERR\b`)
	innerShell   = regexp.MustCompile(`(\b(?:ba|da|z)?sh((?:[ \t]+(?:-[A-Za-z]+|pipefail|errexit))*)[ \t]+-([A-Za-z]*)c[ \t]+['"])`)
	errexitOn    = regexp.MustCompile(`(?:^| )-[a-z]*e|(?:^| )-[a-z]*o errexit`)
	errexitOff   = regexp.MustCompile(`(?:^| )\+[a-z]*e`)
	programName  = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9.+-]*(?:_[A-Za-z0-9.+_-]+)?$`)
	ownPlace     = regexp.MustCompile(`\bPATH=|(?:^|[;&|\n(])[ \t]*(?:\.|source)[ \t]|\balias\b|;;`)
	setsUp       = regexp.MustCompile(`\b(?:install|ci|sync|add|setup|bootstrap|provision)\b`)
	notFoundLine = regexp.MustCompile(`^(?:(?:/\S*/)?(?:ba|da|a|z)?sh: (?:line )?(?:[0-9]+: )?.+: (?:command )?not found|\S*python[0-9.]*: No module named \S+)$`)

	errUnreadable = errors.New("not read")
)

// shellNode is a command, or a group: what stands in brackets, between `if`
// and `fi`, or between `do` and `done`.
type shellNode struct {
	shellPart
	kind      string // "" for a command, "(", "if" or "do"
	loop      bool
	lists     [][]*shellStatement
	condition bool   // inside the test of `if` or `while`, or the head of `for`
	op        string // what stands before the next command
}

type shellStatement struct {
	chain      []shellLink
	background bool
}

type shellLink struct {
	op       string
	pipeline []*shellNode
}

// withoutTexts is the command without here-documents and functions, and the names of those functions.
func withoutTexts(cmd string) (string, []string) {
	var lines, ends, names []string
	for _, line := range strings.Split(strings.ReplaceAll(cmd, "\\\n", " "), "\n") {
		if len(ends) > 0 {
			if strings.Trim(line, "\t") == ends[0] {
				ends = ends[1:]
			}
			continue
		}
		lines = append(lines, line)
		for _, m := range hereDoc.FindAllStringSubmatch(line, -1) {
			ends = append(ends, m[1])
		}
	}
	text := strings.Join(lines, "\n")
	for _, m := range shellFunc.FindAllStringSubmatch(text, -1) {
		names = append(names, m[1])
	}
	return shellFunc.ReplaceAllString(text, "\n:"), names
}

func shellStatements(cmd string) ([]*shellStatement, error) {
	newGroup := func(kind string, loop, negated bool) *shellNode {
		return &shellNode{shellPart: shellPart{negated: negated}, kind: kind, loop: loop, lists: make([][]*shellStatement, 1), op: ";"}
	}
	stack := []*shellNode{newGroup("(", false, false)}
	top := func() *shellNode { return stack[len(stack)-1] }
	attach := func(node *shellNode) {
		frame := top()
		if frame.condition {
			return
		}
		list := &frame.lists[len(frame.lists)-1]
		if n := len(*list); n > 0 && frame.op == "|" {
			last := &(*list)[n-1].chain[len((*list)[n-1].chain)-1]
			last.pipeline = append(last.pipeline, node)
		} else if n > 0 && (frame.op == "&&" || frame.op == "||") {
			(*list)[n-1].chain = append((*list)[n-1].chain, shellLink{frame.op, []*shellNode{node}})
		} else {
			*list = append(*list, &shellStatement{chain: []shellLink{{"", []*shellNode{node}}}})
		}
		frame.op = ";"
	}
	closing := func(kind string) bool {
		if len(stack) < 2 || top().kind != kind {
			return false
		}
		stack = stack[:len(stack)-1]
		return true
	}
	begin := func(kind string, loop, negated bool) {
		group := newGroup(kind, loop, negated)
		attach(group)
		stack = append(stack, group)
	}
	negated := false
	for _, p := range shellParts(cmd) {
		if p.captured {
			continue
		}
		switch {
		case p.before == "(" || p.before == "{":
			begin("(", false, negated)
		case p.before == ")":
			if !closing("(") {
				return nil, errUnreadable
			}
			continue
		case p.before == "|" || p.before == "&&" || p.before == "||":
			top().op = p.before
		case p.before != "" || top().op == ";": // "" is a new line
			if list := top().lists[len(top().lists)-1]; p.before == "&" && len(list) > 0 {
				list[len(list)-1].background = true
			}
			top().op = ";"
		}
		words := strings.Fields(p.text)
		negated = false
		ends := false
	keywords:
		for ; len(words) > 0 && !ends; words = words[1:] {
			switch word := words[0]; word {
			case "if", "while", "until":
				kind := "do"
				if word == "if" {
					kind = "if"
				}
				begin(kind, kind == "do", false)
				top().condition = true
			case "for", "select":
				begin("do", true, false)
				top().condition, ends = true, true
			case "then", "do", "else", "elif":
				top().condition, top().op = word == "elif", ";"
				top().lists = append(top().lists, nil)
			case "fi", "done":
				kind := "do"
				if word == "fi" {
					kind = "if"
				}
				if !closing(kind) {
					return nil, errUnreadable
				}
				ends = true
			case "!":
				negated = true
			case "time":
			default:
				break keywords
			}
		}
		if len(words) > 0 && !ends {
			attach(&shellNode{shellPart: p})
		}
	}
	if len(stack) > 1 {
		return nil, errUnreadable
	}
	return stack[0].lists[0], nil
}

// tells: the failure of this command says something.
func (n *shellNode) tells(key string, asked bool) bool {
	return n.kind == "" && !n.saysNothing(key) && (!asked || slices.Contains(silentTests, n.words[0]))
}

func (n *shellNode) saysNothing(key string) bool {
	if len(n.words) == 0 || slices.Contains(saysNothing, n.words[0]) {
		return true
	}
	if n.words[0] == "git" && !gitSays.MatchString(strings.Join(n.words, " ")) {
		return true
	}
	return key == "verify" && (slices.Contains(prepares, n.words[0]) || slices.Contains(installers, n.words[0]) &&
		(len(n.words) == 1 || slices.ContainsFunc(n.words[1:min(len(n.words), 4)], func(w string) bool { return slices.Contains(installs, w) })))
}

// findLost is the first command whose failure nobody sees, and why. own: why
// the last result is lost ("" when it counts). stops: `set -e` holds. pipes:
// `pipefail` does. asked: the check looks at the output too.
func findLost(statements []*shellStatement, own string, stops, pipes bool, key string, asked bool) (*shellNode, string) {
	for i, st := range statements {
		if first := st.chain[0].pipeline[0]; first.kind == "" && len(first.words) > 0 && first.words[0] == "set" {
			options := strings.Join(first.words[1:], " ")
			stops = (stops || errexitOn.MatchString(options)) && !errexitOff.MatchString(options)
			pipes = pipes || strings.Contains(options, "pipefail")
			continue
		}
		if st.background {
			continue
		}
		lost := own
		if lost == "" && i < len(statements)-1 {
			lost = "line"
		}
		start, last := 0, len(st.chain)-1
		for j, link := range st.chain {
			if link.op == "||" {
				start = j
			}
		}
		// `[ -f .env ] && . .env`: a condition, not a test
		end := st.chain[last].pipeline[len(st.chain[last].pipeline)-1]
		condition := last > start && end.kind == "" && !(len(end.words) > 0 && (end.words[0] == "echo" || end.words[0] == "printf")) && end.saysNothing(key)
		for j, link := range st.chain {
			node, followed, why := link.pipeline[len(link.pipeline)-1], j < last, ""
			if j >= start && !condition && (!stops || followed || node.negated) {
				why = lost
			}
			if why != "" && stops {
				why = "kept"
			}
			if node.kind != "" {
				if node.loop {
					why = "loop"
				}
				for _, inside := range node.lists {
					if found, why := findLost(inside, why, stops && !followed && !node.negated, pipes, key, asked); found != nil {
						return found, why
					}
				}
			} else if why != "" && node.tells(key, asked) && (start == 0 || slices.Contains(silentTests, node.words[0])) {
				return node, why
			}
			if len(link.pipeline) > 1 && !pipes && !asked && node.kind == "" && len(node.words) > 0 && slices.Contains(passesOn, node.words[0]) {
				for _, before := range link.pipeline[:len(link.pipeline)-1] {
					if before.tells(key, asked) {
						return before, "pipe"
					}
				}
			}
		}
	}
	return nil, ""
}

// LostFailure is a command whose failure the whole cmd passes over, "" when
// there is none. why: "line" (others follow it), "loop" (only the last round
// counts), "pipe" (only the pipe's last program does) or "kept" (`set -e` does
// not stop there).
func LostFailure(cmd, key string, asked bool) (command, why string) {
	text, _ := withoutTexts(cmd)
	if unreadable.MatchString(text) {
		return "", ""
	}
	statements, err := shellStatements(innerShell.ReplaceAllStringFunc(text, func(s string) string {
		m := innerShell.FindStringSubmatch(s)
		given := m[2] + " -" + m[3]
		if errexitOn.MatchString(given) {
			s += "set -e; "
		}
		if strings.Contains(given, "pipefail") {
			s += "set -o pipefail; "
		}
		return s
	}))
	if err != nil {
		return "", ""
	}
	found, why := findLost(statements, "", false, false, key, asked)
	if found == nil {
		return "", ""
	}
	for _, line := range strings.Split(text, "\n") { // as it was typed
		if slices.ContainsFunc(shellParts(line), func(p shellPart) bool { return p.text == found.text }) {
			line = strings.TrimSpace(line)
			if r := []rune(line); len(r) > 120 {
				line = string(r[:117]) + "..."
			}
			return line, why
		}
	}
	return found.text, why
}

var lostWhy = map[string]string{
	"line": "the shell goes on after it, and only the last command's result counts",
	"loop": "a loop goes on after it, and only the last round's result counts",
	"pipe": "a pipe has the result of its last program only",
	"kept": "`set -e` does not stop at `!` or at what stands before `&&`",
}

var lostCure = map[string]string{
	"line": "Begin with `set -e`, or join the commands with `&&`",
	"loop": "End the command in the loop with `|| exit 1`",
	"pipe": "Leave the pipe out: ajx keeps the output",
	"kept": "End that line with `|| exit 1`",
}

// LostFailureWarnings warns of each command of the trial, under these keys,
// that counts as passed or done although a part of it failed.
func LostFailureWarnings(sp util.M, keys ...string) []string {
	var out []string
	for _, key := range keys {
		for i, cmd := range util.Maps(sp[key]) {
			if typ, ok := cmd["type"]; ok && typ != "shell" || !util.Truthy(cmd["run"]) || util.Truthy(cmd["expect_exit"]) {
				continue
			}
			command, why := LostFailure(util.Str(cmd["run"]), key, util.Truthy(cmd["expect_stdout"]))
			if command == "" {
				continue
			}
			if key == "verify" {
				out = append(out, fmt.Sprintf("the check %s can pass when %s fails: %s. %s", Repr(util.Str(cmd["name"])), Repr(command), lostWhy[why], lostCure[why]))
				continue
			}
			what, cure := "and the worker starts all the same", lostCure[why]
			if key == "teardown" {
				what = "and what it should remove can stay"
				if why == "line" || why == "kept" {
					cure = "Give each command a [[teardown]] of its own"
				}
			}
			out = append(out, fmt.Sprintf("[[%s]] %d counts as done when %s fails, %s: %s. %s", key, i+1, Repr(command), what, lostWhy[why], cure))
		}
	}
	return out
}

// Programs are the programs that cmd starts by name: none when it finds them
// in a place of its own.
func Programs(cmd string) []string {
	text, functions := withoutTexts(cmd)
	if ownPlace.MatchString(text) {
		return nil
	}
	var out []string
	for _, p := range shellParts(text) {
		words := strings.Fields(p.text)
		if p.before == ")" || p.after == "||" || len(words) > 0 && slices.Contains([]string{"if", "elif", "while", "until", "for", "select"}, words[0]) {
			continue
		}
		for len(words) > 0 && (slices.Contains([]string{"!", "then", "else", "do", "time"}, words[0]) || assignment.MatchString(words[0])) {
			words = words[1:]
		}
		names := words[:min(len(words), 1)]
		if len(names) > 0 && slices.Contains([]string{"timeout", "nohup", "env"}, names[0]) && len(p.words) > 0 && slices.Contains(words, p.words[0]) {
			names = []string{names[0], p.words[0]}
		}
		for _, name := range names {
			if !slices.Contains(out, name) && !slices.Contains(shellsOwn, name) && (!slices.Contains(saysNothing, name) || slices.Contains(realPrograms, name)) &&
				!slices.Contains(functions, name) && programName.MatchString(name) &&
				!regexp.MustCompile(`\b(?:command[ \t]+-[vV]|which|type|hash)[ \t]+`+regexp.QuoteMeta(name)+`(?:[^\w.+-]|$)`).MatchString(text) {
				out = append(out, name)
			}
		}
	}
	return out
}

// onPath: the program is in a folder of path. Also true when a folder there cannot be looked at now.
func onPath(name, path string) bool {
	for _, folder := range filepath.SplitList(path) {
		if !filepath.IsAbs(folder) {
			return true
		}
	}
	return util.WhichIn(name, map[string]string{"PATH": path}) != ""
}

// MissingProgramWarnings names the programs of the checks on this machine that
// are not here now. An environment profile's checks use the PATH of ajx.
func MissingProgramWarnings(sp util.M, plan []PlanItem) []string {
	var setup []string
	for _, c := range util.Maps(sp["setup"]) {
		setup = append(setup, util.Str(c["run"]))
	}
	installed := strings.Join(setup, "\n")
	if setsUp.MatchString(installed) {
		return nil // it may bring them
	}
	var paths, out []string
	for _, item := range plan {
		path := os.Getenv("PATH")
		if EnvironmentFor(sp, item.Cell) == nil {
			if auth, err := AuthFor(sp, item.Cell, ""); err == nil {
				path = util.OrStr(WorkerEnv(sp, item.Cell, auth)["PATH"], path)
			}
		}
		if !slices.Contains(paths, path) {
			paths = append(paths, path)
		}
	}
	for _, check := range util.Maps(sp["verify"]) {
		if wanted := util.Int(check["expect_exit"], 0); check["type"] != "shell" || check["location"] == "environment" || wanted == 126 || wanted == 127 {
			continue
		}
		for _, name := range Programs(util.S(check["run"])) {
			if !strings.Contains(installed, name) && slices.ContainsFunc(paths, func(path string) bool { return !onPath(name, path) }) {
				out = append(out, fmt.Sprintf("the check %s starts %s, and that program is not on this machine's PATH now. Unless the worker "+
					"is asked to install it there, the check fails without a look at the work: install it, or name its full path", Repr(util.Str(check["name"])), name))
			}
		}
	}
	return out
}

// ShellWarnings are both kinds, for validate, doctor and the dry run.
func ShellWarnings(sp util.M, plan []PlanItem) []string {
	return append(LostFailureWarnings(sp, "setup", "preflight", "verify", "teardown"), MissingProgramWarnings(sp, plan)...)
}

// ProgramMissing is what to say beside a check's verdict when a program that
// it needs was not there, else "".
func ProgramMissing(check, res util.M) string {
	if check["type"] != "shell" || util.Truthy(res["timed_out"]) || res["exit_code"] == nil {
		return ""
	}
	code, run := util.Int(res["exit_code"], -1), util.S(check["run"])
	text := util.S(res["stderr"])
	if merged, _ := ErrorOutput(run, util.Truthy(check["expect_exit"])); merged {
		text += "\n" + util.S(res["stdout"])
	}
	said, last := "", ""
	for _, line := range strings.Split(text, "\n") {
		if line = strings.TrimSpace(line); line == "" {
			continue
		}
		if last = line; said == "" && notFoundLine.MatchString(line) {
			said = line
		}
	}
	couldNot := (code == 126 || code == 127) && !util.Truthy(res["passed"])
	if said == "" && !couldNot {
		return ""
	}
	what := "was not found"
	if code == 126 && couldNot {
		what = "was there but could not be started"
	}
	if said = util.OrStr(said, last); said != "" {
		said = "; " + string([]rune(said)[:min(len([]rune(said)), 200)])
	}
	return fmt.Sprintf("a program that this check needs %s (exit %d%s), so the verdict may say nothing about the work. If the worker was "+
		"not asked to install it, install it and make a new attempt", what, code, said)
}
