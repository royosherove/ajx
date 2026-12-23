package spec

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/royosherove/ajx/internal/util"
)

// ErrorOutput says where a check's shell command sends its error output.
// merged: some of it comes out as standard output (`2>&1`), so ajx looks for
// credential errors there too. hidden: the command whose error output nobody
// sees (`2>/dev/null`, a pipe into `grep -q`) although a failed sign-in in it
// would decide the check. The Python CLI's error_output is the same rule.
// shortcut: this reads the everyday shapes, not the whole shell grammar. What
// it does not understand is neither merged nor hidden. Use a real parser when
// here-documents, functions or eval must be judged too.
func ErrorOutput(cmd string, expectsFailure bool) (merged bool, hidden string) {
	parts := shellParts(cmd)
	start := 0         // where the pipeline of this part begins
	showsText := false // an echo or printf whose text comes out: it can be that of a captured command
	for i, p := range parts {
		showsText = showsText || len(p.words) > 0 && (p.words[0] == "echo" || p.words[0] == "printf") && !p.captured && (p.after != "|" || pipeShows(parts[i+1:]))
	}
	for i, p := range parts {
		if p.before != "|" {
			start = i
		}
		out, err := "shown", "error"
		if p.captured && !showsText || p.after == "|" && !pipeShows(parts[i+1:]) {
			out = "gone"
		}
		for _, r := range p.redirects {
			switch r {
			case "2=1":
				err = out
			case "1=2":
				out = err
			case "1:":
				out = "gone"
			case "2:":
				err = "gone"
			case "b:":
				out, err = "gone", "gone"
			}
		}
		first, last := i, i+1
		if p.group { // a redirect behind a bracket, `fi` or `done` is that of the commands before it
			first, last = p.from, i
		} else if len(p.words) == 1 && p.words[0] == "exec" { // that of everything after it
			first, last = i+1, len(parts)
		}
		merged = merged || err == "shown" && (len(p.words) > 0 || p.group)
		for j := first; j < last && err == "gone" && hidden == ""; j++ {
			from := start
			if j != i {
				from = j
			}
			if parts[j].decides(parts, j, from, expectsFailure || j == i && p.captured && emptyTest.MatchString(cmd)) {
				hidden = parts[j].text
			}
		}
	}
	return merged, hidden
}

// HiddenErrorsWarning is the warning for a check whose command hides its errors.
func HiddenErrorsWarning(name, command string) string {
	return fmt.Sprintf("the check %s throws away the error output of %s, so ajx cannot see when it had no valid sign-in, and the check "+
		"can pass or fail for that reason alone: let it print its errors (drop 2>/dev/null, &>/dev/null, or 2>&1 before a pipe), or set "+
		"allow_auth_errors = true when a refused sign-in is what it checks", Repr(name), Repr(command))
}

type shellPart struct {
	text, before, after string // before and after: the operators around it
	words, redirects    []string
	from                int  // for a group: the first part inside its bracket
	negated             bool // its failure does not fail the check
	captured            bool // inside $( ) or backticks
	group               bool // only what follows a closing bracket, `fi`, `done` or `esac`
}

// signsIn are programs that sign in to an account: their hidden errors always matter.
var signsIn = []string{"aws", "gcloud", "gsutil", "bq", "az", "gh", "glab", "kubectl", "helm", "terraform", "tofu", "pulumi", "cdk", "sam",
	"vercel", "netlify", "firebase", "heroku", "fly", "flyctl", "wrangler", "doctl", "supabase", "railway"}

// signsNowhereIn are everyday local programs, and those that print no words ajx could know.
var signsNowhereIn = []string{"test", "[", "[[", "command", "type", "which", "hash", "grep", "egrep", "fgrep", "rg", "ls", "cat", "head", "tail",
	"wc", "stat", "find", "diff", "cmp", "cd", "pwd", "echo", "printf", "true", "false", ":", "rm", "mkdir", "touch", "mv", "cp", "ln", "chmod",
	"sort", "uniq", "cut", "tr", "sed", "awk", "jq", "tee", "kill", "pkill", "pgrep", "ps", "sleep", "wait", "read", "date", "basename", "dirname",
	"readlink", "realpath", "file", "sha256sum", "shasum", "md5sum", "exit", "return", "export", "set", "unset", "local", "source", ".", "lsof",
	"curl", "wget", "nc", "sqlite3", "docker", "podman", "fi", "done", "esac", "for", "case"}

// staysLocal: this call of a program that can sign in, or run anything, does not.
func staysLocal(words []string) bool {
	second := ""
	for i, w := range words[1:] {
		if option := words[i]; i > 0 && !strings.HasPrefix(w, "-") && strings.HasPrefix(option, "-") && !strings.Contains(option, "=") &&
			(words[0] != "git" || option == "-C" || option == "-c") {
			continue // its value, or that of a flag that takes none: then a warning too many
		}
		if second = w; w == "--version" || w == "--help" || w == "-h" || !strings.HasPrefix(w, "-") {
			break
		}
	}
	switch {
	case slices.Contains(signsNowhereIn, words[0]):
		return true
	case slices.Contains(signsIn, words[0]):
		return slices.Contains([]string{"--version", "--help", "-h", "version", "help", "fmt", "validate", "lint", "template", "completion",
			"synth", "build", "local", "bicep"}, second) || slices.Contains(words, "-backend=false")
	case words[0] == "git":
		return !slices.Contains([]string{"ls-remote", "fetch", "pull", "push", "clone"}, second)
	case interpreter.MatchString(words[0]): // `python3 -c ...`, `node -e ...`: a one-line test
		return len(words) > 1 && strings.HasPrefix(words[1], "-")
	}
	return false
}

var (
	shellPrefix   = []string{"!", "if", "elif", "while", "until", "then", "else", "do", "time"}
	launchers     = []string{"env", "sudo", "nohup", "timeout", "command", "xargs", "npx", "pnpx", "bunx", "uvx"}
	quotedScript  = regexp.MustCompile(`\b(?:(?:ba|da|z)?sh\s+(?:-\S+\s+(?:pipefail\s+)?)*?-[a-z]*c|eval)\s+(?:'([^']*)'|"((?:[^"\\]|\\.)*)")`)
	escaped       = regexp.MustCompile(`\\(["$\\` + "`" + `])`)
	quotedText    = regexp.MustCompile("'[^']*'|\"(?:[^\"$`\\\\]|\\\\.|\\$[^(\"`])*\"")
	variableText  = regexp.MustCompile(`\$\{[^}]*\}`)
	shellComment  = regexp.MustCompile(`(?m)(^|\s)#.*$`)
	inputFrom     = regexp.MustCompile(`<<?<?\s*[^\s;|&()<>]+`)
	redirectBoth  = regexp.MustCompile(`(?:&>>?\s*|>&\s*)([^\s;|&()<>0-9-][^\s;|&()<>]*)`)
	redirectFD    = regexp.MustCompile(`([0-9]?)>&\s*([0-9-])`)
	redirectFile  = regexp.MustCompile(`([0-9]?)>[>|]?\s*([^\s;|&()<>]+)`)
	shellOperator = regexp.MustCompile("\\$\\(|&&|\\|\\||[;|&()\\n`]|(?:^|\\s)[{}](?:\\s|$)")
	assignment    = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`)
	interpreter   = regexp.MustCompile(`^(python[0-9.]*|node|ruby|perl|php)$`)
	launcherArg   = regexp.MustCompile(`^(-.*|[0-9.]+[smhd]?)$`)
	emptyTest     = regexp.MustCompile(`-z\s|!=`)
)

func shellParts(cmd string) []shellPart {
	s := strings.ReplaceAll(cmd, "\\\n", " ")
	s = quotedScript.ReplaceAllStringFunc(s, func(m string) string {
		found := quotedScript.FindStringSubmatch(m)
		return "( " + found[1] + escaped.ReplaceAllString(found[2], "$1") + " )"
	})
	s = quotedText.ReplaceAllString(s, "_")
	s = strings.ReplaceAll(s, `"`, " ") // text with a command inside
	s = variableText.ReplaceAllString(s, "_")
	s = shellComment.ReplaceAllString(s, " ")
	s = inputFrom.ReplaceAllString(s, " ")
	s = strings.ReplaceAll(s, "|&", " 2>&1 |")
	s = redirectFD.ReplaceAllString(s, " \x01$1=$2 ")
	s = redirectBoth.ReplaceAllString(s, " \x01b:$1 ")
	s = redirectFile.ReplaceAllString(s, " \x01$1:$2 ")
	var parts []shellPart
	var open []bool // brackets around this place: is their output captured?
	var began []int // and the part each one began with
	closed := 0
	before, resumes := "", false
	add := func(text, after string) {
		p := shellPart{before: before, after: after, captured: slices.Contains(open, true)}
		for _, w := range strings.Fields(text) {
			if w[0] != 1 {
				p.words = append(p.words, w)
				continue
			}
			from, to, isFile := strings.Cut(w[1:], ":")
			if !isFile {
				from, to, _ = strings.Cut(w[1:], "=")
			}
			from = util.OrStr(from, "1")
			switch {
			case !isFile:
				p.redirects = append(p.redirects, from+"="+to)
			case to == "/dev/stderr":
				p.redirects = append(p.redirects, from+"=2")
			case to == "/dev/stdout":
				p.redirects = append(p.redirects, from+"=1")
			case to != "/dev/tty":
				p.redirects = append(p.redirects, from+":")
			}
		}
		p.text = strings.Join(p.words, " ")
		for launched := false; len(p.words) > 0; p.words = p.words[1:] {
			w := p.words[0]
			if launches := slices.Contains(launchers, w) && !(w == "command" && len(p.words) > 1 && strings.ToLower(p.words[1]) == "-v"); !launches &&
				!slices.Contains(shellPrefix, w) && !assignment.MatchString(w) && !(launched && launcherArg.MatchString(w)) {
				break
			} else if launches {
				launched = true
			} else if launched && w == "-u" && len(p.words) > 1 { // a user or a variable
				p.words = p.words[1:]
			}
			p.negated = p.negated || slices.Contains([]string{"!", "if", "elif", "while", "until"}, w)
		}
		if len(p.words) > 2 && (slices.Contains([]string{"npm", "pnpm", "yarn", "bun"}, p.words[0]) && slices.Contains([]string{"dlx", "exec", "x"}, p.words[1]) ||
			slices.Contains([]string{"uv", "poetry", "pipx"}, p.words[0]) && p.words[1] == "run") {
			for p.words = p.words[2:]; len(p.words) > 1 && strings.HasPrefix(p.words[0], "-"); p.words = p.words[1:] {
			}
		}
		if len(p.words) > 0 { // vercel@latest
			if name, _, found := strings.Cut(p.words[0], "@"); found && name != "" {
				p.words[0] = name
			}
		}
		if len(p.words) > 0 && strings.HasPrefix(p.words[0], "/") { // the program, wherever it is installed
			p.words[0] = p.words[0][strings.LastIndex(p.words[0], "/")+1:]
		}
		p.group = before == ")" && len(p.words) == 0 || len(p.words) == 1 && slices.Contains([]string{"fi", "done", "esac"}, p.words[0])
		if before == ")" {
			p.from = closed
		}
		if !resumes { // what follows $( ) belongs to the command around it
			parts = append(parts, p)
		}
		resumes = false
	}
	at := 0
	for _, m := range append(shellOperator.FindAllStringIndex(s, -1), []int{len(s), len(s)}) {
		op := strings.TrimSpace(s[m[0]:m[1]])
		text := s[at:m[0]]
		at = m[1]
		add(text, op)
		before = op
		switch op {
		case "$(":
			open, began = append(open, true), append(began, len(parts))
		case "(", "{":
			open, began = append(open, false), append(began, len(parts))
		case "`":
			if n := len(open); n > 0 && open[n-1] {
				open, began, resumes = open[:n-1], began[:n-1], true
			} else {
				open, began = append(open, true), append(began, len(parts))
			}
		case ")", "}":
			before = ")"
			if n := len(open); n > 0 {
				resumes, closed = open[n-1], began[n-1]
				open, began = open[:n-1], began[:n-1]
			}
		}
	}
	return parts
}

// SignsIn: the command runs a program that signs in to an account.
func SignsIn(cmd string) bool {
	for _, p := range shellParts(cmd) {
		if len(p.words) > 0 && slices.Contains(signsIn, p.words[0]) && !staysLocal(p.words) {
			return true
		}
	}
	return false
}

// pipeShows: what goes into this pipe comes out of the check.
func pipeShows(rest []shellPart) bool {
	for _, p := range rest {
		if len(p.words) == 0 || slices.Contains(p.redirects, "1:") || slices.Contains(p.redirects, "b:") ||
			!slices.Contains([]string{"tee", "cat", "head", "tail", "sort", "uniq", "sed", "awk"}, p.words[0]) {
			return false
		}
		if p.after != "|" {
			return true
		}
	}
	return false
}

// decides: a failed sign-in in this command can decide the check unseen.
func (p shellPart) decides(parts []shellPart, i, start int, failureWanted bool) bool {
	if len(p.words) == 0 || staysLocal(p.words) {
		return false
	}
	if slices.Contains(signsIn, p.words[0]) || failureWanted || p.negated || parts[start].negated {
		return true
	}
	for ; parts[i].after == "|" && i+1 < len(parts); i++ {
	}
	return parts[i].after == "||" && i+1 < len(parts) && len(parts[i+1].words) > 0 &&
		!slices.Contains([]string{"exit", "return", "false"}, parts[i+1].words[0])
}
