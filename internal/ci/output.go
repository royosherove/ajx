package ci

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/royosherove/ajx/internal/render"
	"github.com/royosherove/ajx/internal/runner"
	"github.com/royosherove/ajx/internal/spec"
	"github.com/royosherove/ajx/internal/util"
)

type notFreshError struct{ out string }

func (e *notFreshError) Error() string {
	return fmt.Sprintf("%s already holds attempts; pass a fresh --output for a new evaluation, or --allow-reuse to resume them", e.out)
}

// A run directory remains an attempt even when its state file has been lost.
// Read failures must not be mistaken for an empty output folder.
func hasAttempts(out string, sp util.M) (bool, error) {
	ids, err := spec.AttemptsIn(out, sp)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return len(ids) > 0, err
}

// claimOutput holds the runner's lock until Session.Run returns, including
// freshness checks, provisional artifacts, the runner, and final artifacts.
func (s *Session) claimOutput(out string) error {
	s.mu.Lock()
	s.paths.out = out
	s.mu.Unlock()
	name := util.S(s.sp["_output_name"])
	if s.o.Output != "" {
		name = spec.OutputName(spec.Resolve(s.o.Trial), abs(s.o.Output))
	}
	if left, _ := runner.LeftTexts(out, name, spec.Resolve(s.o.Trial), s.o.Output == ""); left != "" {
		return &runner.LockedError{Msg: left}
	}
	if dead := spec.DeadOutput(util.M{"_output_name": name}); dead != "" {
		return errors.New(dead)
	}
	refused, note := runner.SecondRun(out, name)
	if refused != nil {
		return refused
	} else if note != "" {
		s.o.Say("ci: " + note)
	}
	lock, err := runner.AcquireMatrixLock(out, name)
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.lock = lock
	s.paths.out = out
	s.mu.Unlock()
	attempts, err := hasAttempts(out, s.sp)
	if err != nil {
		return err
	}
	if attempts && !s.o.AllowReuse { // the earlier evaluation was not given up: its files stay
		return &notFreshError{out}
	}
	if found := s.foreignFiles(out); len(found) > 0 {
		return fmt.Errorf("%w; nothing was started", &render.ForeignError{Paths: found})
	}
	s.mu.Lock()
	if !s.done {
		// From here on a refusal is written too: the files that are there can say
		// "passed", and a job that posts or keeps them would take that for this call's.
		s.suppressWrites, s.others = false, s.anothers(out)
	}
	s.mu.Unlock()
	if s.o.AllowReuse { // else new attempts are ordered
		return runner.Question(out, true)
	}
	return nil
}

// anothers: the attempts in out were made there with another trial file, which still stands. Its result files are none of a refusal of this trial.
func (s *Session) anothers(out string) bool {
	plan := util.ReadMap(filepath.Join(out, "matrix-plan.json"))
	theirs, err := os.Stat(util.S(plan["trial_file"]))
	if err != nil || spec.Resolve(util.S(plan["output_dir"])) != spec.Resolve(out) {
		return false
	}
	ours, err := os.Stat(s.o.Trial)
	if err == nil && ours.IsDir() {
		ours, err = os.Stat(filepath.Join(s.o.Trial, "trial.toml"))
	}
	return err == nil && !os.SameFile(ours, theirs)
}

// foreignFiles are the files this evaluation would replace and ajx did not
// write: asked once the lock is held, before anything is written or started.
// A folder under one of ci's own names is left to the write, which cannot
// replace it and says so.
func (s *Session) foreignFiles(out string) []string {
	var found []string
	for _, f := range []struct {
		path string
		own  func([]byte) bool
	}{{s.paths.result, ownResult}, {s.paths.junit, ownJUnit}, {filepath.Join(out, SummaryFile), ownSummary},
		{filepath.Join(out, DoctorFile), ownDoctor}} {
		if st, err := os.Lstat(f.path); err == nil && st.IsDir() {
			continue
		}
		if render.Foreign(f.path, f.own) {
			found = append(found, f.path)
		}
	}
	sp := s.sp
	if sp == nil { // --output is claimed before the evaluation loads the trial
		sp, _ = spec.Load(s.o.Trial, spec.LoadOpts{})
	}
	return append(found, render.ForeignFiles(out, util.S(util.Get(sp, "task", "prompt_sha256")))...)
}

// refuseOutput writes nothing: the folder is not one for results.
func (s *Session) refuseOutput(err error) int {
	s.mu.Lock()
	s.suppressWrites = true
	s.mu.Unlock()
	return s.refuse(err)
}

func (s *Session) refuse(err error) int {
	code, why := ExitInvalid, "invalid_config"
	var locked *runner.LockedError
	var used *notFreshError
	var foreign *render.ForeignError
	switch {
	case errors.As(err, &locked):
		code, why = ExitLocked, "locked"
	case errors.As(err, &used), errors.As(err, &foreign):
		why = "output_not_fresh"
	}
	return s.finish(Inconclusive, code, reason(why, SevInconclusive, err.Error(), nil))
}

// refuseInputAsArtifact ends the evaluation when --result or --junit names
// the trial file or, once the trial is loaded, its task prompt: a result file
// is written whole, so it must not be a file the trial reads. It is asked
// before anything can be written, and then writes nothing. ok is false when
// it refused.
func (s *Session) refuseInputAsArtifact() (code int, ok bool) {
	sp := s.sp
	if sp == nil { // asked before the evaluation loads the trial: a trial that does not load names no prompt
		sp, _ = spec.Load(s.o.Trial, spec.LoadOpts{})
	}
	inputs := []struct{ what, path string }{{"the trial file", s.o.Trial},
		{"the task prompt", util.S(util.Get(sp, "task", "prompt_path"))}}
	for _, item := range []struct{ name, path string }{{"result", s.paths.result}, {"junit", s.paths.junit}} {
		target, err := os.Stat(item.path)
		if err != nil {
			continue
		}
		for _, input := range inputs {
			if st, err := os.Stat(input.path); err == nil && os.SameFile(st, target) {
				s.mu.Lock()
				s.paths.result, s.paths.junit, s.suppressWrites = "", "", true
				s.mu.Unlock()
				return s.finish(Inconclusive, ExitInvalid, reason("invalid_config", SevInconclusive,
					fmt.Sprintf("the %s artifact path is %s: %s", item.name, input.what, item.path), nil)), false
			}
		}
	}
	return 0, true
}

func (s *Session) checkArtifactPaths() error {
	seen := map[string]string{}
	for _, item := range []struct{ name, path string }{
		{"result", s.paths.result}, {"junit", s.paths.junit},
		{"doctor", filepath.Join(s.paths.out, DoctorFile)},
		{"summary", filepath.Join(s.paths.out, SummaryFile)},
		{"matrix report", filepath.Join(s.paths.out, "index.html")},
		{"matrix report", filepath.Join(s.paths.out, "matrix.md")},
		{"matrix report", filepath.Join(s.paths.out, "matrix.json")},
		{"matrix plan", filepath.Join(s.paths.out, "matrix-plan.json")},
		{"saved task prompt", filepath.Join(s.paths.out, "task-prompt.md")},
	} {
		if item.path == "" {
			continue
		}
		path := filepath.Clean(item.path)
		// Resolve an existing parent so aliases cannot overwrite another artifact.
		if parent, err := filepath.EvalSymlinks(filepath.Dir(path)); err == nil {
			path = filepath.Join(parent, filepath.Base(path))
		}
		if previous, ok := seen[path]; ok {
			return fmt.Errorf("%s and %s artifact paths must differ: %s", previous, item.name, path)
		}
		seen[path] = item.name
	}
	return nil
}
