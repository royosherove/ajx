package compare

import (
	"strings"
	"testing"
)

// What is not kept of a version is never a difference, and never the same.
func TestHarnessVersionsOfSeveralAttempts(t *testing.T) {
	const whole, held, none = "2.1.400 (Claude Code)", "2.1.400 (the rest is not kept)", "not kept: this attempt was given a value of OPENAI_API_KEY that ajx does not find here"
	for _, c := range []struct {
		name          string
		before, after []string
		want          string // the list that has the harness version
	}{
		{"whole", []string{whole}, []string{whole, whole}, "equal"},
		{"another whole one", []string{whole}, []string{"2.1.400 (another)"}, "differ"},
		{"a key was renewed", []string{whole, held}, []string{whole}, "unchecked"},
		{"in the later folder", []string{whole}, []string{held}, "unchecked"},
		{"the name before the number", []string{"codex-cli 0.130.0"}, []string{"0.130.0 (the rest is not kept)"}, "unchecked"},
		{"two builds can read alike", []string{held}, []string{held}, "unchecked"},
		{"another number", []string{held}, []string{"2.1.401 (the rest is not kept)"}, "differ"},
		{"another number, one whole", []string{"2.1.401 (Claude Code)"}, []string{held}, "differ"},
		{"one attempt differs for sure", []string{whole, held}, []string{"2.1.401 (Claude Code)", held}, "differ"},
		{"two builds with one number, each whole once", []string{"2.1.400-beta.1", held}, []string{"2.1.400-beta.7", held}, "differ"},
		{"one of two builds in both", []string{whole, "2.1.401 (Claude Code)"}, []string{whole, "2.1.401 (the rest is not kept)"}, "unchecked"},
		{"no number in the whole one", []string{"v2.1.400"}, []string{held}, "differ"},
		{"nothing kept", []string{none}, []string{"v2.1.400"}, "unchecked"},
		{"nothing kept of both", []string{none}, []string{none}, "unchecked"},
		{"nothing kept beside a number", []string{none}, []string{held}, "unchecked"},
		{"a hidden part", []string{"2.1.400 for <redacted>"}, []string{"2.1.400 for <redacted>"}, "unchecked"},
		{"a hidden part after another number", []string{"2.1.400 for <redacted>"}, []string{"2.1.401 (the rest is not kept)"}, "differ"},
		{"a hidden part that can be the number", []string{"agent 2.1<redacted>"}, []string{held}, "unchecked"},
		{"a hidden part beside another build", []string{"<redacted> build 7"}, []string{"<redacted> build 8"}, "differ"},
		{"hidden in one alone", []string{"for me-too build 7"}, []string{"for <redacted> build 7"}, "unchecked"},
		{"hidden in one alone, another build", []string{"for me-too build 7"}, []string{"for <redacted> build 8"}, "differ"},
		{"two agents, each whole on another side", []string{"c|" + whole, "x|0.130.0 (the rest is not kept)"}, []string{"c|" + held, "x|codex-cli 0.130.0"}, "unchecked"},
		{"one of two agents changed", []string{"c|" + whole, "k|" + none}, []string{"c|2.1.401 (Claude Code)", "k|" + none}, "differ"},
		{"one of two agents changed, in part", []string{"c|" + held, "k|0.1"}, []string{"c|2.1.401 (the rest is not kept)", "k|0.1"}, "differ"},
		{"one image", []string{whole + "@a"}, []string{held + "@a"}, "equal"},
		{"one image, another number", []string{whole + "@a"}, []string{"2.1.401 (the rest is not kept)@a"}, "differ"},
		{"one image, two agents", []string{"c|" + whole + "@a"}, []string{"x|" + none + "@a"}, "unchecked"},
		{"one image, and attempts that recorded none", []string{whole + "@a", ""}, []string{held + "@a", ""}, "unchecked"},
		{"two images", []string{whole + "@a"}, []string{held + "@b"}, "unchecked"},
		{"one image, and an attempt outside of it", []string{whole + "@a", whole}, []string{whole + "@a", held}, "unchecked"},
		{"not recorded", []string{""}, []string{held}, "differ"},
	} {
		runs := func(versions []string) (out []Run) {
			for _, v := range versions { // "agent|version@image": the agent and the image can be left out
				r := Run{Image: notSet}
				if agent, rest, ok := strings.Cut(v, "|"); ok {
					r.Harness, v = "s:"+agent, rest
				}
				if version, image, ok := strings.Cut(v, "@"); ok {
					r.Image, v = "s:"+full(image), version
				}
				r.HarnessVersion = condition(v)
				out = append(out, r)
			}
			return out
		}
		for range 2 {
			differ, unchecked, equal := Conditions(runs(c.before), runs(c.after))
			got := ""
			for _, d := range differ {
				if d.What == HarnessVersion {
					got += "differ"
				}
			}
			for list, names := range map[string][]string{"unchecked": unchecked, "equal": equal} {
				for _, name := range names {
					if name == HarnessVersion {
						got += list
					}
				}
			}
			if got != c.want {
				t.Errorf("%s: %q -> %q is %q, want %q", c.name, c.before, c.after, got, c.want)
			}
			c.before, c.after = c.after, c.before
		}
	}
}
