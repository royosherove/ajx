package spec

import (
	"os"
	"regexp"
	"slices"
	"testing"
)

// TestEveryReaderOfOwnFilesIsKnown: copies of a person's own files belong to the folder that they came from, and another one can stand at its path. readKept
// asks for all who read the copies of an attempt. The copies of a whole project (`marks`) are read in few places, and each asks inAnother or in_another itself.
// A new one has to ask too: then add it here.
func TestEveryReaderOfOwnFilesIsKnown(t *testing.T) {
	for folder, want := range map[string][]string{
		".":                        {"begin", "Orphans", "WayBack"},
		"../../skills/ajx/lib/ajx": {"_begin", "orphans", "way_back"},
		"../runner":                nil,
		"../console":               nil,
	} {
		files, _ := os.ReadDir(folder)
		var found []string
		for _, file := range files {
			if !regexp.MustCompile(`\.(go|py)$`).MatchString(file.Name()) || regexp.MustCompile(`_test\.go$`).MatchString(file.Name()) {
				continue
			}
			data, err := os.ReadFile(folder + "/" + file.Name())
			if err != nil {
				t.Fatal(err)
			}
			starts := regexp.MustCompile(`(?m)^ *(?:func (?:\([^)]*\) )?|def )(\w+)`).FindAllSubmatchIndex(data, -1)
			for _, at := range regexp.MustCompile(`[rR]ead_?[rR]ecords\([^\n]*/marks`).FindAllIndex(data, -1) {
				in := ""
				for _, start := range starts {
					if start[0] < at[0] {
						in = string(data[start[2]:start[3]])
					}
				}
				found = append(found, in)
			}
		}
		if slices.Sort(found); !slices.Equal(found, slices.Sorted(slices.Values(want))) {
			t.Errorf("%s: %q read the copies of a project, known are %q", folder, found, want)
		}
	}
}
