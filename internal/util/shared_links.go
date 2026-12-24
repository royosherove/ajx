package util

// SharedLinks is the folder beside a workspace that holds what several links of
// the starting files lead to outside them (spec/sharedlinks.go).
func SharedLinks(workspace string) string { return workspace + "-shared" }
