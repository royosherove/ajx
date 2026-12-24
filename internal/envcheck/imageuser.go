package envcheck

import (
	"context"
	"fmt"
	"os"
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
	if name == "" || name == "root" || name == "0" {
		if rootless || os.Geteuid() == 0 {
			return "", "", true
		}
		return fmt.Sprintf("the worker in image %s runs as root, so its files belong to root: a check that writes there or asks git "+
			"can be refused, and right work then counts as failed. Put %s under [runner], if its agent can work as that user",
			image, spec.RunAsYou()), "", true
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
	if folder.mayWrite(uid, groups) {
		return "", "", true
	}
	return fmt.Sprintf("the worker in image %s works as user %s, who cannot write in the workspace, so right work counts as failed. Put %s "+
			"under [runner], if its agent can work as that user", image, user, cure),
		fmt.Sprintf("the worker's container worked as user %s, who cannot write in the workspace (cure: %s under [runner])", user, cure), true
}

type folderOwner struct{ uid, gid, mode int }

// mayWrite: the one class of rights that counts lets the user make files there.
func (f folderOwner) mayWrite(uid int, groups []int) bool {
	bits := f.mode
	if uid == f.uid {
		bits >>= 6
	} else if slices.Contains(groups, f.gid) {
		bits >>= 3
	}
	return bits&0o3 == 0o3
}

var changesRights = regexp.MustCompile(`\b(chmod|chown|chgrp|setfacl|install)\b`)

// workspaceOwner: whose the workspace is. ok is false when a setup command that
// did not run yet can change it.
// shortcut: only the folder itself is looked at, not each file in it.
func workspaceOwner(sp M, workspace string) (folderOwner, bool) {
	mode := 0o700
	if workspace == "" {
		for _, cmd := range util.Maps(sp["setup"]) {
			if changesRights.MatchString(util.S(cmd["run"])) {
				return folderOwner{}, false
			}
		}
		if fixture := util.S(util.Get(sp, "task", "fixture_dir")); fixture != "" {
			st, err := os.Stat(fixture)
			if err != nil {
				return folderOwner{}, false
			}
			mode = int(st.Mode().Perm())
		}
		return folderOwner{os.Geteuid(), os.Getegid(), mode}, true
	}
	st, err := os.Stat(workspace)
	if err != nil {
		return folderOwner{}, false
	}
	own, ok := st.Sys().(*syscall.Stat_t)
	if !ok {
		return folderOwner{}, false
	}
	return folderOwner{int(own.Uid), int(own.Gid), int(st.Mode().Perm())}, true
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
// image, as Docker reads them from its two files. A container is made for that,
// never started, and removed.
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
	id, ok := ask("create", "--pull", "never", "--network", "none", image, "true")
	if !ok || id == "" {
		return 0, nil, false
	}
	lines := strings.Split(id, "\n") // after what Docker may warn of
	id = lines[len(lines)-1]
	defer func() {
		_, _ = util.Output(context.Background(), []string{"docker", "rm", "-f", "-v", id}, 10*time.Second, nil)
	}()
	table := func(path string) (rows [][]string) {
		text, ok := ask("cp", "-L", id+":"+path, "-")
		if !ok {
			return nil
		}
		for _, line := range strings.Split(text, "\n") { // in a tar: a head with zeros stands before the first line
			if row := strings.Split(line[strings.LastIndexByte(line, 0)+1:], ":"); len(row) >= 4 {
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
