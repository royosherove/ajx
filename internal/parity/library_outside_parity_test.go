package parity

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// A project whose Python environment has an editable install (pip install -e ../lib) of a library outside the project:
// both CLIs say the same about it, and end the same. Go once ended in a panic there.
func TestParityEditableLibraryOutsideTheProject(t *testing.T) {
	put := func(t *testing.T, path, text string) {
		os.MkdirAll(filepath.Dir(path), 0o755)
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	version := regexp.MustCompile(`(?m)^(python|go) \d.*$`) // doctor names its implementation
	for _, c := range []struct {
		name, venv      string // the environment, as seen from the project
		recorded, warns bool   // recorded: pip's own record of the install is beside the .pth file
	}{
		{"in .venv", ".venv", true, true},
		{"in .venv by a .pth file alone", ".venv", false, true},
		{"in an environment outside the project", "../env", true, false},
	} {
		for libs := 1; libs <= 2; libs++ {
			t.Run(fmt.Sprintf("%d installed %s", libs, c.name), func(t *testing.T) {
				t.Parallel()
				f := newTrialFile(t, "", "[[verify]]\nrun = \"test -f app.py || "+c.venv+"/bin/python app.py\"", "")
				f.write(strings.Replace(f.text(), "[task]\n", "[task]\nfixture_dir = \"app\"\n", 1))
				app, warnings := filepath.Join(f.dir, "app"), 0
				put(t, filepath.Join(app, "app.py"), "import lib1\n")
				put(t, filepath.Join(app, "pyproject.toml"), "[project]\nname = \"app\"\n")
				put(t, filepath.Join(app, c.venv, "pyvenv.cfg"), "version = 3.13.1\n")
				for i := 1; i <= libs; i++ {
					name, site := fmt.Sprintf("lib%d", i), filepath.Join(app, c.venv, "lib", "python3.13", "site-packages")
					lib := filepath.Join(f.dir, name)
					put(t, filepath.Join(lib, name+".py"), "v = 1\n")
					put(t, filepath.Join(site, "__editable__."+name+"-0.1.pth"), lib+"\n")
					if c.recorded {
						put(t, filepath.Join(site, name+"-0.1.dist-info", "METADATA"), "Name: "+name+"\n")
						put(t, filepath.Join(site, name+"-0.1.dist-info", "direct_url.json"), `{"dir_info": {"editable": true}, "url": "file://`+lib+`"}`)
					}
					if c.warns {
						warnings++
					}
				}
				for _, step := range []struct {
					exit int
					args []string
				}{
					{0, []string{"validate"}}, {0, []string{"doctor", "--offline"}}, {4, []string{"doctor"}}, // it cannot ask the stand-in reporter for its sign-in
					{0, []string{"run", "--dry-run"}}, {0, []string{"run", "--stages", shortRun}},
					{0, []string{"ci", "--skip-doctor", "--no-synthesis"}}, // only Go has it
				} {
					said := map[string]result{}
					for _, which := range []string{"py", "go"} {
						if step.args[0] == "ci" && which == "py" {
							continue
						}
						os.RemoveAll(filepath.Join(f.dir, "ajx-reports"))
						r := withoutAdvice(runCLI(t, which, f.dir, append([]string{step.args[0], f.trial}, step.args[1:]...)...))
						if n := strings.Count(r.stdout+r.stderr, "has an editable install that leads to"); r.code != step.exit || n != warnings {
							t.Errorf("%s %v: exit %d, %d warnings\n%s%s", which, step.args, r.code, n, r.stdout, r.stderr)
						}
						if r.stdout = version.ReplaceAllString(r.stdout, "[implementation]"); step.args[len(step.args)-1] == "--dry-run" {
							r.stdout = "" // the plan: Go orders and keeps more of it
						}
						said[which] = r
					}
					if step.args[0] != "ci" {
						same(t, fmt.Sprint(step.args), said["py"], said["go"], f.dirs)
					}
				}
			})
		}
	}
}
