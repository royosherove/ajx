package wizard

import "strings"

// Template is a starting task shape for `ajx init --template`: neutral task
// sentences and a real outcome check. A template never names expected
// problems, workarounds or evaluation words; the worker reads only the prompt.
// The sentences hold no blank of their own: the scaffold's placeholder block
// under them is the one blank, and `ajx validate` warns while it is there.
type Template struct {
	Name string
	// Prompt follows "I want to try <product>." in task-prompt.md; {product} is replaced.
	Prompt string
	// Check passes only when the file the task asks for exists and is not
	// empty; CheckName says exactly that. CheckBlank inside the check's
	// table asks the person to make it stricter.
	Check, CheckName string
}

// CheckBlank marks a template's check in trial.toml as a blank to fill.
const CheckBlank = "# <Make this check stricter: it must pass only when the outcome is real, " +
	"for example grep for text the result must hold.>"

var templates = []Template{
	{
		Name:   "cli-quickstart",
		Prompt: "Install {product} and get a first result from it. Save what it prints to result.txt in this folder.",
		Check:  "test -s result.txt", CheckName: "result.txt exists and is not empty",
	},
	{
		Name: "sdk-first-call",
		Prompt: "Write a short program that makes a first call with {product}. Run it and save what the call returns to\n" +
			"result.txt in this folder.",
		Check: "test -s result.txt", CheckName: "result.txt exists and is not empty",
	},
	{
		Name:   "api-first-request",
		Prompt: "Make a first request to {product} and save the response body to response.json in this folder.",
		Check:  "test -s response.json", CheckName: "response.json exists and is not empty",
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

// promptSpace is what may surround a prompt line; `ajx validate` trims the same characters.
const promptSpace = " \t\r\n\f\v"

// HasPlaceholder reports a prompt that still holds a line of that marker.
func HasPlaceholder(prompt string) bool {
	marker := map[string]bool{}
	for _, line := range strings.Split(placeholderBlock(), "\n") {
		if line = strings.Trim(line, promptSpace); line != "" {
			marker[line] = true
		}
	}
	for _, line := range strings.Split(prompt, "\n") {
		if marker[strings.Trim(line, promptSpace)] {
			return true
		}
	}
	return false
}
