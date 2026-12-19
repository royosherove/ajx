package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/royosherove/ajx/internal/util"
)

// offlineDoctorFixture is a trial whose model identity, task identity and
// preflight commands each leave a marker file when they run.
func offlineDoctorFixture(t *testing.T, version string) (string, string) {
	t.Helper()
	marks := t.TempDir()
	touch := func(name string) string { return "/usr/bin/touch " + filepath.Join(marks, name) }
	path := headlessDoctorFixture(t, `['/bin/sh','-c','`+touch("model")+`; echo synthetic-identity']`, version, "", "")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	text := strings.Replace(string(data), "prompt_file='task-prompt.md'\n",
		"prompt_file='task-prompt.md'\nidentity_cmd='"+touch("task")+"; echo task-identity'\n", 1)
	text += "[[preflight]]\nname='reach'\nrun='" + touch("preflight") + "'\n"
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return path, marks
}

func TestDoctorOfflineSkipsSignInChecksAndNeverSaysReady(t *testing.T) {
	offline(t)
	path, marks := offlineDoctorFixture(t, "#!/bin/sh\necho synthetic-v1\n")
	code, text, diagnostic := run(t, "doctor", path, "--offline")
	if code != 0 {
		t.Fatalf("%d %s %s", code, text, diagnostic)
	}
	if left, _ := os.ReadDir(marks); len(left) != 0 {
		t.Fatalf("offline doctor ran a sign-in, identity or preflight command: %v\n%s", left, text)
	}
	last := strings.Split(strings.TrimSpace(text), "\n")
	verdict := last[len(last)-1]
	if strings.Contains(text, "READY") || !strings.HasPrefix(verdict, "CONFIG OK, SIGN-IN NOT CHECKED:") {
		t.Fatalf("offline verdict must not claim readiness: %q\n%s", verdict, text)
	}
	for _, want := range []string{
		"    SKIPPED (--offline) reporter: model sign-in",
		"    SKIPPED (--offline) reporter: model identity",
		"    SKIPPED (--offline) worker: model sign-in",
		"    SKIPPED (--offline) worker: model identity",
		"    SKIPPED (--offline) worker: task identity",
		"    SKIPPED (--offline) worker: task identity in the verify/teardown shell",
		"    SKIPPED (--offline) worker: preflight reach",
	} {
		if !strings.Contains(text, want+"\n") {
			t.Errorf("missing %q in\n%s", want, text)
		}
	}
	code, out, diagnostic := run(t, "doctor", path, "--offline", "--json")
	doc := decode(t, out)
	if code != 0 || doc["offline"] != true || doc["config_ok"] != true || doc["exit_code"] != float64(0) {
		t.Fatalf("%d %s %s", code, out, diagnostic)
	}
	if ready, present := doc["ready"]; !present || ready != nil {
		t.Fatalf("offline ready must be null (not checked), got %v", ready)
	}
	var skipped []string
	for _, s := range util.Maps(doc["skipped"]) {
		skipped = append(skipped, util.Str(s["scope"])+":"+util.Str(s["check"]))
		if util.Str(s["reason"]) != "offline" {
			t.Errorf("skip without a reason: %v", s)
		}
	}
	want := "reporter:sign_in reporter:model_identity worker:sign_in worker:model_identity worker:task_identity " +
		"worker:command_task_identity worker:preflight"
	if strings.Join(skipped, " ") != want {
		t.Fatalf("skipped = %v, want %s", skipped, want)
	}
	cell := util.Maps(doc["cells"])[0]
	if cell["auth_identity_ok"] != nil || util.Get(cell, "auth_identity_probe", "checked") != false || cell["task_identity"] != nil {
		t.Fatalf("offline cell must record no identity result: %v", cell)
	}
	if left, _ := os.ReadDir(marks); len(left) != 0 {
		t.Fatalf("offline doctor --json ran a command: %v", left)
	}
}

func TestDoctorOfflineStillFailsConfigProblems(t *testing.T) {
	offline(t)
	path, marks := offlineDoctorFixture(t, "#!/bin/sh\necho unavailable\nexit 9\n")
	code, text, _ := run(t, "doctor", path, "--offline")
	if code != 1 || !strings.Contains(text, "\nNOT READY (offline):") || strings.Contains(text, "CONFIG OK") {
		t.Fatalf("%d %s", code, text)
	}
	code, out, _ := run(t, "doctor", path, "--offline", "--json")
	doc := decode(t, out)
	if code != 1 || doc["ready"] != false || doc["config_ok"] != false || doc["offline"] != true ||
		len(util.List(doc["skipped"])) == 0 {
		t.Fatalf("%d %s", code, out)
	}
	if left, _ := os.ReadDir(marks); len(left) != 0 {
		t.Fatalf("offline doctor ran a command: %v", left)
	}
}

func TestDoctorWithoutOfflineIsUnchanged(t *testing.T) {
	offline(t)
	path, marks := offlineDoctorFixture(t, "#!/bin/sh\necho synthetic-v1\n")
	code, out, diagnostic := run(t, "doctor", path, "--json")
	doc := decode(t, out)
	if code != 0 || doc["ready"] != true {
		t.Fatalf("%d %s %s", code, out, diagnostic)
	}
	for _, key := range []string{"offline", "config_ok", "skipped"} {
		if _, present := doc[key]; present {
			t.Errorf("online doctor grew %q", key)
		}
	}
	if left, _ := os.ReadDir(marks); len(left) != 3 {
		t.Fatalf("online doctor must still run model identity, task identity and preflight: %v", left)
	}
	if lines := strings.Join(util.Strings(doc["lines"]), "\n"); strings.Contains(lines, "SKIPPED") ||
		!strings.Contains(lines, "READY: the checked prerequisites passed.") {
		t.Fatalf("online lines changed: %s", lines)
	}
}

func TestDoctorOfflineWithoutTrialSkipsNothing(t *testing.T) {
	offline(t)
	code, out, _ := run(t, "doctor", "--offline", "--json")
	doc := decode(t, out)
	if doc["offline"] != true || len(util.List(doc["skipped"])) != 0 || doc["exit_code"] != float64(code) {
		t.Fatalf("%d %s", code, out)
	}
	if code == 0 && (doc["ready"] != nil || doc["config_ok"] != true) {
		t.Fatalf("offline never reports ready: %s", out)
	}
}

// A missing login is a sign-in fact, not a configuration fault: offline lists it as skipped.
func TestDoctorOfflineDoesNotJudgeMissingLogin(t *testing.T) {
	offline(t)
	path, _ := offlineDoctorFixture(t, "#!/bin/sh\necho synthetic-v1\n")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	text := strings.Replace(string(data), "type='env'\n", "type='env'\nrequired_env=['AJX_TEST_ABSENT_CREDENTIAL']\n", 1)
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, out, _ := run(t, "doctor", path); code != 1 || !strings.Contains(out, "missing env var AJX_TEST_ABSENT_CREDENTIAL") {
		t.Fatalf("online doctor must report the missing credential: %d %s", code, out)
	}
	code, out, _ := run(t, "doctor", path, "--offline")
	if code != 0 || strings.Contains(out, "PROBLEMS") || !strings.Contains(out, "CONFIG OK, SIGN-IN NOT CHECKED:") {
		t.Fatalf("%d %s", code, out)
	}
}
