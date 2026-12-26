package wizard

import (
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	tea "charm.land/bubbletea/v2"
	"charm.land/huh/v2"
)

// checkField is the key of the field that takes the text of a check. A check
// must run exactly as it was pasted: joined lines are another command.
const checkField = "check"

// tabSign stands for a tab in that field, which would make four spaces of it.
// oddSign stands for what the field cannot hold and would drop: it is refused.
const tabSign, oddSign = "⇥", "␦"

func showTabs(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\t':
			return '⇥'
		case r == '⇥' || r == utf8.RuneError || r != '\n' && unicode.IsControl(r):
			return '␦'
		}
		return r
	}, strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(s))
}

// pasteGap: keys that come faster than this after an Enter or a Tab were
// pasted. A terminal without bracketed paste sends a paste as such keys.
var pasteGap = 100 * time.Millisecond

// checkInput tells an Enter (or Tab) that goes on from one inside a paste: it
// waits pasteGap for a next key, and becomes text when one comes.
type checkInput struct {
	key     tea.KeyPressMsg // the last Enter or Tab
	held    string          // what they are as text, while they wait
	n       int             // counts them
	last    time.Time       // when the last key came
	several bool            // the keys of this burst held a line break or a tab
}

type nothingFollowed int

func (c *checkInput) filter(m tea.Msg) tea.Msg {
	if fmt.Sprintf("%T", m) == "textarea.pasteMsg" { // Ctrl-V
		m = tea.PasteMsg{Content: fmt.Sprint(m)}
	}
	text := func(s string) tea.Msg {
		s, c.held = c.held+s, ""
		return tea.PasteMsg{Content: showTabs(s)}
	}
	switch m := m.(type) {
	case nothingFollowed:
		switch {
		case int(m) != c.n || c.held == "":
			return nil
		case c.several: // the end of a paste: the person looks at it first
			return text("")
		}
		c.held = ""
		return c.key
	case tea.PasteMsg:
		return text(m.Content)
	case tea.KeyPressMsg:
		if time.Since(c.last) > pasteGap {
			c.several = false
		}
		c.last = time.Now()
		switch k := m.String(); {
		case k == "enter" || k == "tab":
			c.several = c.several || c.held != ""
			c.key, c.n = m, c.n+1
			c.held += map[string]string{"enter": "\n", "tab": "\t"}[k]
			n := c.n
			return tea.BatchMsg{func() tea.Msg { time.Sleep(pasteGap); return nothingFollowed(n) }}
		case k == "ctrl+j": // as text: the key itself does nothing after 99 lines
			if strings.HasSuffix(c.held, "\n") && c.key.String() == "enter" {
				return text("") // CR LF
			}
			return text("\n")
		case c.held == "" || k == "ctrl+c":
			return m
		case m.Text != "" || c.several:
			c.several = true
			return text(m.Text)
		}
		c.held = ""
		return c.key // Enter, then a key that is no text: no paste
	}
	return m
}

// inCheck says whether the person is at the field of a check.
func inCheck(f *huh.Form) bool { return f.GetFocusedField().GetKey() == checkField }
