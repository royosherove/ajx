package runner

// The docker runner must end the container it started: after the time limit,
// after a cancel and on resume. These tests use a stand-in `docker` that
// records its calls. A "container" is a marker file that only `docker rm`
// (or the worker's own exit) removes, as a real container outlives its client.

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/royosherove/ajx/internal/builtin"
	"github.com/royosherove/ajx/internal/plugin"
	"github.com/royosherove/ajx/internal/spec"
	"github.com/royosherove/ajx/internal/util"
)

const standInDocker = `#!/bin/sh
d="$FAKE_DOCKER"
printf '%s\n' "$*" >> "$d/calls"
down() { echo "Cannot connect to the Docker daemon at unix:///var/run/docker.sock." >&2; exit 1; }
case "$1" in
context) echo here ;;
image)
  [ -e "$d/image-fails" ] && down
  cat "$d/image" 2>/dev/null || echo sha256:one ;;
create)
  [ -e "$d/create-fails" ] && { echo "Error response from daemon: Conflict. The container name is already in use." >&2; exit 125; }
  id=$(printf '%064x' $$)
  shift; seen=; : > "$d/$id.argv"
  for a; do
    [ -n "$seen" ] && printf '%s\n' "$a" >> "$d/$id.argv"
    [ "$a" = "img:1" ] && seen=1
  done
  echo '{"Status":"created","StartedAt":"0001-01-01T00:00:00Z"}' > "$d/$id.state"
  : > "$d/$id.alive"; echo "$id" ;;
start)
  id=$4; set --
  while IFS= read -r line; do set -- "$@" "$line"; done < "$d/$id.argv"
  [ -e "$d/no-program" ] && { echo "Error response from daemon: exec: no such program in the image" >&2; exit 127; }
  echo '{"Status":"running","Running":true,"StartedAt":"2026-01-01T00:00:00Z"}' > "$d/$id.state"
  ran() { "$@"; echo "{\"Status\":\"exited\",\"ExitCode\":$?,\"StartedAt\":\"2026-01-01T00:00:00Z\"}" > "$d/$id.new"; mv "$d/$id.new" "$d/$id.state"; }
  if [ -e "$d/cut" ]; then # the connection is lost, the container goes on
    # exec: a dash that runs a function with its output elsewhere keeps the old output open, so the client would not end.
    # The worker ends once ajx has asked for its state three times, however slow the machine is.
    ( exec > /dev/null 2>&1
      n=0; while [ $n -lt 600 ] && [ "$(grep -c 'json .State' "$d/calls")" -lt 3 ]; do n=$((n+1)); sleep 0.05; done
      ran "$@" ) &
    echo "error waiting for container: unexpected EOF" >&2; exit 0
  fi
  ran "$@"; exit "$(sed 's/.*ExitCode":\([0-9]*\).*/\1/' "$d/$id.state")" ;;
container)
  [ -e "$d/down" ] && down
  [ -e "$d/lost" ] && [ "$4" != "{{.Id}}" ] && down
  [ -e "$d/$5.alive" ] && { [ "$4" = "{{.Id}}" ] && echo "$5" || cat "$d/$5.state"; exit 0; }
  echo "Error response from daemon: No such container: $5" >&2; exit 1 ;;
rm)
  [ -e "$d/down" ] && down
  [ -e "$d/stuck" ] && { echo "Error response from daemon: cannot remove container" >&2; exit 1; }
  rm -f "$d/$4.alive" ;;
esac
`

// fakeDocker puts the stand-in first on PATH and returns its state folder.
func fakeDocker(t *testing.T) string {
	t.Helper()
	dir := resolvePath(t.TempDir())
	if err := os.WriteFile(filepath.Join(dir, "docker"), []byte(standInDocker), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAKE_DOCKER", dir)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return dir
}

func dockerTrial(t *testing.T, tmp, harness, trialExtra string) M {
	t.Helper()
	path := writeTrial(t, tmp, "[runner]\ntype = \"docker\"\nimage = \"img:1\"\nargs = [\"--name\", \"mine\"]\n",
		"[[cells]]\nid = \"f\"\nharness = \""+harness+"\"\n")
	text := strings.Replace(readFile(t, path), "product = \"p\"\n", "product = \"p\"\n"+trialExtra, 1)
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	return loadSpec(t, path)
}

func liveContainers(t *testing.T, dir string) []string {
	t.Helper()
	found, err := filepath.Glob(filepath.Join(dir, "*.alive"))
	if err != nil {
		t.Fatal(err)
	}
	return found
}

func dockerCalls(t *testing.T, dir string) string {
	t.Helper()
	return readFile(t, filepath.Join(dir, "calls"))
}

func shortDockerStop(t *testing.T) {
	t.Helper()
	old := builtin.DockerStopWait
	builtin.DockerStopWait = time.Second
	t.Cleanup(func() { builtin.DockerStopWait = old })
}

func TestDockerRunnerRunThatEndsByItselfLeavesNoContainer(t *testing.T) {
	dir := fakeDocker(t)
	tmp := resolvePath(t.TempDir())
	r := newRun(t, dockerTrial(t, tmp, "fake", ""), nil)
	if _, err := r.Go(context.Background(), []string{"prepare", "execute", "teardown"}, false); err != nil {
		t.Fatal(err)
	}
	if r.Status("execute") != "done" || util.Get(r.State, "execute", "stop_reason") != "exit" {
		t.Fatalf("execute %v", r.State["execute"])
	}
	if !strings.Contains(readFile(t, filepath.Join(r.RunDir, "execute.raw.jsonl")), "fake-run") {
		t.Fatal("the worker's output was not captured through the container")
	}
	calls := dockerCalls(t, dir)
	if !strings.Contains(calls, "create -i ") || !strings.Contains(calls, " --name mine img:1 sh -c ") ||
		!strings.Contains(calls, "start -a -i ") {
		t.Fatalf("the trial's own options must reach docker create:\n%s", calls)
	}
	if strings.Count(calls, "\nrm ") != 1 || len(liveContainers(t, dir)) != 0 {
		t.Fatalf("a container that ended is removed once ajx knows how it ended:\n%s", calls)
	}
	if exists(filepath.Join(r.RunDir, "runner.container.json")) {
		t.Fatal("the container record must go once the container is confirmed gone")
	}
}

func TestDockerRunnerTimeLimitRemovesItsContainer(t *testing.T) {
	dir := fakeDocker(t)
	tmp := resolvePath(t.TempDir())
	r := newRun(t, dockerTrial(t, tmp, "fake-slow", "timeout_seconds = 1\n"), nil)
	if _, err := r.Go(context.Background(), []string{"prepare", "execute", "teardown"}, false); err != nil {
		t.Fatal(err)
	}
	if r.Status("execute") != "done" || util.Get(r.State, "execute", "stop_reason") != "timeout" {
		t.Fatalf("execute %v", r.State["execute"])
	}
	stop := util.Map(util.Get(r.State, "execute", "runner_stop"))
	id := util.S(stop["container"])
	if stop["confirmed"] != true || stop["status"] != "removed" || len(id) != 64 {
		t.Fatalf("runner_stop %v", stop)
	}
	// Removed by the exact id docker create returned, never by a name or a filter.
	if calls := dockerCalls(t, dir); !strings.Contains(calls, "rm -f -v "+id+"\n") || strings.Contains(calls, "rm -f -v mine") ||
		strings.Contains(calls, "prune") || strings.Contains(calls, "--filter") {
		t.Fatalf("calls:\n%s", calls)
	}
	if left := liveContainers(t, dir); len(left) != 0 {
		t.Fatalf("container left after the time limit: %v", left)
	}
}

func TestDockerRunnerCancelRemovesItsContainer(t *testing.T) {
	dir := fakeDocker(t)
	tmp := resolvePath(t.TempDir())
	r := newRun(t, dockerTrial(t, tmp, "fake-slow", ""), nil)
	stubExtract(r)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		waitWorkspaceFile(filepath.Join(tmp, "ws"), "child.pid", 20*time.Second)
		cancel()
	}()
	if _, err := r.Go(ctx, nil, false); !util.Interrupted(err) {
		t.Fatalf("want interruption, got %v", err)
	}
	if left := liveContainers(t, dir); len(left) != 0 {
		t.Fatalf("container left after the cancel: %v", left)
	}
	if !strings.Contains(dockerCalls(t, dir), "\nrm -f -v ") {
		t.Fatal("the cancel did not remove the container")
	}
	if !workerEnded(r.State) {
		t.Fatalf("worker_cleanup %v", r.State["worker_cleanup"])
	}
}

func TestDockerRunnerCancelBeforeTheStartStillRemovesTheCreatedContainer(t *testing.T) {
	dir := fakeDocker(t)
	tmp := resolvePath(t.TempDir())
	r := newRun(t, dockerTrial(t, tmp, "fake-slow", ""), nil)
	stubExtract(r)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { // cancel as soon as docker create was called
		for i := 0; i < 20000 && !strings.Contains(readFileQuiet(filepath.Join(dir, "calls")), "create "); i++ {
			time.Sleep(time.Millisecond)
		}
		cancel()
	}()
	if _, err := r.Go(ctx, nil, false); !util.Interrupted(err) {
		t.Fatalf("want interruption, got %v", err)
	}
	if left := liveContainers(t, dir); len(left) != 0 {
		t.Fatalf("container left after a cancel at the start: %v\n%s", left, dockerCalls(t, dir))
	}
}

func TestCleanupEndsTheContainerAlsoWhenTheRunnerIsOutOfTheTrialFile(t *testing.T) {
	dir := fakeDocker(t)
	shortDockerStop(t)
	tmp := resolvePath(t.TempDir())
	r := newRun(t, dockerTrial(t, tmp, "fake-slow", "timeout_seconds = 1\n"), nil)
	stubExtract(r)
	stuck := filepath.Join(dir, "stuck")
	_ = os.WriteFile(stuck, nil, 0o644)
	_, _ = r.Go(context.Background(), nil, false)
	if _ = os.Remove(stuck); len(liveContainers(t, dir)) != 1 {
		t.Fatal("no container is left")
	}
	path := util.S(r.Spec["path"])
	text := strings.Replace(readFile(t, path), "[runner]\ntype = \"docker\"\nimage = \"img:1\"\nargs = [\"--name\", \"mine\"]\n", "", 1) + "[env]\nDOCKER_HOST = \"unix:///another\"\n"
	// That other docker knows nothing of the container, and is not believed.
	other := strings.Replace(standInDocker, `case "$1" in`, "[ -z \"$DOCKER_HOST\" ] && [ \"$DOCKER_CONTEXT\" = here ] || { echo 'No such container' >&2; exit 1; }\ncase \"$1\" in", 1)
	if err := os.WriteFile(filepath.Join(dir, "docker"), []byte(other), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	sp, err := spec.Load(path, spec.LoadOpts{CleanupOnly: true})
	if err != nil || util.Get(sp, "runner", "image") != nil {
		t.Fatal(err, sp["runner"])
	}
	if _, err := newRun(t, sp, nil).Go(context.Background(), []string{"teardown", "release", "archive"}, false); err != nil || len(liveContainers(t, dir)) != 0 {
		t.Fatalf("%v, left %v", err, liveContainers(t, dir))
	}
}

func TestDockerRunnerSaysSoWhenTheContainerCannotBeStoppedAndStopsItOnResume(t *testing.T) {
	for _, name := range []string{"stuck", "down", "stuck, and its record went with the reports", "stuck, and it was the journey call's"} {
		mode, _, gone := strings.Cut(name, ", ")
		t.Run(name, func(t *testing.T) {
			dir := fakeDocker(t)
			shortDockerStop(t)
			tmp := resolvePath(t.TempDir())
			sp := dockerTrial(t, tmp, "fake-slow", "timeout_seconds = 1\n")
			var logs []string
			r := newRun(t, sp, func(s string) { logs = append(logs, s) })
			stubExtract(r)
			if err := os.WriteFile(filepath.Join(dir, mode), nil, 0o644); err != nil {
				t.Fatal(err)
			}
			_, err := r.Go(context.Background(), nil, false)
			var unconfirmed *ProcessRecoveryError
			if !errors.As(err, &unconfirmed) || !strings.Contains(err.Error(), "could not confirm that the worker's container") {
				t.Fatalf("want a plain cleanup failure, got %v", err)
			}
			if r.Status("execute") != "error" || util.Get(r.State, "worker_cleanup", "confirmed") != false ||
				r.Status("teardown") == "done" {
				t.Fatalf("stages %v cleanup %v", statuses(r.State), r.State["worker_cleanup"])
			}
			if text := strings.Join(logs, "\n"); !strings.Contains(text, "`docker --context here rm -f ") {
				t.Fatalf("the person is not told how to remove it:\n%s", text)
			}
			if len(liveContainers(t, dir)) != 1 {
				t.Fatal("the stand-in container should still be there")
			}
			// Docker answers again: the same command ends the recorded container, then tears down.
			if err := os.Remove(filepath.Join(dir, mode)); err != nil {
				t.Fatal(err)
			}
			if gone { // the note of its launch lies beside the reports
				was := util.LeftDir
				util.LeftDir = t.TempDir()
				t.Cleanup(func() { util.LeftDir = was })
				note, file := util.ReadMap(r.processRecordPath()), filepath.Join(r.RunDir, "runner.container.json")
				note["container"] = util.ReadMap(file)
				folder := filepath.Join(util.LeftDir, fmt.Sprintf(".ajx-left-%d", os.Geteuid()))
				if strings.Contains(name, "journey") { // the worker itself is on record as ended
					state := util.ReadMap(filepath.Join(r.RunDir, "state.json"))
					state["worker_cleanup"] = M{"status": util.WorkerUnproven, "confirmed": runtime.GOOS == "linux"} // see workerEnded
					note["token"] = strings.Repeat("b", 64)
					if err := errors.Join(util.WriteJSON(filepath.Join(r.RunDir, "state.json"), state), util.WriteJSON(filepath.Join(r.RunDir, "narrate.process.json"), note)); err != nil {
						t.Fatal(err)
					}
				}
				if err := errors.Join(os.Mkdir(folder, 0o700), util.WriteJSON(filepath.Join(folder, util.LeftName("out", util.S(note["token"]))), note), os.Remove(file)); err != nil {
					t.Fatal(err)
				}
			}
			again := newRun(t, sp, nil)
			stubExtract(again)
			if _, err := again.Go(context.Background(), nil, false); err != nil {
				t.Fatal(err)
			}
			if len(liveContainers(t, dir)) != 0 || !workerEnded(again.State) ||
				again.Status("teardown") != "done" {
				t.Fatalf("resume left %v, cleanup %v, stages %v", liveContainers(t, dir), again.State["worker_cleanup"], statuses(again.State))
			}
		})
	}
}

// The note of the launch has the container too: the printed rm names it, or a cleanup would ask for that container again.
func TestThePrintedRmTakesTheNoteOfTheLaunchToo(t *testing.T) {
	was := util.LeftDir
	util.LeftDir = t.TempDir()
	t.Cleanup(func() { util.LeftDir = was })
	run, launch := resolvePath(t.TempDir()), M{"token": strings.Repeat("b", 64)}
	note := filepath.Join(util.LeftDir, fmt.Sprintf(".ajx-left-%d", os.Geteuid()), util.LeftName("out", util.S(launch["token"])))
	record := filepath.Join(run, "runner.container.json")
	if err := errors.Join(os.Mkdir(filepath.Dir(note), 0o700), util.WriteJSON(note, launch), util.WriteJSON(filepath.Join(run, "narrate.process.json"), launch), os.WriteFile(record, []byte("{"), 0o600)); err != nil {
		t.Fatal(err)
	}
	if _, words := containerLeft(run); !strings.HasSuffix(words, "type `rm "+record+" "+note+"`") {
		t.Error(words)
	}
}

func TestDockerRunnerReportsAFailedCreateInDockersWords(t *testing.T) {
	dir := fakeDocker(t)
	tmp := resolvePath(t.TempDir())
	r := newRun(t, dockerTrial(t, tmp, "fake", ""), nil)
	if err := os.WriteFile(filepath.Join(dir, "create-fails"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Go(context.Background(), []string{"prepare", "execute", "teardown"}, false); err != nil {
		t.Fatal(err)
	}
	problem := util.S(util.Get(r.State, "stages", "execute", "error"))
	if r.Status("execute") != "error" || !strings.Contains(problem, "docker create did not give a container") ||
		!strings.Contains(problem, "name is already in use") {
		t.Fatalf("execute %v: %s", r.Status("execute"), problem)
	}
	if strings.Contains(dockerCalls(t, dir), "\nrm ") {
		t.Fatal("nothing was created, so nothing may be removed")
	}
}

// Docker repeats a line of an --env-file that it does not take, value and all.
func TestDockerRunnerShowsNoLineOfAnEnvFile(t *testing.T) {
	for _, c := range []struct{ name, file, says, want string }{
		{"a wrong line", "A=1\nPASSWORD: GSECRET73\n", "", "docker does not take line 2 of FILE: it has a space or a tab, and no `=`"},
		{"a right file", "PASSWORD=GSECRET73 and more\n", "", ""},
		// docker is a script with other rights, or the file was changed since
		{"docker's answer", "A=1\n", "docker: poorly formatted environment: variable 'PASSWORD: GSECRET73' contains whitespaces.",
			"docker may not take a line of FILE: its answer can repeat the line"},
		{"a cut answer about a file that ajx cannot read", "", strings.Repeat("x", 700) + "GSECRET73'.", "docker may not take a line of FILE: its answer can repeat the line"},
		{"no file", "", "docker: open box.env: no such file or directory.", "docker: open box.env: no such file or directory."},
		{"no image", "A=1\n", "Error response from daemon: No such image: img:1", "Error response from daemon: No such image: img:1"},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir, tmp := fakeDocker(t), resolvePath(t.TempDir())
			file := filepath.Join(tmp, "box.env")
			if c.file != "" {
				if err := os.WriteFile(file, []byte(c.file), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if c.says != "" {
				if err := os.WriteFile(filepath.Join(dir, "docker"), []byte("#!/bin/sh\n[ \"$1\" = create ] && echo '"+strings.ReplaceAll(c.says, "'", `'\''`)+"' >&2\nexit 125\n"), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			sp := dockerTrial(t, tmp, "fake", "")
			util.Map(sp["runner"])["args"] = []any{"--env-file=" + file}
			r := newRun(t, sp, nil)
			if _, err := r.Go(context.Background(), []string{"prepare", "execute", "teardown"}, false); err != nil {
				t.Fatal(err)
			}
			got := util.S(util.Get(r.State, "stages", "execute", "error"))
			if want := strings.ReplaceAll(c.want, "FILE", file); !strings.Contains(got, want) || want == "" && got != "" {
				t.Errorf("execute: %s", got)
			}
			if err := filepath.WalkDir(r.RunDir, func(path string, e fs.DirEntry, err error) error {
				if err == nil && e.Type().IsRegular() && strings.Contains(readFile(t, path), "GSECRET73") {
					t.Errorf("%s shows the value", path)
				}
				return err
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestALineOfAnEnvFileThatDockerRepeatsIsOnlyInTheRawOutput(t *testing.T) {
	const said = "docker: poorly formatted environment: variable 'PASSWORD: GSECRET73' contains whitespaces."
	for script, limit := range map[string]int{`echo starting; echo "` + said + `"`: 60, `echo "` + said + `"; sleep 60`: 2} { // the last: the time limit
		tmp := resolvePath(t.TempDir())
		if err := os.WriteFile(tmp+"/w.sh", []byte(script), 0o644); err != nil {
			t.Fatal(err)
		}
		path := writeTrial(t, tmp, "[runner]\ntype = \"wrapper\"\nprefix = [\"sh\", \""+tmp+"/w.sh\"]\n[adapters.worker]\nexecute = [\"true\"]\n", "[[cells]]\nid = \"f\"\nharness = \"worker\"\n")
		text := strings.Replace(readFile(t, path), "product = \"p\"\n", fmt.Sprintf("product = \"p\"\ntimeout_seconds = %d\n", limit), 1)
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		r := newRun(t, loadSpec(t, path), nil)
		if _, err := r.Go(context.Background(), []string{"prepare", "execute", "teardown", "normalize"}, false); err != nil {
			t.Fatal(err)
		}
		var kept []string
		if err := filepath.WalkDir(r.RunDir, func(path string, e fs.DirEntry, err error) error {
			if err == nil && e.Type().IsRegular() && strings.Contains(readFile(t, path), "GSECRET73") {
				kept = append(kept, e.Name())
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if digest := readFile(t, filepath.Join(r.RunDir, "digest.md")); strings.Join(kept, " ") != "execute.raw.jsonl" || !strings.Contains(digest, "variable '<redacted>' contains whitespaces") {
			t.Errorf("%s: %v\n%s", script, kept, digest)
		}
	}
}

// A worker without an end of its own is no failed worker: its checks are not made.
func TestDockerRunnerAsksDockerHowTheWorkerEnded(t *testing.T) {
	for _, c := range []struct {
		mode, status, exit, problem string
		waits                       bool
	}{
		{mode: "cut", status: "done", exit: "0", waits: true},
		{mode: "no-program", status: "error", problem: "the worker never started in its container: Error response from daemon: exec: no such program"},
		{mode: "lost", status: "error", problem: "Docker gave no answer for"},
	} {
		t.Run(c.mode, func(t *testing.T) {
			dir := fakeDocker(t)
			old := builtin.DockerLostWait
			builtin.DockerLostWait = 500 * time.Millisecond
			t.Cleanup(func() { builtin.DockerLostWait = old })
			tmp := resolvePath(t.TempDir())
			path := writeTrial(t, tmp, "[runner]\ntype = \"docker\"\nimage = \"img:1\"\n[adapters.w]\nexecute = [\"sh\", \"-c\", \"echo whole > out\"]\n"+
				"[[verify]]\nname = \"whole\"\nrun = \"grep whole out\"\n", "[[cells]]\nid = \"f\"\nharness = \"w\"\n")
			var logs []string
			r := newRun(t, loadSpec(t, path), func(s string) { logs = append(logs, s) })
			if err := os.WriteFile(filepath.Join(dir, c.mode), nil, 0o644); err != nil {
				t.Fatal(err)
			}
			if _, err := r.Go(context.Background(), []string{"prepare", "execute", "verify", "teardown"}, false); err != nil {
				t.Fatal(err)
			}
			if r.Status("execute") != c.status || c.exit != "" && fmt.Sprint(util.Get(r.State, "execute", "exit_code")) != c.exit {
				t.Fatalf("execute %v: %v", r.Status("execute"), r.State["execute"])
			}
			verify, text := util.ReadMap(filepath.Join(r.RunDir, "verify.json")), strings.Join(logs, "\n")
			if c.waits {
				if verify["outcome"] != "succeeded" || !strings.Contains(text, "the worker still runs in its container") ||
					util.Get(r.State, "execute", "docker_note") == nil {
					t.Fatalf("half-made work was judged, or the person was not told: %v\n%s", verify, text)
				}
			} else if verify["outcome"] != "not_run" || !strings.Contains(fmt.Sprint(verify["checks"]), "could not check: "+c.problem) ||
				!strings.Contains(text, c.problem) {
				t.Fatalf("%v\n%s", verify, text)
			}
			if left := liveContainers(t, dir); len(left) != 0 {
				t.Fatalf("left %v", left)
			}
		})
	}
}

func TestDockersWordsNameNoKnownSecret(t *testing.T) {
	util.NoteSecret("DT_TOKEN", "tok-docker-truth-1", 1)
	var said string
	(&plugin.Ctx{Log: func(text string) { said = text }}).Say(`exec: "tok-docker-truth-1": not found`)
	if said != `exec: "<redacted>": not found` {
		t.Fatal(said)
	}
}

func TestDockerRunnerRefusesARestartPolicy(t *testing.T) {
	dir := fakeDocker(t)
	tmp := resolvePath(t.TempDir())
	path := writeTrial(t, tmp, "[runner]\ntype = \"docker\"\nimage = \"img:1\"\nargs = [\"--rm\", \"--restart=always\"]\n", "[[cells]]\nid = \"f\"\nharness = \"fake\"\n")
	r := newRun(t, loadSpec(t, path), nil)
	if _, err := r.Go(context.Background(), []string{"prepare", "execute", "teardown"}, false); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(util.S(util.Get(r.State, "stages", "execute", "error")), "takes no restart policy (always)") ||
		strings.Contains(readFileQuiet(filepath.Join(dir, "calls")), "create ") {
		t.Fatalf("%v", r.State["stages"])
	}
}

// With AJX_TEST_CONTAINER_IMAGE set, the same two endings against the real
// docker: the worker is a plain `sleep`, which ignores SIGTERM as process 1.
func TestRealDockerRunnerRemovesItsContainer(t *testing.T) {
	image := os.Getenv("AJX_TEST_CONTAINER_IMAGE")
	if image == "" {
		t.Skip("set AJX_TEST_CONTAINER_IMAGE to opt into real Docker")
	}
	gone := func(t *testing.T, name string) {
		t.Helper()
		out, err := exec.Command("docker", "container", "inspect", "--format", "{{.State.Status}}", name).CombinedOutput()
		if err == nil {
			_ = exec.Command("docker", "rm", "-f", "-v", name).Run() // the exact name this test chose
			t.Fatalf("container %s is still there: %s", name, out)
		}
		if !strings.Contains(strings.ToLower(string(out)), "no such container") {
			t.Fatalf("docker did not answer: %s", out)
		}
	}
	trial := func(t *testing.T, name, extra string) *Run {
		tmp := resolvePath(t.TempDir())
		path := writeTrial(t, tmp, "[runner]\ntype = \"docker\"\nimage = \""+image+"\"\nargs = [\"--name\", \""+name+"\"]\n"+
			"[adapters.sleeper]\nexecute = [\"sh\", \"-c\", \"echo up; exec sleep 300\"]\n",
			"[[cells]]\nid = \"f\"\nharness = \"sleeper\"\n")
		text := strings.Replace(readFile(t, path), "product = \"p\"\n", "product = \"p\"\n"+extra, 1)
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		r := newRun(t, loadSpec(t, path), nil)
		stubExtract(r)
		return r
	}
	name := func() string { return fmt.Sprintf("ajx-test-runner-%d-%d", os.Getpid(), time.Now().UnixNano()) }
	t.Run("time limit", func(t *testing.T) {
		n := name()
		r := trial(t, n, "timeout_seconds = 3\n")
		if _, err := r.Go(context.Background(), []string{"prepare", "execute", "teardown"}, false); err != nil {
			t.Fatal(err)
		}
		if util.Get(r.State, "execute", "stop_reason") != "timeout" || util.Get(r.State, "execute", "runner_stop", "status") != "removed" {
			t.Fatalf("execute %v", r.State["execute"])
		}
		gone(t, n)
	})
	t.Run("cancel", func(t *testing.T) {
		n := name()
		r := trial(t, n, "")
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		go func() {
			for i := 0; i < 600 && !strings.Contains(readFileQuiet(filepath.Join(r.RunDir, "execute.raw.jsonl")), "up"); i++ {
				time.Sleep(50 * time.Millisecond)
			}
			cancel()
		}()
		if _, err := r.Go(ctx, nil, false); !util.Interrupted(err) {
			t.Fatalf("want interruption, got %v", err)
		}
		gone(t, n)
	})
}

// An attempt is the answer about the image its worker ran in, not about what
// the tag leads to later.
func TestDockerRunnerRebuiltImageIsAnotherOne(t *testing.T) {
	dir := fakeDocker(t)
	sp := dockerTrial(t, resolvePath(t.TempDir()), "fake", "")
	stages := []string{"prepare", "execute", "teardown"}
	run := func() (said []string, err error) {
		_, err = RunMatrix(context.Background(), sp, MatrixOpts{Stages: stages, Log: func(line string) {
			if strings.Contains(line, "cannot tell") {
				said = append(said, line)
			}
		}})
		return said, err
	}
	put := func(name, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		if said, err := run(); err != nil || len(said) != 0 {
			t.Fatalf("%v %v", said, err)
		}
		stages = []string{"verify"}
	}
	if got := Images(sp); len(got) != 1 || got[0] != "img:1 (sha256:one)" {
		t.Fatalf("recorded %v", got)
	}
	put("image", "sha256:two\n")
	if _, err := run(); err == nil || !strings.Contains(err.Error(), "f-r1: img:1 sha256:one -> sha256:two") {
		t.Fatalf("not refused: %v", err)
	} else if strings.Contains(err.Error(), "still owed") || !ImageRefused(sp) {
		t.Fatalf("no cleanup is open: %v", err)
	}
	put("image-fails", "")
	if ImageRefused(sp) {
		t.Fatal("a docker that gives no answer refuses nothing")
	}
	if said, err := run(); err != nil || len(said) != 1 || !strings.Contains(said[0], "docker does not name it now: Cannot connect to the Docker daemon") {
		t.Fatalf("docker down: %v %v", said, err)
	}
	os.Remove(filepath.Join(dir, "image-fails"))
	os.Remove(filepath.Join(util.S(util.Get(sp, "trial", "output_dir")), "runs", "f-r1", builtin.ImageRecord))
	if said, err := run(); err != nil || len(said) != 1 || !strings.Contains(said[0], "its id was not recorded") {
		t.Fatalf("an older ajx: %v %v", said, err)
	}
}
