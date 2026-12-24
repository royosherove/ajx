package parity

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/royosherove/ajx/internal/util"
)

// TestParityAStopInACopyAsksAboutARunOfAnOlderAjx: an older ajx wrote no folder into its lock. In a
// copy (cp -r) of the folder, made while the run went on, the page says so; Stop and Restart end
// nothing before the person said yes to that run. In the run's own folder it is the same one question.
func TestParityAStopInACopyAsksAboutARunOfAnOlderAjx(t *testing.T) {
	said := map[string]string{}
	for _, impl := range []string{"py", "go"} {
		base := realpath(t.TempDir())
		first, second := filepath.Join(base, "first"), filepath.Join(base, "second")
		copyTree(t, example("console-demo"), first)
		text := fmt.Sprintf(deadWorkerTrial, filepath.Join(realpath(t.TempDir()), "ws"), 60, "echo $$ > "+filepath.Join(base, "worker.pid")+"; exec sleep 60")
		if err := os.WriteFile(filepath.Join(first, "trial.toml"), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		argv := []string{goBin}
		if impl == "py" {
			argv = []string{python, "-I", filepath.Join(root, "skills", "ajx", "bin", "ajx")}
		}
		run := exec.Command(argv[0], append(argv[1:], "run", filepath.Join(first, "trial.toml"), "--no-synthesis")...)
		run.Dir, run.Env = base, env()
		if err := run.Start(); err != nil {
			t.Fatal(err)
		}
		ended := make(chan struct{})
		go func() { _ = run.Wait(); close(ended) }()
		t.Cleanup(func() {
			select {
			case <-ended:
			default:
				_ = run.Process.Signal(syscall.SIGINT)
				<-ended
			}
		})
		for i := 0; i < 600; i++ {
			if data, _ := os.ReadFile(filepath.Join(base, "worker.pid")); len(data) > 0 {
				break
			}
			time.Sleep(50 * time.Millisecond)
		}
		lock := filepath.Join(first, "out", ".lock")
		record := util.ReadMap(lock)
		delete(record, "place")
		data, _ := json.Marshal(record)
		if err := os.WriteFile(lock, data, 0o644); err != nil { // the same file: ajx holds it
			t.Fatal(err)
		}
		if err := os.CopyFS(second, os.DirFS(first)); err != nil {
			t.Fatal(err)
		}
		pid := fmt.Sprint(run.Process.Pid)
		call := func(link []string, path string, body util.M) (int, util.M) {
			method, data := "GET", []byte(nil)
			if body != nil {
				method = "POST"
				data, _ = json.Marshal(body)
			}
			req, _ := http.NewRequest(method, link[1]+path, bytes.NewReader(data))
			req.Header.Set("X-AJX-Token", link[2])
			req.Header.Set("Content-Type", "application/json")
			res, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer res.Body.Close()
			var doc util.M
			_ = json.NewDecoder(res.Body).Decode(&doc)
			return res.StatusCode, doc
		}
		var link []string
		for _, folder := range []string{first, second} {
			trial := filepath.Join(folder, "trial.toml")
			opened := runCLI(t, impl, base, "console", "open", trial, "--no-open")
			link = regexp.MustCompile(`(http://[0-9.:]+)/#token=([^\s&]+)`).FindStringSubmatch(opened.stdout + opened.stderr)
			if link == nil {
				t.Fatalf("%s: no console link\n%s", impl, opened.stderr)
			}
			t.Cleanup(func() { runCLI(t, impl, base, "console", "stop", trial) })
			_, state := call(link, "/api/state", nil)
			shown := util.S(util.Get(state, "process", "unplaced"))
			for path, body := range map[string]util.M{"/api/stop": {}, "/api/restart": {"mode": "fresh-folder", "plan": util.Get(state, "plan", "sha")}} {
				code, answer := call(link, path, body)
				if code != 409 || util.S(util.Get(answer, "unplaced", "run")) != pid || util.S(answer["error"]) != "Nothing was stopped. "+shown {
					t.Errorf("%s, %s %s: %d %v; the page says %q", impl, filepath.Base(folder), path, code, answer, shown)
				}
			}
			if text := strings.NewReplacer("process "+pid, "process N", base, "BASE").Replace(shown); said[filepath.Base(folder)] == "" {
				said[filepath.Base(folder)] = text
			} else if said[filepath.Base(folder)] != text {
				t.Errorf("the CLIs say %q and %q", said[filepath.Base(folder)], text)
			}
		}
		select {
		case <-ended:
			t.Fatalf("%s: a stop that asks ended the run", impl)
		case <-time.After(500 * time.Millisecond):
		}
		if code, answer := call(link, "/api/stop", util.M{"unplaced_ok": pid}); code != 200 {
			t.Errorf("%s: after the yes: %d %v", impl, code, answer)
		}
		select {
		case <-ended:
		case <-time.After(30 * time.Second):
			t.Errorf("%s: the run goes on after the yes", impl)
		}
	}
}
