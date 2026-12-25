package builtin

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/royosherove/ajx/internal/plugin"
	"github.com/royosherove/ajx/internal/util"
)

// How [runner] type = "wrapper" puts the worker's command behind its prefix
// (Python: lib/ajx/wrapper_prefix.py).
//
// Some programs keep their arguments apart (sudo, docker exec): they get the
// worker's words as they are. ssh joins its arguments with spaces and hands
// the line to a shell on the other side: it gets one quoted line, so nothing
// in the task text, an argument or a path is read as a command there. sudo -i
// and sudo -s make a line of the words again and spoil some: see packed.

func wordSet(words string) map[string]bool {
	set := map[string]bool{}
	for _, w := range strings.Fields(words) {
		set[w] = true
	}
	return set
}

const (
	rightPrefix  = `prefix = ["ssh", "user@host", "cd {workspace} &&"]`
	rightScript  = `prefix = ["sh", "-c", "cd {workspace} && exec \"$@\"", "sh"]`
	shellOptions = `(?: [-+]\w*[oO] \w+| [-+]\S*)*`
	shellCommand = `-(?:\w*(?:c\w*[oO]|[oO]\w*c)\w* \w+|[A-Za-z]*c[A-Za-z]*)`
)

var (
	sshPrograms = wordSet("ssh slogin autossh rsh remsh dbclient plink")
	joinsArgs   = wordSet("ssh slogin autossh rsh remsh dbclient plink watch eval")
	shellNames  = wordSet("sh bash rbash dash zsh ksh mksh yash ash csh tcsh fish nu xonsh elvish pwsh su runuser script")
	// shortcut: only the first program is looked up. A program further on
	// (`sudo ./my-script`) is trusted to keep its arguments apart too; read
	// each program's own options when that must be told apart.
	keepsApart = wordSet("sudo doas env nice ionice nohup setsid stdbuf timeout gtimeout time docker podman nerdctl " +
		"kubectl oc devcontainer firejail bwrap sandbox-exec chroot unshare nsenter chrt taskset numactl systemd-run " +
		"caffeinate arch strace xvfb-run")

	// These change [env], or start the worker where it is not set.
	dropsEnv = wordSet("sudo docker podman nerdctl kubectl oc devcontainer systemd-run")
	// These run the worker on this machine as this user, but it may see other files or no network there.
	sandboxes = wordSet("firejail bwrap sandbox-exec chroot unshare nsenter apptainer singularity distrobox toolbox")
	// These only start the worker: same machine, same user, same variables.
	onlyStarts = wordSet("env nice ionice nohup setsid stdbuf timeout gtimeout time chrt taskset numactl caffeinate arch strace " +
		"xvfb-run exec command @ * 0")
	starterValues = map[string]string{"env": "uC", "nice": "n", "timeout": "sk", "gtimeout": "sk", "ionice": "cn", "stdbuf": "ioe",
		"strace": "oes", "time": "of", "xvfb-run": "nsefwp", "taskset": "c", "sudo": "ugpCDhRrtTU"}
	starterLongValue = wordSet("--signal --kill-after --unset --chdir --adjustment --class --output --format --server-args --server-num --user --group")
	clearsEnv        = wordSet("--ignore-environment --clearenv --cleanenv --containall")
	envClears        = regexp.MustCompile(`^-(?:[v0]*i.*)?$`)
	keepsEnv         = regexp.MustCompile(`^(?:-[A-Za-z]*E|--preserve-env|--scope)$`)
	// sudo's options: `-i`, `-Hiu x`; and those that take the next word as their value
	sudoShellFlag = regexp.MustCompile(`^(?:-[^-ugpCDhRrtTU]*[is].*|--log(?:in?)?|--sh(?:e(?:ll?)?)?)$`)
	sudoValueFlag = regexp.MustCompile(`^(?:-[^-ugpCDhRrtTU]*[ugpCDhRrtTU]|--(?:user|group|chdir|chroot|close-from|` +
		`command-timeout|host|prompt|role|type|other-user))$`)
	// a script that hands "$@" on to a shell, and signs that it quotes them itself
	allArguments = regexp.MustCompile(`\$\{?[@*]`)
	quotesItself = regexp.MustCompile(`(?i)%q|@Q|\(q|:q|\bsed\b|quote|escape`)
	argsToShell  = regexp.MustCompile(`\s-[A-Za-z]*c\s+(?:"[^"]*)?\$\{?[@*]`)
	hereDocument = regexp.MustCompile("(?:^|[^<])<<-?[ \\t]*[\"'\\\\]?([^ \\t\"'\\\\<>|;&()]+)")
	arrayOrSaved = regexp.MustCompile(`(?:^|\s)\w+\+?=(?:\(|"[^"]*\$\{?[@*]|\$\{?[@*])`)
	maskedValue  = regexp.MustCompile(`=(?:"_*"|'_*')`)
	redirection  = regexp.MustCompile(`\d*[<>]+&?\s*[^\s;]*`)
	opensStep    = regexp.MustCompile(`^\s*(?:\{|if\s|while\s|until\s|!\s)`)
	// in a script that has a function or sets "$@" itself, "$@" can be something else than the worker's command
	otherArguments = regexp.MustCompile(`(?m)(?:^|[;&|{(]|\b(?:then|else|do)\s)\s*[^\s"'()]+\s*\(\s*\)|\bfunction\s|` +
		`\bset\s+(?:(?:[-+]\w+\s+(?:\w+\s+)?)*--(?:\s|$)|-\s)`)
	continued = regexp.MustCompile(`\\\n`)
	notPlain  = regexp.MustCompile(`[^A-Za-z0-9_]`)

	shellBreaks = regexp.MustCompile("[\\s\\v\\x00;&|()<>'\"`$\\\\{}]+")
	// A step that starts with a launcher (or one of keepsApart) runs the
	// program behind its options; a container program does so after exec, run
	// or enter.
	containers = wordSet("docker podman nerdctl kubectl oc apptainer singularity distrobox toolbox")
	launchers  = wordSet("exec command srun")
	optionLike = regexp.MustCompile(`^(?:-|\d|[A-Za-z_]\w*=)`)
	// steps that only name a shell: `test -x /bin/bash`, `. init/bash`, `apt-get install zsh`
	namesOnly = wordSet("eval source test if for which type hash cd pushd export set alias unset mkdir ls echo printf touch rm cp " +
		"mv ln cat module chsh install pull add dpkg rpm pacman git make rsync grep")
	posixShells = wordSet("sh bash rbash dash zsh ksh mksh yash ash")
	userShells  = wordSet("su runuser script") // these take a user or a file before -c
	// What follows the last shell's name: it waits for its command (`-lc`,
	// `-c --`), or reads commands from its input (`-s`).
	awaitsCommand     = regexp.MustCompile(`^` + shellOptions + ` ` + shellCommand + shellOptions + `$`)
	userAwaitsCommand = regexp.MustCompile(`^.* ` + shellCommand + shellOptions + `$`)
	readsInput        = regexp.MustCompile(`^` + shellOptions + ` (?:-[A-Za-z]*s[A-Za-z]*|/dev/stdin)(?: .*)?$`)
	rcfile            = regexp.MustCompile(` --(?:rcfile|init-file) \S+`)
	flagC             = regexp.MustCompile(`^(?:-[A-Za-z]*c|--command(?:=.*)?)$`)
	sudoOptions       = regexp.MustCompile(`^(?: -[A-Za-z]*[ugpCDhRrtT] [^-\s]\S*| -\S+)*$`)
	sudoShell         = regexp.MustCompile(` (?:-[A-Za-z]*[is]|--login|--shell)`)
	substitution      = regexp.MustCompile("\\$\\([^()]*\\)|`[^`]*`")
	innerSubstitution = regexp.MustCompile(`\$\([^()]*\)`)
	lastStep          = regexp.MustCompile(`&&|[|;\n]`)
	clusterC          = regexp.MustCompile(`^-[A-Za-z]*c[A-Za-z]*$`)
	takesCommand      = regexp.MustCompile(`^(?:-[A-Za-z]*c|-c[a-z]{1,2}|--run)$`)
	// `eval "$@"`, `eval` at the end, and `cmd="$*"; eval "$cmd"`; not `eval "$(mise activate)"; ...`
	evalsArgs   = regexp.MustCompile(`eval(?:[^;&|\n]*\$\{?[@*1-9]|[^;&|\n]*$)|=["']?\$\{?[@*](?s:.*)eval[^;&|\n]*\$`)
	assignment  = regexp.MustCompile(`^[A-Za-z_]\w*=`)
	quotedValue = regexp.MustCompile(`=(?:"[^"]*"|'[^']*')`)
	shellSteps  = regexp.MustCompile(`&&|\|\||[;\n]`)
	onlyOptions = regexp.MustCompile(`^` + shellOptions + `$`)
	// ssh's own options that take the next item as their value: `-p 22`, `-tp 22`
	sshValue      = regexp.MustCompile(`^-[^BbcDEeFIiJLlmOoPpQRSWw-]*[BbcDEeFIiJLlmOoPpQRSWw]$`)
	prefixValue   = regexp.MustCompile(`^\{([a-z_]+)\}`)
	nearQuote     = regexp.MustCompile(`[^\x00-\x7f].{0,3}'`) // there a quote can be taken as a part of the character
	nearAnyQuote  = regexp.MustCompile("[^\\x00-\\x7f].{0,3}[\"'`]")
	specialInPath = regexp.MustCompile(`[^\p{L}\p{N}_@%+=:,./ -]`)
)

// $1 is a line end and a dot. In a locale that is not UTF-8 a bash or ksh of
// macOS adds bytes to what $(...) gives, so sh puts the words together in the
// C locale, and env gives the worker its own LC_ALL ($2; empty when it had
// none).
const putBack = `set -- "$(printf "\012.")"; case ${LC_ALL:-${LC_CTYPE:-${LANG-}}} in ""|C|POSIX|*[Uu][Tt][Ff]*);; ` +
	`*) set -- "$1" "${LC_ALL-}"; export LC_ALL=C;; esac; exec ${2+env} ${2+"LC_ALL=$2"} `

// joinedLine is argv as one line for a shell ajx does not know. Between
// single quotes csh still reads a line end and `!`, fish a backslash, and a
// bash in a Chinese or Japanese locale takes the last byte of a character and
// the quote after it as one character (GBK on macOS; with a digit between
// them GB18030 on Linux too). A line with one of these goes to sh, as words
// that printf puts back: sh reads none of the text as code.
func joinedLine(argv []string) string { return lineFor(argv, false) }

// lineFor is joinedLine; ascii also hides every character that is not ASCII.
func lineFor(argv []string, ascii bool) string {
	line := util.ShellJoin(argv)
	if !strings.ContainsAny(line, "\n!\\") && isASCII(line) || strings.Contains(line, "\x00") { // no program starts with a NUL in its arguments
		return line
	}
	words := make([]string, len(argv))
	for i, word := range argv {
		words[i] = printedWord(word, ascii)
	}
	start := putBack
	if strings.Contains(argv[0], "=") { // env would take a=b/tool as an assignment; nice takes it as the program
		start += "${2+nice} ${2+-n} ${2+0} "
	}
	return "sh -c '" + start + strings.Join(words, " ") + "'"
}

// printedWord is word for sh, in double quotes, with nothing in it that a
// shell reads. $(...) drops line ends: they follow as ${1%.}. Hidden as octal
// are the signs that sh reads in double quotes, those that a csh or fish reads
// in single ones, braces (bash 3.2 of macOS expands {a,b} here), characters
// above U+FFFF (a tcsh cuts them to one byte: an emoji becomes a backtick),
// bytes that are no UTF-8, and characters that are not ASCII among the last
// four, next to the quote.
func printedWord(word string, ascii bool) string {
	text := strings.TrimRight(word, "\n")
	var out strings.Builder
	left, hidden := utf8.RuneCountInString(text), false
	for i, c := range text {
		_, size := utf8.DecodeRuneInString(text[i:])
		raw := text[i : i+size]
		if hasWide(raw) || strings.Contains("\n!\\'\"$`{}", raw) || c > 0x7f && (ascii || left <= 4) {
			hidden = true
			for _, b := range []byte(raw) {
				fmt.Fprintf(&out, `\%03o`, b)
			}
		} else {
			out.WriteString(strings.ReplaceAll(raw, "%", "%%"))
		}
		left--
	}
	ends := strings.Repeat("${1%.}", len(word)-len(text))
	if !hidden {
		return `"` + text + ends + `"`
	}
	octal := out.String()
	if octal[0] == '-' {
		octal = `\055` + octal[1:] // no option of printf
	}
	return `"$(printf "` + octal + `")` + ends + `"`
}

// packed is argv for a program that spoils some of its words. sudo -i and
// sudo -s put a backslash before each sign but `$`, join the words and give
// them to a shell: a line end and an empty word are gone, $20 becomes 0, and
// in a GBK or Big5 locale a character takes the backslash with it. systemd-run
// fills in ${NAME}. So sh gets the command as printf text without any of
// these. A command that has none of them stays as it is.
func packed(argv []string) []string {
	if script := packedScript(argv); script != "" {
		return []string{"sh", "-c", script}
	}
	return argv
}

func packedScript(argv []string) string {
	script := packedText(argv, true)
	// A long text that is not ASCII would be too long for one argument (128 KB
	// on Linux). Its characters go as they are then, which is right in UTF-8 (fish does not start it).
	if len(backslashed(script)) > 120000 && charsetIsPlain() {
		return packedText(argv, false)
	}
	return script
}

// charsetIsPlain: the locale of this machine is UTF-8 or none, so a backslash
// is never taken as a part of a character.
func charsetIsPlain() bool {
	name := util.OrStr(os.Getenv("LC_ALL"), os.Getenv("LC_CTYPE"), os.Getenv("LANG"))
	return name == "" || name == "C" || name == "POSIX" || strings.Contains(strings.ToUpper(name), "UTF")
}

func packedText(argv []string, ascii bool) string {
	plain := true
	for _, word := range argv {
		plain = plain && word != "" && isASCII(word) && !strings.ContainsAny(word, "$\n!\\")
	}
	if plain {
		return ""
	}
	var text strings.Builder
	for _, b := range []byte("exec " + lineFor(argv, ascii)) {
		if b == '%' {
			text.WriteString("%%")
		} else if b > 0 && b < ' ' || b == 0x7f || b > 0x7f && ascii || strings.IndexByte("!\\'\"$`{}", b) >= 0 {
			fmt.Fprintf(&text, `\%03o`, b)
		} else {
			text.WriteByte(b)
		}
	}
	return "eval \"`printf '" + text.String() + "'`\""
}

// packedLine is packed as one line for a shell. Each sign has a backslash of
// its own, which every shell reads the same, and sudo leaves alone.
func packedLine(argv []string) string {
	if script := packedScript(argv); script != "" {
		return "sh -c " + backslashed(script)
	}
	return util.ShellJoin(argv)
}

func backslashed(text string) string { return notPlain.ReplaceAllString(text, `\$0`) }

// spoils says whether these words run sudo -i, sudo -s or systemd-run.
func spoils(words []string) bool {
	for i, word := range words {
		switch rest := words[i+1:]; programName(word) {
		case "systemd-run":
			if !util.Contains(rest, "--scope") {
				return true
			}
		case "sudo", "doas":
			for k := 0; k < len(rest) && (strings.HasPrefix(rest[k], "-") && rest[k] != "--" || assignment.MatchString(rest[k])); k++ {
				if sudoShellFlag.MatchString(rest[k]) {
					return true
				}
				if sudoValueFlag.MatchString(rest[k]) {
					k++
				}
			}
		}
	}
	return false
}

func isASCII(s string) bool { return !strings.ContainsFunc(s, func(c rune) bool { return c > 0x7f }) }

// hasWide says whether s holds a character above U+FFFF or a byte that is no
// UTF-8.
func hasWide(s string) bool {
	return !utf8.ValidString(s) || strings.ContainsFunc(s, func(c rune) bool { return c > 0xffff })
}

func programName(word string) string {
	return strings.TrimSuffix(word[strings.LastIndexByte(word, '/')+1:], ".exe")
}

func isShell(word string) bool { return shellNames[programName(word)] && !strings.Contains(word, "=") }

var (
	interpreters = regexp.MustCompile(`^(?:python[\d.]*|(node|nodejs|bun|perl|ruby|php))$`)
	oneWord      = regexp.MustCompile(`^(?: -\S+)*(?: [^-\s]\S*)?(?: -\S+)*$`)
	evalOption   = regexp.MustCompile(`^(?:-\w*[eEr]|--eval)$`)
	longCommand  = regexp.MustCompile(`^(?:--command|-Command)$`)
	firstOption  = regexp.MustCompile(`^-[-\w]+`)
	scriptFile   = regexp.MustCompile(`\.(?:py|sh|[cm]?js|ts|pl|rb|php)$`)
	// {prompt} alone, or as the value of one option or variable: `--prompt={prompt}`, `TASK={prompt}`
	ownPart = regexp.MustCompile(`^(?:-*\w[-\w.]*[=:]?|-*)\{prompt\}$`)
)

// codeReader is the program that reads the text of this placeholder as code,
// or "". It does where the word with the placeholder is the code of a shell or
// an interpreter (`bash -lc "agent {prompt}"`), not where it is an argument
// behind the code. stdin: the text also comes on standard input, and a bare
// `bash` runs that.
// shortcut: a line inside another word (`env -S`, a script that evals its own
// arguments) is not looked into.
func codeReader(words []string, placeholder string, stdin bool) string {
	if stdin {
		words = append(slices.Clone(words), "{prompt_file}")
	}
	for i, word := range words {
		text := strings.Contains(word, placeholder)
		for k := 0; k < i && (text || word == "{prompt_file}"); k++ {
			bare, entry := strings.CutPrefix(words[k], "--entrypoint=")
			name, found := programName(bare), false
			language := interpreters.FindStringSubmatch(name)
			if shell := shellNames[name] || language != nil; !text { // `bash {prompt_file}`: the file itself is what the shell runs
				starts, sure := startsShell(words[:i], k, true)
				found = shell && !userShells[name] && starts && sure
			} else if sshPrograms[name] { // all its words are one line for a shell; /etc/ssh is a folder
				found = (words[k] == name || strings.HasSuffix(words[k], "bin/"+name)) && !strings.ContainsAny(words[k], ":=") && runsWord(words, k)
			} else if shell { // the word can start with its option: `--command=agent {prompt}`
				tail, option := slices.Clone(words[k+1:i]), longCommand
				if start := firstOption.FindString(word); start != "" {
					tail = append(tail, start)
				}
				if language != nil && language[1] != "" {
					option = evalOption
				}
				for j := range tail {
					tail[j] = option.ReplaceAllLiteralString(tail[j], "-c")
				}
				entry = entry || k > 0 && words[k-1] == "--entrypoint"
				if option == evalOption && (entry || k > 0 && strings.HasPrefix(words[k-1], "-")) && assignment.MatchString(word) {
					continue // `docker run -u node -e TASK={prompt}`: a variable
				}
				if entry || name == "su" { // words of its own can stand before -c; behind the code are arguments
					first := slices.IndexFunc(tail, clusterC.MatchString)
					found = first >= 0 && !slices.ContainsFunc(tail[first:], func(w string) bool { return !strings.HasPrefix(w, "-") }) &&
						(first == 0 || !scriptFile.MatchString(tail[first-1])) // `img agent.py -c {prompt}`
				} else { // a program behind these two runs as it is
					found = awaits(name, tail) && (name != "runuser" && name != "script" || oneWord.MatchString(tailText(tail)))
				}
			}
			if found {
				return name
			}
		}
	}
	return ""
}

// textInLine is what to say of a command that codeReader lets pass and that
// can still lead to a shell: kind "ssh" and that word, "line" and the word that
// holds other text around {prompt}, or "". No list of programs: whatever runs
// the word, it is said.
func textInLine(words []string) (kind, word string) {
	far := ""
	for _, word := range words {
		if own := ownPart.MatchString(word); strings.Contains(word, "{prompt}") && (far != "" || !own) {
			if far != "" {
				return "ssh", far
			}
			return "line", word
		}
		if far == "" && sshPrograms[programName(word)] && !strings.ContainsAny(word, ":=") {
			far = word
		}
	}
	return "", ""
}

func tailText(tail []string) string {
	text := ""
	for _, w := range tail {
		text += " " + w
	}
	return rcfile.ReplaceAllString(text, "")
}

func awaits(shell string, tail []string) bool {
	if userShells[shell] {
		return userAwaitsCommand.MatchString(tailText(tail))
	}
	return awaitsCommand.MatchString(tailText(tail))
}

// startsShell says whether word k of this step starts a shell that reads its
// commands from standard input: `bash -s`, and before an operator also
// `bash -l`, `su - x` and `sudo -i`. sure is false when ajx cannot tell
// (`conda run -n e bash &&`).
func startsShell(step []string, k int, operator bool) (starts, sure bool) {
	name, tail := programName(step[k]), step[k+1:]
	text := tailText(tail)
	shell := isShell(step[k]) && !userShells[name] && !awaits(name, tail)
	if shell && readsInput.MatchString(text) {
		return true, true
	}
	if !operator || strings.HasPrefix(step[0], "#") || step[0] == "." || step[0] == "[" || step[0] == "[[" ||
		step[0] == "command" && len(step) > 1 && (step[1] == "-v" || step[1] == "-V") {
		return false, true
	}
	for _, w := range step[:k] {
		if namesOnly[w] {
			return false, true
		}
	}
	switch name {
	case "sudo", "doas":
		starts = sudoOptions.MatchString(text) && sudoShell.MatchString(text)
	case "su", "runuser", "newgrp":
		starts = true
		for _, w := range tail {
			if flagC.MatchString(w) || clusterC.MatchString(w) {
				starts = false
			}
		}
	default:
		starts = shell && onlyOptions.MatchString(text) && !util.Contains(tail, "--version") && !util.Contains(tail, "--help")
	}
	return starts, runsWord(step, k)
}

// runsWord says whether ajx sees that this step runs word k as a program: it
// stands first, or behind a launcher and its options.
func runsWord(step []string, k int) bool {
	for i, word := range step[:k] {
		name := programName(word)
		if containers[name] {
			between := step[i:k]
			return util.Contains(between, "exec") || util.Contains(between, "run") || util.Contains(between, "enter")
		}
		if !keepsApart[name] && !launchers[name] && !optionLike.MatchString(word) && !(i > 0 && strings.HasPrefix(step[i-1], "-")) {
			return false
		}
	}
	return true
}

// plainText is text without `$(...)`.
func plainText(text string) string {
	return substitution.ReplaceAllString(innerSubstitution.ReplaceAllString(text, " "), " ")
}

// commandWords is words without what can stand before a command: `!`,
// `then`, `NAME=value`.
func commandWords(words []string) []string {
	for len(words) > 0 && (util.Contains([]string{"!", "then", "do", "else", "time"}, words[0]) || assignment.MatchString(words[0])) {
		words = words[1:]
	}
	return words
}

// shellStepWords is the words of each step of a shell text. `$(...)` is left
// out, and a step with < or |, whose shell reads that: `bash -s < file`,
// `cmd | bash -s`.
func shellStepWords(text string) [][]string {
	var out [][]string
	for _, part := range shellSteps.Split(quotedValue.ReplaceAllString(plainText(text), "=x"), -1) {
		if strings.ContainsAny(part, "<|") {
			part = ""
		}
		out = append(out, commandWords(shellWords(part)))
	}
	return out
}

func shellWords(text string) []string {
	var out []string
	for _, w := range shellBreaks.Split(text, -1) {
		if w != "" {
			out = append(out, w)
		}
	}
	return out
}

func isJoiner(word string) bool {
	return joinsArgs[word] || (sshPrograms[programName(word)] && !strings.ContainsAny(word, ":=@"))
}

func countJoiners(words []string) (n int) {
	for _, w := range words {
		if isJoiner(w) {
			n++
		}
	}
	return n
}

func namesShell(items ...string) bool {
	for _, item := range items {
		for _, w := range shellWords(item) {
			if isShell(w) {
				return true
			}
		}
	}
	return false
}

// WrapperPrefix is a parsed [runner] prefix.
type WrapperPrefix struct {
	items    []string
	program  string // for messages: the first word, nothing after it
	explicit *bool  // shell_join, when set
	joiners  int
	at       int    // the first item that names a joining program, or -1
	operator bool   // ends in a shell operator
	awaits   bool   // ends in a shell that waits for its command: `sh -c`, `bash -lc`
	reads    string // the shell that reads its commands from its input: `bash -s`
	mayRead  string // the same, when ajx cannot tell whether it is started
	posix    bool   // that shell is one whose quoting ajx knows
	unclear  bool   // ends in an option that takes a command, and ajx cannot tell whether a shell reads it
	behind   bool   // the item at `at` names a shell after the joining program
	joins    bool
	spoils   bool // the worker's words go through sudo -i or the like: see packed
	script   int  // the script of a shell further to the left (`sh -c '... "$@"' sh`), or -1
}

// WrapperPrefixOf is the prefix of a built-in wrapper runner, else nil.
func WrapperPrefixOf(r plugin.Runner) *WrapperPrefix {
	if w, ok := r.(*WrapperRunner); ok {
		return w.prefix()
	}
	return nil
}

func (r *WrapperRunner) prefix() *WrapperPrefix {
	p := &WrapperPrefix{items: util.Strings(r.Conf["prefix"]), at: -1, script: -1}
	if v, ok := r.Conf["shell_join"]; ok && v != nil {
		set := util.Truthy(v)
		p.explicit = &set
	}
	last := ""
	var words []string
	if len(p.items) > 0 {
		if first := pySplit(p.items[0]); len(first) > 0 {
			p.program = programName(first[0])
		}
	}
	for i, item := range p.items {
		n := 0
		for _, w := range shellWords(item) {
			if isJoiner(w) && (w != "eval" || evalsArgs.MatchString(plainText(item))) {
				n++
			}
		}
		if i == 0 {
			n = 0
			if joinsArgs[programName(item)] {
				n = 1
			}
		} else if !joinsArgs[programName(p.items[0])] && (item == "eval" || item == "watch") {
			n = 0 // `docker exec eval`: as an item of its own that is a name
		} else if p.at == 0 && p.takesValue(p.items[i-1]) {
			n = 0
		}
		if n > 0 && p.at < 0 {
			p.at = i
		}
		p.joiners += n
		last = pyRStrip(item)
		words = append(words, shellWords(item)...)
	}
	for _, op := range []string{"&&", ";", "||", "|"} {
		if strings.HasSuffix(last, op) && !(len(last) > 1 && last[len(last)-2] == '\\') {
			p.operator = true
		}
	}
	for i := len(words) - 1; i >= 0; i-- {
		if isShell(words[i]) {
			name, tail := programName(words[i]), words[i+1:]
			waits := awaits(name, tail)
			p.awaits = waits && !p.operator
			p.posix = waits && posixShells[name]
			break
		}
	}
	for i, item := range p.items {
		for k := i + 1; k < len(p.items) && p.script < 0 && isShell(item); k++ {
			if name := programName(item); awaits(name, p.items[i+1:k]) && !awaits(name, p.items[i+1:k+1]) {
				p.script = k
			}
		}
	}
	// The texts that a shell reads step by step: what ssh hands over, or what
	// stands before a script and the script.
	texts := []string{strings.Join(p.items, " ")}
	if p.at >= 0 && (p.explicit == nil || *p.explicit) {
		texts = []string{strings.Join(p.behindHost(), " ")}
	} else if p.script >= 0 {
		texts = []string{strings.Join(p.items[p.script+1:], " "), strings.Join(p.items[:p.script], " "), p.items[p.script]}
	}
	for _, text := range texts {
		steps := shellStepWords(text)
		for i, step := range steps {
			for k, word := range step {
				starts, sure := startsShell(step, k, i < len(steps)-1)
				if starts && sure && p.reads == "" {
					p.reads = programName(word)
				} else if starts && !sure && p.mayRead == "" {
					p.mayRead = programName(word)
				}
			}
		}
	}
	// `ssh host $SHELL -c`: the line would need quoting twice if a shell reads
	// it. `vagrant ssh box -c` is that program's own option, and
	// `nix develop -c` takes words.
	parts := lastStep.Split(texts[len(texts)-1], -1)
	end := commandWords(shellWords(parts[len(parts)-1]))
	if len(end) > 0 && end[0] == "exec" {
		end = end[1:]
	}
	for len(end) > 1 && takesCommand.MatchString(end[len(end)-2]) && strings.HasPrefix(end[len(end)-1], "-") {
		end = end[:len(end)-1]
	}
	if p.at >= 0 && !p.awaits && !p.operator && len(end) > 0 {
		nix, program := programName(end[0]) == "nix", false
		for i, w := range end {
			if i < len(end)-1 {
				value := programName(w[strings.LastIndexByte(w, '=')+1:])
				nix = nix && !shellNames[value] && !strings.Contains(w, "SHELL") && !takesCommand.MatchString(w)
			}
			program = program || i < len(end)-1 && !strings.HasPrefix(w, "-")
		}
		flag := end[len(end)-1]
		p.unclear = program && !nix && (takesCommand.MatchString(flag) || flag == "--command" && p.at == 0)
	}
	// `sh -c 'ssh host bash -lc "$@"' sh`: a shell behind the ssh in one item.
	if p.at > 0 {
		seen := false
		for _, w := range shellWords(p.items[p.at]) {
			p.behind = p.behind || seen && isShell(w)
			seen = seen || isJoiner(w)
		}
	}
	p.spoils = spoils(p.items)
	for _, step := range splitSteps(strings.Join(p.items, " ")) {
		p.spoils = p.spoils || spoils(shellWords(step))
	}
	p.joins = p.operator || strings.HasSuffix(last, "-c") || p.awaits || p.at == 0
	if p.explicit != nil { // false: ssh is only a name, but `sh -c` still takes one line
		p.joins = *p.explicit || (p.awaits && p.at > 0)
	}
	return p
}

func (p *WrapperPrefix) takesValue(item string) bool {
	return sshValue.MatchString(item) || item == "-M" && programName(p.items[0]) == "autossh"
}

// behindHost is the items the remote shell reads, without ssh, its options
// and the host.
func (p *WrapperPrefix) behindHost() []string {
	rest, host := p.items[p.at+1:], false
	for len(rest) > 0 && (!host || strings.HasPrefix(rest[0], "-")) {
		host = host || !strings.HasPrefix(rest[0], "-")
		skip := 1
		if p.takesValue(rest[0]) {
			skip = min(2, len(rest))
		}
		rest = rest[skip:]
	}
	return rest
}

// Problem says why this prefix cannot be used, or "".
func (p *WrapperPrefix) Problem() string {
	apart := p.explicit != nil && !*p.explicit
	several := p.joiners > 1 || p.behind && p.at == p.script
	switch {
	case p.reads != "":
		return "runner.prefix starts a shell (" + p.reads + ") that reads its commands from standard input, where the task text can be: " +
			"it would run as commands. Give that shell its command (bash -lc), or leave it out, for example " + rightPrefix
	case p.script >= 0 && p.script == len(p.items)-1 && !strings.Contains(p.items[p.script], "$0") && (p.at < 0 || p.at >= p.script):
		return "runner.prefix ends in the script of a shell, which would drop the worker's command. End the script with " +
			`exec "$@" and add a name after it, for example ` + rightScript
	case p.at == 0 && apart:
		return fmt.Sprintf("runner.shell_join = false cannot be used with %s: it joins its arguments into "+
			"one line for a shell, so words of the task text could run as commands. Leave shell_join out",
			p.program)
	case p.explicit == nil && p.scriptJoins() != "":
		return fmt.Sprintf("runner.prefix runs a script that hands its arguments to %s, which makes one line of them for a "+
			"shell: words of the task text would run as commands. Set runner.shell_join = true (ajx then quotes the "+
			"worker's command once), or shell_join = false when the script quotes them itself", p.scriptJoins())
	case p.at < 0 || p.operator || apart:
		return ""
	case several && (p.at == 0 || p.explicit != nil):
		return "runner.prefix hands the worker's command to more than one remote shell, and ajx cannot quote it for " +
			"all of them. Use one ssh (for a jump host: ssh -J), for example " + rightPrefix
	case p.at > 0 && p.explicit == nil && (several || p.awaits || !p.joins):
		name := ""
		for _, w := range shellWords(p.items[p.at]) {
			if isJoiner(w) {
				name = programName(w)
				break
			}
		}
		return fmt.Sprintf("ajx cannot tell whether runner.prefix runs %s, which joins its arguments into one line for a "+
			"shell, or only names it. Set runner.shell_join = true when it runs %s (ajx then quotes the "+
			"worker's command once), or shell_join = false when it does not", name, name)
	case p.unclear:
		return "runner.prefix ends in an option that takes a command behind ssh, and ajx cannot tell whether a shell reads " +
			"that command once more. End it in a shell ajx knows (bash -lc) or in an operator, for example " + rightPrefix
	}
	return ""
}

// plainSteps is a script without comments, in which only what ends a step
// looks like it: `ssh h "cd /x && $*"` is one step, `ssh h & "$@"` is two.
// mask also makes the words in quotes unreadable, so that they name no
// program, but leaves "$@" and $* where the shell fills them in.
func plainSteps(text string, mask bool) string {
	var out strings.Builder
	inside := byte(0)
	for i := 0; i < len(text); i++ {
		c := text[i]
		switch {
		case c == '\\' && inside != '\'' && i+1 < len(text):
			if mask {
				out.WriteString("__")
			} else {
				out.WriteString(text[i : i+2])
			}
			i++
			continue
		case inside != 0:
			if c == inside {
				inside = 0
			} else if mask && (inside == '\'' || strings.IndexByte("$@*{}()", c) < 0) {
				c = '_'
			}
		case c == '\'' || c == '"':
			inside = c
		case c == '#' && (i == 0 || strings.IndexByte(" \t\n;&|(", text[i-1]) >= 0):
			for i+1 < len(text) && text[i+1] != '\n' {
				i++
			}
			continue
		case c == '&' && !(i > 0 && strings.IndexByte("&><", text[i-1]) >= 0) && !(i+1 < len(text) && strings.IndexByte("&>", text[i+1]) >= 0):
			c = ';'
		}
		out.WriteByte(c)
	}
	return out.String()
}

// withoutSubstitutions is text without any `$(...)`, also one in another.
func withoutSubstitutions(text string) string {
	for shorter := plainText(text); len(shorter) < len(text); shorter = plainText(text) {
		text = shorter
	}
	return text
}

// maskedSteps is the steps of a script as plainSteps masks them; what a pipe
// joins is two steps.
func maskedSteps(text string) []string {
	text = plainSteps(continued.ReplaceAllString(text, " "), false)
	steps := shellSteps.Split(strings.ReplaceAll(plainSteps(withoutSubstitutions(text), true), "|", ";"), -1)
	for i, step := range steps {
		for cut := opensStep.FindString(step); cut != ""; cut = opensStep.FindString(step) {
			step = step[len(cut):]
		}
		steps[i] = maskedValue.ReplaceAllString(step, "=x")
	}
	return steps
}

// withoutHereDocuments drops the text between `<<EOF` and `EOF`.
func withoutHereDocuments(text string) string {
	var out []string
	end := ""
	for _, line := range strings.Split(text, "\n") {
		if end != "" {
			if strings.TrimLeft(line, "\t") == end {
				end = ""
			}
			continue
		}
		if m := hereDocument.FindStringSubmatch(line); m != nil {
			end = m[1]
		}
		out = append(out, line)
	}
	return strings.Join(out, "\n")
}

// scriptJoins is the program to which a shell script in this prefix hands its
// arguments and which joins them for a shell (`ssh host "$@"`), or "".
// shortcut: only a script named by its full path, or a first program found on
// PATH, is read, and only steps that name "$@" or $*; one that keeps them in a
// variable first gets the warning alone.
func (p *WrapperPrefix) scriptJoins() string {
	if p.at >= 0 {
		return ""
	}
	for i, item := range p.items {
		path := item
		if i == 0 && !strings.Contains(item, "/") {
			path, _ = exec.LookPath(item)
		}
		if !filepath.IsAbs(path) {
			continue
		}
		if info, err := os.Stat(path); err != nil || !info.Mode().IsRegular() || info.Size() > 65536 {
			continue
		}
		data, err := os.ReadFile(path)
		text := string(data)
		first, _, _ := strings.Cut(text, "\n")
		if err != nil || !strings.HasPrefix(first, "#!") || !strings.Contains(first, "sh") {
			continue
		}
		if text = plainSteps(withoutHereDocuments(text), false); quotesItself.MatchString(text) || otherArguments.MatchString(withoutSubstitutions(text)) {
			continue
		}
		for _, step := range maskedSteps(text) {
			if !allArguments.MatchString(step) || strings.Contains(step, "$(") {
				continue
			}
			words, toShell := commandWords(shellWords(step)), argsToShell.MatchString(step)
			tries := len(words) > 0 && (words[0] == "retry" || words[0] == "sshpass")
			for k, word := range words {
				name := programName(word)
				if sshPrograms[name] && isJoiner(word) || name == "eval" || toShell && isShell(word) {
					if runsWord(words, k) && !(k > 0 && strings.HasPrefix(words[k-1], "-")) && !strings.Contains(strings.Join(words[:k], " "), "/") || tries {
						return name
					}
					break
				}
			}
		}
	}
	return ""
}

// homeName is a variable that says where an agent's own folders are, set or unset by a prefix; not `$HOME/bin/x`.
var homeName = regexp.MustCompile(`(^|[^A-Za-z0-9_${]|(^| )-[A-Za-z]*[uS])(HOME|KIRO_HOME|CODEX_HOME|CLAUDE_CONFIG_DIR)($|[^A-Za-z0-9_/}])|[$][{](HOME|KIRO_HOME|CODEX_HOME|CLAUDE_CONFIG_DIR):?=`)

// SetsHome: the prefix gives the worker another home folder, or may: `env HOME=/x`.
func (p *WrapperPrefix) SetsHome() bool {
	return homeName.MatchString(strings.Join(p.items, " "))
}

// Reach says what of ajx reaches the worker. env: "yes", "no" or "" (ajx
// cannot tell) for the variables that ajx sets; by is the program that keeps
// them back. here: the worker runs on this machine, as this user, with the
// files and the network that ajx has.
func (p *WrapperPrefix) Reach() (env, by string, here bool) {
	if p.at >= 0 && (p.explicit == nil || *p.explicit) {
		for _, w := range shellWords(p.items[p.at]) {
			if sshPrograms[programName(w)] {
				return "no", programName(w), false
			}
		}
		return "", p.program, false
	}
	words := p.items
	if p.script >= 0 { // the steps of the script that start the worker
		shell := p.script - 1
		for shell > 0 && !isShell(p.items[shell]) {
			shell--
		}
		words = append([]string{}, p.items[:shell]...)
		found := false
		for _, step := range maskedSteps(p.items[p.script]) {
			if arrayOrSaved.MatchString(step) { // `a=("$@"); sudo -u x "${a[@]}"`: ajx does not follow a variable
				return "", p.program, false
			}
			own := commandWords(shellWords(redirection.ReplaceAllString(step, " ")))
			if allArguments.MatchString(step) && len(own) > 0 && (own[0] == "set" || own[0] == "eval") { // `set -- sudo -u x "$@"; exec "$@"`
				return "", p.program, false
			}
			if allArguments.MatchString(step) && len(own) > 0 && !namesOnly[own[0]] {
				words, found = append(words, own...), true
			}
		}
		if len(p.items) > p.script+2 { // `sh -c '... "$@"' sh sudo -u x`
			words = append(words, p.items[p.script+2:]...)
		}
		if !found {
			return "", p.program, false
		}
	}
	here = true
	boxed, starter := false, "" // behind a sandbox: the rest can be its paths; starter: whose options we read
	for i, w := range words {
		name := programName(w)
		switch {
		case clearsEnv[w], starter == "env" && envClears.MatchString(w), (starter == "apptainer" || starter == "singularity") && (w == "-e" || w == "-C"):
			return "no", util.OrStr(starter, programName(words[0])), false
		case dropsEnv[name]:
			if here, starter = false, name; !slicesContain(words[i+1:], keepsEnv) {
				return "no", name, false
			}
		case sandboxes[name]:
			here, boxed, starter = false, true, name
		case onlyStarts[name]:
			if !boxed || name == "env" { // `apptainer exec img`: apptainer's own word
				starter = name
			}
		case i > 0 && takesNext(starter, words[i-1]) || starter == "taskset" && words[i-1] == "taskset":
		case !boxed && isShell(w) && !userShells[name]:
			starter = "" // what follows are its options
		case !boxed && !optionLike.MatchString(w):
			return "", p.program, false
		}
	}
	return "yes", p.program, here
}

// takesNext: this option of a program that only starts the worker takes the
// next word as its value.
func takesNext(starter, option string) bool {
	return len(option) == 2 && option[0] == '-' && strings.IndexByte(starterValues[starter], option[1]) >= 0 || starterLongValue[option]
}

// splitSteps is the steps of a shell text, without `$(...)`.
func splitSteps(text string) []string {
	return shellSteps.Split(plainText(continued.ReplaceAllString(text, " ")), -1)
}

func slicesContain(words []string, pattern *regexp.Regexp) bool {
	for _, w := range words {
		if pattern.MatchString(w) {
			return true
		}
	}
	return false
}

// KeepsBack is the program of this prefix that does not pass on one of these
// variables that ajx sets, or where ajx cannot tell; "" when all get through. A
// prefix that mentions one sets it or takes it away.
func (p *WrapperPrefix) KeepsBack(names ...string) string {
	env, by, _ := p.Reach()
	words := regexp.MustCompile("[^A-Za-z0-9_]+").Split(strings.Join(p.items, " "), -1)
	if env == "yes" && !slices.ContainsFunc(names, func(name string) bool { return slices.Contains(words, name) }) {
		return ""
	}
	return util.OrStr(by, p.program)
}

// EnvWarning says which of the names that ajx sets for the worker do not get
// through this prefix; groups are {what it is, name}. missing is the names.
// A name that the prefix itself mentions is left out.
func (p *WrapperPrefix) EnvWarning(groups [][2]string) (text string, missing []string) {
	env, by, _ := p.Reach()
	if env == "yes" {
		return "", nil
	}
	own := strings.FieldsFunc(strings.Join(p.items, " "), func(c rune) bool {
		return !(c == '_' || c >= '0' && c <= '9' || c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z')
	})
	var parts []string
	for _, g := range groups {
		if !util.Contains(own, g[1]) && !util.Contains(missing, g[1]) {
			missing = append(missing, g[1])
			parts = append(parts, g[1]+" ("+g[0]+")")
		}
	}
	if len(missing) == 0 {
		return "", nil
	}
	names := strings.Join(parts, ", ")
	const rest = "uses what its own side has. Set them on that side, or, for a value that is no secret, end runner.prefix with env NAME=value"
	if env == "no" {
		return fmt.Sprintf("the worker does not get what ajx sets here: %s. %s in runner.prefix does not pass it on, so the worker %s",
			names, by, rest), missing
	}
	return fmt.Sprintf("ajx cannot tell whether runner.prefix (%s ...) passes on what ajx sets here: %s. If it does not, the "+
		"worker %s", by, names, rest), missing
}

// Warning says what ajx cannot know about this prefix, or "".
func (p *WrapperPrefix) Warning() string {
	if p.mayRead != "" {
		return "ajx cannot tell whether runner.prefix starts " + p.mayRead + " with nothing to run. That shell would read its " +
			"commands from standard input, where the task text can be: give it its command (bash -lc)"
	}
	if p.joins && (p.explicit == nil || *p.explicit) && nearAnyQuote.MatchString(strings.Join(p.items, " ")) {
		return "runner.prefix has a character that is not ASCII right before a quote. A shell whose locale is Chinese and not " +
			"UTF-8 (GBK, Big5, GB18030) can lose that quote, and words of the task text can run as commands: use only " +
			"plain letters there, unless the locale on that side is UTF-8"
	}
	rejoined := strings.Contains(strings.Join(p.items, " "), "$*")
	if len(p.items) == 0 || (p.joins && (p.explicit == nil && !rejoined || p.explicit != nil && *p.explicit)) {
		return ""
	}
	if p.explicit != nil {
		if p.at < 0 {
			return ""
		}
		return "runner.shell_join = false, and runner.prefix names a program that joins its arguments for a shell: if " +
			"that program gets the worker's command, words of the task text can run as commands there"
	}
	known := keepsApart[programName(p.items[0])] && !namesShell(p.items...)
	if p.script >= 0 {
		script := p.items[p.script]
		known = strings.Contains(script, `"$@"`) && !rejoined &&
			(len(p.items) < p.script+3 || keepsApart[programName(p.items[p.script+2])] && !namesShell(p.items[p.script+2:]...))
	}
	if known {
		return ""
	}
	return fmt.Sprintf("ajx cannot tell whether runner.prefix (%s ...) keeps the worker's arguments apart. If it "+
		"joins them into one line for a shell, words of the task text can run as commands: set runner.shell_join = "+
		"true then, or shell_join = false when it keeps them apart", p.program)
}

// Command is the full argv, or an error when there is no safe one.
func (p *WrapperPrefix) Command(argv []string, values map[string]string) ([]string, error) {
	if problem := p.Problem(); problem != "" {
		return nil, errors.New(problem)
	}
	items := append([]string{}, p.items...)
	if p.spoils {
		for _, name := range util.SortedKeys(values) {
			if strings.Contains(strings.Join(items, ""), "{"+name+"}") && strings.ContainsAny(values[name], "$\n") {
				return nil, badPath(name)
			}
		}
	}
	// From start on a shell reads the items as text: there a path is quoted too.
	start := len(items)
	onlyNamed := p.explicit != nil && !*p.explicit // what looks like ssh is not run
	if p.joins && p.at >= 0 && !onlyNamed {
		start = max(p.at, 1)
	} else if p.joins && p.operator {
		start = min(1, len(items)-1)
	} else if p.joins && p.explicit != nil && !p.awaits { // which of the items the shell reads is not known
		for _, name := range util.SortedKeys(values) {
			if strings.Contains(strings.Join(items, ""), "{"+name+"}") &&
				(strings.Contains(values[name], " ") || specialInPath.MatchString(values[name])) {
				return nil, badPath(name)
			}
		}
	}
	for i := 0; i < min(start, len(items)); i++ {
		if i != p.script {
			items[i] = util.Fill(items[i], values)
			continue
		}
		filled, err := fillShell(items[i], values, false)
		if err != nil {
			return nil, err
		}
		items[i] = filled
	}
	if start < len(items) {
		filled, err := fillShell(strings.Join(items[start:], "\x00"), values, true)
		if err != nil {
			return nil, err
		}
		items = append(items[:start], strings.Split(filled, "\x00")...)
	}
	twice := p.awaits && p.at >= 0 && !onlyNamed // ssh host bash -lc: the remote shell reads the line first, then bash does
	if p.spoils && !p.joins {
		return append(items, packed(argv)...), nil
	} else if p.spoils {
		line := packedLine(argv)
		if twice {
			line = backslashed(line)
		}
		return append(items, line), nil
	}
	if !p.joins {
		return append(items, argv...), nil
	}
	line := joinedLine(argv)
	// A local `bash -c` is a shell ajx knows; so is no shell at all (`tool -c`).
	if p.at < 0 && !p.operator && (p.posix || !p.awaits) && (p.explicit == nil || !*p.explicit) && isASCII(strings.Join(argv, "")) {
		line = util.ShellJoin(argv)
	}
	if twice {
		line = util.ShellQuote(line)
	}
	return append(items, line), nil
}

func badPath(name string) error {
	return fmt.Errorf("the %s path has a character that the shell in runner.prefix would read as its own: use a path of letters, "+
		"digits, '-', '_' and '.' (trial.workspace_root)", name)
}

// fillShell fills {name} in shell text. joined: the worker's command follows
// this text, so an open quote or comment would swallow the start of it and
// lay the rest open.
func fillShell(text string, values map[string]string, joined bool) (string, error) {
	words := shellWords(text)
	nested := namesShell(text) || (len(words) > 0 && countJoiners(words[1:]) > 0) // a second shell reads a part of it again
	var out strings.Builder
	inside := byte(0)
	for i := 0; i < len(text); {
		if found := prefixValue.FindStringSubmatch(text[i:]); found != nil {
			if value, ok := values[found[1]]; ok {
				unsafe := map[byte]string{'\'': "'", '"': "\"$`"}[inside] + "\n!\\"
				if (nested && specialInPath.MatchString(value)) || (joined && hasWide(value)) || strings.ContainsAny(value, unsafe) {
					return "", badPath(found[1])
				}
				if inside == 0 {
					if value = util.ShellQuote(value); nearQuote.MatchString(value) {
						return "", badPath(found[1])
					}
				}
				out.WriteString(value)
				i += len(found[0])
				continue
			}
		}
		c, step := text[i], 1
		switch {
		case c == '\\' && inside != '\'':
			step = min(2, len(text)-i)
		case inside != 0:
			if c == inside {
				inside = 0
			}
		case c == '\'' || c == '"':
			inside = c
		case c == '#' && (i == 0 || strings.IndexByte(" \t\n\x00;&|(", text[i-1]) >= 0):
			step = strings.IndexByte(text[i:], '\n')
			if step < 0 {
				inside, step = '#', len(text)-i
			}
		}
		out.WriteString(text[i : i+step])
		i += step
	}
	if joined && inside != 0 {
		return "", errors.New("runner.prefix leaves a quote or a comment open, so the shell would misread the worker's " +
			"command after it. Close it, for example " + rightPrefix)
	}
	return out.String(), nil
}
