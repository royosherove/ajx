package wizard

import (
	"io"
	"strings"
	"testing"
	"time"

	"charm.land/huh/v2"
)

// A check is taken as it was typed or pasted, in brackets or as plain keys,
// and a single Enter goes on.
func TestCheckFieldTakesAPasteAsItIs(t *testing.T) {
	t.Setenv("TERM", "xterm-256color")
	t.Setenv("ACCESSIBLE", "")
	gap := pasteGap
	t.Cleanup(func() { pasteGap = gap })
	pasteGap = 500 * time.Millisecond // a busy machine reads slowly
	bracket := func(s string) string { return "\x1b[200~" + s + "\x1b[201~" }
	for name, c := range map[string]struct {
		keys []string // each comes at once, a moment after the one before
		want string
	}{
		"one line":            {[]string{"test -s a\r"}, "test -s a"},
		"tab goes on":         {[]string{"test -s a", "\t"}, "test -s a"},
		"brackets":            {[]string{bracket("set -e\r\rgrep '\t' a"), "\r"}, "set -e\n\ngrep '" + tabSign + "' a"},
		"brackets, CR LF":     {[]string{bracket("a \\\r\n b"), "\r"}, "a \\\n b"},
		"plain keys":          {[]string{"set -e\r\r\tgrep '\t' a", "\r"}, "set -e\n\n" + tabSign + "grep '" + tabSign + "' a"},
		"plain keys, CR LF":   {[]string{"a\r\nb", "\r"}, "a\nb"},
		"plain keys, an end":  {[]string{"a\rb\r", "\r"}, "a\nb\n"},
		"plain keys, in bits": {[]string{"a\rb\r", "c", "\r"}, "a\nb\nc"},
		"plain keys, LF":      {[]string{"a &&\t\nb" + strings.Repeat("\n", 120) + "c", "\r"}, "a &&" + tabSign + "\nb" + strings.Repeat("\n", 120) + "c"},
		"no such character":   {[]string{bracket("a\x0b⇥b"), "\r"}, "a" + oddSign + oddSign + "b"},
		"a typed sign":        {[]string{"a⇥", "\r"}, "a" + oddSign},
		"typed new line":      {[]string{"a", "\n", "b", "\r"}, "a\nb"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			in, writer := io.Pipe()
			defer in.Close()
			var got string
			done := make(chan error, 1)
			go func() {
				done <- (IO{In: in, Out: io.Discard}).run(huh.NewForm(huh.NewGroup(huh.NewText().Key(checkField).Value(&got))))
			}()
			for i, keys := range c.keys {
				select {
				case err := <-done:
					t.Fatalf("went on before step %d with %q: %v", i, got, err)
				case <-time.After(3 * 500 * time.Millisecond):
				}
				io.WriteString(writer, keys)
			}
			select {
			case err := <-done:
				if err != nil || got != c.want {
					t.Errorf("got %q, %v; want %q", got, err, c.want)
				}
			case <-time.After(20 * time.Second):
				t.Fatal("Enter did not go on")
			}
		})
	}
}
