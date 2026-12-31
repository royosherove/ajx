package util

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"hash"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

var stamped = regexp.MustCompile(`(?m)^\{"at": ?"([^"]+)"`)
var saidMark = regexp.MustCompile(`\n?(?m:^\[ajx: (.*)\]$)\n?`)
var noteLock sync.Mutex // the errors have a line in it too
var textOver = []byte(`{"line": "{\"type\": \"tool_use\"}"}`)

// Streams has of each such file that this process printed the digest of what it wrote, also when the note is gone with its folder.
var Streams sync.Map // path -> string

// StreamNote lies beside a *.raw.jsonl. Its first lines tell of that file, of the *.stderr.txt and of the words below them how much ajx
// wrote so far, and the digest of that. The words: what an agent sends in small pieces, joined, as no search finds it in the raw file.
func StreamNote(path string) string {
	return filepath.Join(filepath.Dir(path), "runner.printed."+strings.TrimSuffix(filepath.Base(path), ".raw.jsonl")+".json")
}

const noteLine, noteLineSize = "{\"bytes\": %20d, \"sha256\": \"%s\"}\n", 110 // its size with both values

// streamNote writes one of these lines: a person can change the file while the worker works, and a kill leaves no end.
type streamNote struct {
	path       string
	line, size int64
	sum        hash.Hash
	file       *os.File
	last       *[3]int64 // the size and the time of the note as ajx left it, and how often it was another one
	said       *saidWords
}

func (n *streamNote) writeAt(data []byte, at int64) (done int, last [3]int64) { // it also counts how often somebody else wrote into the note: by its size and time, so not a text as long as before in the same tick of the clock.
	noteLock.Lock()
	defer noteLock.Unlock()
	if is, err := n.file.Stat(); err == nil {
		done, _ = n.file.WriteAt(data, at)
		now, _ := n.file.Stat()
		if is.Size() != n.last[0] || is.ModTime().UnixNano() != n.last[1] || now.Size() != max(is.Size(), at+int64(done)) {
			n.last[2]++
		}
		n.last[0], n.last[1] = now.Size(), now.ModTime().UnixNano()
	}
	return done, *n.last
}

// newStreamNote is the first line, and of an agent that speaks in pieces its words.
func newStreamNote(path string, pieces bool) (n streamNote) {
	if name := filepath.Base(path); name == "execute.raw.jsonl" || name == "narrate.raw.jsonl" { // the worker's own words
		file, _ := os.Create(StreamNote(path))
		Wrote(StreamNote(path), true)
		n = newNoteLine(path, 0, file, &[3]int64{})
		newNoteLine("", 1, file, n.last)
		if words := newNoteLine("", 2, file, n.last); pieces && file != nil {
			n.said = &saidWords{note: words, at: 3 * noteLineSize, edits: n.last[2], shown: map[string][2]int64{}}
		}
	}
	return n
}

func newNoteLine(path string, line int64, file *os.File, last *[3]int64) streamNote {
	n := streamNote{path: path, line: line, sum: sha256.New(), file: file, last: last}
	n.add(nil)
	return n
}

func (n *streamNote) add(data []byte) {
	if n.file != nil {
		n.size += int64(len(data))
		n.sum.Write(data)
		sum := fmt.Sprintf("%x", n.sum.Sum(nil))
		Streams.Store(n.path, sum)                                                     // only the first line has a path
		_, _ = n.writeAt(fmt.Appendf(nil, noteLine, n.size, sum), n.line*noteLineSize) // it can be behind on a full disk, never before
	}
}

type saidWords struct { // it writes the words, each before its piece is in the raw file
	note      streamNote
	at, edits int64               // where the next one goes
	waits     []byte              // for a full disk
	of        string              // whose text grows at the end
	shown     map[string][2]int64 // where a tool's text is: another one can come between, then it begins again, as it stands there now. {0, -1}: a person changed the words before it was over
}

func (w *saidWords) add(record []byte) {
	if w == nil {
		return
	}
	row, _ := DecodeJSON(record)
	ev, _ := DecodeJSON([]byte(S(Get(row, "line"))))
	of, key, parts := piecesIn(MapOr(ev))
	if _, last := w.note.writeAt(nil, 0); last[2] != w.edits {
		w.edits = last[2]
		w.note.add(nil)                   // an older copy of the file has an older digest
		if WordsCut(w.note.file.Name()) { // not only touched. A text that is not over can end what a person took out: it gets no end, and no more of it is kept
			w.at = max(last[0], 3*noteLineSize)
			for text := range w.shown {
				w.waits = fmt.Appendf(w.waits, "\n[ajx: %s]\n", text)
				w.shown[text] = [2]int64{0, -1}
			}
		}
	}
	if of != "" && of != w.of {
		if (w.of == "said" || of == "other") && w.shown[w.of][1] > 0 { // a tool is not over when another one speaks
			w.waits = append(w.waits, "\n[ajx: end]\n"...)
		}
		w.of = ""
		delete(w.shown, "said") // each text of its own
	}
	for _, part := range append(parts, M{}) { // the empty one: when a tool is over, all of its text stands before its end
		if text := S(part[key]); w.shown[of][1] > 0 || text != "" && w.shown[of][1] == 0 {
			if w.of == "" {
				w.of = of
				far := make([]byte, min(w.shown[of][1]-w.shown[of][0], 6000)) // the report has 1500 signs of it
				_, _ = w.note.file.ReadAt(far, w.shown[of][1]-int64(len(far)))
				w.waits = fmt.Appendf(w.waits, "\n[ajx: %s]\n", cmp.Or(strings.TrimPrefix(of, "said"), S(Get(row, "at"))))
				w.shown[of] = [2]int64{w.end()}
				w.waits = append(w.waits, far...)
			}
			w.waits = append(w.waits, text...)
			w.shown[of] = [2]int64{w.shown[of][0], w.end()}
		}
	}
	if status := Get(ev, "data", "update", "status"); w.shown[of][1] > 0 && (status == "completed" || status == "failed") {
		w.add(textOver)
		delete(w.shown, of)
	}
	w.flush()
}

func (w *saidWords) end() int64 { return w.at + int64(len(w.waits)) }

func (w *saidWords) flush() {
	n, _ := w.note.writeAt(w.waits, w.at)
	w.note.add(w.waits[:n])
	w.at, w.waits = w.at+int64(n), w.waits[n:]
}

// piecesIn: whose text ("said": the agent's) an event of Kiro CLI or Gemini CLI has, and where. Another name ends the text before it, "" does not.
func piecesIn(ev M) (of, key string, parts []M) {
	update := MapOr(MapOr(ev["data"])["update"])
	switch kind := update["sessionUpdate"]; {
	case kind == "agent_message_chunk":
		return "said", "text", []M{MapOr(update["content"])}
	case kind == "tool_call_update":
		for _, one := range Maps(update["content"]) {
			parts = append(parts, MapOr(one["content"]))
		}
		fallthrough
	case kind == "tool_call":
		return strings.Join(strings.Fields("shown by "+S(update["toolCallId"])), " "), "text", parts
	case ev["type"] == "message" && ev["role"] == "assistant":
		return "said", "content", []M{ev}
	case ev["type"] == "tool_use" || ev["type"] == "tool_result":
		return "other", "", nil
	}
	return "", "", nil
}

// SaidNow is for each event of the raw file: when a person changed or deleted the words in the StreamNote, its text becomes what stands there now.
func SaidNow(path string, state M) func(at any, ev M) {
	words, changed := saidWordsNow(path, state)
	if !changed {
		return func(any, M) {}
	}
	now, texts := map[string]string{}, saidMark.Split(words, -1)
	marks := saidMark.FindAllStringSubmatch(words, -1)
	for i, mark := range marks {
		if strings.HasPrefix(mark[1], "shown") {
			now[mark[1]] = ""
		}
		if i+1 < len(marks) && marks[i+1][1] == "end" && !strings.Contains(texts[i+1], "\x00") { // else a kill or a cut came before it was over
			now[mark[1]] += texts[i+1]
		}
	}
	return func(at any, ev M) {
		if ev["type"] == "runFinished" && ev["data"] != nil { // Kiro CLI repeats all that was said, also after a cut
			MapOr(ev["data"])["finalText"] = ""
		}
		of, key, parts := piecesIn(ev)
		if of == "said" {
			of = ""
			for begin := range now { // a time, or shown by
				if begin <= S(at) {
					of = max(of, begin)
				}
			}
		}
		for _, part := range parts {
			part[key], now[of] = now[of], "" // the first piece has all of it
		}
	}
}

func noteLines(note string) [][]byte {
	data, _ := os.ReadFile(note)
	return bytes.SplitN(data, []byte("\n"), 4)
}

// saidWordsNow: changed is also true when a person deleted the note. Only an agent that speaks in pieces has words.
func saidWordsNow(path string, state M) (words string, changed bool) {
	has := Get(state, "execute", "output_note") == true
	if note := noteLines(StreamNote(path)); len(note) == 4 {
		return string(note[3]), has && lineChanged(note[2], note[3])
	}
	return "", has && filepath.Base(path) == "execute.raw.jsonl"
}

// WordsCut: the words in this StreamNote are not what ajx wrote there.
func WordsCut(note string) bool {
	lines := noteLines(note)
	return len(lines) < 4 || lineChanged(lines[2], lines[3])
}

func lineChanged(line, data []byte) bool {
	var note M
	_ = json.Unmarshal(line, &note)
	return S(note["sha256"]) != Sha256Bytes(data[:max(0, min(Int(note["bytes"], 0), len(data)))])
}

// OutputChanged is which file with the worker's output is not as ajx left it, or "".
func OutputChanged(runDir string, state M) string {
	raw := filepath.Join(runDir, "execute.raw.jsonl")
	note := noteLines(StreamNote(raw))
	errs, _ := os.ReadFile(filepath.Join(runDir, "execute.stderr.txt"))
	switch _, cut := saidWordsNow(raw, state); {
	case StreamChanged(raw, state):
		return "execute.raw.jsonl"
	case cut:
		return filepath.Base(StreamNote(raw))
	case len(note) == 4 && lineChanged(note[1], errs):
		return "execute.stderr.txt"
	}
	return ""
}

// StreamChanged: a *.raw.jsonl is not as ajx left it, by its StreamNote. Of a plugin that writes the file itself, state (of the attempt) has a digest.
// An older ajx has neither after a kill: then the time tells, as ajx stamps each line when it comes. An empty one is as old as the start.
func StreamChanged(path string, state M) bool {
	info, err := os.Lstat(path)
	data, _ := os.ReadFile(path) // one that is not there is as an empty one: a plugin can record nothing
	if note := noteLines(StreamNote(path)); len(note) > 1 {
		return lineChanged(note[0], data)
	}
	if sums := List(MapOr(state["pages"])[filepath.Base(path)]); len(sums) > 0 {
		return sums[0] != Sha256Bytes(data)
	}
	last, room := S(Get(state, "execute", "started_at")), 5*time.Second
	if len(data) > 0 {
		last, room = "", time.Second
	}
	if lines := stamped.FindAllSubmatch(data, -1); len(lines) > 0 { // a kill can cut the last one
		last = string(lines[len(lines)-1][1])
	}
	at, no := ParseTS(last)
	return err != nil || no != nil || info.ModTime().After(at.Add(room))
}

// WasChanged is said of it.
const WasChanged = " is not as ajx left it (changed, deleted, or copied after a kill)"
