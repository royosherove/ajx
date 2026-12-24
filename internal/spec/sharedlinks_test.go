package spec

import (
	"os"
	"os/exec"
	"reflect"
	"testing"
)

// What a command wrote down while the attempt ran is found when checks are asked
// again after the archive. The Python suite has the same (test_own_workspace.py).
func TestCommandsFindTheOldPlaceOnceEachLinkHasItsCopy(t *testing.T) {
	root := Resolve(t.TempDir())
	cmd := exec.Command("sh", "-c", "mkdir -p ws/a ws/b ws-shared/lib/in saved && echo 1 > ws-shared/lib/in/f && ln -s ../../ws-shared/lib ws/a/l && "+
		"ln -s ../../ws-shared/lib/in ws/b/in && echo 2 > ws-shared/beside")
	cmd.Dir = root
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatal(err, string(out))
	}
	ws, shared, moved := root+"/ws", root+"/ws-shared", root+"/saved/ws"
	names := func() (names []string) {
		entries, _ := os.ReadDir(shared)
		for _, e := range entries {
			names = append(names, e.Name())
		}
		return names
	}
	places, err := SharedPlaces(ws)
	if err != nil || !reflect.DeepEqual(places, []SharedPlace{{"a/l", "lib"}, {"b/in", "lib/in"}}) {
		t.Fatal(places, err)
	}
	if left, beside, err := OwnPlaces(ws, places); left != nil || beside != shared+"/beside" || err != nil {
		t.Fatal(left, beside, err)
	}
	if err := os.Rename(ws, moved); err != nil {
		t.Fatal(err)
	}
	if err := LeadBack(ws, moved, places); err != nil {
		t.Fatal(err)
	}
	if text, err := os.ReadFile(shared + "/lib/in/f"); string(text) != "1\n" {
		t.Error(string(text), err)
	}
	DropBack(ws, moved)
	if got := names(); !reflect.DeepEqual(got, []string{"beside"}) {
		t.Error(got)
	}
	if text, err := os.ReadFile(moved + "/b/in/f"); string(text) != "1\n" {
		t.Error(string(text), err)
	}
}
