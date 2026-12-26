package util

import (
	"os"
	"strings"
)

// AsksEnv is set by a console for the checks that it runs: they name on standard error each line made with AsksFirst.
const AsksEnv, asksMark = "AJX_ASKS", "AJX-ASKS "

var tellsAsks = func() bool { // no command that ajx starts gets the variable
	defer os.Unsetenv(AsksEnv)
	return os.Getenv(AsksEnv) != ""
}()

// AsksFirst marks a line that says that an attempt can overwrite, delete, empty, change or stop something of the
// person's: a console starts nothing before the person accepts it. The line itself stays as it is. A line about doubt
// or quality gets no mark. Each line that validate and doctor print is of one kind or the other:
// skills/ajx/tests/fixtures/asks_first.json.
func AsksFirst(line string) string {
	if tellsAsks && line != "" {
		_, _ = os.Stderr.WriteString(asksMark + oneLine(line) + "\n")
	}
	return line
}

// oneLine: a name in it can hold a line end. The console then finds no such line in the output, and shows this one.
func oneLine(s string) string {
	return strings.TrimSpace(strings.NewReplacer("\r", " ", "\n", " ").Replace(s))
}

// TakeAsks parts what a check wrote to standard error from the lines that it marked.
func TakeAsks(stderr string) (rest string, asks []string) {
	var b strings.Builder
	for _, line := range strings.SplitAfter(stderr, "\n") {
		if marked, ok := strings.CutPrefix(line, asksMark); ok {
			asks = append(asks, strings.TrimSpace(marked))
		} else {
			b.WriteString(line)
		}
	}
	return b.String(), Uniq(asks)
}
