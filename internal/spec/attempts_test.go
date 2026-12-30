package spec

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/royosherove/ajx/internal/util"
)

// Fault H942: a folder of the person in runs/ ended a paid run with "this attempt started and its state is gone".
func TestAFolderOfThePersonInRunsIsNoAttempt(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	data, _ := os.ReadFile("../../skills/ajx/tests/fixtures/attempts_in_runs.json")
	doc, err := util.DecodeJSON(data)
	if err != nil {
		t.Fatal(err)
	}
	out, want := t.TempDir(), []string{}
	for _, kind := range []string{"person", "attempt"} {
		for id, files := range util.MapOr(util.Map(doc)[kind]) {
			if kind == "attempt" {
				want = append(want, id)
			}
			if err := os.MkdirAll(filepath.Join(out, "runs", id), 0o755); err != nil {
				t.Fatal(err)
			}
			for name, text := range util.MapOr(files) {
				path := filepath.Join(out, "runs", id, name)
				_ = os.MkdirAll(filepath.Dir(path), 0o755)
				if strings.HasSuffix(name, "/") {
					err = os.Mkdir(path, 0o755)
				} else {
					err = os.WriteFile(path, []byte(util.S(text)), 0o644)
				}
				if err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	slices.Sort(want)
	if err := util.WriteJSON(filepath.Join(out, "matrix-plan.json"), M{"order": []any{"a-r1", "a-r2", "a-r3", "a-r4"}}); err != nil {
		t.Fatal(err)
	}
	sp := M{"trial": M{"repetitions": int64(2), "order_seed": int64(1)}, "cells": []any{M{"id": "a"}}}
	if got, err := AttemptsIn(out, sp); err != nil || !slices.Equal(got, want) {
		t.Fatalf("attempts:\n%q\nwant:\n%q\n%v", got, want, err)
	}
	if InPlan(out, sp, "a-r4") || !InPlan(out, sp, "a-r2") || !InPlan(out, nil, "a-r4") {
		t.Fatal("the plan is the one of the trial, and the one on record when the trial is not known")
	}
	if _, err := AttemptsIn(filepath.Join(out, "none"), sp); !os.IsNotExist(err) {
		t.Fatal(err)
	}
}

// A file can stand in the place of the folder of an attempt: nobody knows what that is, and nothing falls over it.
func TestAFileInThePlaceOfAnAttempt(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a-r1")
	if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if NothingBegan(path) {
		t.Error("it counts as an attempt that has not started")
	}
}
