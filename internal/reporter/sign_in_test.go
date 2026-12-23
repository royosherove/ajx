package reporter_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/royosherove/ajx/internal/plugin"
	"github.com/royosherove/ajx/internal/reporter"
	"github.com/royosherove/ajx/internal/util"
)

type swapper struct {
	plugin.BaseHarness
	own   string
	live  bool
	calls int
}

func (h *swapper) Report(ctx *plugin.Ctx, _ string, _ util.M) (util.M, error) {
	_, err := os.Stat(filepath.Join(ctx.ConfigDir, "auth.json"))
	info, statErr := os.Stat(ctx.ConfigDir)
	h.live = err == nil && statErr == nil && time.Since(info.ModTime()) < time.Minute
	scratch := ctx.Workspace
	h.calls++
	if err := os.Rename(scratch, fmt.Sprint(scratch, ".old", h.calls)); err != nil {
		return nil, err
	}
	if err := os.Symlink(h.own, scratch); err != nil {
		return nil, err
	}
	return util.M{"proc": util.M{"exit_code": int64(0)}, "text": ""}, nil
}

// copied does with a sign-in what the built-in codex-chatgpt does.
type copied struct{ *plugin.AuthBase }

func (copied) Prepare(ctx *plugin.Ctx) error {
	return os.WriteFile(filepath.Join(ctx.ConfigDir, "auth.json"), []byte("{}"), 0o600)
}

func (copied) Cleanup(ctx *plugin.Ctx) error {
	return os.Remove(filepath.Join(ctx.ConfigDir, "auth.json"))
}

// A reporter that swaps its folder for a link does not make ajx delete the
// person's own sign-in; and a call's copy never looks like an old one.
func TestAReporterThatSwapsItsFolderDoesNotReachTheOriginal(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	original := filepath.Join(root, "own", "config", "auth.json")
	old := filepath.Join(root, "out", "synthesize.reporter", "config", "auth.json") // a killed ajx left it
	for _, name := range []string{original, old} {
		if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chtimes(filepath.Dir(old), time.Unix(1, 0), time.Unix(1, 0)); err != nil {
		t.Fatal(err)
	}
	h := &swapper{BaseHarness: plugin.BaseHarness{CanReport: true}, own: filepath.Join(root, "own")}
	plugin.RegisterHarness("swapper", "test", func() plugin.Harness { return h })
	plugin.RegisterAuth("copied", "test", func(conf util.M) plugin.Auth {
		b := plugin.NewAuthBase(conf)
		b.StagesSignIn = true
		return copied{b}
	})
	sp := util.M{"trial": util.M{}, "reporter": util.M{"harness": "swapper", "auth": "copied"}}
	for call := 1; call <= 2; call++ { // the link of the first call is still there when the second begins
		if _, err := reporter.ReporterCall(context.Background(), sp, filepath.Join(root, "out"), "synthesize", "x", nil); err != nil {
			t.Fatal(err)
		}
		if !h.live {
			t.Errorf("call %d had no live copy, or it looked old", call)
		}
		if _, err := os.Stat(original); err != nil {
			t.Fatalf("call %d: the person's own sign-in was deleted", call)
		}
	}
}
