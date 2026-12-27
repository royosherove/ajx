package parity

import (
	"os"
	"strings"
	"testing"
)

// TestParityDamagedFilesOfAProject: a path that is not UTF-8, or that has a NUL in it, in what ajx reads from a project ends in no crash.
func TestParityDamagedFilesOfAProject(t *testing.T) {
	const venv = ".venv/lib/python3.13/site-packages/"
	for name, files := range map[string]map[string]string{
		"an environment made in a folder that is not UTF-8": {".venv/pyvenv.cfg": "home = /usr/bin\n", ".venv/bin/python": "", ".venv/bin/activate": "VIRTUAL_ENV='/caf\xe9/.venv'\n"},
		"a NUL in a .pth":    {".venv/pyvenv.cfg": "home = /usr/bin\n", ".venv/bin/python": "", venv + "a.pth": "/x\x00y\n"},
		"a NUL in .git":      {"w/.git": "gitdir: /x\x00y\n"},
		"a NUL in a kernel":  {".venv/pyvenv.cfg": "home = /usr/bin\n", ".venv/bin/python": "", ".venv/share/jupyter/kernels/k/kernel.json": "{\"argv\": [\"/x\\u0000y/bin/python\"]}"},
		"a NUL in .pnp.cjs":  {".pnp.cjs": "\"packageLocation\": \"../../x\x00y/cache/a.zip/\"\n"},
		"a folder not UTF-8": {"caf\xe9/supabase/config.toml": "project_id = \"shop\"\n"},
	} {
		dir := printedTrial(t, "true", "true", "true", "[[setup]]\nrun = 'true'\n")
		if strings.HasPrefix(name, "a folder") && os.Mkdir(dir+"fixture/caf\xe9", 0o755) != nil {
			continue // a Mac makes no such name
		}
		for file, text := range files {
			put(t, dir+"fixture/"+file, text)
		}
		var said [2]string
		for i, which := range []string{"py", "go"} {
			r := runCLI(t, which, dir, "validate", dir+"trial.toml")
			if said[i] = r.stdout + r.stderr; r.code != 0 {
				t.Errorf("%s, %s: exit %d\n%s", name, which, r.code, said[i])
			}
			said[i], _, _ = strings.Cut(said[i], "ADVICE")
		}
		diff(t, name, said[0], said[1])
	}
}
