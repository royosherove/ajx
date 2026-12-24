package runner

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/royosherove/ajx/internal/spec"
	"github.com/royosherove/ajx/internal/util"
)

// The cases are shared with the Python suite (test_waysback.py).
func TestNoSetupAndNoTeardownRunWhenOneWouldWriteInThePersonsFolder(t *testing.T) {
	data, err := os.ReadFile("../../skills/ajx/tests/fixtures/waysback.json")
	if err != nil {
		t.Fatal(err)
	}
	var shared struct {
		Early []struct {
			Files map[string]string
			Run   string
		}
	}
	if err := json.Unmarshal(data, &shared); err != nil {
		t.Fatal(err)
	}
	if len(shared.Early) != 4 {
		t.Fatalf("%d cases", len(shared.Early))
	}
	for _, c := range shared.Early {
		t.Run(c.Run, func(t *testing.T) {
			root := spec.Resolve(t.TempDir())
			proj := root + "/proj"
			c.Files["inst/old"], c.Files["install_manifest.txt"] = "x", "@P@/inst/old\n"
			for name, text := range c.Files {
				path := filepath.Join(proj, name)
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(strings.NewReplacer("@P@", proj, "@ROOT@", root).Replace(text)), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			here := func() map[string]string {
				all := map[string]string{}
				_ = filepath.WalkDir(proj, func(path string, d os.DirEntry, err error) error {
					if err == nil && !d.IsDir() {
						data, _ := os.ReadFile(path)
						all[path] = string(data)
					}
					return nil
				})
				return all
			}
			before := here()
			sp := loadSpec(t, writeTrial(t, root, "fixture_dir = \"proj\"\n[[setup]]\nrun = \"touch "+proj+"/new; "+c.Run+"\"\n"+
				"[[teardown]]\nrun = \"xargs rm < install_manifest.txt\"\n[[verify]]\nname = \"c\"\nrun = \"true\"\n", ""))
			if err := CheckStart(sp, MatrixOpts{}); err == nil || !strings.Contains(err.Error(), "ajx starts no worker with it, and no [[setup]]") {
				t.Errorf("the start: %v", err)
			}
			state, _ := newRun(t, sp, nil).Go(context.Background(), []string{"prepare", "execute", "verify", "teardown"}, false) // what changed since is seen in the copy
			if why := util.S(util.Get(state, "stages", "prepare", "error")); !strings.Contains(why, "no [[setup]] and no worker was started") {
				t.Errorf("prepare: %q", why)
			}
			if util.Truthy(state["setup_started"]) || !reflect.DeepEqual(here(), before) {
				t.Errorf("setup_started %v, the person's folder %v", state["setup_started"], here())
			}
		})
	}
}

// A setup that asks for what ajx took out is told so.
func TestASetupThatFailsInAnEmptiedFolderSaysWhoEmptiedIt(t *testing.T) {
	root := spec.Resolve(t.TempDir())
	if err := os.MkdirAll(root+"/proj/build", 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(root+"/proj/build/CMakeCache.txt", []byte("CMAKE_HOME_DIRECTORY:INTERNAL="+root+"/proj\nCMAKE_CACHEFILE_DIR:INTERNAL="+root+"/proj/build\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	sp := loadSpec(t, writeTrial(t, root, "fixture_dir = \"proj\"\n[[setup]]\nrun = \"rm -r build/CMakeFiles\"\n[[verify]]\nname = \"c\"\nrun = \"true\"\n", ""))
	state, _ := newRun(t, sp, nil).Go(context.Background(), []string{"prepare"}, false)
	if why := util.S(util.Get(state, "stages", "prepare", "error")); !strings.Contains(why, "exit=1; build in the workspace is empty: ") {
		t.Error(why)
	}
}
