package spec

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/royosherove/ajx/internal/util"
)

// loadProduct loads a trial of that product and returns its folder and output_dir.
func loadProduct(t *testing.T, product, more string) (base, output string, err error) {
	t.Helper()
	return loadProductWith(t, product, more, LoadOpts{})
}

func loadProductWith(t *testing.T, product, more string, opts LoadOpts) (base, output string, err error) {
	t.Helper()
	base = Resolve(t.TempDir())
	trial := "[trial]\nid = \"t\"\nproduct = \"" + product + "\"\n" + more + "\n[task]\nprompt_file = \"task.md\"\n" +
		"[[cells]]\nid = \"a\"\nharness = \"claude-code\"\n"
	for name, text := range map[string]string{"trial.toml": trial, "task.md": "Do the task.\n"} {
		if err := os.WriteFile(filepath.Join(base, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	sp, err := Load(filepath.Join(base, "trial.toml"), opts)
	if err != nil {
		return base, "", err
	}
	return base, util.S(util.Get(sp, "trial", "output_dir")), nil
}

func TestAProductThatLeadsOutOfAjxReportsIsRefused(t *testing.T) {
	for _, product := range []string{"..", "../x", "../../x", "/../x", "a/../../x", `x\u0000y`} {
		_, _, err := loadProduct(t, product, "")
		if err == nil || !strings.HasPrefix(err.Error(), "trial.product ") || !strings.Contains(err.Error(), "cannot name the report folder") {
			t.Errorf("%s: got %v", product, err)
		}
		base, output, err := loadProduct(t, product, `output_dir = "out"`)
		if err != nil || output != filepath.Join(base, "out") {
			t.Errorf("%s with output_dir: got %q, %v", product, output, err)
		}
	}
}

func TestASlashInTheProductStaysInsideAjxReports(t *testing.T) {
	for product, folder := range map[string]string{"/abs/x": "abs/x", "//x": "x", "a/b": "a/b", "@s/p": "@s/p", ".": ".",
		"a/../b": "b", "..x": "..x"} {
		base, output, err := loadProduct(t, product, "")
		if want := filepath.Join(base, "ajx-reports", folder, "t"); err != nil || output != want {
			t.Errorf("%s: got %q, %v; want %q", product, output, err, want)
		}
	}
}
