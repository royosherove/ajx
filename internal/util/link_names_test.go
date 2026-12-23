package util

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestLinkNames(t *testing.T) {
	tmp, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	at := func(parts ...string) string { return filepath.Join(append([]string{tmp}, parts...)...) }
	for _, dir := range []string{at("a", "b"), at("real")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for name, target := range map[string]string{"one": "two", "two": at("real"), "deep": "a/b", "loop": "loop"} {
		if err := os.Symlink(target, at(name)); err != nil {
			t.Fatal(err)
		}
	}
	for path, want := range map[string][]string{
		at("real", "new"):     {at("real", "new")},
		at("one", "new"):      {at("one", "new"), at("two", "new"), at("real", "new")},
		tmp + "/deep/../new/": {at("a", "new")}, // the parent of the folder that the link leads to
		at("loop", "new"):     {at("loop", "new")},
	} {
		if got := LinkNames(path); !slices.Equal(got, want) {
			t.Errorf("%s: %v, want %v", path, got, want)
		}
	}
}
