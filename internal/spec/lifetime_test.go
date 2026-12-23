package spec

import (
	"strings"
	"testing"

	"github.com/royosherove/ajx/internal/util"
)

func TestLifetimeWarningNamesAContainerThatEndsTooSoon(t *testing.T) {
	cell := util.M{"id": "a", "environment": "box"}
	plan := []PlanItem{{Cell: cell, Rep: 1}, {Cell: cell, Rep: 2}}
	for _, c := range []struct {
		backend string
		life    int64
		want    int
	}{{"container", 3600, 1}, {"container", 4499, 1}, {"container", 4500, 0}, {"local", 0, 0}} {
		sp := util.M{"trial": util.M{"timeout_seconds": int64(3600), "narrate_timeout_seconds": int64(900)}, "cells": []any{cell},
			"environments": util.M{"box": util.M{"id": "box", "backend": c.backend, "limits": util.M{"lifetime_seconds": c.life}}}}
		got := LifetimeWarnings(sp, plan)
		if len(got) != c.want || c.want == 1 && !strings.Contains(got[0], "Set lifetime_seconds to 5100 or more") {
			t.Errorf("%s %d: %q", c.backend, c.life, got)
		}
	}
}
