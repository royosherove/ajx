package spec

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/royosherove/ajx/internal/util"
)

var (
	betweenWords = regexp.MustCompile("[ \t()\"'`]+")
	betweenSteps = regexp.MustCompile("[\r\n;&|]+")
	sudoLike     = map[string]bool{"sudo": true, "doas": true, "pkexec": true}
	sudoUser     = regexp.MustCompile(`^(?:-[ABbEeHiKklNnPSsVv]*u=?|--user(?:=|$))(.*)$`)
	sudoValue    = regexp.MustCompile(`^(?:-[ABbEeHiKklNnPSsVv]*[gpCDhRrtTU]|--(?:group|prompt|close-from|chdir|host|chroot|role|type|command-timeout|other-user))$`)
	suCommand    = regexp.MustCompile(`\b((?:su|runuser)(?:[ \t]+-[^ \t]*)*?)[ \t]+-c[ \t]+(?:"[^"]*"|'[^']*'|[^ \t]+)`)
	switches     = map[string]bool{"su": true, "runuser": true, "gosu": true, "su-exec": true, "setuidgid": true}
	sshLike      = map[string]bool{"ssh": true, "slogin": true, "autossh": true}
	sshHost      = regexp.MustCompile(`^(?:ssh://)?([^@/]+)@`)
	sshValue     = regexp.MustCompile(`^-[46AaCfGgKkNnqsTtVvXxYyM]*([BbcDEeFIiJLlmOoPpQRSWw])(.*)$`)
	containerCLI = map[string]bool{"docker": true, "podman": true, "nerdctl": true, "kubectl": true, "oc": true, "devcontainer": true}
	mountsIt     = regexp.MustCompile(`\{workspace\}:|(?:source|src)=\{workspace\}`)
	asUser       = regexp.MustCompile(`^(?:--uid|User|--property=User|--reuid|--userspec)(?:=([^:]*).*)?$`)
)

// switchesUser names the program in text that starts something as another user
// than the caller and root; "" when none does.
// shortcut: only the text is read, not a script that it starts.
// (Python: closed_folder.switches_user, with the same cases in fixtures/other-user.json.)
func switchesUser(text, me string, prefix bool) string {
	words := betweenWords.Split(betweenSteps.ReplaceAllString(suCommand.ReplaceAllString(text, "$1 -c="), " ; "), -1)
	another := func(name string) bool {
		return !util.Contains([]string{"", ";", me, strconv.Itoa(os.Getuid()), "#" + strconv.Itoa(os.Getuid()), "root", "0", "#0", "$USER", "${USER}", "$LOGNAME", "${LOGNAME}", "$", "whoami"}, name)
	}
	at := func(i int) string {
		if i < len(words) {
			return words[i]
		}
		return ""
	}
	for i, word := range words {
		name := filepath.Base(word)
		switch {
		case sudoLike[name]:
			for k := i + 1; strings.HasPrefix(at(k), "-") || strings.Contains(at(k), "="); k++ { // or a variable for the program
				if m := sudoUser.FindStringSubmatch(at(k)); m != nil {
					if another(util.OrStr(m[1], at(k+1))) {
						return name
					}
					if m[1] == "" {
						k++
					}
				} else if sudoValue.MatchString(at(k)) {
					k++
				}
			}
		case switches[name]:
			k := i + 1
			for ; strings.HasPrefix(at(k), "-"); k++ {
				if at(k) == "-u" || at(k) == "--user" {
					k++
					break
				}
			}
			if another(at(k)) {
				return name
			}
		case name == "setpriv" || name == "systemd-run" || name == "chroot":
			for k := i + 1; k < len(words); k++ {
				if m := asUser.FindStringSubmatch(words[k]); m != nil && another(util.OrStr(m[1], at(k+1))) {
					return name
				}
			}
		case prefix && sshLike[name]:
			k := i + 1
			for ; strings.HasPrefix(at(k), "-"); k++ {
				m := sshValue.FindStringSubmatch(at(k))
				if m == nil {
					continue
				}
				value := m[2]
				if value == "" {
					k++
					value = at(k)
				}
				user, isUser := strings.CutPrefix(value, "User=")
				if m[1] == "l" && another(value) || m[1] == "o" && isUser && another(user) {
					return name
				}
			}
			if m := sshHost.FindStringSubmatch(at(k)); m != nil && another(m[1]) {
				return name
			}
		case prefix && containerCLI[name] && !mountsIt.MatchString(text):
			return name
		}
	}
	return ""
}

// OtherUser says what in the trial works in the cell's workspace as another user
// of this machine, who must be able to enter it, and where that is said; "" when
// nothing does. An environment profile has always closed the workspace.
func OtherUser(sp, cell M) (program, where string) {
	if EnvironmentFor(sp, cell) != nil {
		return "", ""
	}
	me := util.OrStr(os.Getenv("LOGNAME"), os.Getenv("USER"))
	conf := util.MapOr(util.Or(cell["runner"], sp["runner"]))
	if conf["type"] == "wrapper" {
		text, isText := conf["prefix"].(string)
		if !isText {
			text = strings.Join(util.Strings(conf["prefix"]), " ")
		}
		if program := switchesUser(text, me, true); program != "" {
			return program, "runner.prefix"
		}
	}
	if adapter := util.S(cell["harness"]); conf["type"] != "docker" {
		argv := util.Strings(util.Get(sp, "adapters", adapter, "execute"))
		if program := switchesUser(strings.Join(argv, " "), me, false); program != "" {
			return program, "[adapters." + adapter + "]"
		}
	}
	for _, key := range []string{"setup", "preflight", "verify", "teardown"} {
		for _, cmd := range util.Maps(sp[key]) {
			if program := switchesUser(util.S(cmd["run"]), me, false); program != "" {
				return program, "[[" + key + "]]"
			}
		}
	}
	return "", ""
}

var workspaceName = regexp.MustCompile(`^[0-9a-f]{10}(-changed(-\d+)?)?$`)

// Beside are the names in trial.workspace_root that are none of ajx's own folders:
// what `../x` leads to from a workspace that lies directly in it.
func Beside(sp M) (names []string) {
	root := Resolve(util.S(util.Get(sp, "trial", "workspace_root")))
	output, trial := Resolve(util.S(util.Get(sp, "trial", "output_dir"))), Resolve(util.S(sp["path"]))
	entries, _ := os.ReadDir(root)
	if inside(root, output) {
		return nil // all of it is ajx's
	}
	for _, e := range entries {
		at := filepath.Join(root, e.Name())
		if !util.Contains([]string{".git", ".gitignore", ".DS_Store"}, e.Name()) && !workspaceName.MatchString(e.Name()) && (!inside(output, at) || inside(trial, at)) {
			names = append(names, e.Name())
		}
	}
	return names
}

// TemporaryFolder: what lies in it is of many programs, and nobody means it by `../x`.
func TemporaryFolder(root string) bool {
	st, err := os.Stat(root)
	return err == nil && st.Mode()&os.ModeSticky != 0 || Resolve(root) == Resolve(os.TempDir())
}

// deeperWorkspace: there are files beside the workspaces, which `../x` does not
// reach from a workspace that lies one folder deeper: a workspace_root in the
// person's project. A shared temporary folder is not one.
func deeperWorkspace(sp M) string {
	root := util.S(util.Get(sp, "trial", "workspace_root"))
	if TemporaryFolder(root) {
		return ""
	}
	output := Resolve(util.S(util.Get(sp, "trial", "output_dir")))
	_, more := util.Admits(root)
	closed := !more
	for _, name := range Beside(sp) {
		if !closed && inside(output, filepath.Join(Resolve(root), name)) {
			continue
		}
		if closed {
			return fmt.Sprintf("there are files in trial.workspace_root (%s, such as %s), so the workspaces lie directly in it, where ../%s leads to them: what an "+
				"attempt makes there too, as `git worktree add ../feature` does, the next one meets. When the work does not need these files, set "+
				"trial.workspace_root to an empty folder: each workspace then has a folder of its own around it", root, name, name)
		}
		return fmt.Sprintf("other users of this machine can enter trial.workspace_root (%s), so each workspace lies one folder deeper in it, in a closed "+
			"one: a path such as ../%s does not lead from the workspace to what is in that folder. When the work needs such a "+
			"path, close the folder, or one above it, to others (chmod o-rwx,g-rwx): the workspaces then lie directly in it", root, name)
	}
	return ""
}

// groupWarning: the person let a group into the output folder, but a saved workspace is for the caller only.
func groupWarning(sp, cell M) string {
	output := util.S(util.Get(sp, "trial", "output_dir"))
	if output == "" || EnvironmentFor(sp, cell) != nil {
		return ""
	}
	group := util.ChosenGroup(output)
	if group < 0 || group == os.Geteuid() { // the caller's own group, as Linux makes for each user
		return ""
	}
	return fmt.Sprintf("the output folder (%s) is open to the group with the number %d: that group can read the reports at most, not the saved "+
		"workspaces in them, which ajx closes to everybody but you. To let it into one after the run: `chgrp %d <run folder>/workspace && chmod 750 <run folder>/workspace`", output, group, group)
}

// openWorkspace warns of a workspace that other users of the machine can read.
func openWorkspace(sp, cell M) string {
	program, where := OtherUser(sp, cell)
	root := util.S(util.Get(sp, "trial", "workspace_root"))
	if others, _ := util.Admits(root); program == "" || !others {
		return groupWarning(sp, cell)
	}
	also := groupWarning(sp, cell)
	if also != "" {
		also = ". Also: " + also
	}
	return program + " in " + where + " works as another user, who must get into the workspace, so ajx does not close it to the other users of " +
		"this machine: they can read a file in it that is open to all, as most files are. To close it, set trial.workspace_root to a folder that " +
		"only you and that user can enter" + also
}
