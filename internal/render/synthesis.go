package render

import (
	"context"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/royosherove/ajx/internal/render/pyfmt"
	"github.com/royosherove/ajx/internal/reporter"
	"github.com/royosherove/ajx/internal/spec"
	"github.com/royosherove/ajx/internal/util"
)

// synthesisInputs is one hash over everything the synthesis answer depends on
// that ajx can see: the whole text sent to the reporter (runs, asks, prompt,
// schema) and the reporter's settings. The Python CLI computes the same value.
// shortcut: a default model or an environment variable that changes outside
// the trial file is not seen; `ajx report --new-synthesis` is for that.
func synthesisInputs(sp M, prompt string, schema M) string {
	rep := rec(sp["reporter"])
	auth := util.S(rep["auth"])
	if auth == "" {
		if h, err := spec.HarnessFor(sp, util.S(rep["harness"])); err == nil {
			auth = h.Base().DefaultAuthName()
		}
	}
	settings := M{"harness": rep["harness"], "model": rep["model"], "effort": rep["effort"], "auth": auth,
		"auth_profile": rec(sp["auth"])[auth], "plugin_sha256": nil}
	return util.Sha256Bytes([]byte(reporter.FullPrompt(prompt, schema) + "\x00" + pyfmt.Dumps(settings, pyfmt.DumpOpts{ASCII: true})))
}

// keptClusters reads the synthesis an earlier report saved. It is false when
// there is none, it was made from other inputs, or the file is damaged.
func keptClusters(path, inputs string, schema M, known map[string]bool) ([]M, bool) {
	if st, err := os.Stat(path); err != nil || !st.Mode().IsRegular() {
		return nil, false
	}
	v, err := pyfmt.ReadJSON(path, nil)
	saved, ok := v.(M)
	if err != nil || !ok || util.S(saved["inputs_sha256"]) != inputs {
		return nil, false
	}
	list, ok := saved["clusters"].([]any)
	if !ok {
		return nil, false
	}
	answer := make([]any, len(list))
	for i, c := range list {
		m, ok := c.(M)
		if !ok {
			return nil, false
		}
		m = util.Copy(m)
		delete(m, "id") // ajx adds these two to the reporter's answer
		delete(m, "observed_in")
		answer[i] = m
	}
	data := M{"clusters": answer}
	if !reporter.SchemaValid(data, schema) {
		return nil, false
	}
	clusters, err := numberClusters(data, known)
	return clusters, err == nil
}

// EndLeftCall ends the comparison that a killed report left at work in the output
// folder. holds: the caller has the lock of the report. The runner sets it.
var EndLeftCall = func(output string, holds bool, log func(string)) {}

// LockReport lets one report at a time write the pages and make the synthesis,
// so a second one started meanwhile reads the kept synthesis instead of paying
// for its own. Not to be taken twice. The kernel drops the lock when the process ends. A file
// system that cannot lock gives no lock: the report is still right, and may
// then cost a second call.
func LockReport(ctx context.Context, out string, log func(string)) (func(), error) {
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if st, err := os.Stat(filepath.Join(out, "runs")); err != nil || !st.IsDir() {
		EndLeftCall(out, false, log)
		return func() {}, nil // no runs, no synthesis: leave no file in a folder that may be another tool's
	}
	f, err := os.OpenFile(filepath.Join(out, ".report.lock"), os.O_RDONLY|os.O_CREATE|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0o644)
	if err != nil {
		return func() {}, nil
	}
	for said := false; ; said = true {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err != syscall.EWOULDBLOCK && err != syscall.EINTR {
			EndLeftCall(out, err == nil, log)
			return func() { f.Close() }, nil
		}
		if !said {
			log("another ajx is making this matrix report; waiting for it")
		}
		select {
		case <-ctx.Done():
			f.Close()
			return nil, ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}
