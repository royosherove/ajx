package spec

import (
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/royosherove/ajx/internal/util"
)

// A [[setup]] can take out of the workspace what leads to the person's own servers or data. An attempt that ended before
// that setup is cleaned up all the same, and its [[teardown]] would then work on the person's. (Python: unrun_setup.py.)

// Undone is a file in the workspace that still leads to the person's own things, though Setup, a command of the trial, changes
// that. Remove: by removing it.
type Undone struct {
	File   string
	Setup  M
	Remove bool
}

// StillLeads are such files in the workspace now. since: when the attempt began, zero when that is not known.
func StillLeads(sp, cell M, workspace string, since time.Time) (out []Undone) {
	fixture, setup := util.S(util.Get(sp, "task", "fixture_dir")), util.Maps(sp["setup"])
	if fixture == "" || len(setup) == 0 {
		return nil
	}
	list, set := realThings(), map[string]string{}
	if auth, err := AuthFor(sp, cell, ""); err == nil {
		set = WorkerEnv(sp, cell, auth)
	}
	b := waysBack{fixture: Resolve(fixture), typed: fixture, root: Resolve(workspace), copied: true, inner: true, leaveOut: func(string) bool { return false }}
	working, its := workingIn(b.fixture), workingIn(b.root)
	maps.DeleteFunc(working, func(pid, _ int) bool { return its[pid] != 0 })
	b.seen = func(path, rel string) {
		text, yours := smallText(path), filepath.Join(b.fixture, rel)
		if stackFile.MatchString(rel) {
			if own := supabaseID(text); own != "" && own == supabaseID(smallText(yours)) && !strings.HasPrefix(own, "env(") {
				if i := slices.IndexFunc(setup, func(cmd M) bool { return stackSettled(util.S(cmd["run"]), rel, own) }); i >= 0 {
					out = append(out, Undone{File: rel, Setup: setup[i]})
				}
			}
			return
		}
		i := slices.IndexFunc(setup, func(cmd M) bool { return settledIn(besideCd(util.S(cmd["run"])), rel) })
		if i < 0 {
			return
		}
		// The copy keeps the time of a file, and the person can have changed theirs since.
		copied := text != "" && (text == smallText(yours) || wroteAt(path).Before(since) && !wroteAt(yours).Before(since))
		leads := serversIn(path, rel, working) > 0
		if copied && !list.Skip.MatchString(rel) {
			for _, f := range list.Files {
				leads = leads || f.Name.MatchString(rel) && f.Holds.MatchString(text)
			}
			for _, m := range list.Assignment.FindAllStringSubmatch(text, -1) {
				_, own := set[m[1]]
				leads = leads || !own && list.Dotenv.MatchString(rel) && leadsElsewhere(m[1], m[2])
			}
		}
		if store := bigDatabase(path); store != "" { // the attempt's own store has its files in another place
			place := b.artifacts(store + smallText(path+"-wal"))
			leads = place != "" && place == b.artifacts(bigDatabase(yours)+smallText(yours+"-wal"))
		}
		remove := removedIn(besideCd(util.S(setup[i]["run"])), rel)
		if leads && (remove || !hasOverride(filepath.Dir(path))) {
			out = append(out, Undone{rel, setup[i], remove})
		}
	}
	b.look(b.root)
	return out
}

func wroteAt(path string) time.Time {
	st, err := os.Stat(path)
	if err != nil {
		return time.Now()
	}
	return st.ModTime()
}

// besideCd is a command without its lines that can work in another folder.
func besideCd(run string) string {
	lines := strings.Split(run, "\n")
	return strings.Join(slices.DeleteFunc(lines, otherFolder.MatchString), "\n")
}

// leadsElsewhere: the variable of a .env leads to another machine.
func leadsElsewhere(name, value string) bool {
	list := realThings()
	for _, v := range list.Variables {
		if value != "" && v.Name.MatchString(name) && v.Leads.MatchString(value) && !v.Harmless.MatchString(value) {
			if host := v.Remote.FindStringSubmatch(value); len(host) > 1 && !list.Here.MatchString(host[1]) {
				return true
			}
		}
	}
	return false
}

// hasOverride: a file in dir gives Terraform another backend.
func hasOverride(dir string) bool {
	entries, _ := os.ReadDir(dir)
	return slices.ContainsFunc(entries, func(e os.DirEntry) bool {
		return overrideFile.MatchString(e.Name()) && strings.Contains(smallText(filepath.Join(dir, e.Name())), "backend")
	})
}

var (
	overrideFile = regexp.MustCompile(`^(?:\w*_)?override\.(?:tf|tofu)(?:\.json)?$`)
	touchesFiles = regexp.MustCompile(`^(?:rm|mv|cp|sed|printf|echo|cat|mkdir|rmdir|touch|chmod|ls|test|\[|true|:|cd|set|exit)$`)
	hereDocument = regexp.MustCompile(`^<<[ \t]*(?:'(\w+)'|"(\w+)"|(\w+))`)
	// sedReplaces: sed can start programs and write other files too, so only `s` and `d` count.
	sedReplaces = func() *regexp.Regexp {
		var by []string
		for _, d := range []string{"/", `\|`, "#", ",", ":", "@"} {
			by = append(by, "s"+d+strings.Repeat(`(?:[^`+d+`\\\n]|\\.)*`+d, 2)+"[gpI0-9]*")
		}
		one := `[ \t]*(?:[0-9,$]+|/(?:[^/\\\n]|\\.)*/)?[ \t]*(?:d|` + strings.Join(by, "|") + `)[ \t]*`
		return regexp.MustCompile("^" + one + "(?:[;\n]" + one + ")*$")
	}()
)

// OnlyFiles reports whether a command does nothing but read and write files, so that it can run in a cleanup too. What it
// does not know in full is a no.
func OnlyFiles(run string) bool {
	var words []string // of one command
	word, inWord, quote, tag := "", false, byte(0), ""
	ends := func() bool { // the word, and the command with it
		if inWord {
			words = append(words, word)
		}
		word, inWord = "", false
		if len(words) == 0 {
			return true
		}
		ok := touchesFiles.MatchString(words[0])
		if ok && words[0] == "sed" {
			script := ""
			for i := 1; i < len(words) && script == ""; i++ {
				if !strings.HasPrefix(words[i], "-") {
					script = words[i]
				} else if !regexp.MustCompile(`^(?:-[Enr]*i?|-i\.\w+|-e|--in-place(?:=\.\w+)?)$`).MatchString(words[i]) {
					return false
				}
			}
			ok = sedReplaces.MatchString(script) && !slices.Contains(words[min(len(words), 1+slices.Index(words, script)):], "-e")
		}
		words = nil
		return ok
	}
	for i := 0; i < len(run); i++ {
		c, rest := run[i], run[i:]
		switch {
		case quote == '\'':
			if c == quote {
				quote = 0
			} else {
				word += run[i : i+1]
			}
		case c == '`' || strings.HasPrefix(rest, "$("):
			return false
		case c == '\\':
			if i++; i == len(run) {
				return false
			} else if run[i] == '\n' {
				continue
			}
			if quote != 0 && !strings.ContainsRune("$`\"\\", rune(run[i])) {
				word += `\`
			}
			word, inWord = word+run[i:i+1], true
		case quote == '"':
			if c == quote {
				quote = 0
			} else {
				word += run[i : i+1]
			}
		case c == '\'' || c == '"':
			if strings.HasSuffix(word, "$") {
				return false
			}
			quote, inWord = c, true
		case c == '#' && !inWord:
			if end := strings.IndexByte(rest, '\n'); end >= 0 {
				i += end - 1
			} else {
				i = len(run)
			}
		case (c == '<' || c == '>') && !inWord && len(words) == 0: // its file would count as the command
			return false
		case strings.HasPrefix(rest, "<<"):
			m := hereDocument.FindStringSubmatch(rest)
			if m == nil || tag != "" {
				return false
			}
			tag, i = m[1]+m[2]+m[3], i+len(m[0])-1
		case c == '<' || c == '>':
			if strings.HasPrefix(rest[1:], "(") {
				return false
			} else if strings.HasPrefix(rest, ">&") || strings.HasPrefix(rest, ">>") {
				i++
			}
			if inWord {
				words, word, inWord = append(words, word), "", false
			}
		case strings.HasPrefix(rest, "&&") || strings.HasPrefix(rest, "||"):
			if i++; !ends() {
				return false
			}
		case c == '&':
			return false
		case strings.IndexByte(";|()\n", c) >= 0:
			if !ends() {
				return false
			}
			if c == '\n' && tag != "" { // what is written, no command
				_, after, found := strings.Cut(rest, "\n"+tag+"\n")
				if !found && !strings.HasSuffix(rest, "\n"+tag) {
					return false
				}
				if strings.ContainsAny(rest[:len(rest)-len(after)], "`") || strings.Contains(rest[:len(rest)-len(after)], "$(") {
					return false
				}
				i, tag = len(run)-len(after)-1, ""
			}
		case c == ' ' || c == '\t':
			if inWord {
				words, word, inWord = append(words, word), "", false
			}
		default:
			word, inWord = word+run[i:i+1], true
		}
	}
	return quote == 0 && tag == "" && ends()
}

// StepFor is what the person can type in the workspace in place of the [[setup]] of the first of them, "" when that does more.
func StepFor(undone []Undone, token string) string {
	run := util.S(undone[0].Setup["run"])
	if !undone[0].Remove {
		if !OnlyFiles(run) {
			return ""
		}
		return strings.NewReplacer("${AJX_RUN_TOKEN}", token, "$AJX_RUN_TOKEN", token).Replace(run)
	}
	step := "rm -f"
	for _, one := range undone {
		if one.Remove {
			step += " " + util.ShellQuote("./"+one.File)
		}
	}
	return step
}
