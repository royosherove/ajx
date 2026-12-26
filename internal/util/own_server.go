package util

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Servers of the person's own that work in a folder (spec.OwnServers). Python: own_server.py.

// aListener is a process that listens, as far as ajx can see it.
type aListener struct {
	pid    int
	folder string
	words  []string
	ports  func() []int
}

var (
	// Ports of helpers beside a dev server: a debugger's, live reload's, vite's websocket.
	helperPorts = []int{9222, 9229, 9230, 24678, 35729}
	helperNames = regexp.MustCompile(`(?i)language[-_.]?server|\blsp\b|gopls|jdtls|tsserver|rust-analyzer|pylsp|pyright|metals`)
	ajxConsole  = regexp.MustCompile(`ajx\S* console `)
)

// OwnServers gives port -> pid of the servers that work in root (a real path), or whose command names a path there. Not what
// leavesOut names (an attempt's workspace), nor what ajx, a [[setup]] or a worker started.
func OwnServers(root string, leavesOut func(path string) bool) map[int]int {
	top, err := os.Stat(root)
	if err != nil {
		return nil
	}
	known := map[string]bool{}
	var inside func(path string) bool
	inside = func(path string) bool {
		is, seen := known[path]
		if seen {
			return is
		}
		if !liesIn(path, root) { // asks no disk about another program's folder: it can hang
			return false
		}
		if st, err := os.Stat(path); err == nil { // by number: a Mac's disk does not tell A from a, a Linux one does
			above := filepath.Dir(path)
			is = os.SameFile(st, top) || above != path && inside(above) && !leavesOut(path)
		}
		known[path] = is
		return is
	}
	namesIt := func(folder string, words []string) bool {
		for _, word := range words[min(1, len(words)):] {
			path := word[strings.LastIndex(word, "=")+1:]
			if !filepath.IsAbs(path) {
				if path == "" || !strings.HasPrefix(root+"/", strings.TrimSuffix(folder, "/")+"/") {
					continue
				}
				path = folder + "/" + path
			}
			if path = filepath.Clean(path); !liesIn(path, root) {
				continue
			}
			if real, err := filepath.EvalSymlinks(path); err == nil && inside(real) {
				return true
			}
		}
		return false
	}
	found := map[int]int{}
	first, last := anyPort()
	for _, one := range tcpListeners() {
		text := strings.Join(one.words, " ")
		if !inside(one.folder) && !namesIt(one.folder, one.words) || helperNames.MatchString(text) || ajxConsole.MatchString(text) {
			continue
		}
		ports := slices.DeleteFunc(one.ports(), func(port int) bool { return slices.Contains(helperPorts, port) })
		if len(ports) == 0 {
			continue
		}
		environ := processEnviron(one.pid)
		if checkMark.MatchString(environ) || tokenMark.MatchString(environ) {
			continue
		}
		for _, port := range ports {
			// What a language server gets when it asks for any free port counts only when the person chose it.
			if port >= first && port <= last && !portNamed(port, []string{one.folder, root}, text, environ) {
				continue
			}
			if pid, seen := found[port]; !seen || one.pid < pid {
				found[port] = one.pid
			}
		}
	}
	return found
}

// liesIn: path is root or lies in it, for a disk that does not tell A from a.
func liesIn(path, root string) bool {
	return strings.HasPrefix(strings.ToLower(path)+"/", strings.ToLower(strings.TrimSuffix(root, "/"))+"/")
}

// portNamed: on the command line, in PORT, or in a file at the top of the project.
func portNamed(port int, folders []string, text, environ string) bool {
	number := regexp.MustCompile(`(?:^|[^\w.])` + strconv.Itoa(port) + `(?:\W|$)`)
	if number.MatchString(text) || regexp.MustCompile(`(?:^|[\x00 ])\w*PORT=`+strconv.Itoa(port)+`(?:[\x00 ]|$)`).MatchString(environ) {
		return true
	}
	for _, folder := range folders {
		entries, _ := os.ReadDir(folder)
		for _, e := range entries {
			path := filepath.Join(folder, e.Name())
			if st, err := os.Stat(path); err != nil || !st.Mode().IsRegular() || st.Size() >= 1<<18 || strings.Contains(e.Name(), "lock") {
				continue
			}
			if data, _ := os.ReadFile(path); number.Match(data) {
				return true
			}
		}
	}
	return false
}

// ProcessName is "12 (node)": the program's name only, for arguments can hold a secret.
func ProcessName(pid int) string { return processName(pid) }
