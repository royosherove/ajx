package spec

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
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
// A person saves what ajx prints beside the trial (`| tee logs/run.txt`, `>>
// NOTES.md`). What ajx printed counts as nothing there: a file is compared by
// what is left of it without that, and one with nothing left counts as not
// there (util.Printed). Whatever else is in the file is the person's, and so
// is every byte of a folder that holds starting files only.
//
// Not compared: ajx's own folders (fixtureRule), .git, trial files (the tables
// of this trial's are compared by themselves), and any file outside the two folders.
//
// skills/ajx/lib/ajx/inputfiles.py is the same code; the record is shared.

// InputsFile is the record's name in the output folder.
const InputsFile = "input-files.json"

// The most files one folder may hold to be compared, and how much of it is read
// whole: one file, and all together.
const (
	maxInputFiles = 100000
	maxWholeFile  = 64 << 20
	maxInputBytes = 1 << 30
)

var processStart = time.Now()

// OwnInputs reports whether data is a record ajx wrote.
func OwnInputs(data []byte) bool {
	v, err := util.DecodeJSON(data)
	return err == nil && util.S(util.Get(v, "recorded_at")) != "" && util.Get(v, "files") != nil && util.Get(v, "ajx_files") != nil
}

// readInputs is the record in out; empty when there is none that ajx wrote.
func readInputs(out string) M {
	if data, err := os.ReadFile(filepath.Join(out, InputsFile)); err == nil && OwnInputs(data) {
		return util.ReadMap(filepath.Join(out, InputsFile))
	}
	return M{}
}

// InputCheck is what a comparison of the record with today's files found.
type InputCheck struct {
	Changed []string // the verdicts are older than these: "expected.csv (changed)"
	Unsure  []string // files ajx cannot tell about: "notes.md (new)", or one the trial's own commands may have written
	Doubt   []string // of Unsure: attempts of an older ajx are there, and these changed since it was first seen
	Older   bool     // attempts of an older ajx are there: Changed is not known
	Unknown string   // why (some of) the files cannot be compared; "" when all were
	Record  M        // the record the attempts were made with, nil when there is none
	Started bool     // the output folder holds attempts
	now     M
	ended   M // "<folder>/<file>" -> [its mark today, or nil when gone; "unsure" or "changed"]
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

type markKey struct {
	path  string
	whole bool
}

type markEntry struct {
	size    int64
	changed time.Time
	mark    string
}

var (
	marksMu sync.Mutex
	marks   = map[markKey]markEntry{} // one process reads an unchanged file once: a console asks again and again
)

// changedAt is when the file's content, name or mode last changed: a copy or
// an unpacked archive can carry an old modification time.
func changedAt(info fs.FileInfo) time.Time {
	at := info.ModTime()
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		ts := changeTime(st)
		if c := time.Unix(ts.Unix()); c.After(at) {
			at = c
		}
	}
	return at
}

// fileMark is what is recorded of a file: its content's sha256 and size, and
// whether it can be executed. Of a file too big to read each time it is "part",
// the sha256 of its two ends, the size and the modification time.
func fileMark(path string, info fs.FileInfo, whole bool) string {
	exec := execMark(info)
	key, now := markKey{path, whole}, markEntry{size: info.Size(), changed: changedAt(info)}
	marksMu.Lock()
	old, ok := marks[key]
	marksMu.Unlock()
	if ok && old.size == now.size && old.changed.Equal(now.changed) {
		return old.mark + exec
	}
	if whole {
		sum, n, err := hashFile(path, -1)
		if err != nil {
			return "unreadable"
		}
		now.mark = fmt.Sprintf("%s %d", sum, n)
	} else {
		sum, err := hashEnds(path, info.Size())
		if err != nil {
			return "unreadable"
		}
		now.mark = fmt.Sprintf("part %s %d %d", sum, info.Size(), info.ModTime().UnixNano())
	}
	marksMu.Lock()
	marks[key] = now
	marksMu.Unlock()
	return now.mark + exec
}

func execMark(info fs.FileInfo) string {
	if info.Mode()&0o111 != 0 {
		return " x"
	}
	return ""
}

func hashEnds(path string, size int64) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	for _, at := range []int64{0, max(0, size-1<<20)} {
		if _, err := io.Copy(h, io.NewSectionReader(f, at, 1<<20)); err != nil {
			return "", err
		}
	}
	return hex.EncodeToString(h.Sum(nil)), nil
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
	return util.Contains([]string{".git", ".DS_Store", ".pytest_cache", ".idea", ".vscode"}, name) ||
		name == ".lock" || name == "matrix-plan.json.tmp" || // another trial's output folder, just being made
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
			if len(files) >= maxInputFiles {
				return false
			}
			whole := info.Size() <= maxWholeFile && total+info.Size() <= maxInputBytes
			if whole {
				total += info.Size()
			}
			files[key] = fileMark(target, info, whole)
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
	util.StateDir(dir) // the key must not be committed beside the digests
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, fs.ErrExist) {
		for range 10 { // another run is writing it now
			time.Sleep(20 * time.Millisecond)
			if key := read(); key != "" {
				return key
			}
		}
		f, err = os.OpenFile(path, os.O_WRONLY|os.O_TRUNC, 0o600) // damaged: no digest can be tested with it
	}
	if err != nil {
		return ""
	}
	_, err = f.WriteString(hex.EncodeToString(random) + "\n")
	if cerr := f.Close(); err != nil || cerr != nil {
		return ""
	}
	return read()
}

func keyedDigest(key, text string) string {
	h := hmac.New(sha256.New, []byte(key))
	h.Write([]byte(text))
	return hex.EncodeToString(h.Sum(nil))
}

// settingsRecord is what is kept of the settings: that one is set, and its keyed
// digest. It returns the key too; used says that something else needs one.
func settingsRecord(sp M, create, used bool) (M, string) {
	settings := inputSettings(sp)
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
				tags[name] = keyedDigest(key, name+"\x00"+util.PyJSON(DatesAsText(v)))
			}
		}
		cells[cell] = tags
	}
	record := M{"key": nil, "cells": cells, "trial_sha256": sp["sha256"]}
	if key != "" {
		record["key"] = keyedDigest(key, "key")
	}
	return record, key
}

// compareSettings adds the settings that changed.
func (c *InputCheck) compareSettings(sp M) {
	saved := util.MapOr(c.Record["settings"])
	if saved["trial_sha256"] == sp["sha256"] {
		return // the trial file is, byte for byte, the one the last run read
	}
	now, _ := settingsRecord(sp, false, false)
	comparable := saved["key"] != nil && saved["key"] == now["key"]
	olderCells := M{}
	if older := Older(sp); comparable && older != nil {
		record, _ := settingsRecord(older, false, false)
		olderCells = util.MapOr(record["cells"])
	}
	unknown := false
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
			case was == nil || is == nil || comparable && was != is && was != util.MapOr(olderCells[cell])[setting[0]]:
				changed = append(changed, cell)
			case !comparable:
				unknown = true
			}
		}
		if len(changed) > 0 {
			c.Changed = append(c.Changed, setting[1]+" of "+strings.Join(changed, "+")+" (changed)")
		}
	}
	if unknown {
		c.Changed = append(c.Changed, filepath.Base(util.S(sp["path"]))+" (changed, and the key to compare its [env], [adapters] and [runner] with is gone from "+consoleState+")")
	}
}

// CheckInputs compares today's files with the record in the trial's output
// folder. It writes nothing there.
func CheckInputs(sp M) *InputCheck {
	out := util.S(util.Get(sp, "trial", "output_dir"))
	c := &InputCheck{Record: readInputs(out)}
	states, _ := filepath.Glob(filepath.Join(out, "runs", "*", "state.json"))
	c.Started = len(states) > 0
	ownPaths := append(util.Strings(sp["_ajx_files"]), util.Strings(c.Record["ajx_files"])...)
	if !c.Started || len(util.MapOr(c.Record["files"])) == 0 {
		c.Record = nil
	}
	trialFile := Resolve(util.S(sp["path"]))
	base := filepath.Dir(trialFile)
	own := map[string]bool{} // files ajx wrote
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
	isOutput := func(real string) bool {
		for _, o := range outputs {
			if st, err := os.Stat(real); err == nil && os.SameFile(o, st) {
				return true
			}
		}
		return false
	}
	if c.Record != nil { // `ajx ci --output` has it elsewhere than the trial file says
		util.KeepPrinted(filepath.Join(base, consoleState))
	}
	skip := func(notThis string) func(string) bool {
		return func(real string) bool { return real == notThis || real == trialFile || own[real] }
	}
	roots := []inputRoot{{label: "trial", path: base}}
	fixture := util.S(util.Get(sp, "task", "fixture_dir"))
	if fixture != "" {
		if fixture = Resolve(fixture); !inside(fixture, base) {
			roots = append(roots, inputRoot{label: "fixture", path: fixture, except: base})
		}
	}
	files, opened, saved, began := M{}, []any{}, []any{}, util.Now()
	said := []string{} // files that hold an answer of doctor
	var times *commandTimes
	for _, r := range roots {
		r.now, r.seen = inputTree(sp, r.path, skip(r.except))
		// After the files were looked at: what ajx had printed into them by then is noted.
		printed := util.ReadPrinted(filepath.Join(base, consoleState))
		files[r.label] = nil
		if r.now != nil {
			files[r.label] = r.now
		}
		if c.Record != nil {
			if times == nil {
				times = readCommandTimes(out, c.Record)
			}
			c.compareFiles(r, base, fixture, own, times, isOutput, printed)
			continue
		}
		for _, key := range util.SortedKeys(r.now) {
			f := r.seen[key]
			if otherTrial(f.path) && !onlyStarting(f.path, base, fixture) {
				delete(r.now, key) // never compared, and its digest could be of an [env] value
				continue
			}
			if r.label == "trial" && !(fixture != "" && inside(f.path, fixture)) && doctorSaid(f) {
				said = append(said, key) // the next answer has other words: see compareFiles
			}
			size := f.info.Size()
			if sinceStart(f.info) { // this command's output may go there already: what was there before counts
				size = util.WithoutOwnOutput(f.path, size)
				if size < f.info.Size() {
					if sum, _, err := hashFile(f.path, size); err == nil {
						r.now[key] = fmt.Sprintf("%s %d%s", sum, size, execMark(f.info))
					}
				}
			}
			if onlyStarting(filepath.Join(r.path, filepath.FromSlash(key)), base, fixture) {
				continue
			}
			if size == 0 && (size < f.info.Size() || isOutput(f.path) || justMade(f.info)) { // made for this command's output (`| tee logs/run.txt`)
				opened = append(opened, r.label+"/"+key)
			} else if onlyPrinted(printed, f, util.S(r.now[key])) { // an earlier command's output
				saved = append(saved, r.label+"/"+key)
			}
		}
	}
	if c.Record != nil {
		c.compareSettings(sp)
		c.adopted()
	} else if c.Started {
		c.Older, c.Unknown = true, olderAttempts
	}
	if c.Started {
		c.compareAgentFolders(sp)
	}
	paths := []string{}
	for real := range own {
		if rel, err := filepath.Rel(base, real); err == nil {
			paths = append(paths, filepath.ToSlash(rel))
		}
	}
	sort.Strings(paths)
	c.now = M{"schema_version": int64(1), "recorded_at": began, "files": files, "opened": opened, "saved": saved, "doctor_said": anyList(said), "ajx_files": anyList(paths)}
	return c
}

const olderAttempts = "an older ajx made the attempts in this output folder and recorded none of their files, [env] values or worker commands; to be sure, run in a new output folder"

// adopted: the attempts are older than their record, which was made by the first
// later run. Whether a file is still what they had is not known, and stays so:
// a change since then may have put back what they had, or not. A run refuses
// it, with these words.
func (c *InputCheck) adopted() {
	at := util.S(c.Record["adopted_at"])
	if at == "" {
		return
	}
	for _, name := range c.Changed {
		c.Doubt = append(c.Doubt, strings.TrimSuffix(name, ")")+" since ajx first recorded this folder)")
	}
	c.Unsure, c.Changed, c.ended, c.Older = append(c.Unsure, c.Doubt...), nil, nil, true
	c.Unknown = strings.TrimPrefix(c.Unknown+"; ", "; ") + olderAttempts
}

// onlyPrinted reports whether all that is in the file (its mark today: mark) was printed by ajx.
func onlyPrinted(p *util.Printed, f inputFile, mark string) bool {
	return !strings.HasPrefix(mark, "part") && p.Only(f.path, 0, f.info.Size())
}

// printedAfter reports whether the file is the one of mark was, with nothing but ajx's outputs added.
func printedAfter(p *util.Printed, f inputFile, was, mark string) bool {
	parts := strings.Fields(was)
	if len(parts) < 2 || strings.HasPrefix(mark, "part") || strings.HasSuffix(was, " x") != strings.HasSuffix(mark, " x") {
		return false
	}
	size, err := strconv.ParseInt(parts[1], 10, 64)
	return err == nil && p.Only(f.path, size, f.info.Size()) && grown(was, f.path)
}

// doctorSaid reports whether a file holds the whole answer of one `ajx doctor`,
// from the banner to the verdict, or its --json document. The name proves
// nothing, and a file with anything after the answer is the person's.
func doctorSaid(f inputFile) bool {
	if f.info.Size() < 100 || f.info.Size() > 4<<20 {
		return false
	}
	file, err := os.Open(f.path)
	if err != nil {
		return false
	}
	defer file.Close()
	head := make([]byte, len(bannerLine))
	if _, err := io.ReadFull(file, head); err != nil || head[0] != '{' && string(head) != bannerLine {
		return false
	}
	rest, err := io.ReadAll(file)
	if err != nil {
		return false
	}
	if head[0] == '{' {
		v, err := util.DecodeJSON(append(head, rest...))
		return err == nil && util.Get(v, "command") == "doctor" && util.Get(v, "schema_version") != nil && util.Get(v, "exit_code") != nil
	}
	lines := strings.Split(strings.TrimRight(string(rest), "\n"), "\n")
	return doctorVerdict.MatchString(lines[len(lines)-1])
}

const bannerLine = "   ░███        ░█████ ░██    ░██"

var doctorVerdict = regexp.MustCompile(`^(READY: |NOT READY|NOT FULLY CHECKED: |CONFIG OK, SIGN-IN NOT CHECKED: )`)

func sinceStart(info fs.FileInfo) bool { return info.ModTime().After(processStart) }

// justMade: an empty file from the moment this command began. `| tee logs/run.txt` makes one.
func justMade(info fs.FileInfo) bool {
	return info.Size() == 0 && info.ModTime().After(processStart.Add(-2*time.Second)) && time.Since(info.ModTime()) < time.Minute
}

// inputRoot is a folder whose files are compared.
type inputRoot struct {
	label, path, except string
	now                 M
	seen                map[string]inputFile
}

func (c *InputCheck) compareFiles(r inputRoot, base, fixture string, own map[string]bool, times *commandTimes, isOutput func(string) bool, printed *util.Printed) {
	rel, err := filepath.Rel(base, r.path)
	if err != nil {
		rel = r.path
	}
	show := func(key string) string { return filepath.ToSlash(filepath.Join(inputKey(rel), key)) }
	was, ok := util.MapOr(c.Record["files"])[r.label].(M)
	if !ok {
		c.Unknown = fmt.Sprintf("ajx compares a folder of up to %d files, and %s held more when these attempts were made", maxInputFiles, r.path)
		return
	}
	if r.now == nil {
		c.Changed = append(c.Changed, show("")+" (holds more files than ajx can compare)")
		return
	}
	// Files that held ajx's output only when the attempts were made. They count as not there.
	opened := keysOf(c.Record["opened"], r.label)
	// Files with an earlier output of ajx. A check may read that: another output there is named, anything else is a change.
	saved := keysOf(c.Record["saved"], r.label)
	held := map[string]bool{} // the folders that held files
	keys := make([]string, 0, len(was)+len(r.now))
	for key := range was {
		keys = append(keys, key)
		for d := dirOf(key); d != "" && !held[d]; d = dirOf(d) {
			held[d] = true
		}
	}
	for key := range r.now {
		if _, ok := was[key]; !ok {
			keys = append(keys, key)
		}
	}
	during := util.MapOr(c.Record["during"])
	for key := range during {
		if key, here := strings.CutPrefix(key, r.label+"/"); here && was[key] == nil && r.now[key] == nil {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	key256 := ""
	if saved := util.MapOr(c.Record["settings"])["key"]; saved != nil {
		if key := settingsKey(filepath.Join(base, "x"), false); key != "" && saved == keyedDigest(key, "key") {
			key256 = key
		}
	}
	said := util.Strings(c.Record["doctor_said"])
	for _, key := range keys {
		markV, there := r.now[key]
		oldV, then := was[key]
		mark, old := util.S(markV), util.S(oldV)
		// What the file was when a run ended: its time moves on, by a copy or a neighbour's change.
		ended := util.List(during[r.label+"/"+key])
		if !then && !there {
			if len(ended) == 2 && ended[0] != nil {
				c.Unsure = append(c.Unsure, show(key)+" (was there when a run ended)")
			}
			continue
		}
		f, path := r.seen[key], filepath.Join(r.path, filepath.FromSlash(key))
		only := onlyStarting(path, base, fixture)
		answer := then && util.Contains(said, key) // it held an answer of doctor when the attempts were made
		isNew := !then && len(ended) == 0          // a command of the attempts did not write it either
		if there && !only && mark != old {
			if isNew || opened[key] || answer {
				if f.info.Size() == 0 && isOutput(f.path) {
					util.NoteEmpty(f.path)
					continue
				}
				if f.info.Size() == 0 && (opened[key] || answer && justMade(f.info) || printed.Empty(f.path)) || onlyPrinted(printed, f, util.S(r.now[key])) {
					continue
				}
				if isNew && justMade(f.info) { // made for `| tee logs/run.txt`, or by the person just now
					c.Unsure = append(c.Unsure, show(key)+" (new)")
					continue
				}
			}
			if saved[key] && (f.info.Size() == 0 || onlyPrinted(printed, f, util.S(r.now[key]))) {
				c.Unsure = append(c.Unsure, show(key)+" (another output of ajx)")
				continue
			}
			for _, was := range []string{old, endMarkOf(ended)} {
				if printedAfter(printed, f, was, mark) {
					markV, mark = was, was
					if was == old {
						c.Unsure = append(c.Unsure, show(key)+" (ajx's output was added)")
					}
					break
				}
			}
		}
		if there && strings.HasPrefix(old, "keyed") {
			if key256 == "" || old == "keyed" {
				c.Unsure = append(c.Unsure, show(key)+" (its key is gone from "+consoleState+")")
				continue
			}
			mark = sealMark(key256, key, mark)
		}
		if then && there && mark == old {
			if len(ended) == 2 && ended[1] == lostKey {
				c.Unsure = append(c.Unsure, show(key)+" (not compared when its key was lost)")
			} else if len(ended) == 2 && ended[0] != markV && ended[0] != any(mark) {
				c.Unsure = append(c.Unsure, show(key)+" (was different when a run ended)")
			}
			continue
		}
		starting := fixture != "" && inside(path, fixture)
		var at time.Time
		// Where doctor's answer may lie: beside the trial, not in a starting file, also not behind a link.
		beside := there && !starting && r.label == "trial" && !(fixture != "" && inside(f.path, fixture))
		switch {
		case !there && own[Resolve(path)]:
			continue // ajx writes there now
		case there && !only && otherTrial(f.path):
			continue
		case beside && (isNew || answer) && doctorSaid(f):
			continue
		case there:
			at = changedAt(f.info)
		default:
			at = folderTime(path)
		}
		content := !then || !there || strings.TrimSuffix(old, " x") != strings.TrimSuffix(mark, " x")
		byCommand := content && times.during(at)
		beforeChecks := content && !starting && r.label == "trial" && times.beforeChecks(at)
		log := logFile(filepath.Base(key)) && !only
		what := " (changed)"
		switch {
		case !then:
			what = " (new)"
		case !there:
			what = " (gone)"
		}
		endMark := mark // "keyed" for a secret's name when there is no key
		if there && secretFile(key) && !strings.HasPrefix(mark, "keyed") {
			if endMark = "keyed"; key256 != "" {
				endMark = sealMark(key256, key, mark)
			}
		}
		note := func(kind string) {
			if c.ended == nil {
				c.ended = M{}
			}
			if there {
				c.ended[r.label+"/"+key] = []any{endMark, kind}
			} else {
				c.ended[r.label+"/"+key] = []any{nil, kind}
			}
		}
		asItEnded := len(ended) == 2 && ended[1] == "unsure" && (!there && ended[0] == nil || there && (ended[0] == any(endMark) ||
			strings.HasPrefix(util.S(ended[0]), "keyed") && (key256 == "" || ended[0] == "keyed"))) // cannot be compared
		switch {
		case !there && (opened[key] || saved[key]):
			c.Unsure = append(c.Unsure, show(key)+what)
		case then && there && log && grown(old, f.path):
			c.Unsure = append(c.Unsure, show(key)+" (longer)")
		case then && there && sameEnds(old, mark):
			c.Unsure = append(c.Unsure, show(key)+" (too big to compare whole; its time changed)")
		case byCommand || beforeChecks || asItEnded:
			note("unsure")
			c.Unsure = append(c.Unsure, show(key)+strings.TrimSuffix(what, ")")+" while the attempts ran)")
		case then || only || !log && inHeldFolder(key, held):
			note("changed")
			c.Changed = append(c.Changed, show(key)+what)
		default:
			c.Unsure = append(c.Unsure, show(key)+what)
		}
	}
}

// keysOf are the names in a list of the record that belong to one of the compared folders.
func keysOf(list any, label string) map[string]bool {
	out := map[string]bool{}
	for _, key := range util.Strings(list) {
		if key, here := strings.CutPrefix(key, label+"/"); here {
			out[key] = true
		} else if label == "trial" && !strings.Contains(key, "/") {
			out[key] = true // written before the names held their folder
		}
	}
	return out
}

// endMarkOf is what a file was when a run ended; "" when that is not known.
func endMarkOf(ended []any) string {
	if len(ended) == 2 {
		return util.S(ended[0])
	}
	return ""
}

// onlyStarting: path is in a folder of starting files and nothing else.
func onlyStarting(path, base, fixture string) bool {
	return fixture != "" && inside(path, fixture) && !inside(base, fixture)
}

// folderTime is when the folder that held path last changed.
func folderTime(path string) time.Time {
	for dir := filepath.Dir(path); ; dir = filepath.Dir(dir) {
		if st, err := os.Stat(dir); err == nil {
			return st.ModTime()
		}
		if dir == filepath.Dir(dir) {
			return time.Time{}
		}
	}
}

// sameEnds: one of the marks is of a file read in part, and as far as they can
// be compared they agree.
func sameEnds(a, b string) bool {
	x, y := strings.Fields(a), strings.Fields(b)
	if len(x) < 2 || len(y) < 2 || x[0] != "part" && y[0] != "part" {
		return false
	}
	if x[0] == y[0] {
		return len(x) >= 4 && len(y) >= 4 && x[1] == y[1] && x[2] == y[2] && x[3] != y[3]
	}
	if x[0] == "part" {
		x, y = y, x
	}
	return len(y) >= 4 && x[1] == y[2]
}

// secretFile: by its name a file that may hold a password or token. A plain
// digest of a short one could be guessed, so its digest is keyed like a setting's.
func secretFile(key string) bool {
	return secretName.MatchString(strings.ToLower(key[strings.LastIndex(key, "/")+1:]))
}

var secretName = regexp.MustCompile(`(secrets?|tokens?|credentials?|api[_-]?keys?|passwords?|passwd|passphrase|pgpass|netrc|npmrc|pypirc|envrc|id_rsa|id_ed25519)([^a-z]|$)` +
	`|\.(key|pem|env)(\.|$)|^pass\.|^auth\.json$`)

func sealMark(key, name, mark string) string {
	return "keyed " + keyedDigest(key, "file\x00"+name+"\x00"+mark)
}

// Save writes the record. With one already there, its files stay what the
// recorded attempts were made with; only ajx's own files are added. The settings
// are those of today: a changed one was refused before.
func (c *InputCheck) Save(sp M) error {
	record, out := c.now, util.S(util.Get(sp, "trial", "output_dir"))
	secret := false
	for _, files := range util.MapOr(record["files"]) {
		for name := range util.MapOr(files) {
			secret = secret || secretFile(name)
		}
	}
	keyed := util.MapOr(util.MapOr(c.Record)["settings"])["key"] != nil // by a cell that is out of the plan today
	settings, key := settingsRecord(sp, true, secret || keyed)
	record["settings"] = settings
	if c.Record == nil && c.Started {
		record["adopted_at"] = record["recorded_at"]
	}
	if c.Record != nil {
		if at := c.Record["adopted_at"]; at != nil {
			record["adopted_at"] = at
		}
		today := util.MapOr(record["files"])
		for _, name := range []string{"files", "opened", "saved", "doctor_said", "recorded_at", "preflights", "during", "ended_at"} {
			record[name] = c.Record[name]
		}
		newKey := util.MapOr(c.Record["settings"])["key"] != settings["key"]
		if newKey { // the old one is gone: compared with today's file from now on, and named as that
			for _, end := range util.MapOr(record["during"]) {
				if end := util.List(end); len(end) == 2 && strings.HasPrefix(util.S(end[0]), "keyed") {
					end[0] = "keyed"
				}
			}
			for label, files := range util.MapOr(record["files"]) {
				for name, mark := range util.MapOr(files) {
					if now := util.S(util.MapOr(today[label])[name]); key != "" && now != "" && strings.HasPrefix(util.S(mark), "keyed") {
						util.MapOr(files)[name] = sealMark(key, name, now)
						during := util.MapOr(record["during"])
						during[label+"/"+name] = []any{"", lostKey}
						record["during"] = during
					}
				}
			}
		}
		// A cell that is out of the plan today can come back.
		cells := util.MapOr(settings["cells"])
		for cell, tags := range util.MapOr(util.MapOr(c.Record["settings"])["cells"]) {
			if _, ok := cells[cell]; !ok {
				for name, tag := range util.MapOr(tags) {
					if newKey && tag != nil {
						util.MapOr(tags)[name] = "set" // cannot be compared any more
					}
				}
				cells[cell] = tags
			}
		}
	} else if secret {
		for _, files := range util.MapOr(record["files"]) {
			for name, mark := range util.MapOr(files) {
				if secretFile(name) && key == "" {
					util.MapOr(files)[name] = "keyed"
				} else if secretFile(name) {
					util.MapOr(files)[name] = sealMark(key, name, util.S(mark))
				}
			}
		}
	}
	if err := util.WriteJSON(filepath.Join(out, InputsFile), record); err != nil {
		return err
	}
	util.KeepPrinted(filepath.Join(filepath.Dir(Resolve(util.S(sp["path"]))), consoleState))
	return nil
}

// NoteEnd records what differs now that a run has ended. A file that is put back
// later must not make the verdicts look as if they were about it, and one that a
// command of the trial wrote stays known as that.
func (c *InputCheck) NoteEnd(sp M) {
	out := util.S(util.Get(sp, "trial", "output_dir"))
	path, record := filepath.Join(out, InputsFile), readInputs(out)
	if len(record) == 0 {
		return
	}
	during := util.MapOr(record["during"])
	for key, end := range c.ended {
		during[key] = end
	}
	record["during"], record["ended_at"] = during, c.now["recorded_at"]
	_ = util.WriteJSON(path, record) // without the note, one more file is refused or one fewer named
}

// NoteOwnFiles records files ajx wrote for a person outside its output folder
// (`ajx export --dest`), so that they never look like the person's own.
func NoteOwnFiles(sp M, paths []string) {
	out := util.S(util.Get(sp, "trial", "output_dir"))
	record := readInputs(out)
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

// NotePreflights records when `ajx doctor` ran the trial's preflight commands:
// they can write files, as they do in a run.
func NotePreflights(sp M, from, to string) {
	out := util.S(util.Get(sp, "trial", "output_dir"))
	path, record := filepath.Join(out, InputsFile), readInputs(out)
	if len(record) == 0 || len(util.List(sp["preflight"])) == 0 {
		return
	}
	list := append(util.List(record["preflights"]), []any{from, to})
	record["preflights"] = list[max(0, len(list)-50):]
	_ = util.WriteJSON(path, record)
}

// lostKey: the file's digest was made again with a new key, without a comparison.
const lostKey = "key lost"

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
// commands and checks, and the time from the record to the first check. A file's
// time can lag the clock by a kernel tick or two, and the recorded times are cut
// to the millisecond.
type commandTimes struct {
	windows     [][2]time.Time
	ran         [][2]time.Time // the same, with those of runs that have ended: how long a command takes
	cuts        [][2]time.Time // since when an ajx that is gone left a command unfinished, and when a later one found that
	recorded    time.Time
	ended       time.Time // zero: no run has ended
	firstVerify time.Time // zero: no attempt has a verdict
}

func readCommandTimes(out string, record M) *commandTimes {
	t := &commandTimes{}
	t.recorded, _ = util.ParseTS(util.S(record["recorded_at"]))
	// What a command wrote before a run ended is noted ("during"). Any other change is later, even
	// when the clock of the disk lags behind, so only what ran after that is asked for its time.
	ended, _ := util.ParseTS(util.S(record["ended_at"]))
	t.ended = ended
	add := func(from, to any) {
		a, errA := util.ParseTS(util.S(from))
		b, errB := util.ParseTS(util.S(to))
		if errA != nil || errB != nil {
			return
		}
		t.ran = append(t.ran, [2]time.Time{a, b})
		if b.After(ended) {
			t.windows = append(t.windows, [2]time.Time{a.Add(-25 * time.Millisecond), b.Add(time.Millisecond)})
		}
	}
	addCut := func(since, found any) {
		a, errA := util.ParseTS(util.S(since))
		b, errB := util.ParseTS(util.S(found))
		known := slices.ContainsFunc(t.cuts, func(c [2]time.Time) bool { return c[0].Equal(a) })
		if errA == nil && errB == nil && !a.Before(ended) && !known {
			t.cuts = append(t.cuts, [2]time.Time{a, b})
		}
	}
	for _, w := range util.List(readInputs(out)["preflights"]) {
		if w := util.List(w); len(w) == 2 {
			add(w[0], w[1])
		}
	}
	live := otherRunner(out)
	dirs, _ := filepath.Glob(filepath.Join(out, "runs", "*"))
	for _, d := range dirs {
		if _, err := os.Stat(filepath.Join(d, "verify.json")); err == nil {
			window := util.MapOr(util.ReadMap(filepath.Join(d, "verify.json"))["window"])
			add(window["start"], window["end"])
			start, err := util.ParseTS(util.S(window["start"]))
			if err != nil {
				start = time.Unix(0, 0)
			}
			if t.firstVerify.IsZero() || start.Before(t.firstVerify) {
				t.firstVerify = start
			}
		}
		// A stage that was cut short has no such file; its marks say when it ran.
		state := util.ReadMap(filepath.Join(d, "state.json"))
		for _, cut := range util.List(state["cut"]) {
			if cut := util.List(cut); len(cut) == 2 {
				addCut(cut[0], cut[1])
			}
		}
		stages := util.MapOr(state["stages"])
		for _, name := range []string{"prepare", "verify", "teardown"} {
			stage := util.MapOr(stages[name])
			if stage["status"] == "running" && live {
				add(stage["at"], "9999-01-01T00:00:00Z")
			} else if stage["status"] == "running" {
				addCut(stage["at"], "9999-01-01T00:00:00Z")
			} else {
				add(stage["started_at"], stage["at"])
			}
		}
		for _, name := range []string{"preflight.json", "setup.json", "teardown.json"} {
			list, _ := util.ReadJSON(filepath.Join(d, name), nil)
			for _, res := range util.Maps(list) {
				add(res["started_at"], res["stopped_at"])
			}
		}
	}
	return t
}

// otherRunner reports whether another ajx process runs this output folder now.
func otherRunner(out string) bool {
	lock := util.ReadMap(filepath.Join(out, ".lock"))
	host, _ := os.Hostname()
	pid := util.Int(lock["pid"], 0)
	if pid <= 0 || pid == os.Getpid() || lock["host"] != host {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

func (t *commandTimes) during(at time.Time) bool {
	// How long a killed command went on is not known: while no attempt has a verdict from before, a
	// change since then can do no harm. Else it gets twice the time of the longest command, and 5 s.
	for _, cut := range t.cuts {
		if at.Before(cut[0].Add(-25 * time.Millisecond)) {
			continue
		}
		longest := time.Duration(0)
		for _, w := range t.ran {
			if w[0].Before(cut[1]) { // not one of the cleanup that came later
				longest = max(longest, w[1].Sub(w[0]))
			}
		}
		if t.firstVerify.IsZero() || at.Before(t.firstVerify) || at.Before(cut[0].Add(2*longest+5*time.Second)) {
			return true
		}
	}
	for _, w := range t.windows {
		if !at.Before(w[0]) && !at.After(w[1]) {
			return true
		}
	}
	return false
}

// beforeChecks: at is after the record was made and before any check that gave a
// verdict: every verdict is about the file as it was after that. A change that
// was not there when a run with a verdict ended is later, whatever its time says.
func (t *commandTimes) beforeChecks(at time.Time) bool {
	if !t.firstVerify.IsZero() && t.firstVerify.Before(t.ended) {
		return false
	}
	return !t.recorded.IsZero() && !at.Before(t.recorded.Add(-25*time.Millisecond)) && (t.firstVerify.IsZero() || at.Before(t.firstVerify))
}

// NotKnown begins the text that Since gives for attempts of an older ajx.
const NotKnown = "It is not known whether"

// Since is the text for the pages and for `ajx report` and `ajx export`: what
// changed since the attempts, or that this is not known. "" for nothing.
func (c *InputCheck) Since() string {
	if !c.Older || len(c.Changed) > 0 {
		return InputList(c.Changed)
	}
	text := NotKnown + " these results are about today's files and settings: an older ajx made attempts here and recorded none of them."
	if len(c.Doubt) > 0 {
		text += " Other than when this ajx first ran here: " + InputList(c.Doubt) + "."
	}
	return text + " To be sure, run in a new output directory."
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
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return '?'
		}
		return r
	}, strings.Join(names, ", ")) + more
}

// DatesAsText is json.loads(json.dumps(v, default=str)) for TOML dates and times.
func DatesAsText(v any) any {
	switch t := v.(type) {
	case M:
		out := make(M, len(t))
		for k, x := range t {
			out[k] = DatesAsText(x)
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, x := range t {
			out[i] = DatesAsText(x)
		}
		return out
	case time.Time:
		frac := ""
		if us := t.Nanosecond() / 1000; us != 0 {
			frac = fmt.Sprintf(".%06d", us)
		}
		switch t.Location().String() {
		case "date-local":
			return t.Format("2006-01-02")
		case "time-local":
			return t.Format("15:04:05") + frac
		case "datetime-local":
			return t.Format("2006-01-02 15:04:05") + frac
		}
		return t.Format("2006-01-02 15:04:05") + frac + t.Format("-07:00")
	}
	return v
}

func anyList(items []string) []any {
	out := make([]any, len(items))
	for i, x := range items {
		out[i] = x
	}
	return out
}
