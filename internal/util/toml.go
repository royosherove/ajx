package util

import (
	"errors"
	"fmt"
	"os"
	"regexp"

	"github.com/BurntSushi/toml"
)

const tomlDepth = 300 // about what Python's reader takes, and no real file has it

var tomlTexts = regexp.MustCompile(`"""(?s:\\.|[^\\])*?"{3,5}|'''(?s:.)*?'{3,5}|"(?:\\.|[^"\\\n])*"|'[^'\n]*'|#[^\n]*`)

// tomlValues are the decoder's messages that repeat what was typed, which can
// be a password without its quotes, and what stands in their place.
var tomlValues = []struct {
	said *regexp.Regexp
	say  string
}{
	{regexp.MustCompile(`(?s)^expected value but found ".*`), "expected a value; a text needs quotes"},
	{regexp.MustCompile(`(?s)^(Invalid (?:integer|float)) ".*": `), "$1: "},
	{regexp.MustCompile(`(?s)^([Ii]nvalid (?:float|datetime|duration)|cannot use sign with non-decimal numbers|not an? [a-z]+ number)(?: value)?: .*`), "$1"},
	{regexp.MustCompile(`(?s)^.* is out of `), "the number is out of "},
	{regexp.MustCompile(`(?s)^(expected [a-z]+ hexadecimal digits after '\\.').*`), "$1"},
}

// DecodeTOML is toml.Decode, for all TOML that ajx reads. The decoder's memory
// grows with the square of the depth, and 150 KB of open brackets took 2 GB: such
// a text is refused before it. A part of a dotted key is a level too. An error
// names the place and never repeats a value.
func DecodeTOML(text string, into any) (toml.MetaData, error) {
	depth, open := 0, []int{0}
	for _, c := range []byte(tomlTexts.ReplaceAllString(text, "s")) {
		switch c {
		case '.':
			depth++
		case '[', '{':
			depth++
			open = append(open, depth)
		case ']', '}':
			open = open[:max(len(open)-1, 1)]
			depth = open[len(open)-1]
		case ',', '\n':
			depth = open[len(open)-1]
		}
		if depth > tomlDepth {
			return toml.MetaData{}, fmt.Errorf("TOML is nested more than the allowed %d levels", tomlDepth)
		}
	}
	md, err := toml.Decode(text, into)
	if pe := (toml.ParseError{}); errors.As(err, &pe) {
		for _, value := range tomlValues {
			if value.said.MatchString(pe.Message) {
				pe.Message = value.said.ReplaceAllString(pe.Message, value.say)
				break
			}
		}
		err = pe
	}
	return md, err
}

// DecodeTOMLFile is toml.DecodeFile, with the same limit.
func DecodeTOMLFile(path string, into any) (toml.MetaData, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return toml.MetaData{}, err
	}
	return DecodeTOML(string(data), into)
}
