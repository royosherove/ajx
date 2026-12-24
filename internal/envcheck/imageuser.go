package envcheck

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/royosherove/ajx/internal/spec"
	"github.com/royosherove/ajx/internal/util"
)

// ImageUserProblem says before the run that the user of a docker runner's
// container and the caller cannot both work with the files of the workspace. beside
// is what must stand with a failed verdict then: the worker itself cannot write.
//
// On Linux the files of root belong to root, and a check, which runs as the
// caller, can be refused them. Another user can often write nothing. workspace is
// the folder as the worker gets it, "" before there is one. known is false when
// Docker does not say. On macOS all files belong to the caller.
// (Python: image_user.problem.)
func ImageUserProblem(ctx context.Context, sp, cell M, workspace string) (warning, beside string, known bool) {
	conf := util.Map(util.Or(cell["runner"], sp["runner"]))
	if runtime.GOOS != "linux" || spec.EnvironmentFor(sp, cell) != nil || util.S(conf["type"]) != "docker" {
		return "", "", true
	}
	image, args := util.S(conf["image"]), util.Strings(conf["args"])
	ask := func(args ...string) (string, bool) {
		out, err := util.Output(ctx, append([]string{"docker"}, args...), 10*time.Second, nil)
		return strings.TrimSpace(out), err == nil
	}
	user := spec.DockerUser(args)
	if user == "" {
		var ok bool
		if user, ok = ask("image", "inspect", "--format", "{{.Config.User}}", image); !ok {
			return "", "", false // not here yet, or no Docker: others say that
		}
	}
	security, _ := ask("info", "--format", "{{.SecurityOptions}}")
	rootless := strings.Contains(security, "rootless") // root in there is the caller out here, and nobody else is
	name, group, _ := strings.Cut(user, ":")
	asRoot := func() (string, string, bool) {
		if rootless || os.Geteuid() == 0 {
			return "", "", true
		}
		return fmt.Sprintf("the worker in image %s runs as root, so its files belong to root: a check that writes there or asks git "+
			"can be refused, and right work then counts as failed. Put %s under [runner], if its agent can work as that user",
			image, spec.RunAsYou()), "", true
	}
	if name == "" || name == "root" || name == "0" {
		return asRoot()
	}
	if strings.Contains(security, "name=userns") {
		return "", "", true // shortcut: which ids a remapping daemon gives is not looked up
	}
	folder, ok := workspaceOwner(sp, workspace)
	if !ok {
		return "", "", true
	}
	uid, groups, ok := containerIDs(ask, image, name, group, added(args))
	if !ok {
		return "", "", false
	}
	if uid == 0 { // by another name
		return asRoot()
	}
	cure := spec.RunAsYou()
	if rootless {
		cure = `"--user", "0:0" in args`
		uid = -1
		if slices.Contains(groups, 0) {
			groups = []int{os.Getegid()}
		} else {
			groups = nil
		}
	}
	where := folder.closed(uid, groups)
	if where == "" {
		return "", "", true
	}
	return fmt.Sprintf("the worker in image %s works as user %s, who cannot write in %s, so right work can count as failed. Put %s "+
			"under [runner], if its agent can work as that user", image, user, where, cure),
		fmt.Sprintf("the worker's container worked as user %s, who cannot write in %s (cure: %s under [runner])", user, where, cure), true
}

// folderOwner is a workspace, or the starting files that will be one: whose it is then.
type folderOwner struct {
	path          string
	uid, gid      int
	mode          int
	startingFiles bool
}

const looksAt = 20000 // files; more would hold a run up

// closed names what the caller can write and that user cannot: the workspace, or
// the first such file or folder in it; "" for nothing. Of the three classes of rights
// one counts.
func (f folderOwner) closed(uid int, groups []int) string {
	refused := func(owner, gid, mode, need int) bool {
		if mode>>6&need != need { // nor can the owner
			return false
		}
		if uid == owner {
			mode >>= 6
		} else if slices.Contains(groups, gid) {
			mode >>= 3
		}
		return mode&need != need
	}
	if refused(f.uid, f.gid, f.mode, 0o3) {
		return "the workspace"
	}
	if uid == f.uid || f.path == "" {
		return ""
	}
	found, seen := "", 0
	_ = filepath.WalkDir(f.path, func(path string, d fs.DirEntry, err error) error {
		if seen++; seen > looksAt {
			return filepath.SkipAll
		}
		if err != nil || d.Type()&fs.ModeSymlink != 0 || path == f.path {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		owner, gid, need := f.uid, f.gid, 0o2
		if own, ok := info.Sys().(*syscall.Stat_t); ok && !f.startingFiles {
			owner, gid = int(own.Uid), int(own.Gid)
		}
		if d.IsDir() {
			need = 0o3
		} else if info.Mode().Perm()&0o077 == 0 { // private on purpose, as a key is
			return nil
		}
		if refused(owner, gid, int(info.Mode().Perm()), need) {
			rel, _ := filepath.Rel(f.path, path)
			found = util.ShellQuote(rel) + " in the workspace"
			return filepath.SkipAll
		}
		return nil
	})
	return found
}

var changesRights = regexp.MustCompile(`\b(chmod|chown|chgrp|setfacl|install)\b`)

// workspaceOwner: whose the workspace is. ok is false when a setup command that
// did not run yet can change it.
func workspaceOwner(sp M, workspace string) (folderOwner, bool) {
	mode := 0o700
	if workspace == "" {
		for _, cmd := range util.Maps(sp["setup"]) {
			if changesRights.MatchString(util.S(cmd["run"])) {
				return folderOwner{}, false
			}
		}
		fixture := util.S(util.Get(sp, "task", "fixture_dir"))
		if fixture != "" {
			st, err := os.Stat(fixture)
			if err != nil {
				return folderOwner{}, false
			}
			mode = int(st.Mode().Perm())
		}
		return folderOwner{fixture, os.Geteuid(), os.Getegid(), mode, true}, true
	}
	st, err := os.Stat(workspace)
	if err != nil {
		return folderOwner{}, false
	}
	own, ok := st.Sys().(*syscall.Stat_t)
	if !ok {
		return folderOwner{}, false
	}
	return folderOwner{workspace, int(own.Uid), int(own.Gid), int(st.Mode().Perm()), false}, true
}

// added are the values of --group-add.
func added(args []string) (groups []string) {
	for i, arg := range args {
		if value, found := strings.CutPrefix(arg, "--group-add="); found {
			groups = append(groups, value)
		} else if arg == "--group-add" && i+1 < len(args) {
			groups = append(groups, args[i+1])
		}
	}
	return groups
}

// containerIDs are the numbers of a user, which can be known only inside the
// image, as Docker reads them from its two files. A container shows them and goes by
// itself. ok is false for a name that Docker or ajx does not find.
func containerIDs(ask func(...string) (string, bool), image, name, group string, more []string) (uid int, groups []int, ok bool) {
	uid, nameErr := strconv.Atoi(name)
	numbers := nameErr == nil && group != ""
	for _, g := range append([]string{group}, more...) {
		if g == "" {
			continue
		}
		n, err := strconv.Atoi(g)
		numbers = numbers && err == nil
		groups = append(groups, n)
	}
	if numbers {
		return uid, groups, true
	}
	table := func(path string) (rows [][]string) {
		text, ok := ask("run", "--rm", "--pull", "never", "--network", "none", "--user", "0:0", "--entrypoint", "cat", image, path)
		if !ok {
			return nil // the image has no such file, or not even cat
		}
		for _, line := range strings.Split(text, "\n") {
			if row := strings.Split(line, ":"); len(row) >= 4 {
				rows = append(rows, row)
			}
		}
		return rows
	}
	number := func(text string) int {
		n, err := strconv.Atoi(text)
		if err != nil {
			return -1
		}
		return n
	}
	groups = []int{0} // of a number that the image does not know
	found := nameErr == nil
	for _, row := range table("/etc/passwd") {
		if row[0] == name || nameErr == nil && row[2] == name {
			name, uid, groups, found = row[0], number(row[2]), []int{number(row[3])}, true
			break
		}
	}
	if !found {
		return 0, nil, false // Docker refuses that user itself
	}
	all := table("/etc/group")
	named := func(g string) int {
		for _, row := range all {
			if row[0] == g {
				return number(row[2])
			}
		}
		return number(g)
	}
	if group != "" {
		groups = []int{named(group)}
	} else {
		for _, row := range all {
			if slices.Contains(strings.Split(row[3], ","), name) {
				groups = append(groups, number(row[2]))
			}
		}
	}
	for _, g := range more {
		groups = append(groups, named(g))
	}
	return uid, groups, true
}
