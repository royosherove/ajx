package spec

import "testing"

// The rule both CLIs share: these commands exit 0 whatever the worker did.
// The Python suite checks the same table (test_check_never_fails_rule).
func TestNeverFails(t *testing.T) {
	for cmd, want := range map[string]bool{
		"true": true, ":": true, "exit 0": true, "exit": true, "/bin/true": true, "/usr/bin/true": true,
		"  true  ": true, "\ttrue\t": true, " : ": true, "  exit   0 ": true, " /bin/true ": true,
		"true anything": true, ": a comment": true, `echo "hello"`: true, "echo done": true, "printf ok": true,
		// real checks, among them the ones the init templates write
		"test -s result.txt": false, "test -s response.json": false, "test -s out.csv": false, "jq . out.json": false,
		"exit 1": false, "exit 0 1": false, "exit $?": false, "false": false, "truex": false, "/bin/false": false,
		"./true": false, "bin/true": false, "true && test -f out": false, "true; test -f out": false,
		"true\ntest -f out": false, "echo ok | grep ok": false, "echo ok > out.txt": false, "echo $(cat out)": false,
		"echo `cat out`": false, "printf": false, "printf %d x": false, `printf '\x'`: false, `echo "open`: false,
		"echo it's": false, "": false, "   ": false, "cmp -s out.csv expected.csv": false, "grep -q true out.txt": false,
		"! true": false, "X=1 true": false, "(true)": false, "{ true; }": false,
	} {
		if got := NeverFails(cmd); got != want {
			t.Errorf("NeverFails(%q) = %v, want %v", cmd, got, want)
		}
	}
}
