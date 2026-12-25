package spec

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/royosherove/ajx/internal/util"
)

type fileTimes struct {
	Record, Verify M
	Setup          []M
	Edges          []struct {
		Name         string
		At           [2]int64 // seconds, nanoseconds
		During       bool
		BeforeChecks bool `json:"before_checks"`
	}
	Ends []struct {
		End string
		At  [2]int64
	}
	Files []struct {
		Name, Text      string
		Window          [2]int // the command's start and end, and when this ajx began: milliseconds from the file's own time
		Began           int
		NotedEmpty      bool `json:"noted_empty"` // the end of the run saw the file, empty
		Changed, Unsure []string
	}
}

// The cases are shared with the Python suite (test_file_times.py).
func sharedTimes(t *testing.T) (shared fileTimes) {
	data, err := os.ReadFile("../../skills/ajx/tests/fixtures/file_times.json")
	if err == nil {
		err = json.Unmarshal(data, &shared)
	}
	if err != nil || len(shared.Edges) == 0 || len(shared.Ends) == 0 || len(shared.Files) == 0 {
		t.Fatal(err)
	}
	return shared
}

func writeJSON(t *testing.T, value any, path ...string) {
	file := filepath.Join(path...)
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := util.WriteJSON(file, value); err != nil {
		t.Fatal(err)
	}
}

func TestAFilesTimeAtTheEdgeOfARunTime(t *testing.T) {
	shared, out := sharedTimes(t), t.TempDir()
	writeJSON(t, shared.Setup, out, "runs", "a-r1", "setup.json")
	writeJSON(t, shared.Verify, out, "runs", "a-r1", "verify.json")
	times := readCommandTimes(out, shared.Record)
	for _, c := range shared.Edges {
		at := time.Unix(c.At[0], c.At[1])
		if during, before := times.during(at), times.beforeChecks(at); during != c.During || before != c.BeforeChecks {
			t.Errorf("%s: during %v, before the checks %v", c.Name, during, before)
		}
	}
	for _, c := range shared.Ends {
		writeJSON(t, []M{{"started_at": c.End, "stopped_at": c.End}}, out, "runs", "a-r1", "setup.json")
		times := readCommandTimes(out, shared.Record)
		if at := time.Unix(c.At[0], c.At[1]); !times.during(at) || times.during(at.Add(1)) {
			t.Errorf("end %s: %v, a nanosecond later %v", c.End, times.during(at), times.during(at.Add(1)))
		}
	}
}

func TestANewFileIsJudgedByItsTimeNotByWhenAjxLooks(t *testing.T) {
	defer func(was time.Time) { processStart = was }(processStart)
	for _, c := range sharedTimes(t).Files {
		t.Run(c.Name, func(t *testing.T) {
			root := Resolve(t.TempDir())
			out, file := filepath.Join(root, "out"), filepath.Join(root, "cases", "new.flag")
			writeJSON(t, M{}, root, "cases", "a.json")
			if err := os.WriteFile(file, []byte(c.Text), 0o644); err != nil {
				t.Fatal(err)
			}
			info, err := os.Stat(file)
			if err != nil {
				t.Fatal(err)
			}
			at := func(ms int) string { return util.FormatTS(changedAt(info).Add(time.Duration(ms) * time.Millisecond)) }
			processStart = info.ModTime().Add(time.Duration(c.Began) * time.Millisecond)
			writeJSON(t, M{"window": M{"start": at(c.Window[0]), "end": at(c.Window[1])}}, out, "runs", "a-r1", "verify.json")
			writeJSON(t, M{}, out, "runs", "a-r1", "state.json")
			during := M{}
			if c.NotedEmpty {
				during["trial/cases/new.flag"] = []any{emptyDigest + " 0", "unsure"}
			}
			writeJSON(t, M{"schema_version": 1, "during": during, "ended_at": at(-9500), "recorded_at": at(-10000), "ajx_files": []any{}, "files": M{"trial": M{"cases/a.json": "x"}}}, out, InputsFile)
			check := CheckInputs(M{"path": filepath.Join(root, "trial.toml"), "trial": M{"output_dir": out, "workspace_root": t.TempDir()}})
			ours := func(names []string) (found []string) {
				for _, name := range names {
					if strings.HasPrefix(name, "cases/new.flag") {
						found = append(found, name)
					}
				}
				return found
			}
			if changed, unsure := ours(check.Changed), ours(check.Unsure); !reflect.DeepEqual(changed, c.Changed) || !reflect.DeepEqual(unsure, c.Unsure) {
				t.Errorf("changed %q, unsure %q", changed, unsure)
			}
		})
	}
}
