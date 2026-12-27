package runner

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/royosherove/ajx/internal/spec"
	"github.com/royosherove/ajx/internal/util"
)

// What an attempt changes or removes in the person's own folder can be put back, with the command that ajx prints. The
// cases are shared with the Python suite (test_kept.py).

type keptTrial struct {
	t    *testing.T
	root string
	said []string
}

func newKeptTrial(t *testing.T) *keptTrial {
	k := &keptTrial{t: t, root: spec.Resolve(t.TempDir())}
	t.Cleanup(func() { _ = exec.Command("chmod", "-R", "u+rwx", k.root).Run() })
	t.Setenv("XDG_STATE_HOME", k.root+"/state")
	k.sh("mkdir p")
	return k
}

func (k *keptTrial) sh(command string) string {
	k.t.Helper()
	cmd := exec.Command("/bin/sh", "-c", command)
	cmd.Dir = k.root
	out, err := cmd.CombinedOutput()
	if err != nil {
		k.t.Fatalf("%s: %v %s", command, err, out)
	}
	return string(out)
}

func (k *keptTrial) trial(worker string, attempts int) string {
	path := k.root + "/trial/trial.toml"
	for name, text := range map[string]string{
		"trial/task-prompt.md": "x\n", "work.sh": "cd '" + k.root + "'\n" + worker + "\n",
		"trial/trial.toml": strings.NewReplacer("@", k.root, "#", fmt.Sprint(attempts)).Replace("[trial]\nid = \"t\"\nproduct = \"p\"\nworkspace_root = \"@/ws\"\nrepetitions = #\n" +
			"[task]\nprompt_file = \"task-prompt.md\"\nfixture_dir = \"../p\"\n[[verify]]\nname = \"c\"\nrun = \"true\"\n" +
			"[adapters.sh1]\nversion = [\"true\"]\nexecute = [\"/bin/sh\", \"@/work.sh\"]\n[[cells]]\nid = \"a\"\nharness = \"sh1\"\n"),
	} {
		if err := util.WriteFileAtomic(k.root+"/"+name, []byte(text), 0o644); err != nil {
			k.t.Fatal(err)
		}
	}
	return path
}

func (k *keptTrial) run(path string, clean bool, stages ...string) M {
	k.t.Helper()
	sp, err := spec.Load(path, spec.LoadOpts{CleanupOnly: clean})
	if err == nil {
		_, err = RunMatrix(context.Background(), sp, MatrixOpts{Stages: stages, Log: func(line string) { k.said = append(k.said, line) }})
	}
	if err != nil {
		k.t.Fatal(err)
	}
	return util.Map(util.ReadMap(util.S(util.Get(sp, "trial", "output_dir")) + "/runs/a-r1/state.json")["project_folder"])
}

// tree: each path with its kind, mode, content or target, and the time of a file.
func (k *keptTrial) tree() map[string]string {
	found := map[string]string{}
	_ = filepath.WalkDir(k.root, func(path string, d fs.DirEntry, err error) error {
		rel, _ := filepath.Rel(k.root, path)
		if rel == "state" || rel == "ws" || rel == "trial" {
			return filepath.SkipDir
		}
		st, _ := os.Lstat(path)
		what := fmt.Sprint(st.Mode())
		if st.Mode()&os.ModeSymlink != 0 {
			to, _ := os.Readlink(path)
			what += to
		} else if st.Mode().IsRegular() {
			data, _ := os.ReadFile(path)
			what += st.ModTime().String() + string(data)
		}
		found[rel] = what
		return nil
	})
	delete(found, ".")
	delete(found, "work.sh")
	return found
}

func (k *keptTrial) putBack(said string) {
	k.t.Helper()
	m := regexp.MustCompile("(?s)back: `(.*?)`\\.").FindStringSubmatch(said)
	if m == nil {
		k.t.Fatalf("no command in %q", said)
	}
	k.sh(m[1])
}

func TestEachLossComesBackWithThePrintedCommand(t *testing.T) {
	data, err := os.ReadFile("../../skills/ajx/tests/fixtures/kept.json")
	if err != nil {
		t.Fatal(err)
	}
	var shared struct {
		Cases []struct {
			Name, Before, Run, After string
			Words                    *string
			Still                    []string
		}
	}
	if err := json.Unmarshal(data, &shared); err != nil || len(shared.Cases) < 11 {
		t.Fatal(err, len(shared.Cases))
	}
	for _, c := range shared.Cases {
		t.Run(c.Name, func(t *testing.T) {
			k := newKeptTrial(t)
			k.sh(c.Before)
			before := k.tree()
			record := k.run(k.trial(c.Run, 1), false, "prepare", "execute", "verify", "teardown", "render")
			said, expect := spec.KeptWords(record), "^$"
			if folders := util.Strings(record["kept"]); c.Words != nil {
				expect = "^" + strings.ReplaceAll(regexp.QuoteMeta(strings.NewReplacer("@", k.root, "K", append(folders, "")[0]).Replace(*c.Words)), `\*`, `.+`) + "$"
			}
			if !regexp.MustCompile(expect).MatchString(said) {
				t.Fatalf("%q is not %s", said, expect)
			}
			if strings.Contains(said, "To put it back") {
				k.putBack(said)
				if said = spec.KeptWords(record); strings.Contains(said, "To put it back") {
					t.Error("it is back, and ajx says", said)
				}
			}
			now, differ := k.tree(), []string{}
			for name, what := range now {
				if before[name] != what {
					differ = append(differ, name)
				}
			}
			for name := range before {
				if now[name] == "" {
					differ = append(differ, name)
				}
			}
			slices.Sort(differ)
			slices.Sort(c.Still)
			if c.Still != nil && !slices.Equal(differ, c.Still) { // else git writes there
				t.Errorf("%q differ from before, not %q", differ, c.Still)
			}
			if c.After != "" {
				k.sh(c.After)
			}
			if left, _ := filepath.Glob(k.root + "/state/ajx/kept/*/all-*"); (left != nil) != (record["stays"] != nil) {
				t.Error("wrong copies stay", left)
			}
		})
	}
}

// One CLI is killed while an attempt runs, the other one finishes it.
func TestEitherCLIPutsAsideWhatTheOtherKept(t *testing.T) {
	python := pythonCLI(t)
	for _, first := range []string{"go", "python"} {
		t.Run(first, func(t *testing.T) {
			k := newKeptTrial(t)
			k.sh("echo a > p/a; echo b > p/b; ln -s ../o p/l; mkdir o; echo c > o/c; cd p; git init -q .")
			path := k.trial("echo bad > p/a; rm p/b o/c; rm -r p/.git", 1)
			py := func(stages string) {
				cmd := exec.Command(python[0], append(slices.Clone(python[1:]), "run", path, "--stages", stages)...)
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("%v %s", err, out)
				}
			}
			before := k.tree()
			sp := loadSpec(t, path)
			k.run(path, false, "prepare", "execute") // it is looked at; what follows is as after a kill
			record := util.ReadMap(util.S(util.Get(sp, "trial", "output_dir")) + "/runs/a-r1/state.json")
			k.putBack(spec.KeptWords(record["project_folder"]))
			if differ := k.tree(); fmt.Sprint(differ) != fmt.Sprint(before) {
				t.Fatalf("%v\n%v", before, differ)
			}
			r := newRun(t, sp, nil)
			look, err := spec.LookAtProject(sp, true)
			if err != nil {
				t.Fatal(err)
			}
			if first == "go" {
				if err := spec.KeptFor(r.OutDir).Keep(look, "", r.Log, r.interrupted); err != nil {
					t.Fatal(err)
				}
				if err := look.Save(filepath.Join(r.RunDir, projectFile)); err != nil {
					t.Fatal(err)
				}
			} else {
				lib := filepath.Join(filepath.Dir(filepath.Dir(python[len(python)-1])), "lib")
				code := "import sys; sys.path.insert(0, sys.argv[1])\nfrom ajx import kept, project_files, spec\ns = spec.load(sys.argv[2]); look = project_files.look(s, True)\n" +
					"kept.store(sys.argv[3]).keep(look, print); project_files.save(look, sys.argv[4])"
				if out, err := exec.Command(python[0], "-c", code, lib, path, r.OutDir, filepath.Join(r.RunDir, projectFile)).CombinedOutput(); err != nil {
					t.Fatalf("%v %s", err, out)
				}
			}
			state := util.Map(r.State["project_folder"])
			state["not_looked"], state["kept"] = stoppedBefore, nil
			delete(state, "kept")
			if err := r.save(); err != nil {
				t.Fatal(err)
			}
			k.sh("sh work.sh")
			if first == "go" {
				py("teardown,render")
			} else {
				k.run(path, true, "teardown", "render")
			}
			record = util.ReadMap(filepath.Join(r.RunDir, "state.json"))
			k.putBack(spec.KeptWords(record["project_folder"]))
			if differ := k.tree(); fmt.Sprint(differ) != fmt.Sprint(before) {
				t.Errorf("%v\n%v", before, differ)
			}
		})
	}
}

func TestSeveralAttemptsHaveOneCommandAndReportsThatGoTakeNoCopyAlong(t *testing.T) {
	stages := []string{"prepare", "execute", "verify", "teardown", "render"}
	k := newKeptTrial(t)
	k.sh("echo a > p/a; echo b > p/b; echo c > p/c")
	before := k.tree()
	path := k.trial("echo x >> n; case $(wc -l < n | tr -d ' ') in 1) echo z1 > p/a;; 2) echo z2 > p/a; echo z2 > p/b;; 3) echo z3 > p/a; rm p/c;; esac", 3)
	k.run(path, false, stages...)
	said := func() string {
		var ids []string
		var states []M
		runs, _ := filepath.Glob(util.S(util.Get(loadSpec(t, path), "trial", "output_dir")) + "/runs/*/state.json")
		for _, file := range runs {
			ids, states = append(ids, filepath.Base(filepath.Dir(file))), append(states, util.ReadMap(file))
		}
		return strings.Join(ProjectLines(ids, states, make([]bool, len(ids))), "\n")
	}
	if text := said(); !strings.Contains(text, "(3 files)") || strings.Contains(text, "\n") {
		t.Fatal(text)
	}
	k.putBack(said())
	k.sh("rm n")
	if now := k.tree(); fmt.Sprint(now) != fmt.Sprint(before) || strings.Contains(said(), "back") {
		t.Error(now, said())
	}

	k = newKeptTrial(t)
	k.sh("echo a > p/a")
	record := k.run(k.trial("echo bad > p/a; rm -rf trial/ajx-reports", 1), false, "prepare", "execute") // git clean, for one
	k.putBack(spec.KeptWords(record))

	k = newKeptTrial(t) // a second part of the attempt goes on saying it
	k.sh("mkdir p/d; echo a > p/d/a")
	path = k.trial("rm -r p/d; mkdir -m 0 p/d", 1)
	for i, some := range [][]string{{"prepare", "execute"}, {"teardown", "render"}} {
		if said := spec.KeptWords(k.run(path, i == 1, some...)); !strings.Contains(said, "ajx may not read d, so ajx removed none of its copies") {
			t.Error(said)
		}
	}

	k = newKeptTrial(t) // killed in the worker, and the reports are moved away
	k.sh("echo a > p/a")
	path = k.trial("true", 1)
	sp := loadSpec(t, path)
	look, err := spec.LookAtProject(sp, true)
	if err == nil {
		err = spec.KeptFor(k.root+"/elsewhere").Keep(look, "", func(line string) { t.Error(line) }, func() bool { return false })
	}
	if err != nil {
		t.Fatal(err)
	}
	k.sh("echo bad > p/a; mv state/ajx/kept/* moved; mkdir -p state/ajx/kept")
	spec.KeptFor(k.root + "/elsewhere").Closes("")
	id := fmt.Sprintf("%x", sha256.Sum256([]byte(spec.Resolve(util.S(util.Get(sp, "trial", "output_dir"))))))[:12]
	k.sh("mv moved state/ajx/kept/" + id)
	k.run(path, false, stages...)
	m := regexp.MustCompile("NOTE an earlier run of this trial ended .* lie in `(.*?)`").FindStringSubmatch(strings.Join(k.said, "\n"))
	if m == nil || k.sh("cat "+m[1]+"/a") != "a\n" {
		t.Error(k.said)
	}
}
