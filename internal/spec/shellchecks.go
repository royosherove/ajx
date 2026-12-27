package spec

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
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
		"cat ls head tail tee date env exit return false break continue find du df ps stat . source exec read less wc clear disown jobs")
	// prepares: in a check these only prepare. When one fails, what follows it fails too.
	prepares   = strings.Fields("mkdir touch mv cp ln chmod chown sed awk sort tar unzip gunzip")
	installers = strings.Fields("npm pnpm yarn bun pip pip3 uv poetry pipx gem bundle brew apt apt-get apk dnf yum composer go cargo docker podman docker-compose git " +
		"python python3 corepack playwright")
	installs = strings.Fields("install ci i add sync restore update venv fetch mod get up down rm stop kill logs pull ps init create start clone checkout " +
		"commit config log show enable switch stash branch")
	gitSays     = regexp.MustCompile(`(?:^| )(?:--exit-code|diff .*(?:--quiet|-q)|--error-unmatch|--check|grep|merge-base|show-ref|cat-file)(?: |$)`)
	silentTests = []string{"test", "[", "[[", "cmp", "diff", "grep"} // they answer with their exit code alone
	passesOn    = []string{"tee", "cat", "head", "tail", "sort", "sed", "awk", "tr", "cut", "uniq", "wc", "less", "nl", "column"}
	// realPrograms are those of saysNothing that are no part of the shell.
	realPrograms = strings.Fields("sleep kill pkill rm rmdir cat ls head tail tee date env find du df ps stat less wc clear")
	shellsOwn    = strings.Fields("test [ [[ command type hash alias eval jobs fg bg getopts false times builtin let popd pushd shopt then else fi do done esac time " +
		"for case select function in ! if elif while until mapfile readarray dirs enable caller compgen complete history bind coproc")
	leaves   = []string{"exit", "return", "false", "break", "continue"}
	endsWell = []string{"echo", "printf", "true", ":"}

	hereDoc     = regexp.MustCompile("(?:^|[^<])<<-?[ \\t]*['\"\\\\]?([A-Za-z_][A-Za-z0-9_]*)")
	shellFunc   = regexp.MustCompile(`(?:^|[;\n])[ \t]*(?:function[ \t]+([A-Za-z_][A-Za-z0-9_-]*)[ \t]*(?:\([ \t]*\))?|([A-Za-z_][A-Za-z0-9_-]*)[ \t]*\([ \t]*\))[ \t\n]*\{(?:\$\{[^}]*\}|[^}])*\}`)
	commentLine = regexp.MustCompile(`^[ \t]*#`)
	braceLine   = regexp.MustCompile(`([{}])[ \t]*\n`) // the operator takes one space with it, and must leave the new line
	unreadable  = regexp.MustCompile(`=~|=\(|\(\(|\[\[[^\]]*\(|\beval\b|[<>]\(|;;|[A-Za-z0-9_-][ \t]*\([ \t]*\)[ \t\n]*[{(]|\btrap\b[^\n]*\bERR\b`)
	asksFor     = regexp.MustCompile(`\b(?:command[ \t]+-[vV]|which|type|hash)[ \t]+([A-Za-z0-9_.+-]+)`)
	noProgram   = regexp.MustCompile(`'[^']*'(?:\\''[^']*')+|\$\(\([^()]*\)\)`) // it's in quotes, and sums
	listsOrSums = regexp.MustCompile(`=\(|\(\(|\[\[[^\]]*\(`)
	asksResult  = regexp.MustCompile(`\$\?|PIPESTATUS`)
	// a script in quotes, another quoted text, or a comment
	quotedOrComment = regexp.MustCompile(`(?m)(\b(?:(?:ba|da|z)?sh\s+(?:-\S+\s+(?:pipefail\s+)?)*?-[a-z]*c|eval)\s+(?:'[^']*'|"(?:[^"\\]|\\.)*"))|` +
		"'[^']*'(?:\\\\''[^']*')*|\"(?:[^\"$`\\\\]|\\\\.|\\$\\((?:[^()\"]|\"[^\"]*\"|\\([^()]*\\))*\\)|\\$[^(\"`]|`[^`\"]*`)*\"|\\$\\{[^}]*\\}|\\$\\(\\([^()]*\\)\\)|(?:^|\\s)#[^\\n]*")
	keptText    = regexp.MustCompile(`_q([0-9]+)q_`)
	innerShell  = regexp.MustCompile(`(\b(?:ba|da|z)?sh((?:[ \t]+(?:-[A-Za-z]+|pipefail|errexit))*)[ \t]+-([A-Za-z]*)c[ \t]+['"])`)
	errexitOn   = regexp.MustCompile(`(?:^| )-[A-Za-z]*e|(?:^| )-[A-Za-z]*o errexit`)
	errexitOff  = regexp.MustCompile(`(?:^| )\+[A-Za-z]*e`)
	programName = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9.+-]*(?:_[A-Za-z0-9.+_-]+)?$`)
	ownPlace    = regexp.MustCompile(`\bPATH=|(?:^|[;&|\n(])[ \t]*(?:\.|source)[ \t]|\balias\b|;;`)
	setsUp      = regexp.MustCompile(`\b(?:install|i|ci|sync|add|setup|bootstrap|provision|deps|bundle|enable|use|make|curl|wget|docker)\b|\.sh\b`)
	// where: what the message begins with, its line, name: what was not there, words: the shell's reason, module: python's
	notThere = regexp.MustCompile(`^(?:([^\s:]+): ((?:line )?[0-9]+: )?([^:]+): (?:command )?` +
		`(not found|No such file or directory|Permission denied|cannot execute.*|Exec format error|Is a directory)` +
		`|\S*python[0-9.]*: No module named (\S+))$`)
	ourShells = []string{"/bin/sh", "sh", "bash", "/bin/bash", "dash", "zsh"}
	keyword   = regexp.MustCompile(`^(?:(?:then|do|else) )+`)
	password  = regexp.MustCompile(`://[^/\s'"]+@`)

	errUnreadable = errors.New("not read")
)

// longestRead is how many characters a command may have to be read at all.
const longestRead = 20_000

// shellNode is a command, or a group: what stands in brackets, between `if`
// and `fi`, or between `do` and `done`.
type shellNode struct {
	shellPart
	kind      string // "" for a command, "(", "{", "if" or "do"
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
		if commentLine.MatchString(line) {
			continue
		}
		lines = append(lines, line)
		for _, m := range hereDoc.FindAllStringSubmatch(line, -1) {
			ends = append(ends, m[1])
		}
	}
	text := braceLine.ReplaceAllString(strings.Join(lines, "\n"), "$1 \n")
	text = strings.ReplaceAll(strings.ReplaceAll(text, "\n{", "\n {"), "\n}", "\n }")
	for _, m := range shellFunc.FindAllStringSubmatch(text, -1) {
		names = append(names, util.OrStr(m[1], m[2]))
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
	closing := func(kinds ...string) bool {
		if len(stack) < 2 || !slices.Contains(kinds, top().kind) {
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
			begin(p.before, false, negated)
		case p.before == ")":
			if !closing("(", "{") {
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

func (n *shellNode) saysNothing(key string) bool {
	if len(n.words) == 0 || slices.Contains(saysNothing, n.words[0]) {
		return true
	}
	if key == "verify" && n.words[0] == "git" && !gitSays.MatchString(strings.Join(n.words, " ")) {
		return true
	}
	return key == "verify" && (slices.Contains(prepares, n.words[0]) || slices.Contains(installers, n.words[0]) &&
		(len(n.words) == 1 || slices.ContainsFunc(n.words[1:min(len(n.words), 4)], func(w string) bool { return slices.Contains(installs, w) })))
}

// commands are those in a command or a group.
func (n *shellNode) commands() []*shellNode {
	if n.kind == "" {
		return []*shellNode{n}
	}
	var out []*shellNode
	for _, inside := range n.lists {
		for _, st := range inside {
			for _, link := range st.chain {
				for _, each := range link.pipeline {
					out = append(out, each.commands()...)
				}
			}
		}
	}
	return out
}

func (n *shellNode) is(names []string) bool {
	return n.kind == "" && len(n.words) > 0 && slices.Contains(names, n.words[0])
}

func (l shellLink) end() *shellNode { return l.pipeline[len(l.pipeline)-1] }

// lostFinder looks for the first failure that nobody sees. key: the section of
// the trial. asked: the check looks at the output too. functions: the script's own.
type lostFinder struct {
	key       string
	asked     bool
	functions []string
}

type lostCommand struct {
	node  *shellNode
	why   string
	chain []shellLink
}

// tells: the failure of this command says something.
func (f lostFinder) tells(n *shellNode) bool {
	return n.kind == "" && !n.saysNothing(f.key) && !n.is(f.functions) && (!f.asked || n.is(silentTests))
}

// condition: `[ -f .env ] && . .env`, `grep -q TODO x && { echo no; exit 1; }`: a question, not a test.
func (f lostFinder) condition(judged []shellLink) bool {
	if len(judged) < 2 {
		return false
	}
	head, end := judged[0].end(), judged[len(judged)-1].end()
	if end.kind != "" {
		return slices.ContainsFunc(end.commands(), func(c *shellNode) bool { return c.is(leaves) })
	}
	if len(end.words) == 0 || end.is(leaves) || end.is(f.functions) {
		return true
	}
	return end.saysNothing(f.key) && !end.is(endsWell) && head.is(silentTests)
}

// find is the first lost command, nil when there is none. own: why the last
// result is lost ("" when it counts). stops: `set -e` holds. pipes: `pipefail`
// does. inner: in brackets or a pipe, where `exit` leaves only these.
func (f lostFinder) find(statements []*shellStatement, own string, stops, pipes, inner bool) *lostCommand {
	for i, st := range statements {
		if first := st.chain[0].pipeline[0]; first.is([]string{"set"}) {
			options := strings.Join(first.words[1:], " ")
			stops = (stops || errexitOn.MatchString(options)) && !errexitOff.MatchString(options)
			pipes = (pipes || strings.Contains(options, "pipefail")) && !strings.Contains(options, "+o pipefail")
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
		condition := f.condition(st.chain[start:])
		for j, link := range st.chain {
			node, followed, why := link.end(), j < last, ""
			if j >= start && !condition && (!stops || followed || node.negated) {
				why = lost
			}
			if why != "" && stops {
				why = "kept"
			}
			if node.kind != "" {
				if condition && !followed {
					continue
				}
				if why != "" && !stops && start > 0 && j == start && node.kind == "(" &&
					slices.ContainsFunc(node.commands(), func(c *shellNode) bool { return c.is([]string{"exit"}) }) &&
					slices.ContainsFunc(st.chain[:start], func(l shellLink) bool { return f.tells(l.end()) }) {
					return &lostCommand{st.chain[0].end(), "inner", st.chain}
				}
				inside := why
				if node.loop {
					inside = "loop"
				}
				ownShell := node.kind == "(" || len(link.pipeline) > 1
				for _, list := range node.lists {
					if found := f.find(list, inside, stops && !followed && !node.negated, pipes, (inner || ownShell) && why != ""); found != nil {
						return found
					}
				}
			} else if why != "" && f.tells(node) && (start == 0 || node.is(silentTests)) {
				return &lostCommand{node, why, st.chain}
			} else if inner && start > 0 && j == start && node.is([]string{"exit"}) &&
				slices.ContainsFunc(st.chain[:start], func(l shellLink) bool { return f.tells(l.end()) }) {
				return &lostCommand{st.chain[0].end(), "inner", st.chain}
			}
			if len(link.pipeline) > 1 && !pipes && !f.asked && node.is(passesOn) {
				for _, each := range link.pipeline[:len(link.pipeline)-1] {
					for _, before := range each.commands() {
						if f.tells(before) {
							return &lostCommand{before, "pipe", st.chain}
						}
					}
				}
			}
		}
	}
	return nil
}

// alwaysPasses is the one command that tests something, when `|| echo ...`
// behind it always ends well; else nil.
func (f lostFinder) alwaysPasses(statements []*shellStatement) *shellNode {
	var telling *shellNode
	for i, st := range statements {
		for _, link := range st.chain {
			for _, c := range link.end().commands() {
				if !f.tells(c) {
					continue
				}
				if i < len(statements)-1 {
					return nil
				}
				if telling == nil {
					telling = c
				}
			}
		}
	}
	if telling == nil {
		return nil
	}
	chain := statements[len(statements)-1].chain
	if behind := chain[len(chain)-1]; len(chain) < 2 || behind.op != "||" || !behind.end().is(endsWell) {
		return nil
	}
	return telling
}

// LostFailure is a command whose failure the whole cmd passes over, "" when
// there is none. why: "line" (others follow it), "loop" (only the last round
// counts), "pipe" (only the pipe's last program does), "kept" (`set -e` does
// not stop there), "inner" (`exit` leaves only the brackets or the pipe) or
// "answer" (`|| echo` always ends well).
func LostFailure(cmd, key string, asked bool) (command, why string) {
	return lostFailure(cmd, key, asked, false)
}

func lostFailure(cmd, key string, asked, brief bool) (command, why string) {
	if len([]rune(cmd)) > longestRead {
		return "", ""
	}
	text, functions := withoutTexts(cmd)
	if asksResult.MatchString(text) {
		return "", ""
	}
	var texts []string // a quoted text can hold anything; a script for another shell is read, a comment is not
	text = quotedOrComment.ReplaceAllStringFunc(text, func(s string) string {
		if at := strings.Index(s, "#"); at == 0 || at > 0 && strings.TrimSpace(s[:at]) == "" {
			return s[:at]
		}
		if quotedOrComment.FindStringSubmatch(s)[1] != "" {
			return s
		}
		texts = append(texts, s)
		return fmt.Sprintf("_q%dq_", len(texts)-1)
	})
	if unreadable.MatchString(text) {
		return "", ""
	}
	statements, err := shellStatements(innerShell.ReplaceAllStringFunc(text, func(s string) string {
		m := innerShell.FindStringSubmatch(s)
		given, stops, pipes := m[2]+" -"+m[3], "set +e; ", "set +o pipefail; "
		if errexitOn.MatchString(given) {
			stops = "set -e; "
		}
		if strings.Contains(given, "pipefail") {
			pipes = "set -o pipefail; "
		}
		return s + stops + pipes
	}))
	if err != nil {
		return "", ""
	}
	finder := lostFinder{key, asked, functions}
	found := finder.find(statements, "", false, false, false)
	if found == nil && key == "verify" && !asked {
		if node := finder.alwaysPasses(statements); node != nil {
			found = &lostCommand{node, "answer", statements[len(statements)-1].chain}
		}
	}
	if found == nil {
		return "", ""
	}
	var shown []string
	for _, link := range found.chain {
		var pipeline []string
		for _, node := range link.pipeline {
			if text := node.typed(); brief && node.kind == "" && len(node.words) > 0 {
				pipeline = append(pipeline, node.words[0])
			} else if !brief || node.kind != "" {
				pipeline = append(pipeline, text)
			}
		}
		if link.op != "" {
			shown = append(shown, link.op)
		}
		if text := strings.Join(pipeline, " | "); text != "" {
			shown = append(shown, text)
		}
	}
	return shownCommand(keptText.ReplaceAllStringFunc(strings.Join(shown, " "), func(s string) string {
		n, err := strconv.Atoi(strings.Trim(s, "_q"))
		if err != nil || n >= len(texts) {
			return s
		}
		return texts[n]
	})), found.why
}

// typed is the command as it was typed, without its redirects; a group in short.
func (n *shellNode) typed() string {
	switch n.kind {
	case "":
		return keyword.ReplaceAllString(n.text, "")
	case "(":
		return "( ... )"
	case "{":
		return "{ ... }"
	case "if":
		return "if ... fi"
	}
	return "the loop"
}

func shownCommand(line string) string {
	line = password.ReplaceAllString(line, "://***@")
	if r := []rune(line); len(r) > 120 {
		line = string(r[:117]) + "..."
	}
	return line
}

var lostWhy = map[string]string{
	"line":   "the shell goes on after it, and only the last command's result counts",
	"loop":   "a loop goes on after it, and only the last round's result counts",
	"pipe":   "a pipe has the result of its last program only",
	"kept":   "`set -e` does not stop at `!` or at what stands before `&&`",
	"inner":  "`exit` leaves only the brackets or the pipe that it stands in, and the shell goes on after them",
	"answer": "what stands behind `||` always ends well",
}

var lostCure = map[string]string{
	"line":   "If its failure should count, put `|| exit 1` behind it",
	"loop":   "If its failure should count, put `|| exit 1` behind it, in the loop",
	"pipe":   "If its failure should count, write its output to a file first (`... > out.log || exit 1`), and read that file after it",
	"kept":   "If its failure should count, put `|| exit 1` behind it",
	"inner":  "Put `|| exit 1` behind the brackets or the pipe too",
	"answer": "Leave that out, or end it with `exit 1`: `|| { echo ...; exit 1; }`",
}

// LostFailureWarnings warns of each command of the trial, under these keys,
// that counts as passed or done although a part of it failed. brief names only
// the programs, for a text that others read: an argument can hold a secret.
func LostFailureWarnings(sp util.M, brief bool, keys ...string) []string {
	var out []string
	for _, key := range keys {
		for i, cmd := range util.Maps(sp[key]) {
			if typ, ok := cmd["type"]; ok && typ != "shell" || !util.Truthy(cmd["run"]) || util.Truthy(cmd["expect_exit"]) {
				continue
			}
			command, why := lostFailure(util.Str(cmd["run"]), key, util.Truthy(cmd["expect_stdout"]), brief)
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
			part := Repr(command)
			if brief { // what stands first can be the end of a value
				part = "a part of it"
			}
			out = append(out, fmt.Sprintf("[[%s]] %d counts as done when %s fails, %s: %s. %s", key, i+1, part, what, lostWhy[why], cure))
		}
	}
	return out
}

// Programs are the programs that cmd starts by name: none when it finds them
// in a place of its own.
func Programs(cmd string) []string {
	if len([]rune(cmd)) > longestRead {
		return nil
	}
	text, functions := withoutTexts(cmd)
	if ownPlace.MatchString(text) {
		return nil
	}
	asked := map[string]bool{}
	for _, m := range asksFor.FindAllStringSubmatch(text, -1) {
		asked[m[1]] = true
	}
	text = noProgram.ReplaceAllString(text, "_")
	if listsOrSums.MatchString(text) {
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
				!asked[name] {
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
	for _, key := range []string{"setup", "preflight"} {
		for _, c := range util.Maps(sp[key]) {
			setup = append(setup, util.Str(c["run"]))
		}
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
					"is asked to install it there, that part of the check cannot run: install it, or name its full path", Repr(util.Str(check["name"])), name))
			}
		}
	}
	return out
}

// ShellWarnings are both kinds, for validate, doctor and the dry run.
func ShellWarnings(sp util.M, plan []PlanItem) []string {
	return append(LostFailureWarnings(sp, false, "setup", "preflight", "verify", "teardown"), MissingProgramWarnings(sp, plan)...)
}

// answered: what stands behind `||` answered for the program, as in `rg x || grep x`.
func answered(run, name string) bool {
	parts := shellParts(run)
	for i, p := range parts {
		if !slices.Contains(strings.Fields(p.text), name) {
			continue
		}
		for parts[i].after == "|" && i+1 < len(parts) {
			i++
		}
		if parts[i].after == "||" && i+1 < len(parts) && len(parts[i+1].words) > 0 && !slices.Contains(leaves, parts[i+1].words[0]) {
			return true
		}
	}
	return false
}

// ProgramMissing is what to say beside a check's verdict when a program that
// it needs was not there, else "".
func ProgramMissing(check, res util.M) string {
	if check["type"] != "shell" || util.Truthy(res["timed_out"]) || res["exit_code"] == nil {
		return ""
	}
	code, run, passed := util.Int(res["exit_code"], -1), util.S(check["run"]), util.Truthy(res["passed"])
	couldNot := code == 126 || code == 127
	if passed && couldNot {
		return "" // that is what it asks for
	}
	text := util.S(res["stderr"])
	if merged, _ := ErrorOutput(run, util.Truthy(check["expect_exit"])); merged {
		text += "\n" + util.S(res["stdout"])
	}
	said, name := "", ""
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		m := notThere.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		name = util.OrStr(m[3], m[5])
		// only the check's own shell or script, and what the check itself names: a product can print such lines too
		ours := m[5] != ""
		if m[4] == "not found" {
			ours = m[2] != "" && strings.Contains(run, m[1])
			if slices.Contains(ourShells, m[1]) {
				ours = strings.Contains(run, name)
			}
		}
		if couldNot || ours {
			if said = line; !strings.Contains(run, name) { // not in the trial's words: it can be a secret's value
				said = strings.Replace(line, name, "...", 1)
			}
			break
		}
	}
	if said == "" && !couldNot || passed && answered(run, name) {
		return ""
	}
	what, verb := "was not found", "install"
	if code == 126 {
		what = "was there but could not be started"
	}
	if said != "" && strings.Contains(name, "/") {
		verb = "make"
	}
	said = util.OrStr(util.Clip(password.ReplaceAllString(said, "://***@"), 200), fmt.Sprintf("exit %d", code))
	if passed {
		return fmt.Sprintf("a program it needs %s (%s). The check passed without it, and may not have judged the work: put it there and make a new attempt", what, said)
	}
	return fmt.Sprintf("a program it needs %s (%s). If the worker was to %s it, that is its failure. If not, the check may not have judged the work: "+
		"put it there and make a new attempt", what, said, verb)
}
