package reportui

import "testing"

func TestTheCommandInANoticeIsShownAsCode(t *testing.T) {
	for note, want := range map[string]string{
		"To put it back: `cp 'a b' c`.": "To put it back: <code>cp &#x27;a b&#x27; c</code>.",
		"To put it back: `cp 'a`b' c`.": "To put it back: `cp &#x27;a`b&#x27; c`.",
		"It is in `a`, `b c`. Type `d`": "It is in <code>a</code>, <code>b c</code>. Type <code>d</code>",
		"nothing":                       "nothing",
	} {
		if got := commandShown(note); got != want {
			t.Errorf("%q, not %q", got, want)
		}
	}
}
