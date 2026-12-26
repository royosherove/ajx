package parity

import (
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestParityChangedSettings: what the worker may do, its sign-in, the trial's
// name or the product changes after the attempts were made. Neither CLI gives
// the old verdict as today's, and both say it with the same words.
func TestParityChangedSettings(t *testing.T) {
	for _, first := range []string{"py", "go"} {
		version := filepath.Join(t.TempDir(), "version")
		put := func(path, text string) {
			t.Helper()
			if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		put(version, "tool 1.0\n")
		base, trial, original, dirs := rerunFolder(t, first,
			"[trial]\n", "[adapters.sh1]\nversion = [\"true\"]\nexecute = [\"/bin/sh\", \"-c\", \"echo one > f\"]\n"+
				"[auth.gw]\ntype = \"env\"\nargs = [\"--provider=one\"]\nenv = { PIN = \"hunter2\" }\n"+
				"[auth.rep]\ntype = \"env\"\nenv = { WHO = \"rep-one\" }\n[auth.other]\ntype = \"env\"\nargs = [\"--unused\"]\n"+
				"[trial]\nproduct_version_cmd = \"cat "+version+"\"\n",
			"id = \"demo\"\nharness = \"console-demo\"", "id = \"demo\"\nharness = \"sh1\"\nauth = \"gw\"\nnote = \"a\"",
			"[reporter]\n", "[reporter]\nauth = \"rep\"\n")
		out := filepath.Join(filepath.Dir(trial), "out")
		before := evidence(t, out)
		for _, secret := range []string{"hunter2", "--provider=one", "rep-one"} {
			if data, _ := os.ReadFile(filepath.Join(out, "input-files.json")); strings.Contains(string(data), secret) {
				t.Errorf("%s: input-files.json holds %s", first, secret)
			}
		}
		refused := func(what, name string, status bool, args ...string) {
			t.Helper()
			py, gov := runCLI(t, "py", base, args...), runCLI(t, "go", base, args...)
			same(t, first+" then "+what, py, gov, dirs)
			if gov.code != 2 || !strings.Contains(gov.stderr, name) || strings.Contains(gov.stderr, "hunter") {
				t.Errorf("%s then %s: %d\n%s\n%s", first, what, gov.code, gov.stdout, gov.stderr)
			}
			if after := evidence(t, out); after != before {
				diff(t, first+" then "+what+": the refused runs changed the folder", before, after)
			}
			py, gov = runCLI(t, "py", base, "status", trial), runCLI(t, "go", base, "status", trial)
			same(t, first+" status after "+what, py, gov, dirs)
			if strings.HasPrefix(name, "trial id") || strings.HasPrefix(name, "trial product:") {
				if gov.code != 2 || !strings.Contains(gov.stderr, "(id 't', product 'orders-cli')") {
					t.Errorf("%s: status after %s: %d\n%s", first, what, gov.code, gov.stderr)
				}
				return
			}
			if status != strings.Contains(gov.stdout, "CHANGED SINCE THESE RUNS: "+name) || !strings.Contains(gov.stdout, "Product version when these attempts ran: tool 1.0.") {
				t.Errorf("%s: status after %s:\n%s", first, what, gov.stdout)
			}
		}
		for _, c := range [][3]string{
			{"the cell key note of demo (changed)", "note = \"a\"", "note = \"b\""},
			{"the cell key note of demo (changed)", "note = \"a\"", ""},
			{"[auth.gw] args of demo (changed)", "--provider=one", "--provider=two"},
			{"[auth.gw] env of demo (changed)", "hunter2", "hunter3"},
			{"[auth.gw] unset of demo (changed)", "[auth.gw]\n", "[auth.gw]\nunset = [\"X\"]\n"},
			{"[auth.gw] type of demo (changed)", "[auth.gw]\ntype = \"env\"", "[auth.gw]\ntype = \"inherit\""},
			{"trial id: 't' -> 't2'", "id = \"t\"", "id = \"t2\""},
			{"trial product: 'orders-cli' -> 'orders 2'", "product = \"orders-cli\"", "product = \"orders 2\""},
			{"product_version_cmd of demo (changed)", "product_version_cmd = \"cat ", "product_version_cmd = \"cat  "},
		} {
			if !strings.Contains(original, c[1]) {
				t.Fatalf("the trial file has no %q", c[1])
			}
			put(trial, strings.Replace(original, c[1], c[2], 1))
			refused(c[0], c[0], true, "run", trial, "--no-synthesis")
			doctorSaysAsRun(t, base, trial, first+" then "+c[0], "--offline")
		}
		put(trial, original)
		put(version, "tool 2.0\n")
		refused("a new version", "demo-r1: 'tool 1.0' -> 'tool 2.0'", false, "run", trial, "--no-synthesis")
		goesOn := func(what, says string) {
			t.Helper()
			for _, which := range []string{"py", "go"} {
				r := runCLI(t, which, base, "run", trial, "--no-synthesis")
				if r.code == 2 || strings.Contains(r.stdout, "CHANGED") || strings.Contains(r.stdout, "cannot tell") != (says != "") || !strings.Contains(r.stdout, says) {
					t.Errorf("%s then %s, %s: %d\n%s\n%s", first, which, what, r.code, r.stdout, r.stderr)
				}
			}
		}
		put(version, "tool 1.0\n")
		put(trial, strings.Replace(original, "rep-one", "rep-two", 1))
		goesOn("the sign-in of a reporter that wrote nothing", "")
		asks := filepath.Join(out, "runs", "demo-r1", "asks.json")
		stub, _ := os.ReadFile(asks)
		put(trial, original)
		goesOn("the sign-in is put back", "")
		put(asks, `{"asks": [], "extraction_status": "ok"}`)
		before = evidence(t, out)
		put(trial, strings.Replace(original, "rep-one", "rep-two", 1))
		refused("the sign-in of a reporter that wrote", "[auth.rep] env of the reporter (changed)", true, "run", trial, "--no-synthesis")
		put(asks, string(stub))
		put(version, "tool 2.0\n")
		put(trial, strings.Replace(original, "product_version_cmd = ", "# ", 1))
		goesOn("no version command", "product_version_cmd is gone from trial.toml")
		put(trial, original)
		before = evidence(t, out)
		refused("the command is back", "demo-r1: 'tool 1.0' -> 'tool 2.0'", false, "run", trial, "--no-synthesis")
		os.Remove(version)
		goesOn("a version command that fails", "gives no version here: unavailable (exit 1)")
		put(version, "tool 1.0\n")
		put(trial, strings.Replace(original, "--unused", "--still-unused", 1))
		goesOn("a sign-in nothing used", "")
	}
}

// TestParityAnotherBuildBehindAHiddenVersion: the version holds a value that ajx
// hides, a build id say. Another one is still another version for both CLIs, and
// `ajx ci` gives no "passed" when it cannot tell.
func TestParityAnotherBuildBehindAHiddenVersion(t *testing.T) {
	version := filepath.Join(t.TempDir(), "version")
	for first, name := range map[string]string{"py": "shop", "go": strings.Repeat("shop", 38)} { // a version is recorded up to character 160
		build := func(id string) {
			t.Setenv("SHOP_IMAGE", "ghcr.example/acme/shop:"+id)
			put(t, version, name+" "+id+"\n")
		}
		one, two := strings.Repeat("4f2a9c81d0e7b35a", 2), strings.Repeat("9b1d7e40c3f8a26b", 2)
		build(one)
		base, trial, _, dirs := rerunFolder(t, first, "[trial]\n", "[auth.x]\ntype = \"inherit\"\nrequired_env = [\"SHOP_IMAGE\"]\n[trial]\nproduct_version_cmd = \"cat "+version+"\"\n",
			"id = \"demo\"\n", "id = \"demo\"\nauth = \"x\"\n")
		out, key := filepath.Join(filepath.Dir(trial), "out"), filepath.Join(filepath.Dir(trial), ".ajx-console", "settings.key")
		asked := func(what string, code int, words string) {
			t.Helper()
			py, gov := runCLI(t, "py", base, "run", trial, "--no-synthesis"), runCLI(t, "go", base, "run", trial, "--no-synthesis")
			same(t, first+", "+what, py, gov, dirs)
			if said := gov.stdout + gov.stderr; gov.code != code || !strings.Contains(said, words) || words == "" && strings.Contains(said, "cannot tell") {
				t.Errorf("%s, %s: exit %d\n%s", first, what, gov.code, said)
			}
			ci := runCLI(t, "go", base, "ci", trial, "--output", out, "--allow-reuse", "--skip-doctor", "--no-synthesis")
			if passed := strings.Contains(ci.stdout, "decision passed"); passed != (words == "") || (ci.code == 0) != passed || !strings.Contains(ci.stdout, words) {
				t.Errorf("%s, %s: ci exit %d\n%s", first, what, ci.code, ci.stdout)
			}
			if held := evidence(t, out); strings.Contains(held, hex.EncodeToString([]byte(one))) || strings.Contains(held, hex.EncodeToString([]byte(two))) {
				t.Errorf("%s, %s: the build id is in the folder", first, what)
			}
		}
		asked("the same build", 0, "")
		build(two)
		asked("another build", 2, "another version of the product")
		build(one)
		if err := os.Rename(key, key+".away"); err != nil {
			t.Fatal(err)
		}
		asked("the same build without the key", 0, "a part of it is hidden, and ajx cannot compare it")
		// An older ajx recorded the id as it was, and it is another one today: no line and no result file shows it.
		record := filepath.Join(out, "runs", "demo-r1", "environment.json")
		data, _ := os.ReadFile(record)
		var v map[string]any
		if err := json.Unmarshal(data, &v); err != nil {
			t.Fatal(err)
		}
		delete(v, "product_version_outside")
		v["product_version_before"], v["product_version_after"] = name+" "+one, name+" "+one
		data, _ = json.Marshal(v)
		put(t, record, string(data))
		build(two)
		text, _ := os.ReadFile(trial)
		for i, edit := range []string{"product_version_cmd = \"cat ", "# ", "product_version_cmd = \"cat "} {
			want := 2
			if i == 2 { // the worker changed the version to one with the id
				want = 0
				v["product_version_before"] = "tool"
				data, _ = json.Marshal(v)
				put(t, record, string(data))
				put(t, version, "tool\n")
			}
			put(t, trial, strings.Replace(string(text), "product_version_cmd = \"cat ", edit, 1))
			py, gov := runCLI(t, "py", base, "run", trial, "--no-synthesis"), runCLI(t, "go", base, "run", trial, "--no-synthesis")
			same(t, first+", an older record", py, gov, dirs)
			ci := runCLI(t, "go", base, "ci", trial, "--output", out, "--allow-reuse", "--skip-doctor", "--no-synthesis")
			said := ci.stdout + ci.stderr
			for _, line := range strings.Split(gov.stdout+py.stdout, "\n") {
				if strings.Contains(line, "cannot tell") {
					said += line + "\n"
				}
			}
			for _, file := range []string{"ci-result.json", "junit.xml", "ci-summary.md"} {
				held, _ := os.ReadFile(filepath.Join(out, file))
				said += string(held)
			}
			if ci.code != want || strings.Contains(said, one) || !strings.Contains(said, "cannot tell") {
				t.Errorf("%s, an older record: ci exit %d\n%s", first, ci.code, said)
			}
		}
	}
}

// TestParityAnotherBuildInAFolderOfAnOlderAjx: v1.2.3 did not ask for the version
// outside an attempt, so nobody can tell. `ajx ci` gives no "passed" then, and
// its result files say why; the same version goes on.
func TestParityAnotherBuildInAFolderOfAnOlderAjx(t *testing.T) {
	version := filepath.Join(t.TempDir(), "version")
	for _, first := range []string{"py", "go"} {
		put(t, version, "tool 1.0\n")
		command := "product_version_cmd = \"cat " + version + "\"\n"
		base, trial, original, dirs := rerunFolder(t, first, "[trial]\n", "[trial]\n"+command)
		out := filepath.Join(filepath.Dir(trial), "out")
		record := filepath.Join(out, "runs", "demo-r1", "environment.json")
		data, _ := os.ReadFile(record)
		var v map[string]any
		if err := json.Unmarshal(data, &v); err != nil || v["product_version_outside"] != "tool 1.0" {
			t.Fatalf("%s: %v %s", first, err, data)
		}
		without := original[:strings.Index(original, command)] + original[strings.Index(original, command)+len(command):]
		today := func(what, words string, code int) { // attempts of this ajx: the result files name each doubt
			t.Helper()
			ci := runCLI(t, "go", base, "ci", trial, "--output", out, "--allow-reuse", "--skip-doctor", "--no-synthesis")
			if ci.code != code {
				t.Errorf("%s, %s: ci exit %d\n%s", first, what, ci.code, ci.stdout)
			}
			for _, name := range []string{"ci-result.json", "junit.xml", "ci-summary.md"} {
				held, _ := os.ReadFile(filepath.Join(out, name))
				if text := strings.ReplaceAll(string(held), "\\", ""); !strings.Contains(text, words) || words == "" && strings.Contains(text, "cannot tell") {
					t.Errorf("%s, %s: %s:\n%s", first, what, name, held)
				}
			}
		}
		today("the same build", "", 0)
		put(t, trial, without)
		today("no command", "product_version_cmd is gone from trial.toml", 0)
		put(t, trial, original)
		os.Remove(version)
		today("no version", "gives no version here", 2)
		put(t, version, "tool 1.0\n")
		v["product_version_outside"] = "unavailable (exit 1)"
		inside, _ := json.Marshal(v)
		put(t, record, string(inside))
		os.Remove(version)
		today("a product that the setup installs", "gives no version here", 0)
		put(t, version, "tool 1.0\n")
		delete(v, "product_version_outside")
		data, _ = json.Marshal(v)
		put(t, record, string(data))
		asked := func(what, words string) {
			t.Helper()
			py, gov := runCLI(t, "py", base, "run", trial, "--no-synthesis"), runCLI(t, "go", base, "run", trial, "--no-synthesis")
			same(t, first+", "+what, py, gov, dirs)
			if gov.code != 0 || !strings.Contains(gov.stdout, words) {
				t.Errorf("%s, %s: exit %d\n%s", first, what, gov.code, gov.stdout+gov.stderr)
			}
			want, code := "passed", 0
			if words != "" {
				want, code = "inconclusive", 2
			}
			ci := runCLI(t, "go", base, "ci", trial, "--output", out, "--allow-reuse", "--skip-doctor", "--no-synthesis")
			if ci.code != code || !strings.Contains(ci.stdout, "decision "+want) {
				t.Errorf("%s, %s: ci exit %d\n%s", first, what, ci.code, ci.stdout)
			}
			for _, name := range []string{"ci-result.json", "junit.xml", "ci-summary.md"} {
				if held, _ := os.ReadFile(filepath.Join(out, name)); words != "" && !strings.Contains(string(held), "ajx cannot tell whether the product is still the version of") {
					t.Errorf("%s, %s: %s does not say why:\n%s", first, what, name, held)
				}
			}
		}
		asked("the same build", "")
		put(t, version, "tool 2.0\n")
		asked("another build", "it was 'tool 1.0' then, product_version_cmd prints 'tool 2.0' now")
		put(t, trial, without)
		asked("no command", "product_version_cmd is gone from trial.toml")
		put(t, trial, original)
		os.Remove(version)
		asked("no version", "gives no version here: unavailable (exit 1)")
		put(t, version, "tool 1.0\n")
		other := "\n[[cells]]\nid = \"new\"\nharness = \"console-demo\"\nmodel = \"m1\"\n"
		put(t, trial, original+other)
		put(t, version, "tool 2.0\n")
		if ci := runCLI(t, "go", base, "ci", trial, "--output", out, "--allow-reuse", "--skip-doctor", "--no-synthesis", "--cells", "new"); ci.code != 0 {
			t.Errorf("%s: a new cell is refused for an old attempt of another one: exit %d\n%s", first, ci.code, ci.stdout)
		}
		put(t, version, "tool 1.0\n")
		asked("an attempt of this ajx met another build", "attempts in this folder met both")
	}
}

// TestParityACellThatComesBackAndASharedFolder: runs that came between do not
// change what an attempt was made with, and one output folder does not answer
// for two trials.
func TestParityACellThatComesBackAndASharedFolder(t *testing.T) {
	const two = "\n[[cells]]\nid = \"two\"\nharness = \"console-demo\"\nmodel = \"m1\"\n"
	for _, first := range []string{"py", "go"} {
		base, trial, original, dirs := rerunFolder(t, first)
		dir := filepath.Dir(trial)
		out := filepath.Join(dir, "out")
		put := func(path, text string) {
			t.Helper()
			if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		put(trial, original+two)
		if r := runCLI(t, first, base, "run", trial, "--no-synthesis"); r.code != 0 {
			t.Fatalf("%s: %d\n%s\n%s", first, r.code, r.stdout, r.stderr)
		}
		put(trial, original)
		runCLI(t, first, base, "run", trial, "--dry-run")
		forget := func() { // what an older ajx left: the plan knows the cells of the last run only
			for _, name := range []string{"matrix-plan.json", "runs/two-r1/state.json", "runs/demo-r1/state.json"} {
				data, _ := os.ReadFile(filepath.Join(out, name))
				var v map[string]any
				if err := json.Unmarshal(data, &v); err != nil {
					t.Fatal(err)
				}
				delete(v, "cell_contract")
				delete(v, "output_dir")
				if c, ok := v["cells_contract"].(map[string]any); ok {
					delete(c["cells"].(map[string]any), "two")
				}
				data, _ = json.Marshal(v)
				put(filepath.Join(out, name), string(data))
			}
		}
		for i, change := range []string{"model = \"m2\"", "model = \"m1\"\nargs = [\"--x\"]", "model = \"m1\"\neffort = \"high\"",
			"model = \"m1\"\npermission_mode = \"plan\"", "model = \"m1\"\npermission_args = [\"--ask\"]", "model = \"m2\""} {
			if i == 5 {
				forget()
			}
			put(trial, original+strings.Replace(two, "model = \"m1\"", change, 1))
			py, gov := runCLI(t, "py", base, "run", trial, "--no-synthesis"), runCLI(t, "go", base, "run", trial, "--no-synthesis")
			same(t, first+" then "+change, py, gov, dirs)
			if gov.code != 2 || !strings.Contains(gov.stderr, "cell two ") {
				t.Errorf("%s then %s: %d\n%s\n%s", first, change, gov.code, gov.stdout, gov.stderr)
			}
		}
		// Another trial, with the same words in it, in the same output folder.
		put(trial, original+two)
		other := filepath.Join(base, "other")
		copyTree(t, dir, other)
		if err := os.RemoveAll(filepath.Join(other, "out")); err != nil {
			t.Fatal(err)
		}
		runCLI(t, first, base, "run", trial, "--no-synthesis")
		forget() // also when an older ajx made the folder
		put(trial, original+two)
		before := evidence(t, out)
		shared := strings.Replace(original+two, "output_dir = \"out\"", "output_dir = \"../trial/out\"", 1)
		for _, c := range [][2]string{{"", "holds the attempts of another trial"}, {"id = \"t\"", "holds the attempts of another trial"}} {
			put(filepath.Join(other, "trial.toml"), strings.Replace(shared, c[0], strings.Replace(c[0], "t", "u", 1), 1))
			py, gov := runCLI(t, "py", base, "run", filepath.Join(other, "trial.toml"), "--no-synthesis"), runCLI(t, "go", base, "run", filepath.Join(other, "trial.toml"), "--no-synthesis")
			same(t, first+" then another trial", py, gov, dirs)
			if gov.code != 2 || !strings.Contains(gov.stderr, c[1]) {
				t.Errorf("%s then another trial: %d\n%s\n%s", first, gov.code, gov.stdout, gov.stderr)
			}
		}
		if after := evidence(t, out); after != before {
			diff(t, first+": another trial changed the folder", before, after)
		}
		// The trial moved, or copied with its reports, is the same trial.
		moved := filepath.Join(base, "moved")
		copyTree(t, dir, moved)
		for _, which := range []string{"py", "go"} {
			if r := runCLI(t, which, base, "run", filepath.Join(moved, "trial.toml"), "--no-synthesis"); r.code != 0 {
				t.Errorf("%s then %s, a copy with its reports: %d\n%s\n%s", first, which, r.code, r.stdout, r.stderr)
			}
		}
	}
}
