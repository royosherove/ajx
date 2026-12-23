package builtin

import "testing"

// The same rows as in test_input_files.py: who sets another home folder reads other skills.
func TestAPrefixThatSetsAHomeFolderIsKnown(t *testing.T) {
	for _, c := range []struct {
		prefix []string
		sets   bool
	}{
		{[]string{"nice", "-n", "5"}, false},
		{[]string{"sh", "-c", `PATH=$HOME/bin exec "$@"`, "sh"}, false},
		{[]string{"sh", "-c", `exec ${HOME}/bin/x "$@"`, "sh"}, false},
		{[]string{"env", "MY_HOME=/x"}, false},
		{[]string{"env", "KIRO_HOME=/x"}, true},
		{[]string{"env", "-u", "HOME"}, true},
		{[]string{"env", "-uHOME"}, true},
		{[]string{"env", "-SKIRO_HOME=/x"}, true},
		{[]string{"sh", "-c", `: ${HOME:=/x}; exec "$@"`, "sh"}, true},
		{[]string{"sh", "-c", `HOME=/x exec "$@"`, "sh"}, true},
	} {
		if got := (&WrapperPrefix{items: c.prefix}).SetsHome(); got != c.sets {
			t.Errorf("%q: %v", c.prefix, got)
		}
	}
}
