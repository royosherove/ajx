package ci

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/royosherove/ajx/internal/render"
	"github.com/royosherove/ajx/internal/util"
)

// writeArtifact publishes a complete, synced file. A unique temporary filename
// avoids colliding with another invocation's temporary data. When the output
// folder is unknown (early invalid input), exclusive publication (own is nil)
// preserves any existing standalone result supplied by --result or --junit.
// Otherwise own says what a file ajx wrote looks like, and only such a file is
// replaced: another step can write the same name while the evaluation runs.
func writeArtifact(path string, data []byte, own func([]byte) bool) (err error) {
	defer func() {
		if err != nil {
			err = fmt.Errorf("cannot write %s: %w", path, err)
		}
	}()
	if own != nil && render.Foreign(path, own) {
		return errors.New("ajx did not write what is there now, and will not replace it")
	}
	parent := filepath.Dir(path)
	if err = os.MkdirAll(parent, 0o755); err != nil {
		return err
	}
	f, err := os.CreateTemp(parent, ".ajx-ci-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	if err = f.Chmod(0o644); err != nil {
		return err
	}
	if _, err = f.Write(data); err != nil {
		return err
	}
	if err = f.Sync(); err != nil {
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	if own != nil {
		err = os.Rename(f.Name(), path)
	} else {
		err = os.Link(f.Name(), path)
	}
	if err != nil {
		return err
	}
	dir, err := os.Open(parent)
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

func (s *Session) artifactErrorLocked(err error, code int) {
	s.o.Say("ci: " + err.Error())
	s.result["decision"] = Inconclusive
	// Keep a more specific usage or cancellation exit when reporting it fails.
	switch util.Int(s.result["exit_code"], code) {
	case ExitInvalid, ExitLocked, ExitInterrupted:
	default:
		s.result["exit_code"] = code
	}
	s.result["reasons"] = append(util.List(s.result["reasons"]),
		reason("artifact_write_error", SevInconclusive, err.Error(), nil))
	s.result["finished_at"] = util.Now()
}

// writeSummaryLocked renders the result that was just published as Markdown
// in the output folder this session holds. The summary is a view of the
// result, never part of the decision: failing to write it is said, not fatal.
func (s *Session) writeSummaryLocked() {
	if s.paths.out == "" || s.lock == nil {
		return
	}
	path := filepath.Join(s.paths.out, SummaryFile)
	s.summary = SummaryMarkdown(s.result)
	if err := writeArtifact(path, []byte(s.summary), ownSummary); err != nil {
		// An older summary must not stay behind and contradict the result.
		if !render.Foreign(path, ownSummary) {
			os.Remove(path)
		}
		s.written.summary = ""
		s.o.Say("ci: summary not written: " + err.Error())
		return
	}
	s.written.summary = path
}

// writeLocked writes JUnit first and JSON last. The JSON decision is the commit
// record: it cannot say passed after a known JUnit write failure. A JSON write
// failure also updates any writable JUnit file to report the infrastructure
// error. The caller holds s.mu.
func (s *Session) writeLocked(failureCode int) error {
	if s.suppressWrites {
		return nil
	}
	var errs []error
	art := util.MapOr(s.result["artifacts"])
	s.result["artifacts"] = art
	junitWritten := false
	junitOwn, resultOwn := ownJUnit, ownResult
	if s.lock == nil && s.written.junit == "" {
		junitOwn = nil
	}
	if s.lock == nil && s.written.result == "" {
		resultOwn = nil
	}
	if s.paths.junit != "" {
		err := writeArtifact(s.paths.junit, []byte(JUnit(s.result)), junitOwn)
		if err != nil {
			s.written.junit = ""
			art["junit"] = nil
			s.artifactErrorLocked(err, failureCode)
			errs = append(errs, err)
		} else {
			junitWritten = true
			s.written.junit = s.paths.junit
			art["junit"] = s.paths.junit
		}
	}
	if s.paths.result != "" {
		art["result"] = s.paths.result
		// Standard encoding rejects non-finite values instead of emitting NaN.
		data, err := json.MarshalIndent(s.result, "", "  ")
		if err == nil {
			err = writeArtifact(s.paths.result, append(data, '\n'), resultOwn)
		}
		if err != nil {
			s.written.result = ""
			art["result"] = nil
			s.artifactErrorLocked(err, failureCode)
			errs = append(errs, err)
			if junitWritten {
				if e := writeArtifact(s.paths.junit, []byte(JUnit(s.result)), ownJUnit); e != nil {
					s.written.junit = ""
					art["junit"] = nil
					errs = append(errs, e)
					s.artifactErrorLocked(e, failureCode)
				}
			}
		} else {
			s.written.result = s.paths.result
		}
		// Also after a failed result write: the summary must say what the session now holds.
		s.writeSummaryLocked()
	}
	return errors.Join(errs...)
}
