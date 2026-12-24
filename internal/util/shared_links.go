package util

import "strings"

// SharedLinks is the folder beside a workspace that holds what several links of
// the starting files lead to outside them (spec/sharedlinks.go).
func SharedLinks(workspace string) string { return workspace + "-shared" }

// SharedAs is what name, a path in the workspace, was in SharedLinks while the
// attempt ran, "" for nothing. places: shared_links in state.json.
func SharedAs(places any, name string) string {
	for _, one := range List(places) {
		if pair := Strings(one); len(pair) == 2 {
			if rest, below := strings.CutPrefix(name+"/", pair[0]+"/"); below {
				return strings.TrimSuffix(pair[1]+"/"+rest, "/")
			}
		}
	}
	return ""
}
