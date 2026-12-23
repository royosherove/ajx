package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/royosherove/ajx/internal/util"
)

// `ajx ci` pays no agent after a sign-in that was asked and failed. A [[setup]]
// is no excuse, unless the trial says that it signs in; then the run goes on.
func TestCIStartsNothingAfterAFailedSignIn(t *testing.T) {
	const check = "\n[[verify]]\nrun = \"test -e out.csv\"\n"
	const setup = "\n[[setup]]\nrun = \"touch '@BASE@/signed-in'\"\n"
	const cell = "id = \"fake\"\nharness = \"fake\"\n"
	const who = `["/bin/sh", "-c", "test -e '@BASE@/signed-in' && echo me"]`
	for _, c := range []struct {
		name, tables, signs string
		edit                [2]string
	}{
		{"task account", setup, "task", [2]string{"fixture_dir = \"fixture\"\n", "fixture_dir = \"fixture\"\nidentity_cmd = " + who + "\n"}},
		{"worker", setup + "\n[auth.mine]\ntype = \"env\"\nidentity_cmd = " + who + "\n", "mine", [2]string{cell, cell + "auth = \"mine\"\n"}},
		{"reporter", setup + "\n[auth.mine]\ntype = \"env\"\nidentity_cmd = " + who + "\n", "mine",
			[2]string{"harness = \"console-demo\"\n", "harness = \"console-demo\"\nauth = \"mine\"\n"}},
	} {
		for _, says := range []bool{false, true} {
			t.Run(c.name+map[bool]string{false: " with a plain setup", true: " with a setup that signs in"}[says], func(t *testing.T) {
				offline(t)
				trial, worker, _ := ciMarkerTrial(t, check+c.tables)
				rewrite(t, trial, func(text string) string {
					if !strings.Contains(text, c.edit[0]) {
						t.Fatalf("no %q in\n%s", c.edit[0], text)
					}
					text = strings.Replace(text, c.edit[0], c.edit[1], 1)
					if says {
						text = strings.Replace(text, "[[setup]]\n", "[[setup]]\nsigns_in = \""+c.signs+"\"\n", 1)
					}
					return strings.ReplaceAll(text, "@BASE@", filepath.Dir(worker))
				})
				out := filepath.Join(t.TempDir(), "ci")
				code, text, errText := run(t, "ci", trial, "--output", out, "--no-synthesis")
				_, notStarted := os.Stat(worker)
				if says {
					if code != 0 || notStarted != nil || !strings.Contains(text, "ci: decision passed") {
						t.Fatalf("the setup signs in: %d %v\n%s\n%s", code, notStarted, text, errText)
					}
					return
				}
				reasons := util.Maps(util.ReadMap(filepath.Join(out, "ci-result.json"))["reasons"])
				if code != 4 || notStarted == nil || len(reasons) != 1 || reasons[0]["code"] != "not_ready" ||
					!strings.Contains(util.S(reasons[0]["message"]), "write `signs_in = \""+c.signs+"\"` in it") {
					t.Fatalf("%d, worker started: %v, %v\n%s\n%s", code, notStarted == nil, reasons, text, errText)
				}
				if _, err := os.Stat(filepath.Join(out, "runs")); err == nil {
					t.Fatalf("an attempt was made\n%s", text)
				}
			})
		}
	}
}

// Naming the sign-in later changes nothing an attempt did: the folder goes on.
// And with --cells, a sign-in that only another cell needs stops nothing.
func TestCIGoesOnAfterSignsInIsWrittenAndAsksOnlyForItsCells(t *testing.T) {
	offline(t)
	trial, worker, _ := ciMarkerTrial(t, "\n[[verify]]\nrun = \"test -e out.csv\"\n\n[[setup]]\nrun = \"true\"\n[auth.mine]\ntype = \"env\"\nidentity_cmd = [\"false\"]\n")
	rewrite(t, trial, func(text string) string {
		return text + "\n[[cells]]\nid = \"other\"\nharness = \"fake\"\nauth = \"mine\"\n"
	})
	out := filepath.Join(t.TempDir(), "ci")
	code, text, errText := run(t, "ci", trial, "--output", out, "--no-synthesis", "--cells", "fake")
	if _, err := os.Stat(worker); code != 0 || err != nil {
		t.Fatalf("the chosen cell needs no sign-in: %d %v\n%s\n%s", code, err, text, errText)
	}
	rewrite(t, trial, func(text string) string {
		return strings.Replace(text, "[[setup]]\n", "[[setup]]\nsigns_in = \"mine\"\n", 1)
	})
	code, text, errText = run(t, "ci", trial, "--output", out, "--no-synthesis", "--allow-reuse")
	if code != 0 || !strings.Contains(text, "2 run(s) planned, 2 passed") {
		t.Fatalf("%d\n%s\n%s", code, text, errText)
	}
}
