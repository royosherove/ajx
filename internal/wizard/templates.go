package wizard

import "strings"

// Template is a starting task shape for `ajx init --template`: a neutral
// task with <...> blanks and a real outcome check. A template never names
// expected problems, workarounds or evaluation words; the worker reads only
// the prompt.
type Template struct {
	Name    string
	Summary string
	// Prompt follows "I want to try <product>." in task-prompt.md.
	// {product} is replaced; a <...> blank is for the person to fill.
	Prompt string
	// Check passes only when the file the task asks for exists and is not
	// empty; CheckBlank above it asks the person to make it stricter.
	Check, CheckName string
}

// CheckBlank marks a template's check in trial.toml as a blank to fill.
const CheckBlank = "# <Make this check stricter: it must pass only when the outcome is real, " +
	"for example grep for text the result must hold.>"

var templates = []Template{
	{
		Name:    "cli-quickstart",
		Summary: "install a command-line tool and get a first result",
		Prompt: "Install {product} the way its own getting-started instructions say. Then use it to\n" +
			"<the first useful thing a new user does with it, in one sentence>, and save what it prints to\n" +
			"result.txt in this folder.",
		Check: "test -s result.txt", CheckName: "result.txt holds the output",
	},
	{
		Name:    "sdk-first-call",
		Summary: "write a short program that makes a first call with an SDK or library",
		Prompt: "Write a short program in <language> that uses {product} to\n" +
			"<the first call a new user makes, in one sentence>. Run it and save what the call returns to\n" +
			"result.txt in this folder.",
		Check: "test -s result.txt", CheckName: "result.txt holds what the call returned",
	},
	{
		Name:    "api-first-request",
		Summary: "make a first successful request to an API",
		Prompt: "Make one successful request to <the endpoint or operation a new user calls first> of {product}\n" +
			"and save the response body to response.json in this folder.",
		Check: "test -s response.json", CheckName: "response.json holds the response body",
	},
}

// Templates lists the task shapes, in the order they are offered.
func Templates() []Template { return append([]Template(nil), templates...) }

// TemplateNames lists the names `--template` accepts.
func TemplateNames() []string {
	names := make([]string, len(templates))
	for i, t := range templates {
		names[i] = t.Name
	}
	return names
}

func findTemplate(name string) (Template, bool) {
	for _, t := range templates {
		if t.Name == name {
			return t, true
		}
	}
	return Template{}, false
}

// placeholderBlock is the scaffold's marker for unfilled task text:
// `ajx validate` warns while one of its lines is in the prompt.
func placeholderBlock() string { return promptTemplate[strings.Index(promptTemplate, "<"):] }

// HasPlaceholder reports a prompt that still holds a line of that marker.
func HasPlaceholder(prompt string) bool {
	marker := map[string]bool{}
	for _, line := range strings.Split(placeholderBlock(), "\n") {
		if line = strings.TrimSpace(line); line != "" {
			marker[line] = true
		}
	}
	for _, line := range strings.Split(prompt, "\n") {
		if marker[strings.TrimSpace(line)] {
			return true
		}
	}
	return false
}
