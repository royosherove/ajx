package util

import (
	"fmt"
	"os"
	"regexp"

	"github.com/BurntSushi/toml"
)

const tomlDepth = 300 // about what Python's reader takes, and no real file has it

var tomlTexts = regexp.MustCompile(`"""(?s:\\.|[^\\])*?"{3,5}|'''(?s:.)*?'{3,5}|"(?:\\.|[^"\\\n])*"|'[^'\n]*'|#[^\n]*`)

// DecodeTOML is toml.Decode, for all TOML that ajx reads. The decoder's memory
// grows with the square of the depth, and 150 KB of open brackets took 2 GB: such
// a text is refused before it. A part of a dotted key is a level too.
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
	return toml.Decode(text, into)
}

// DecodeTOMLFile is toml.DecodeFile, with the same limit.
func DecodeTOMLFile(path string, into any) (toml.MetaData, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return toml.MetaData{}, err
	}
	return DecodeTOML(string(data), into)
}
