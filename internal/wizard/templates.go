package wizard

import "strings"

// Template is a starting task shape for `ajx init --template`: neutral task
// sentences and a real outcome check. A template never names expected
// problems, workarounds or evaluation words; the worker reads only the prompt.
// The sentences hold no blank of their own: the scaffold's placeholder block
// under them is the one blank, and `ajx validate` warns while it is there.
type Template struct {
	Name    string
	Summary string
	// Prompt follows "I want to try <product>." in task-prompt.md; {product} is replaced.
	Prompt string
	// Check passes only when the file the task asks for exists and is not
	// empty. CheckScope records what that does not prove, and CheckBlank
	// above the check asks the person to make it stricter.
	Check, CheckName, CheckScope string
}

// CheckBlank marks a template's check in trial.toml as a blank to fill.
const CheckBlank = "# <Make this check stricter: it must pass only when the outcome is real, " +
	"for example grep for text the result must hold.>"

func notEmpty(file string) string {
	return "proves " + file + " exists and is not empty; does not prove its content is right"
}

var templates = []Template{
	{
		Name:    "cli-quickstart",
		Summary: "install a command-line tool and get a first result",
		Prompt: "Install {product} and use it for the first thing a new user would do with it. Save what it prints to\n" +
			"result.txt in this folder.",
		Check: "test -s result.txt", CheckName: "result.txt holds the output", CheckScope: notEmpty("result.txt"),
	},
	{
		Name:    "sdk-first-call",
		Summary: "write a short program that makes a first call with an SDK or library",
		Prompt: "Write a short program that uses {product} to make the first call a new user would make. Run it and\n" +
			"save what the call returns to result.txt in this folder.",
		Check: "test -s result.txt", CheckName: "result.txt holds what the call returned", CheckScope: notEmpty("result.txt"),
	},
	{
		Name:    "api-first-request",
		Summary: "make a first request to an API",
		Prompt: "Make a first request to {product}, the way a new user would, and save the response body to\n" +
			"response.json in this folder.",
		Check: "test -s response.json", CheckName: "response.json holds the response body", CheckScope: notEmpty("response.json"),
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
