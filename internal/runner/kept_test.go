package runner

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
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

// putBack types the commands that ajx printed, and gives what ajx says to that.
func (k *keptTrial) putBack(said string) (answers string) {
	k.t.Helper()
	m := regexp.MustCompile("(?s)over nothing: `(.*?)`\\.").FindStringSubmatch(said)
	if m == nil {
		k.t.Fatalf("no command in %q", said)
	}
	for _, folder := range strings.Split(strings.TrimSuffix(k.sh("ajx() { [ \"$1 $#\" = 'put-back 2' ] && printf '%s\\0' \"$2\"; }; "+m[1]), "\x00"), "\x00") {
		answer, err := spec.PutBack(folder)
		if err != nil {
			k.t.Fatal(err)
		}
		answers += answer
	}
	return answers
}

func TestEachLossComesBackWithThePrintedCommand(t *testing.T) {
	data, err := os.ReadFile("../../skills/ajx/tests/fixtures/kept.json")
	if err != nil {
		t.Fatal(err)
	}
	var shared struct {
		Sentences map[string]string
		Cases     []struct {
			Name, Before, Run, After string
			Words                    *string
			Still                    []string
		}
	}
	if err := json.Unmarshal(data, &shared); err != nil || len(shared.Cases) < 11 {
		t.Fatal(err, len(shared.Cases))
	}
	words := func(short string) string {
		return regexp.MustCompile(`<(\w+) ([^>]*)>`).ReplaceAllStringFunc(short, func(one string) string {
			name, files, _ := strings.Cut(strings.Trim(one, "<>"), " ")
			said := shared.Sentences[name]
			for _, part := range strings.Split(files, "|") {
				said = strings.Replace(said, "%", part, 1)
			}
			return said
		})
	}
	for _, c := range shared.Cases {
		t.Run(c.Name, func(t *testing.T) {
			k := newKeptTrial(t)
			k.sh(c.Before)
			before := k.tree()
			record := k.run(k.trial(c.Run, 1), false, "prepare", "execute", "verify", "teardown", "render")
			said, expect := spec.KeptWords(record), "^$"
			if folders := util.Strings(record["kept"]); c.Words != nil {
				expect = "^" + strings.ReplaceAll(regexp.QuoteMeta(strings.NewReplacer("@", k.root, "K", append(folders, "")[0]).Replace(words(*c.Words))), `\*`, `.+`) + "$"
			}
			if !regexp.MustCompile(expect).MatchString(said) {
				t.Fatalf("%q is not %s", said, expect)
			}
			if strings.Contains(said, "put-back") {
				k.putBack(said)
				if said = spec.KeptWords(record); strings.Contains(said, "put-back") {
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

// The person goes on with their work before they type what is printed, and a repository that is away has nothing back.
func TestWhatIsPrintedHoldsAtAnyTime(t *testing.T) {
	k := newKeptTrial(t)
	k.sh("cd p; git init -q -b main .; git config user.name a; git config tag.gpgSign true; git config user.email a@example.com; echo one > a; git add a; git commit -qm x; echo S > a; git stash -q; echo GOOD > a; git add a; echo two > a")
	record := k.run(k.trial("cd p; git stash drop -q; git reset -q", 1), false, "prepare", "execute", "verify", "teardown", "render")
	said := spec.KeptWords(record)
	k.sh("mv p/.git g")
	if away := spec.KeptWords(record); !strings.Contains(away, "the stash WIP on main") || !strings.Contains(away, "its repository `"+k.root+"/p/.git` is not there now") || strings.Contains(away, "type `") {
		t.Error("nobody looked, and ajx says", away)
	}
	k.sh("mv g p/.git; cd p; echo NEWER > a; git add a; echo later > a")
	typed := regexp.MustCompile("which writes over nothing, type `(.*?)`\\. Then `(.*?)` shows").FindStringSubmatch(said)
	if typed == nil {
		t.Fatal(said)
	}
	k.sh(typed[1])
	if got := k.sh("cd p; git show :a; cat a; " + typed[2]); got != "NEWER\nlater\nGOOD\n" {
		t.Error(got)
	}
	if left := spec.KeptWords(record); left != "" {
		t.Error("all is back", left)
	}
}

// The tag is in the repository, also when the worktree that it was staged in is gone.
func TestAStagedVersionOfARemovedWorktree(t *testing.T) {
	k := newKeptTrial(t)
	k.sh("rmdir p; mkdir m; cd m; git init -q -b main .; git config user.name a; git config user.email a@example.com; echo one > a; git add a; git commit -qm x; git worktree add -q -b w ../p; cd ../p; echo GOOD > a; git add a; echo two > a")
	record := k.run(k.trial("cd p; git reset -q", 1), false, "prepare", "execute", "verify", "teardown", "render")
	k.sh("git -C m worktree remove --force ../p")
	typed := regexp.MustCompile("which writes over nothing, type `(.*?)`\\. Then `(.*?)` shows").FindStringSubmatch(spec.KeptWords(record))
	if typed == nil || k.sh(typed[1]+"; "+typed[2]) != "GOOD\n" || spec.KeptWords(record) != "" {
		t.Error(typed, spec.KeptWords(record))
	}
}

// The folder of the attempts can be a link: what lies there is ajx's own by either way, and comes back through a link that was there before.
func TestALinkedFolderOfAttempts(t *testing.T) {
	k := newKeptTrial(t)
	path := k.trial("[ -e n ] && rm -rf p/data/a-r1; touch n", 2)
	k.sh("mkdir -p p/data p/out; ln -s ../data p/out/runs; echo 1 > p/data/mine; mkdir p/data/exp-r1; echo 1 > p/data/exp-r1/mine; sed 's|^repetitions|output_dir = \"../p/out\"\\n&|' trial/trial.toml > new; cat new > trial/trial.toml")
	k.run(path, false, withArchive...)
	for _, id := range []string{"a-r1", "a-r2"} {
		if record := util.Map(util.ReadMap(k.root + "/p/data/" + id + "/state.json")["project_folder"]); record == nil || util.Truthy(record["count"]) || spec.KeptWords(record) != "" {
			t.Fatal(id, record)
		}
	}
	k.sh("grep -q succeeded p/data/a-r1/verify.json && ! ls p/data/a-r2/workspace/data/a-r1 && test -e p/data/a-r2/workspace/data/mine && test -e p/data/a-r2/workspace/data/exp-r1/mine && test ! -e state/ajx/kept/*/reports")
}

// Of an attempt that is not archived ajx keeps only what it wrote itself.
func TestANoteInAKeptAttemptIsNamed(t *testing.T) {
	k := newKeptTrial(t)
	out := k.root + "/p/out"
	path := k.trial("[ -e n ] && rm -rf "+out+"/runs; touch n", 2)
	k.sh("sed -i.old 's|^repetitions|output_dir = \"../p/out\"\\n&|' trial/trial.toml")
	one := func(id string) {
		if _, err := RunMatrix(context.Background(), loadSpec(t, path), MatrixOpts{OnlyRuns: []string{id}, Stages: []string{"prepare", "execute", "verify", "teardown", "render"}, Log: func(string) {}}); err != nil {
			t.Fatal(err)
		}
	}
	one("a-r1")
	k.sh("mkdir " + out + "/runs/a-r1/own; echo 1 > " + out + "/runs/a-r1/own/note")
	one("a-r2")
	record := util.Map(util.ReadMap(out + "/runs/a-r2/state.json")["project_folder"])
	if said := spec.KeptWords(record); said != "ajx has no earlier copy of out/runs/a-r1/own/note." || fmt.Sprint(record["files"]) != "[out/runs/a-r1/own (gone)]" {
		t.Error(said, record)
	}
	k.trial("mkdir -p "+out+"/replaced; mv "+out+"/runs/a-r1 "+out+"/replaced/a-r1-0a1b2c3d", 3)
	k.sh("sed 's|^repetitions|output_dir = \"../p/out\"\\n&|' trial/trial.toml > new; cat new > trial/trial.toml; echo 1 > " + out + "/runs/a-r1/note")
	one("a-r3")
	if record := util.Map(util.ReadMap(out + "/runs/a-r3/state.json")["project_folder"]); spec.KeptWords(record) != "" {
		t.Error("it is in replaced/", record)
	}
}

// One CLI is killed while an attempt runs, the other one finishes it.
func TestEitherCLIPutsAsideWhatTheOtherKept(t *testing.T) {
	python := pythonCLI(t)
	for _, first := range []string{"go", "python"} {
		t.Run(first, func(t *testing.T) {
			k := newKeptTrial(t)
			k.sh("echo a > p/a; echo b > p/b; ln -s ../o p/l; mkdir o; echo c > o/c; cd p; git init -q .")
			path := k.trial("rm p/a p/b o/c; rm -r p/.git", 1)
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

func earlierPart(sp M, states ...M) M {
	for _, part := range NotBack(sp, make([]string, len(states)), states, false) {
		if part["earlier"] == true {
			return part
		}
	}
	return nil
}

// A fresh output folder has no report of what an attempt took from the project before, and says it all the same.
func TestAFreshOutputFolderSaysWhatIsStillGone(t *testing.T) {
	k := newKeptTrial(t)
	k.sh("echo a > p/a; echo b > p/b; mkdir q; echo q > q/a")
	path := k.trial("rm p/a; echo bad > p/b", 1)
	record := k.run(path, false, allStages...)
	k.trial("true", 1)
	sp := loadSpec(t, path)
	if part := earlierPart(sp, M{"project_folder": record}); part != nil {
		t.Error("an attempt at hand says it", part)
	}
	if said := k.sh("git init -q state; git -C state add -A; git -C state ls-files; rm -r state/.git"); said != "" {
		t.Error("a home that is a repository takes the copies", said)
	}
	part := earlierPart(sp)
	if part == nil || !strings.HasPrefix(util.S(part["who"]), "An earlier attempt on this project, a-r1 in ") || !strings.Contains(ProjectLine(part), "is gone now: a. ") ||
		!strings.Contains(ProjectLine(part), "for you to decide: b. ") {
		t.Fatal(part)
	}
	k.putBack(ProjectLine(part))
	k.sh("rm p/a") // a run that was at work meanwhile
	if said := ProjectLine(earlierPart(sp)); !strings.Contains(said, "is gone now: a. ") {
		t.Error(said)
	}
	k.putBack(ProjectLine(part))
	if said := ProjectLine(earlierPart(sp)); strings.Contains(said, "put-back") || !strings.Contains(said, "for you to decide: b. ") {
		t.Error(said)
	}
	k.sh("echo b > p/b")
	if part := earlierPart(sp); part != nil {
		t.Error("all is back", part)
	}
	again := k.trial("rm -f p/b", 1)
	k.sh("sed -i.old 's/^repetitions/output_dir = \"other\"\\n&/' trial/trial.toml")
	k.run(again, false, allStages...)
	util.MapOr(sp["task"])["fixture_dir"] = k.root + "/q"
	if part := earlierPart(sp); part != nil {
		t.Error("another project", part)
	}
	util.MapOr(sp["task"])["fixture_dir"] = k.root + "/p"
	if part = earlierPart(sp); part == nil {
		t.Fatal("silent")
	}
	k.sh(strings.NewReplacer("When your folder is as you want it, or it was you, delete `", "rm -r '", "` and `", "' '", "`, and ajx says no more of this.", "'").Replace(util.S(part["end"])))
	if part := earlierPart(sp); part != nil {
		t.Error("the person said that it is well", part)
	}
}

func TestCopiesWithoutAReportAndBehindANewLink(t *testing.T) {
	k := newKeptTrial(t)
	k.sh("mkdir p/d; echo a > p/d/a")
	path := k.trial("cp -r p/d cache; rm -r p/d; ln -s ../cache p/d", 1)
	k.run(path, false, allStages...)
	if said := strings.Join(k.lines(), ""); !strings.Contains(said, "d/a") {
		t.Error("it is seen through the link, but is not in its place", said)
	}
	sp := loadSpec(t, path)
	out := k.root + "/trial/killed"
	look, err := spec.LookAtProject(sp, true)
	if err == nil {
		err = spec.KeptFor(out).Keep(look, "", func(string) {}, func() bool { return false })
	}
	if err != nil {
		t.Fatal(err)
	}
	for _, part := range NotBack(sp, nil, nil, false) {
		if strings.Contains(ProjectLine(part), "ajx was stopped before it looked again, and its reports are not there any more. Your files as they were before lie in `") {
			return
		}
	}
	t.Error(NotBack(sp, nil, nil, false))
}

// Two attempts each write other content to one file, and the person puts back what stood there first.
func TestTheOriginalThatIsBackIsNamedSo(t *testing.T) {
	k := newKeptTrial(t)
	k.sh("echo good > p/a; echo 0 > n")
	path := k.trial("echo x >> n; cat n > p/a", 2)
	k.run(path, false, allStages...)
	if said := strings.Join(k.lines(), "\n"); strings.Count(said, "for you to decide: a. ") != 2 {
		t.Fatal(said)
	}
	k.sh("echo good > p/a")
	sp := loadSpec(t, path)
	util.Map(sp["trial"])["output_dir"] = k.root + "/fresh"
	if said := ProjectLine(earlierPart(sp)); !strings.Contains(said, "now as before an earlier attempt: a. If you put that back, there is nothing more to do") {
		t.Error(said)
	}
	// but an attempt that itself brings an older version of the file took the person's work
	k = newKeptTrial(t)
	k.sh("echo good > p/a")
	k.run(k.trial("echo bad > p/a", 1), false, allStages...)
	k.sh("echo work > p/a")
	again := k.trial("echo good > p/a", 1)
	k.sh("sed -i.old 's/^repetitions/output_dir = \"other\"\\n&/' trial/trial.toml")
	k.run(again, false, allStages...)
	if said := k.lines(); !strings.Contains(said[len(said)-1]+said[0], "now as before an earlier attempt: a. ") { // it is still told
		t.Error(said)
	}
}

// Only the first of two attempts sees the log of a database go, so each took other files.
func TestTwoAttemptsOnOneDatabaseHaveOneSetOfSteps(t *testing.T) {
	k := newKeptTrial(t)
	k.sh("printf 'SQLite format 3\\0001' > p/a.db; printf '2\\000' > p/a.db-wal; echo good > p/a; echo b > p/b; echo 0 > n")
	k.run(k.trial("rm -f p/a.db-wal p/b; echo x >> n; { printf 'SQLite format 3\\000'; cat n; } > p/a.db; cat n > p/a", 2), false, allStages...)
	steps := regexp.MustCompile("lies under the same names in `[^`]*/a-r2-[^`]*`, `[^`]*/a-r1-[^`]*`: take each from one place only .* copy back all from one place only .*from `[^`]*/a-r2-[^`]*`: a[.]db; from `([^`]*/a-r1-[^`]*)`: a[.]db, a[.]db-wal[.]")
	lines := func() []string {
		states := []M{util.ReadMap(k.root + "/trial/ajx-reports/p/t/runs/a-r1/state.json"), util.ReadMap(k.root + "/trial/ajx-reports/p/t/runs/a-r2/state.json")}
		return ProjectLines(nil, []string{"a-r1", "a-r2"}, states, false)
	}
	said := lines()
	if len(said) != 1 || steps.FindString(said[0]) == "" {
		t.Fatalf("%q", said)
	}
	first := steps.FindStringSubmatch(said[0])[1]
	k.sh("cp " + first + "/a.db " + first + "/a.db-wal " + first + "/a p/") // as told, from the last place
	if said = lines(); strings.Contains(strings.Join(said, ""), "Before you open") || strings.Contains(strings.Join(said, ""), "for you to decide") ||
		!strings.Contains(said[0], "now as before an earlier attempt: a, a.db. If you put that back, there is nothing more to do for it. ") {
		t.Errorf("%q", said)
	}
}

func TestARepositoryOfAnyNameComesBackAlsoAfterAStop(t *testing.T) {
	k := newKeptTrial(t)
	k.sh("git init -q --bare p/x.git; for i in a b c z; do echo 1 > p/x.git/refs/heads/$i; done")
	k.run(k.trial("if test -e n; then rm -r p/x.git; else rm p/x.git/refs/heads/z; fi; touch n", 2), false, allStages...)
	lines := func() string {
		return strings.Join(ProjectLines(nil, []string{"a-r1", "a-r2"}, []M{util.ReadMap(k.root + "/trial/ajx-reports/p/t/runs/a-r1/state.json"), util.ReadMap(k.root + "/trial/ajx-reports/p/t/runs/a-r2/state.json")}, false), "\n")
	}
	said := lines()
	if !strings.Contains(said, "for you to decide: x.git/refs/heads/z. ") { // it does not go into what a newer attempt gives back
		t.Fatal(said)
	}
	folder := regexp.MustCompile("ajx put-back ([^`]*)`").FindStringSubmatch(said)[1]
	_, _ = spec.PutBack(folder)
	k.sh("rm p/x.git/refs/heads/b p/x.git/refs/heads/c") // as after a stop
	if said := lines(); !strings.Contains(said, "is gone now: x.git/refs/heads/b, x.git/refs/heads/c. ") {
		t.Error(said)
	}
	if said, err := spec.PutBack(folder); err != nil || !strings.HasPrefix(said, "Brought back 2 of 2:") {
		t.Error(said, err)
	}
	k.sh("rm p/x.git/refs/heads/b; echo 2 > p/x.git/refs/heads/new") // it went on: what is gone can be meant so
	if said := lines(); strings.Contains(said, "put-back") {
		t.Error(said)
	}
}

func TestAPartOfARepositoryThatWentMeanwhileStaysInTheStore(t *testing.T) {
	k := newKeptTrial(t)
	const git = "git -c user.name=a -c user.email=a@example.com"
	k.sh("mkdir s; for d in s p; do (cd $d; git init -q .; echo a > a; git add -A; " + git + " commit -qm x); done; cd p; git -c protocol.file.allow=always submodule --quiet add ../s sub; " +
		"mkdir -p .git/modules/sub/lfs/objects; echo 1 > .git/modules/sub/lfs/objects/k; git checkout -qb side; " + git + " commit -qm y --allow-empty; git checkout -q -; git pack-refs --all")
	k.run(k.trial("rm -r p/.git/modules/sub/lfs p/.git/packed-refs", 1), false, allStages...)
	line := strings.Join(ProjectLines(nil, []string{"a-r1"}, []M{util.ReadMap(k.root + "/trial/ajx-reports/p/t/runs/a-r1/state.json")}, false), "\n")
	k.sh("cd p; rm -rf .git/modules/sub; git reflog expire --expire=now --all; git prune --expire=now")
	said, err := spec.PutBack(regexp.MustCompile("ajx put-back ([^`]*)`").FindStringSubmatch(line)[1])
	if err != nil || !strings.Contains(said, "for you to decide: .git/modules/sub/lfs/objects/k, .git/packed-refs.") {
		t.Error(said, err)
	}
	k.sh("test ! -e p/.git/modules/sub && test ! -e p/.git/packed-refs")
}

func TestADeletedBranchComesBackWithThePrintedCommand(t *testing.T) {
	k := newKeptTrial(t)
	const git = "git -c user.name=a -c user.email=a@example.com"
	k.sh("cd p; git init -q .; echo a > a; git add -A; " + git + " commit -qm x; for b in 'f;x' g; do git checkout -qb $b; " + git + " commit -qm $b --allow-empty; git checkout -q -; done; echo b > a; " +
		git + " stash -qm \"it's\"; git rev-parse 'f;x' g stash@{0} > ../ids")
	k.run(k.trial("cd p; git branch -qD 'f;x' g; git branch g; git stash drop -q; git reflog expire --expire=now --all; echo n > n", 1), false, allStages...)
	line := func() string {
		return strings.Join(ProjectLines(nil, []string{"a-r1"}, []M{util.ReadMap(k.root + "/trial/ajx-reports/p/t/runs/a-r1/state.json")}, false), "\n")
	}
	said := line()
	typed := regexp.MustCompile("over nothing, type `(.*?)`\\.").FindStringSubmatch(said)
	if typed == nil {
		t.Fatal(said)
	}
	k.sh(typed[1])
	k.sh("cd p; { git rev-parse 'f;x'; git for-each-ref --format='%(objectname)' 'refs/heads/g-before-*' refs/stash; } | cmp - ../ids")
	if said := line(); strings.Contains(said, "Deleted") {
		t.Error(said)
	}
	k.sh("cd p; git stash drop -q; git branch -qD 'f;x'; git reflog expire --expire=now --all; git gc -q --prune=now") // git cleans the commits up
	again := regexp.MustCompile("the stash .*over nothing, type `(.*?)`\\.").FindStringSubmatch(line())
	if again == nil {
		t.Fatal(line())
	}
	k.sh(again[1])
	k.sh("cd p; git rev-parse 'f;x' | cmp - ../ids 2>&1 | grep -q EOF && git branch -qD 'f;x'")
	k.sh("rm -r " + regexp.MustCompile("from there, delete `([^`]*)`").FindStringSubmatch(said)[1]) // how it ends for who wants it so
	if said := line(); strings.Contains(said, "Deleted") {
		t.Error(said)
	}
}

func TestANameIsNoOption(t *testing.T) {
	k := newKeptTrial(t)
	const git = "git -c user.name=a -c user.email=a@example.com"
	k.sh("cd p; git init -q .; echo a > a; git add -A; " + git + " commit -qm x; " + git + " commit -qm own --allow-empty; git update-ref refs/heads/-M HEAD; git reset -q --hard HEAD~1; echo b > a; echo n > n; " + git + " stash -qu; git symbolic-ref HEAD > ../was")
	k.run(k.trial("cd p; git update-ref -d refs/heads/-M; git stash pop -q; echo more >> a; git reflog expire --expire=now --all", 1), false, allStages...)
	said := strings.Join(ProjectLines(nil, []string{"a-r1"}, []M{util.ReadMap(k.root + "/trial/ajx-reports/p/t/runs/a-r1/state.json")}, false), "\n")
	typed := regexp.MustCompile("over nothing, type `(.*?)`\\.").FindStringSubmatch(said)
	if typed == nil || !strings.Contains(said, "the stash") {
		t.Fatal(said)
	}
	k.sh(typed[1])
	k.sh("cd p; git symbolic-ref HEAD | cmp - ../was; git rev-parse refs/heads/-M")
}

func TestAPoppedStashIsNamedWhileACopyCouldTakeItOut(t *testing.T) {
	k := newKeptTrial(t)
	const git = "git -c user.name=a -c user.email=a@example.com"
	k.sh("cd p; git init -q .; echo a > a; git add -A; " + git + " commit -qm x; for i in 1 2 3 4; do echo $i > s; " + git + " stash -qu; done; echo mine >> a; echo n > n; " + git + " stash -qu; git log -g --format=%H refs/stash > ../ids")
	record := k.run(k.trial("cd p; git stash pop -q; git stash clear", 1), false, allStages...)
	bringBack := func() {
		t.Helper()
		said := spec.KeptWords(record)
		typed := regexp.MustCompile("over nothing, type `(.*?)`\\.").FindStringSubmatch(said)
		if typed == nil || !strings.Contains(said, "the stash") {
			t.Fatal(said)
		}
		k.sh(typed[1] + "; git -C p log -g --format=%H refs/stash | cmp - ids") // in their order
	}
	k.sh("echo more >> p/a; git -C p gc -q --prune=now") // also when git cleaned it up since
	bringBack()
	k.sh("git -C p stash clear; cp " + util.Strings(record["kept"])[0] + "/0/a p/a; rm p/n") // copied back first
	bringBack()
	if said := spec.KeptWords(record); said != "" {
		t.Error(said)
	}
	k.sh("git -C p stash pop -q") // the line on a is there again, so this one is too
	if said := spec.KeptWords(record); !strings.Contains(said, "the stash") || !strings.Contains(said, "decide: a.") {
		t.Error(said)
	}
}

func TestAStashIsNamedWithTheCopyOfAnotherAttempt(t *testing.T) {
	for _, at := range []string{"", "w/"} { // w: a worktree in the project
		t.Run(at, func(t *testing.T) { stashOfAnotherAttempt(t, at) })
	}
}

func stashOfAnotherAttempt(t *testing.T, at string) {
	k := newKeptTrial(t)
	const git = "git -c user.name=a -c user.email=a@example.com"
	k.sh("cd p; git init -q .; echo a > a; git add -A; " + git + " commit -qm x; git worktree add -q -b w w; cd ./" + at + "; echo mine >> a; " + git + " stash -q")
	k.run(k.trial("cd p/"+at+"; echo x >> '"+k.root+"/n'; case $(wc -l < '"+k.root+"/n' | tr -d ' ') in 1) rm a;; 2) git stash pop -q;; 3) echo more >> a;; esac", 3), false, allStages...)
	for _, attempt := range []string{"a-r1", "a-r3"} { // the file is gone in the first, the stash in the second
		record := util.Map(util.ReadMap(k.root + "/trial/ajx-reports/p/t/runs/" + attempt + "/state.json")["project_folder"])
		if said := spec.KeptWords(record); !regexp.MustCompile("the stash .*you copy an earlier .*decide: " + at + "a\\.").MatchString(said) {
			t.Error(attempt, said)
		}
	}
}

func TestOnlyFilesAndFoldersAreCopied(t *testing.T) {
	k := newKeptTrial(t)
	k.sh("cd p; echo a > a; mkdir odd sub; mkfifo pipe; ln -s /dev/null odd/null; ln -s ../pipe odd/way; echo 'gitdir: /' > sub/.git") // no repository: its folder would be the whole disk
	sp, err := spec.Load(k.trial("true", 1), spec.LoadOpts{})
	if err != nil {
		t.Fatal(err)
	}
	want := "the workspace gets a copy of files and folders only, so these of your starting files are not in it: odd/null (a device), odd/way (a named pipe), pipe (a named pipe)"
	if got := spec.LeftOutNotes(sp); len(got) != 1 || got[0] != want {
		t.Errorf("%q", got)
	}
	leaveOut, err := spec.FixtureFilter(sp, k.root+"/copy")
	if err == nil {
		err = copyTree(context.Background(), k.root+"/p", k.root+"/copy", leaveOut)
	}
	if err == nil {
		_, err = spec.OwnCopy(sp, k.root+"/copy", true)
	}
	if err != nil {
		t.Fatal(err)
	}
	k.sh("cd copy; test \"$(find . -type f -o -type l | sort | tr '\\n' ' ')\" = './a ./sub/.git '; test \"$(cat sub/.git)\" = 'gitdir: /'")
}

func TestAMovedProjectIsNotAllBack(t *testing.T) {
	k := newKeptTrial(t)
	k.sh("echo a > p/a; echo b > p/b; git init -q --bare p/x.git; echo 1 > p/x.git/refs/heads/z")
	k.run(k.trial("if test -e n; then rm -r p/x.git/refs p/b; else rm p/x.git/refs/heads/z; echo bad > p/a; fi; touch n", 2), false, allStages...)
	said := ProjectLines(nil, []string{"a-r1", "a-r2"}, []M{util.ReadMap(k.root + "/trial/ajx-reports/p/t/runs/a-r1/state.json"), util.ReadMap(k.root + "/trial/ajx-reports/p/t/runs/a-r2/state.json")}, false)
	if len(said) != 1 || !strings.Contains(said[0], "for you to decide: a, x.git/refs/heads/z. ") { // the second attempt's copies make that repository whole again
		t.Fatal(said)
	}
	folder := regexp.MustCompile("lies under the same names in `([^`]*)/0`").FindStringSubmatch(said[0])[1]
	k.sh("mv p moved; ln -s moved p")
	if said, _ := spec.PutBack(folder); strings.Contains(said, "named is back") || !strings.Contains(said, "for you to decide: a") {
		t.Error(said)
	}
}

func TestAMissingNeighbourTakesNoStepsFromADatabase(t *testing.T) {
	k := newKeptTrial(t)
	k.sh("printf 'SQLite format 3\\0001' > p/a.db; printf '2\\000' > p/a.db-wal; echo text > p/a.db.bak")
	k.run(k.trial("rm p/a.db-wal p/a.db.bak; printf 'SQLite format 3\\0002' > p/a.db", 1), false, allStages...)
	folder := regexp.MustCompile("copy back from `([^`]*)`: a[.]db, a[.]db-wal").FindStringSubmatch(k.lines()[0])[1]
	k.sh("rm " + folder + "/a.db.bak")
	if said := k.lines()[0]; !regexp.MustCompile("copy back from `[^`]*`: a[.]db, a[.]db-wal[.] Copies that ajx kept .*/a[.]db[.]bak[.]").MatchString(said) {
		t.Error(said)
	}
	k.sh("rm " + folder + "/a.db-wal")
	if said := k.lines()[0]; strings.Contains(said, "copy back from") || !strings.Contains(said, "a.db can be a database, and its copy in `"+folder+"` is not whole: ") {
		t.Error(said)
	}
}

func TestTwoDatabasesHaveStepsOfTheirOwn(t *testing.T) {
	k := newKeptTrial(t)
	k.sh("for i in a b; do printf 'SQLite format 3\\0001' > p/$i.db; done; echo a > p/a")
	k.run(k.trial("if test -e n; then printf 'SQLite format 3\\0002' > p/b.db; rm p/a; else printf 'SQLite format 3\\0002' > p/a.db; echo bad > p/a; fi; touch n", 2), false, allStages...)
	states := []M{util.ReadMap(k.root + "/trial/ajx-reports/p/t/runs/a-r1/state.json"), util.ReadMap(k.root + "/trial/ajx-reports/p/t/runs/a-r2/state.json")}
	said := strings.Join(ProjectLines(nil, []string{"a-r1", "a-r2"}, states, false), "\n")
	for _, want := range []string{"open a[.]db again: [^`]*, move a[.]db away, then copy back from `[^`]*/a-r1-[^`]*`: a[.]db[.]", "open b[.]db again: [^`]*, move b[.]db away, then copy back from `[^`]*/a-r2-[^`]*`: b[.]db[.]"} {
		if !regexp.MustCompile(want).MatchString(said) {
			t.Error(said)
		}
	}
	// that a has the damage of the first attempt
	back, err := spec.PutBack(regexp.MustCompile("ajx put-back ([^`]*)").FindStringSubmatch(said)[1])
	if err != nil || strings.Contains(back, "named is back") || !strings.Contains(back, "for you to decide: a, a.db, b.db. ") {
		t.Error(back, err)
	}
}

func TestACopyThatIsMissingIsTold(t *testing.T) {
	k := newKeptTrial(t)
	k.sh("echo a > p/a; echo b > p/b; git init -q --bare p/x.git; echo 1 > p/x.git/refs/heads/a; echo 1 > p/x.git/refs/heads/b")
	k.run(k.trial("rm -r p/a p/b p/x.git", 1), false, allStages...)
	folder := regexp.MustCompile("ajx put-back ([^`]*)").FindStringSubmatch(k.lines()[0])[1]
	k.sh("rm " + folder + "/0/a")
	if said, err := spec.PutBack(folder); err == nil || strings.Contains(said, "is back") || !strings.HasPrefix(said, "Brought back ") ||
		!strings.HasSuffix(err.Error(), "/p/a (its copy is not in the store any more)") || !strings.Contains(said, "Copies that ajx kept are not in `"+folder+"` any more: "+k.root+"/p/a.") {
		t.Error(said, err)
	}
	if text := k.sh("cat p/b p/x.git/refs/heads/a p/x.git/refs/heads/b"); text != "b\n1\n1\n" { // a repository of any name is whole again
		t.Error(text)
	}
	if said := k.lines()[0]; !strings.Contains(said, " any more: ") {
		t.Error(said)
	}
	k.sh("rm p/b; mv " + folder + "/0/b p/b; rm " + folder + "/to; mv " + folder + "/0 " + folder + "/gone") // by hand: that is known again
	if said, err := spec.PutBack(folder); err == nil || strings.Contains(err.Error(), "/p/b") || !strings.Contains(err.Error(), "/p/a (") {
		t.Error(said, err)
	}
	k.sh("echo a > p/a")
	if _, err := RunMatrix(context.Background(), loadSpec(t, k.trial("true", 2)), MatrixOpts{OnlyRuns: []string{"a-r2"}, Stages: allStages, Log: func(string) {}}); err != nil {
		t.Error(err) // a new run does not take it for all back
	}
	k.sh("rm p/a")
	if now := spec.NotBack([]string{folder}, nil, nil); len(now.Left) != 1 {
		t.Error(now)
	}
	k.sh("mv " + folder + "/gone " + folder + "/0; echo '[' > " + folder + "/names")
	if said, err := spec.PutBack(folder); said != "" || err == nil || !strings.Contains(err.Error(), "cannot read all of its copies in `"+folder+"`") {
		t.Error(said, err)
	}
	if said := k.lines()[0]; !strings.Contains(said, "cannot read all of its copies in `"+folder+"`") {
		t.Error(said)
	}
	k.sh("rm -r " + folder)
	if said := k.lines()[0]; strings.Contains(said, "cannot read") {
		t.Error(said)
	}
}

// An ajx was killed after its last command and before it looked: the next run looks, also when it then refuses to go on.
func TestTheNextRunLooksForAKilledOne(t *testing.T) {
	k := newKeptTrial(t)
	k.sh("echo a > p/a")
	path := k.trial("true", 1)
	sp := loadSpec(t, path)
	k.run(path, false, allStages...)
	r := newRun(t, sp, nil)
	look, err := spec.LookAtProject(sp, true)
	if err == nil {
		err = spec.KeptFor(r.OutDir).Keep(look, "", r.Log, r.interrupted)
	}
	if err == nil {
		err = look.Save(filepath.Join(r.RunDir, projectFile))
	}
	util.Map(r.State["project_folder"])["not_looked"] = stoppedBefore
	if err == nil {
		err = r.save()
	}
	if err != nil {
		t.Fatal(err)
	}
	spec.KeptFor(r.OutDir).Closes("")
	k.sh("rm p/a")
	if said := strings.Join(k.lines(), ""); !strings.Contains(said, "The next `ajx run` of this trial looks") {
		t.Error(said)
	}
	fresh := loadSpec(t, path) // a fresh output folder: nobody goes back to that run
	util.Map(fresh["trial"])["output_dir"] = k.root + "/fresh"
	if part := earlierPart(fresh); part == nil || part["unseen"] != true || !strings.Contains(ProjectLine(part), "The next `ajx run` of this trial looks") {
		t.Fatal(part)
	}
	if owed := spec.LooksOwed(k.root + "/p"); len(owed) != 1 {
		t.Fatal(owed)
	}
	looksAgain(fresh, k.root+"/fresh", func(string) {})
	if part := earlierPart(fresh); part == nil || !strings.Contains(ProjectLine(part), "is gone now: a. ") {
		t.Fatal(part)
	}
	var logged []string
	_, err = RunMatrix(context.Background(), loadSpec(t, path), MatrixOpts{DryRun: true, Log: func(line string) { logged = append(logged, line) }})
	if err != nil || !strings.Contains(strings.Join(logged, "\n"), "says how to bring them back") {
		t.Error("it finishes the attempt, and says where the way back is:", err, logged)
	}
	if said := strings.Join(k.lines(), ""); !strings.Contains(said, "is gone now: a. ") || strings.Contains(said, "could not see") {
		t.Error(said)
	}
}

// lines are what `ajx status` says of each attempt.
func (k *keptTrial) lines() []string {
	var lines []string
	for _, file := range strings.Fields(k.sh("find trial -name state.json | sort")) {
		lines = append(lines, ProjectLines(nil, []string{"a"}, []M{util.ReadMap(k.root + "/" + file)}, false)...)
	}
	return lines
}

var allStages = []string{"prepare", "execute", "verify", "teardown", "render"}

// Each attempt's loss is told with its place, whatever came before it, and no command takes away what the person did since.
func TestTheCommandTakesNoWorkAwayWhenItIsTypedAgain(t *testing.T) {
	k := newKeptTrial(t)
	k.sh("echo good > p/a; echo b > p/b; cd p; git init -q .")
	k.run(k.trial("echo bad > p/a; rm p/b", 1), false, allStages...)
	k.putBack(k.lines()[0])
	k.sh("echo work > p/a; git -C p -c user.name=a -c user.email=a@example.com commit -qm x --allow-empty")
	other := func(name, worker string) {
		path := k.trial(worker, 1)
		k.sh("sed -i.old 's/^repetitions/output_dir = \"" + name + "\"\\n&/' trial/trial.toml")
		k.run(path, false, allStages...)
	}
	other("other", "rm -rf p/a p/.git p/b")
	said := k.lines()
	if len(said) != 2 || !strings.Contains(said[0], "is gone now: a, b. ") || !strings.Contains(said[1], "is gone now: .git, a, b. ") {
		t.Fatalf("%q", said)
	}
	k.putBack(said[1])
	if text := k.sh("cat p/a p/b; git -C p log --format=%s"); text != "work\nb\nx\n" {
		t.Error(text)
	}
	k.sh("echo more > p/a; echo mine > p/b; git -C p -c user.name=a -c user.email=a@example.com commit -qm y --allow-empty; git -C p pack-refs --all")
	before := k.tree()
	for _, one := range said {
		if answer := k.putBack(one); fmt.Sprint(k.tree()) != fmt.Sprint(before) || !strings.Contains(answer, "Nothing to bring back") {
			t.Error(answer)
		}
	}
	if said := strings.Join(k.lines(), "\n"); strings.Contains(said, "put-back") || strings.Count(said, "What stood there before lies") != 2 {
		t.Error(said)
	}
	other("third", "true")
	if runs, _ := filepath.Glob(k.root + "/state/ajx/kept/*/runs/*"); len(runs) != 2 {
		t.Error("a copy that is not in the project went", runs)
	}
}

func TestReportsThatGoTakeNoCopyAlong(t *testing.T) {
	stages := allStages
	k := newKeptTrial(t)
	k.sh("echo a > p/a")
	path := k.trial("rm -rf p/a trial/ajx-reports", 1) // git clean, for one
	k.putBack(spec.KeptWords(k.run(path, false, "prepare", "execute")))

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
	k.sh("mv moved state/ajx/kept/" + id) // as of an older ajx, which goes by the path
	if err := util.WriteJSON(k.root+"/state/ajx/kept/"+id+"/of", []any{1, base64.StdEncoding.EncodeToString([]byte(spec.Resolve(util.S(util.Get(sp, "trial", "output_dir")))))}); err != nil {
		t.Fatal(err)
	}
	k.run(path, false, stages...)
	m := regexp.MustCompile("NOTE an earlier run of this trial ended .* lie in `(.*?)`").FindStringSubmatch(strings.Join(k.said, "\n"))
	if m == nil || k.sh("cat "+m[1]+"/a") != "a\n" {
		t.Error(k.said)
	}
}

func TestAfterAStopInTheCopyTheAttemptBeginsAnew(t *testing.T) {
	k := newKeptTrial(t)
	k.sh("echo a > p/a")
	path := k.trial("echo worked > seen", 1)
	k.sh("printf '[[setup]]\\nrun = \"echo setup >> %s/seen-setup\"\\n[[teardown]]\\nrun = \"echo no > %s/seen-teardown\"\\n' '" + k.root + "' '" + k.root + "' >> trial/trial.toml")
	sp, ctx, stop := loadSpec(t, path), context.Context(nil), context.CancelFunc(nil)
	ctx, stop = context.WithCancel(context.Background())
	_, err := RunMatrix(ctx, sp, MatrixOpts{Stages: allStages, Log: func(line string) {
		if k.said = append(k.said, line); strings.HasSuffix(line, "stage prepare: running") {
			stop()
		}
	}})
	state := util.ReadMap(util.S(util.Get(sp, "trial", "output_dir")) + "/runs/a-r1/state.json")
	if !util.Interrupted(err) || len(util.Map(state["stages"])) != 0 || !strings.Contains(strings.Join(k.said, "\n"), "before any command of prepare: the next `ajx run` begins it anew") {
		t.Fatal(err, state["stages"], k.said)
	}
	k.run(path, false, allStages...)
	if text := k.sh("cat seen-setup seen seen-teardown; ls state/ajx/kept"); text != "setup\nworked\nno\n" || len(k.lines()) != 0 {
		t.Error(text, k.lines())
	}
}

func TestAStopTellsTheLossOfEachAttemptAtOnce(t *testing.T) {
	k := newKeptTrial(t)
	k.sh("echo a > p/a")
	path := k.trial("rm p/a trial/trial.toml", 2)
	sp := loadSpec(t, path)
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	_, err := RunMatrix(ctx, sp, MatrixOpts{Stages: allStages, Log: func(line string) {
		if k.said = append(k.said, line); strings.HasSuffix(line, "[a-r2] stage prepare: running") {
			stop()
		}
	}})
	said := strings.Join(k.said, "\n")
	again := "\n`ajx status " + util.S(util.Get(sp, "trial", "output_dir")) + "` says this again. " + path + " is gone too: `ajx run` goes on only when it is back."
	if !util.Interrupted(err) || !strings.Contains(said, " is gone now: a. ") || !strings.HasSuffix(said, again) {
		t.Fatal(err, said)
	}
}

func TestWorkSinceAKillIsWhatComesBack(t *testing.T) {
	k := newKeptTrial(t)
	k.sh("echo a > p/a")
	path := k.trial("true", 1)
	k.sh("printf '[[teardown]]\\nrun = \"rm -r %s/p/a %s/p/new\"\\n' '" + k.root + "' '" + k.root + "' >> trial/trial.toml")
	k.run(path, false, "prepare", "execute")
	r := newRun(t, loadSpec(t, path), nil)
	look, err := spec.LookAtProject(r.Spec, true)
	if err == nil { // as a kill leaves it
		err = spec.KeptFor(r.OutDir).Keep(look, "", r.Log, r.interrupted)
	}
	if err == nil {
		err = look.Save(filepath.Join(r.RunDir, projectFile))
	}
	util.Map(r.State["project_folder"])["not_looked"] = stoppedBefore
	if err == nil {
		err = r.save()
	}
	if err != nil {
		t.Fatal(err)
	}
	spec.KeptFor(r.OutDir).Closes("")
	k.sh("echo work > p/a; echo work > p/new")
	k.run(path, true, "teardown", "render")
	said := strings.Join(k.lines(), "\n")
	if !strings.Contains(said, "a (gone). ") || !strings.Contains(said, " is gone now: a, new. ") {
		t.Fatal(said)
	}
	k.putBack(said)
	if text := k.sh("cat p/a p/new"); text != "work\nwork\n" || !strings.Contains(strings.Join(k.lines(), ""), "for you to decide: a. ") {
		t.Error(text, k.lines())
	}
}
