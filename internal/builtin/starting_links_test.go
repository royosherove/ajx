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
	write("ws-shared/lib/deep/shared.txt")
	write("lib/deep/shared.txt")
	for _, folder := range []string{"ws", "proj"} {
		write(folder + "/packages/lib/out.txt")
		link("packages", folder+"/node_modules")
		link("../far", folder+"/way-out")
		link("packages/lib/out.txt", folder+"/out.txt")
	}
	for _, name := range []string{"one", "two"} { // two links to one folder outside; and one copy
		write("ws/" + name + "/x")
		write("proj/" + name + "/x")
		link("../../ws-shared/lib", "ws/"+name+"/lib")
		link("../../lib", "proj/"+name+"/lib")
	}
	link("deep", "lib/around")
	link("..", "ws-shared/lib/around") // the worker made a circle
	write("ws/moved/x")
	link("../../ws-shared/lib", "ws/moved/lib") // with the folder it was in
	write("ws/own/lib/deep/shared.txt")         // a link that the worker replaced by a folder
	link("packages", "ws/made")
	link("packages/lib/out.txt", "ws/made.txt")
	ctx := &plugin.Ctx{Workspace: root + "/ws", Spec: M{"task": M{"fixture_dir": root + "/proj"}},
		State: M{"shared_links": []any{[]any{"own/lib", "lib"}}}}
	for pattern, count := range map[string]int{"node_modules/lib/out.txt": 1, "node_modules/*/out.txt": 1, "node*/lib/out.txt": 1, "way-out/out.txt": 0,
		"way-out/*": 0, "out.txt": 1, "*.txt": 1, "made/lib/out.txt": 0, "ma*/lib/out.txt": 0, "made.txt": 0, "*/lib/out.txt": 2, "**/lib/out.txt": 1,
		"two/**/shared.txt": 1, "moved/lib/deep/shared.txt": 1, "**/shared.txt": 2, "*/lib/deep/*.txt": 4, "two/lib/deep/*.txt": 1, "two/**/deep/shared.txt": 1, "**/two/**/shared.txt": 1} {
		res, err := FileExistsCheck(M{"path": pattern}, ctx)
		if detail, _ := res["detail"].(string); err != nil || !strings.HasPrefix(detail, strconv.Itoa(count)+" match") {
			t.Errorf("%s: %v %v, want %d", pattern, res["detail"], err, count)
		}
	}
}
