package spec

import (
	"os"
	"path/filepath"
	"testing"
)

// A folder that nobody may write in, as a package manager leaves it, does not stop the copy.
func TestADependencyListInAReadOnlyFolderIsSettled(t *testing.T) {
	root := Resolve(t.TempDir())
	for _, tree := range []string{"proj", "ws"} {
		if err := os.MkdirAll(filepath.Join(root, tree, "ro"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, tree, "ro/m.d"), []byte("m.o: "+root+"/proj/a.h\n"), 0o444); err != nil {
			t.Fatal(err)
		}
	}
	ro := filepath.Join(root, "ws/ro")
	if err := os.Chmod(ro, 0o555); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(ro, 0o755)
	if _, err := OwnCopy(M{"task": M{"fixture_dir": root + "/proj"}}, root+"/ws", true); err != nil {
		t.Fatal(err)
	}
	st, _ := os.Stat(ro + "/m.d")
	if text, _ := os.ReadFile(ro + "/m.d"); string(text) != "m.o: "+root+"/ws/a.h\n" || st.Mode().Perm() != 0o444 {
		t.Errorf("%s %v", text, st.Mode())
	}
}

// The temporary folder in the project gets a place in a workspace that is there. One that is not is not made: that is
// the work of prepare, which also closes it to other users.
func TestATemporaryFolderIsMadeInAWorkspaceThatIsThere(t *testing.T) {
	root := Resolve(t.TempDir())
	if err := os.MkdirAll(root+"/proj/tmp", 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMPDIR", root+"/proj/tmp")
	for _, there := range []bool{false, true} {
		if there {
			if err := os.Mkdir(root+"/ws", 0o700); err != nil {
				t.Fatal(err)
			}
		}
		env := map[string]string{}
		OwnEnv(M{"task": M{"fixture_dir": root + "/proj"}}, root+"/ws", env, true, nil)
		if env["TMPDIR"] != root+"/ws/tmp" || isDir(root+"/ws/tmp") != there || isDir(root+"/ws") != there {
			t.Errorf("workspace there %v: TMPDIR %q, made %v", there, env["TMPDIR"], isDir(root+"/ws/tmp"))
		}
	}
}
