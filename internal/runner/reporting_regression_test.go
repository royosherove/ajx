package runner

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/royosherove/ajx/internal/plugin"
	"github.com/royosherove/ajx/internal/reporter"
	"github.com/royosherove/ajx/internal/spec"
	"github.com/royosherove/ajx/internal/util"
)

func TestRunRecordFollowsFinalStageFailure(t *testing.T) {
	for _, stage := range []string{"render", "archive"} {
		t.Run(stage, func(t *testing.T) {
			tmp := t.TempDir()
			r := newRun(t, loadSpec(t, writeTrial(t, tmp, "", "")), nil)
			r.Override["extract"] = noModelExtract
			r.Override[stage] = func(r *Run) error {
				if stage == "render" {
					if err := r.stageRender(); err != nil {
						return err
					}
				}
				return runtimeErr("synthetic final-stage failure")
			}
			state, err := r.Go(context.Background(), nil, false)
			if err != nil {
				t.Fatal(err)
			}
			run := readMapT(t, filepath.Join(r.RunDir, "run.json"))
			if got := util.Get(run, "stages", stage); got != "error" {
				t.Fatalf("run.json says %s=%v, state=%v", stage, got, statuses(state))
			}
			if util.Compact(run["stages"]) != util.Compact(statuses(state)) {
				t.Fatalf("run.json stages differ from final state: %v / %v", run["stages"], statuses(state))
			}
		})
	}
}

func TestFinalRecordWriteFailureDoesNotPreventCleanup(t *testing.T) {
	tmp := t.TempDir()
	r := newRun(t, loadSpec(t, writeTrial(t, tmp, "", "")), nil)
	r.Override["extract"] = noModelExtract
	r.Override["render"] = func(r *Run) error {
		// A broken derived record must not block archival or credential cleanup.
		return os.Mkdir(filepath.Join(r.RunDir, "run.json"), 0o755)
	}
	state, err := r.Go(context.Background(), nil, false)
	if err == nil {
		t.Fatal("expected the derived-record write error")
	}
	// Archive's final evidence-pointer rewrite also encounters the broken
	// record, so the stage is an error; its preceding cleanup must still run.
	if util.Get(state, "stages", "teardown", "status") != "done" ||
		!exists(filepath.Join(r.RunDir, "workspace", "made.txt")) ||
		exists(util.S(util.Get(state, "paths", "workspace"))) {
		t.Fatalf("metadata failure prevented archival: %v", state["stages"])
	}
}

type narrationFailureHarness struct {
	fakeHarness
	failure error
	tel     M
}

func (h *narrationFailureHarness) Narrate(*plugin.Ctx, string) (M, error) {
	if h.failure != nil {
		return nil, h.failure
	}
	return M{"exit_code": 0}, nil
}

func (h *narrationFailureHarness) Normalize(*plugin.Ctx, string, []string) (M, error) {
	return h.tel, nil
}

// The session of the agent still has what a person took out of the recorded output: it is not asked, and the reporter gets the digest.
func TestTheWorkerTellsNothingWhenItsOutputWasChanged(t *testing.T) {
	saved := reporter.Call
	var sent string
	reporter.Call = func(_ context.Context, _ M, _, _, prompt string, _ M) (M, error) {
		sent = prompt
		return M{"text": "# Journey: synthetic reconstruction", "proc": M{"exit_code": 0}}, nil
	}
	defer func() { reporter.Call = saved }()
	r := newRun(t, loadSpec(t, writeTrial(t, t.TempDir(), "", "")), nil)
	r.Harness = &narrationFailureHarness{fakeHarness: fakeHarness{BaseHarness: plugin.BaseHarness{CanResume: true}}, failure: runtimeErr("it was asked")}
	r.State["execute"], r.State["pages"] = M{"session_id": "synthetic-session"}, M{"execute.raw.jsonl": spec.PageSums("")}
	for name, text := range map[string]string{"telemetry.execute.json": "{}", "digest.md": "Synthetic evidence.", "execute.raw.jsonl": "changed"} {
		if err := os.WriteFile(filepath.Join(r.RunDir, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := errors.Join(r.mark("execute", "done", nil), r.stageNarrate()); err != nil {
		t.Fatal(err)
	}
	failure := util.MapOr(r.State["narration_failure"])
	if failure["category"] != "session_unavailable" || !strings.Contains(util.S(failure["message"]), "execute.raw.jsonl"+util.WasChanged) || !strings.Contains(sent, "Synthetic evidence.") {
		t.Fatal(failure, sent)
	}
}

type toldHarness struct {
	narrationFailureHarness
	tell func()
}

func (h *toldHarness) Narrate(*plugin.Ctx, string) (M, error) {
	h.tell()
	return M{"exit_code": 0}, nil
}

func TestAChangeWhileTheJourneyIsToldIsSaid(t *testing.T) {
	saved := reporter.Call
	reporter.Call = func(context.Context, M, string, string, string, M) (M, error) {
		return M{"text": "# Journey: synthetic", "proc": M{"exit_code": 0}}, nil
	}
	defer func() { reporter.Call = saved }()
	for _, change := range []bool{false, true} {
		r := newRun(t, loadSpec(t, writeTrial(t, t.TempDir(), "", "")), nil)
		said := ""
		r.Log = func(line string) { said += line + "\n" }
		write := func(name, text string) {
			if err := os.WriteFile(filepath.Join(r.RunDir, name), []byte(text), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		for name, text := range map[string]string{"telemetry.execute.json": "{}", "digest.md": "Synthetic evidence.", "execute.raw.jsonl": "all of it", "events.jsonl": ""} {
			write(name, text)
		}
		at := time.Now().Add(-time.Minute) // the events were made from it
		if err := errors.Join(os.Chtimes(filepath.Join(r.RunDir, "execute.raw.jsonl"), at, at), os.Chtimes(filepath.Join(r.RunDir, "events.jsonl"), at.Add(time.Second), at.Add(time.Second))); err != nil {
			t.Fatal(err)
		}
		r.Harness = &toldHarness{narrationFailureHarness{fakeHarness: fakeHarness{BaseHarness: plugin.BaseHarness{CanResume: true}}, tel: M{"final_text": "# Journey: synthetic"}}, func() {
			if change {
				write("execute.raw.jsonl", "a part")
			}
			write("narrate.raw.jsonl", "")
		}}
		r.State["execute"], r.State["pages"] = M{"session_id": "synthetic-session"}, M{"execute.raw.jsonl": spec.PageSums(filepath.Join(r.RunDir, "execute.raw.jsonl"))}
		if err := errors.Join(r.mark("execute", "done", nil), r.stageNarrate()); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(said, "changed while the agent told its journey") != change || strings.Contains(said, "narrate.raw.jsonl, telemetry.narrate.json can have") != change {
			t.Error(change, said)
		}
		said = ""
		if err := r.stageRender(); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(said, "after the events were made from it. report.html and pretty-journey.html, which are made now, and events.jsonl, digest.md, journey.md can have what was taken out") != change || !change && said != "" {
			t.Error("before the pages", change, said)
		}
	}
}

type leftOutHarness struct{ fakeHarness }

func (*leftOutHarness) Normalize(*plugin.Ctx, string, []string) (M, error) {
	return plugin.EmptyTelemetry(M{"left_out": int64(2), "transcript_path": "/log"}), nil
}

// Hunt 18: only execute.raw.jsonl was cleaned, and the pages of before still had the secret, unsaid.
func TestWhatNormalizeDidNotMakeAnewIsNamed(t *testing.T) {
	for _, there := range [][]string{nil, {"journey.md", "report.html"}} {
		r := newRun(t, loadSpec(t, writeTrial(t, t.TempDir(), "", "")), nil)
		var said []string
		r.Harness, r.Log = &leftOutHarness{}, func(line string) { said = append(said, line) }
		for _, name := range there {
			if err := os.WriteFile(filepath.Join(r.RunDir, name), []byte("of before"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		if err := r.stageNormalize(); err != nil || len(said) != 1 {
			t.Fatal(err, said)
		}
		for _, want := range []string{"This stage did not make journey.md, report.html anew: they can still have what was taken out", "--runs " + r.RunID + " --stages render"} {
			if strings.Contains(said[0], want) != (there != nil) {
				t.Error(there, said)
			}
		}
	}
}

func TestNarrationFailureSurvivesReconstruction(t *testing.T) {
	saved := reporter.Call
	reporter.Call = func(context.Context, M, string, string, string, M) (M, error) {
		return M{"text": "# Journey: synthetic reconstruction", "proc": M{"exit_code": 0}}, nil
	}
	defer func() { reporter.Call = saved }()
	for _, tc := range []struct {
		name, category, message string
		canResume, session      bool
		failure                 error
		tel                     M
	}{
		{"safeguard", "safety_stop", "model's safeguards", true, true, nil,
			M{"final_text": "", "harness_reported": M{"safety_stops": 1}}},
		{"invocation", "resume_error", "synthetic resume failure", true, true,
			runtimeErr("synthetic resume failure"), nil},
		{"comment-terminator", "resume_error", "synthetic —> failure", true, true,
			runtimeErr("synthetic -->\nfailure"), nil},
		{"long-message", "resume_error", "[truncated; see narration_failure.message]", true, true,
			runtimeErr("%s", "synthetic -->\n"+strings.Repeat("λ detail ", 10000)), nil},
		{"unsupported", "resume_unsupported", "does not support", false, true, nil, nil},
		{"missing-session", "session_unavailable", "session identifier", true, false, nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tmp := t.TempDir()
			r := newRun(t, loadSpec(t, writeTrial(t, tmp, "", "")), nil)
			r.Harness = &narrationFailureHarness{
				fakeHarness: fakeHarness{BaseHarness: plugin.BaseHarness{CanResume: tc.canResume}},
				failure:     tc.failure, tel: tc.tel,
			}
			r.State["execute"] = M{}
			r.State["pages"] = M{"execute.raw.jsonl": spec.PageSums("")} // nothing was recorded, and nobody changed that
			if tc.session {
				r.State["execute"] = M{"session_id": "synthetic-session"}
			}
			if err := r.mark("execute", "done", nil); err != nil {
				t.Fatal(err)
			}
			if err := util.WriteJSON(filepath.Join(r.RunDir, "telemetry.execute.json"), M{}); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(r.RunDir, "digest.md"), []byte("Synthetic evidence."), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := r.stageNarrate(); err != nil {
				t.Fatal(err)
			}
			if got := util.Get(r.State, "narration_failure", "category"); got != tc.category {
				t.Fatalf("failure category %v, want %s", got, tc.category)
			}
			journey := readFile(t, filepath.Join(r.RunDir, "journey.md"))
			if !strings.Contains(journey, tc.message) || strings.Contains(journey, "harness cannot resume or resume failed") {
				t.Fatalf("provenance lost failure: %s", journey)
			}
			header := strings.SplitN(journey, "\n", 2)[0]
			if len([]rune(header)) > 600 || strings.Count(header, "-->") != 1 {
				t.Fatalf("provenance header is unbounded or closes early: %.650s", header)
			}
			if tc.failure != nil && util.Get(r.State, "narration_failure", "message") != pyErrString(tc.failure) {
				t.Fatal("structured state lost the full narration failure")
			}
			if err := r.stageRender(); err != nil {
				t.Fatal(err)
			}
			run := readMapT(t, filepath.Join(r.RunDir, "run.json"))
			if util.Get(run, "narration_failure", "category") != tc.category {
				t.Fatalf("run.json lost failure: %v", run["narration_failure"])
			}
			if tc.failure != nil && util.Get(run, "narration_failure", "message") != pyErrString(tc.failure) {
				t.Fatal("run.json lost the full narration failure")
			}
		})
	}
}
