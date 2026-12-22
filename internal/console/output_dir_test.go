package console

import (
	"os"
	"path/filepath"
	"testing"
)

func TestTheFolderOfATrialThatDoesNotLoadStaysInsideAjxReports(t *testing.T) {
	for _, c := range []struct{ product, id, folder string }{
		{"../x", "t", "product/trial"}, {`x\u0000y`, "t", "product/trial"}, {"p", "../../../q", "product/trial"},
		{"p", "/etc", "p/etc"}, {"/a", "B", "a/B"},
	} {
		base := resolvePath(t.TempDir())
		trial := filepath.Join(base, "trial.toml")
		text := "[trial]\nid = \"" + c.id + "\"\nproduct = \"" + c.product + "\"\n"
		if err := os.WriteFile(trial, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		if got, want := outputDir(trial, nil), filepath.Join(base, "ajx-reports", c.folder); got != want {
			t.Errorf("product %s, id %s: got %q, want %q", c.product, c.id, got, want)
		}
	}
}
