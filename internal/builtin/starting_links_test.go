package builtin

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/royosherove/ajx/internal/plugin"
)

// A link of the starting files counts as what it leads to in the workspace;
// one that the worker made does not. The Python suite has the same table (test_waysback.py).
func TestAFileCheckFollowsTheLinksOfTheStartingFiles(t *testing.T) {
	root := t.TempDir()
	write := func(name string) {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("text"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	link := func(target, name string) {
		if err := os.Symlink(target, filepath.Join(root, name)); err != nil {
			t.Fatal(err)
		}
	}
	write("far/out.txt")
	for _, folder := range []string{"ws", "proj"} {
		write(folder + "/packages/lib/out.txt")
		link("packages", folder+"/node_modules")
		link("../far", folder+"/way-out")
		link("packages/lib/out.txt", folder+"/out.txt")
	}
	link("packages", "ws/made")
	link("packages/lib/out.txt", "ws/made.txt")
	ctx := &plugin.Ctx{Workspace: root + "/ws", Spec: M{"task": M{"fixture_dir": root + "/proj"}}}
	for pattern, count := range map[string]int{"node_modules/lib/out.txt": 1, "node_modules/*/out.txt": 1, "node*/lib/out.txt": 1, "way-out/out.txt": 0,
		"way-out/*": 0, "out.txt": 1, "*.txt": 1, "made/lib/out.txt": 0, "ma*/lib/out.txt": 0, "made.txt": 0, "*/lib/out.txt": 2, "**/lib/out.txt": 1} {
		res, err := FileExistsCheck(M{"path": pattern}, ctx)
		if detail, _ := res["detail"].(string); err != nil || !strings.HasPrefix(detail, strconv.Itoa(count)+" match") {
			t.Errorf("%s: %v %v, want %d", pattern, res["detail"], err, count)
		}
	}
}
