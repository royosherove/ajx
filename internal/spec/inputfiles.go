package spec

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/BurntSushi/toml"

	"github.com/royosherove/ajx/internal/util"
)

// The files a check can read. A check runs a command, and ajx cannot know which
// files that command opens. So a run records every file of the trial folder and
// of the starting files, with its content's digest, in <output>/input-files.json,
// and a later command compares. A file that was there and is changed or gone, or
// a new file in a folder that held files then, means the recorded verdicts are
// not about today's files: `ajx run` and `ajx ci` refuse the folder and the other
// surfaces say so. Another new file (notes, a saved log), and a file that was
// written while the trial's own commands ran, is only mentioned.
//
// Not compared: ajx's own folders (fixtureRule), .git, trial files (the tables
// of this trial's are compared by themselves), and any file outside the two folders.
//
// skills/ajx/lib/ajx/inputfiles.py is the same code; the record is shared.

// InputsFile is the record's name in the output folder.
const InputsFile = "input-files.json"

// The most one folder may hold to be compared. Variables for tests.
var maxInputFiles, maxInputBytes = 100000, int64(1 << 30)

var processStart = time.Now()

// InputCheck is what a comparison of the record with today's files found.
type InputCheck struct {
	Changed []string // the verdicts are older than these: "expected.csv (changed)"
	Unsure  []string // files ajx cannot tell about: "notes.md (new)", or one the trial's own commands may have written
	Unknown string   // why (some of) the files cannot be compared; "" when all were
	Record  M        // the record the attempts were made with, nil when there is none
	Started bool     // the output folder holds attempts
	now     M
}

type inputFile struct {
	path string
	info fs.FileInfo
}

// inputKey is a file name that JSON can hold in both CLIs (Python backslashreplace).
func inputKey(name string) string {
	if utf8.ValidString(name) {
		return name
	}
	var b strings.Builder
	for i := 0; i < len(name); {
		r, n := utf8.DecodeRuneInString(name[i:])
		if r == utf8.RuneError && n == 1 {
			fmt.Fprintf(&b, "\\x%02x", name[i])
		} else {
			b.WriteString(name[i : i+n])
		}
		i += n
	}
	return b.String()
}

type markEntry struct {
	size, mtime int64
	mark        string
}

var (
	marksMu sync.Mutex
	marks   = map[string]markEntry{} // one process reads an unchanged file once: a console asks again and again
)

// fileMark is what is recorded of a file: its content's sha256 and size, and
// whether it can be executed.
func fileMark(path string, info fs.FileInfo) string {
	exec := ""
	if info.Mode()&0o111 != 0 {
		exec = " x"
	}
	key := markEntry{size: info.Size(), mtime: info.ModTime().UnixNano()}
	marksMu.Lock()
	old, ok := marks[path]
	marksMu.Unlock()
	if ok && old.size == key.size && old.mtime == key.mtime {
		return old.mark + exec
	}
	sum, n, err := hashFile(path, -1)
	if err != nil {
		return "unreadable"
	}
	key.mark = fmt.Sprintf("%s %d", sum, n)
	marksMu.Lock()
	marks[path] = key
	marksMu.Unlock()
	return key.mark + exec
}

// hashFile is the sha256 of a file's first limit bytes (-1: all) and how many it read.
func hashFile(path string, limit int64) (string, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	var r io.Reader = f
	if limit >= 0 {
		r = io.LimitReader(f, limit)
	}
	h := sha256.New()
	n, err := io.Copy(h, r)
	return hex.EncodeToString(h.Sum(nil)), n, err
}

// logFile: a saved log of a run, by its name.
func logFile(name string) bool { return strings.HasSuffix(name, ".log") || name == "nohup.out" }

// neverInput: files of tools and editors, which no person means as an input.
func neverInput(name string) bool {
	return name == ".git" || name == ".DS_Store" || name == ".pytest_cache" ||
		strings.HasSuffix(name, ".swp") || strings.HasSuffix(name, "~") ||
		strings.HasPrefix(name, ".") && strings.HasSuffix(name, ".tmp") // the console's, while it saves
}

// inputTree lists the files below root by path relative to it, links followed
// as the fixture copy follows them; nil when root holds too much to compare.
func inputTree(sp M, root string, skip func(real string) bool) (M, map[string]inputFile) {
	_, leaveOut := fixtureRule(sp, root, "")
	files, seen := M{}, map[string]inputFile{}
	var total int64
	open := map[string]bool{} // the folders the walk is in: a link back to one of them is not followed
	var walk func(dir, real, rel string) bool
	walk = func(dir, real, rel string) bool {
		open[real] = true
		defer delete(open, real)
		names, _ := os.ReadDir(dir)
		for _, e := range names {
			if neverInput(e.Name()) {
				continue
			}
			path, target, key := filepath.Join(dir, e.Name()), filepath.Join(real, e.Name()), rel+inputKey(e.Name())
			info, err := os.Lstat(path)
			if err != nil {
				continue
			}
			link := info.Mode()&os.ModeSymlink != 0
			if (link || info.IsDir()) && leaveOut(path) {
				continue
			}
			if link {
				if info, err = os.Stat(path); err == nil {
					target, err = filepath.EvalSymlinks(path)
				}
				if err != nil {
					continue // it leads nowhere; what it leads to later is new then
				}
			}
			if skip(target) {
				continue
			}
			if info.IsDir() {
				if !open[target] && !walk(path, target, key+"/") {
					return false
				}
				continue
			}
			if !info.Mode().IsRegular() {
				continue
			}
			if total += info.Size(); total > maxInputBytes || len(files) >= maxInputFiles {
				return false
			}
			files[key] = fileMark(target, info)
			seen[key] = inputFile{target, info}
		}
		return true
	}
	if !walk(root, root, "") {
		return nil, nil
	}
	return files, seen
}

// settingNames are the settings compared per cell, with the words a person reads.
var settingNames = [][2]string{{"env", "the [env] values"}, {"worker", "the worker's command ([adapters])"}, {"runner", "[runner]"}}

// inputSettings are the values, per cell, that decide what a worker and a check
// do and that no other record in the output folder holds. nil: not set.
func inputSettings(sp M) map[string]M {
	out := map[string]M{}
	for _, cell := range util.Maps(sp["cells"]) {
		values := M{"env": nil, "worker": nil, "runner": nil}
		env := M{}
		for k, v := range util.StrMap(sp["env"]) {
			env[k] = v
		}
		for k, v := range util.MapOr(cell["env"]) {
			env[k] = PyStr(v)
		}
		if len(env) > 0 {
			values["env"] = env
		}
		if adapter := util.Map(util.MapOr(sp["adapters"])[util.S(cell["harness"])]); len(adapter) > 0 {
			values["worker"] = adapter
		}
		runner := util.Or(cell["runner"], sp["runner"])
		if m, ok := runner.(M); util.Truthy(runner) && runner != any("local") && !(ok && len(m) == 1 && m["type"] == "local") {
			values["runner"] = runner
		}
		out[util.Str(cell["id"])] = values
	}
	return out
}

// settingsKey is the secret the settings' digests are made with. An output
// folder is shared (a CI artifact, a report), and a plain digest of a short
// password can be guessed there. So the key stays beside the trial file, which
// holds the values themselves; nothing in the output folder can be tested
// without it. "" when there is none and none may or can be made.
func settingsKey(trialFile string, create bool) string {
	dir := filepath.Join(filepath.Dir(trialFile), consoleState)
	path := filepath.Join(dir, "settings.key")
	read := func() string {
		data, err := os.ReadFile(path)
		if key := strings.TrimSpace(string(data)); err == nil && len(key) == 64 {
			return key
		}
		return ""
	}
	if key := read(); key != "" || !create {
		return key
	}
	random := make([]byte, 32)
	if _, err := rand.Read(random); err != nil {
		return ""
	}
	_ = os.Mkdir(dir, 0o700)
	f, err := os.CreateTemp(dir, ".settings.*.tmp") // readable by its owner only
	if err != nil {
		return ""
	}
	defer os.Remove(f.Name())
	_, err = f.WriteString(hex.EncodeToString(random) + "\n")
	if cerr := f.Close(); err != nil || cerr != nil {
		return ""
	}
	_ = os.Link(f.Name(), path) // fails when another run was first: its key is read below
	return read()
}

func keyedDigest(key, text string) string {
	h := hmac.New(sha256.New, []byte(key))
	h.Write([]byte(text))
	return hex.EncodeToString(h.Sum(nil))
}

// settingsRecord is what is kept of the settings: that one is set, and its keyed digest.
func settingsRecord(sp M, create bool) M {
	settings := inputSettings(sp)
	used := false
	for _, values := range settings {
		for _, v := range values {
			used = used || v != nil
		}
	}
	key := ""
	if used {
		key = settingsKey(Resolve(util.S(sp["path"])), create)
	}
	cells := M{}
	for cell, values := range settings {
		tags := M{}
		for name, v := range values {
			switch {
			case v == nil:
				tags[name] = nil
			case key == "":
				tags[name] = "set"
			default:
				tags[name] = keyedDigest(key, name+"\x00"+util.PyJSON(v))
			}
		}
		cells[cell] = tags
	}
	record := M{"key": nil, "cells": cells}
	if key != "" {
		record["key"] = keyedDigest(key, "key")
	}
	return record
}

// compareSettings adds the settings that changed. sameFile: trial.toml is, byte
// for byte, the one the last run read.
func (c *InputCheck) compareSettings(sp M, sameFile bool) {
	saved, now := util.Map(c.Record["settings"]), settingsRecord(sp, false)
	if sameFile {
		return
	}
	comparable := saved["key"] != nil && saved["key"] == now["key"]
	unknown := ""
	savedCells, cells := util.MapOr(saved["cells"]), util.MapOr(now["cells"])
	for _, setting := range settingNames {
		var changed []string
		for _, cell := range util.SortedKeys(savedCells) {
			if _, ok := cells[cell]; !ok {
				continue
			}
			was, is := util.MapOr(savedCells[cell])[setting[0]], util.MapOr(cells[cell])[setting[0]]
			switch {
			case was == nil && is == nil:
			case was == nil || is == nil || comparable && was != is:
				changed = append(changed, cell)
			case !comparable:
				unknown = "the key that " + setting[1] + " are compared with is gone from " + consoleState + ", and the trial file changed"
			}
		}
		if len(changed) > 0 {
			c.Changed = append(c.Changed, setting[1]+" of "+strings.Join(changed, "+")+" (changed)")
		}
	}
	if unknown != "" {
		c.Unknown = unknown
	}
}

// CheckInputs compares today's files with the record in the trial's output
// folder. It writes nothing.
func CheckInputs(sp M) *InputCheck {
	out := util.S(util.Get(sp, "trial", "output_dir"))
	c := &InputCheck{Record: util.ReadMap(filepath.Join(out, InputsFile))}
	states, _ := filepath.Glob(filepath.Join(out, "runs", "*", "state.json"))
	c.Started = len(states) > 0
	ownPaths := append(util.Strings(sp["_ajx_files"]), util.Strings(c.Record["ajx_files"])...)
	if !c.Started || len(util.MapOr(c.Record["files"])) == 0 {
		c.Record = nil
	}
	trialFile := Resolve(util.S(sp["path"]))
	base := filepath.Dir(trialFile)
	own := map[string]bool{trialFile: true}
	for _, p := range ownPaths {
		if !filepath.IsAbs(p) {
			p = filepath.Join(base, filepath.FromSlash(p))
		}
		own[Resolve(p)] = true
	}
	var outputs []fs.FileInfo // `ajx run trial.toml > out.txt` writes a file of its own beside the trial
	for _, f := range []*os.File{os.Stdout, os.Stderr} {
		if st, err := f.Stat(); err == nil && st.Mode().IsRegular() {
			outputs = append(outputs, st)
		}
	}
	saved := map[string]bool{}
	skip := func(notThis string) func(string) bool {
		return func(real string) bool {
			if real == notThis || own[real] {
				return true
			}
			for _, o := range outputs {
				if st, err := os.Stat(real); err == nil && os.SameFile(o, st) {
					saved[real] = true
					return true
				}
			}
			return false
		}
	}
	type root struct{ label, path, except string }
	roots := []root{{"trial", base, ""}}
	fixture := util.S(util.Get(sp, "task", "fixture_dir"))
	if fixture != "" {
		if fixture = Resolve(fixture); !inside(fixture, base) {
			roots = append(roots, root{"fixture", fixture, base})
		}
	}
	files, windows := M{}, [][2]time.Time(nil)
	written := func(at time.Time) bool { // while a check or another command of the trial ran
		if windows == nil {
			windows = commandTimes(out)
		}
		for _, t := range windows {
			if !at.Before(t[0]) && !at.After(t[1]) {
				return true
			}
		}
		return false
	}
	before := util.MapOr(c.Record["files"])
	for _, r := range roots {
		now, seen := inputTree(sp, r.path, skip(r.except))
		if now == nil {
			files[r.label] = nil
		} else {
			for key, f := range seen {
				// A log that was opened for this very run (`ajx run | tee run.log`) is not an input.
				name := filepath.Base(f.path)
				if c.Record == nil && f.info.ModTime().After(processStart.Add(-2*time.Second)) && (logFile(name) || f.info.Size() == 0) {
					delete(now, key)
				}
			}
			files[r.label] = now
		}
		if c.Record == nil {
			continue
		}
		rel, err := filepath.Rel(base, r.path)
		if err != nil {
			rel = r.path
		}
		show := func(key string) string { return filepath.ToSlash(filepath.Join(inputKey(rel), key)) }
		was, ok := before[r.label].(M)
		if !ok {
			c.Unknown = "ajx compares a folder of up to 100000 files and 1 GB, and " + r.path + " held more when these attempts were made"
			continue
		}
		if now == nil {
			c.Changed = append(c.Changed, show("")+" (holds more files than ajx can compare)")
			continue
		}
		held := map[string]bool{} // the folders that held files
		for key := range was {
			for d := dirOf(key); d != "" && !held[d]; d = dirOf(d) {
				held[d] = true
			}
		}
		keys := make([]string, 0, len(was)+len(now))
		for key := range was {
			keys = append(keys, key)
		}
		for key := range now {
			if _, ok := was[key]; !ok {
				keys = append(keys, key)
			}
		}
		sort.Strings(keys)
		for _, key := range keys {
			mark, there := now[key]
			old, then := was[key]
			switch {
			case then && !there:
				c.Changed = append(c.Changed, show(key)+" (gone)")
			case then && mark == old:
			case there && otherTrial(seen[key].path):
			case then && logFile(filepath.Base(key)) && grown(util.S(old), seen[key].path):
				c.Unsure = append(c.Unsure, show(key)+" (longer)")
			case then && strings.TrimSuffix(util.S(old), " x") != strings.TrimSuffix(util.S(mark), " x") && written(seen[key].info.ModTime()):
				c.Unsure = append(c.Unsure, show(key)+" (changed while the trial's commands ran)")
			case then:
				c.Changed = append(c.Changed, show(key)+" (changed)")
			case logFile(filepath.Base(key)):
			default:
				if f, ok := seen[key]; ok && written(f.info.ModTime()) {
					continue // a check or another command of the trial wrote it
				}
				path := filepath.Join(r.path, filepath.FromSlash(key))
				if inHeldFolder(key, held) || fixture != "" && inside(path, fixture) && !inside(base, fixture) { // a starting file
					c.Changed = append(c.Changed, show(key)+" (new)")
				} else {
					c.Unsure = append(c.Unsure, show(key)+" (new)")
				}
			}
		}
	}
	if c.Record != nil {
		c.compareSettings(sp, util.ReadMap(filepath.Join(out, "matrix-plan.json"))["trial_sha256"] == sp["sha256"])
	}
	for real := range own {
		saved[real] = real != trialFile
	}
	paths := []string{}
	for real, yes := range saved {
		if rel, err := filepath.Rel(base, real); yes && err == nil {
			paths = append(paths, filepath.ToSlash(rel))
		}
	}
	sort.Strings(paths)
	list := make([]any, len(paths))
	for i, p := range paths {
		list[i] = p
	}
	c.now = M{"schema_version": int64(1), "files": files, "ajx_files": list}
	return c
}

// Save writes the record. With one already there, its files stay what the
// recorded attempts were made with; only ajx's own files are added. The settings
// are those of today: a changed one was refused before.
func (c *InputCheck) Save(sp M) error {
	record, out := c.now, util.S(util.Get(sp, "trial", "output_dir"))
	record["settings"] = settingsRecord(sp, true)
	if c.Record != nil {
		record["files"] = c.Record["files"]
	}
	return util.WriteJSON(filepath.Join(out, InputsFile), record)
}

// NoteOwnFiles records files ajx wrote for a person outside its output folder
// (`ajx export --dest`), so that they never look like the person's own.
func NoteOwnFiles(sp M, paths []string) {
	out := util.S(util.Get(sp, "trial", "output_dir"))
	record := util.ReadMap(filepath.Join(out, InputsFile))
	if len(record) == 0 {
		return
	}
	base := filepath.Dir(Resolve(util.S(sp["path"])))
	list := util.List(record["ajx_files"])
	for _, p := range paths {
		if rel, err := filepath.Rel(base, Resolve(p)); err == nil && !util.Contains(util.Strings(list), filepath.ToSlash(rel)) {
			list = append(list, filepath.ToSlash(rel))
		}
	}
	record["ajx_files"] = list
	_ = util.WriteJSON(filepath.Join(out, InputsFile), record) // a missing note only means one more file is named
}

func dirOf(key string) string {
	if i := strings.LastIndex(key, "/"); i >= 0 {
		return key[:i]
	}
	return ""
}

// inHeldFolder: a new file where files were before (cases/new.json) can be one
// a check picks up. Tools put theirs in folders whose name starts with a dot.
func inHeldFolder(key string, held map[string]bool) bool {
	if strings.HasPrefix(key, ".") || strings.Contains(key, "/.") {
		return false
	}
	for d := dirOf(key); d != ""; d = dirOf(d) {
		if held[d] {
			return true
		}
	}
	return false
}

// otherTrial reports whether the file is the trial file of another trial: the
// person, or ajx itself for one more attempt, edits it for that trial.
func otherTrial(path string) bool {
	if !strings.HasSuffix(path, ".toml") {
		return false
	}
	var raw M
	if _, err := toml.DecodeFile(path, &raw); err != nil {
		return false
	}
	_, trial := raw["trial"].(M)
	return trial && raw["cells"] != nil
}

// grown reports whether the file still starts with the content of mark.
func grown(mark, path string) bool {
	parts := strings.Fields(mark)
	if len(parts) < 2 {
		return false
	}
	size, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil {
		return false
	}
	sum, n, err := hashFile(path, size)
	return err == nil && n == size && sum == parts[0]
}

// commandTimes are the times in which the recorded attempts ran the trial's own
// commands and checks. A file's time can lag the clock by a kernel tick or two, and
// the recorded times are cut to the millisecond.
func commandTimes(out string) [][2]time.Time {
	times := [][2]time.Time{}
	add := func(from, to any) {
		a, errA := util.ParseTS(util.S(from))
		b, errB := util.ParseTS(util.S(to))
		if errA == nil && errB == nil {
			times = append(times, [2]time.Time{a.Add(-25 * time.Millisecond), b.Add(time.Millisecond)})
		}
	}
	dirs, _ := filepath.Glob(filepath.Join(out, "runs", "*"))
	for _, d := range dirs {
		window := util.MapOr(util.ReadMap(filepath.Join(d, "verify.json"))["window"])
		add(window["start"], window["end"])
		for _, name := range []string{"preflight.json", "setup.json", "teardown.json"} {
			list, _ := util.ReadJSON(filepath.Join(d, name), nil)
			for _, res := range util.Maps(list) {
				add(res["started_at"], res["stopped_at"])
			}
		}
	}
	return times
}

// UnsureLines are the sentences for what ajx cannot tell; nil for none.
func (c *InputCheck) UnsureLines() (lines []string) {
	if len(c.Unsure) > 0 {
		lines = append(lines, "ajx cannot tell whether these files matter to the recorded results: "+InputList(c.Unsure)+".")
	}
	if c.Unknown != "" {
		lines = append(lines, "ajx cannot tell whether everything that a check can read is unchanged: "+c.Unknown+".")
	}
	return lines
}

// InputList is names for one line: the first five, then how many more.
func InputList(names []string) string {
	more := ""
	if len(names) > 5 {
		names, more = names[:5], fmt.Sprintf(" and %d more", len(names)-5)
	}
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return '?'
		}
		return r
	}, strings.Join(names, ", ")) + more
}
