package runner

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/royosherove/ajx/internal/envcheck"
	"github.com/royosherove/ajx/internal/plugin"
	"github.com/royosherove/ajx/internal/spec"
	"github.com/royosherove/ajx/internal/util"
)

const noVersion = "unavailable ("

// ProductVersions are the versions the product had when the recorded attempts ran.
func ProductVersions(sp M) []string {
	return slices.DeleteFunc(firstVersions(spec.RecordedVersions(sp)), func(v string) bool { return strings.HasPrefix(v, noVersion) })
}

// VersionLine is what a command that starts nothing says about the product's
// version; "" when none is recorded.
func VersionLine(versions []string) string {
	if len(versions) == 0 {
		return ""
	}
	return "Product version when these attempts ran: " + spec.InputList(versions) + ". `ajx run` compares it with today's."
}

func firstVersions(recorded map[string]map[string][]string) []string {
	var out []string
	for _, attempts := range recorded {
		for _, v := range attempts {
			out = append(out, v[0])
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// RefuseVersion is an error when product_version_cmd prints another version today
// than when the recorded attempts were made: they are no answer about today's
// product. What cannot be compared is said through log. A command that prints
// something new each time says nothing about the product, so it refuses nothing.
func RefuseVersion(ctx context.Context, sp M, log func(string)) error {
	recorded, cmd := spec.RecordedVersions(sp), util.S(util.Get(sp, "trial", "product_version_cmd"))
	if len(recorded) == 0 {
		return nil
	}
	const reuse = "The attempts that are in this output folder already are used as they are."
	if cmd == "" {
		log("ajx cannot tell whether the product is still the version of the recorded attempts (" + spec.InputList(firstVersions(recorded)) +
			"): product_version_cmd is gone from " + filepath.Base(util.S(sp["path"])) + ". " + reuse)
		return nil
	}
	known := map[string]string{} // environment -> version, so that equal cells ask once
	ask := func(cell M, again bool) (string, error) {
		auth, err := spec.AuthFor(sp, cell, "")
		if err != nil {
			return "", err
		}
		key := util.PyJSON([]any{cell["environment"], spec.EnvironmentFor(sp, cell) != nil, util.AnyMap(spec.WorkerEnv(sp, cell, auth)), strings.Join(auth.Unset(), "\x00")})
		if v, ok := known[key]; ok && !again {
			return v, nil
		}
		v, err := versionToday(ctx, sp, cell, auth, cmd)
		known[key] = v
		return v, err
	}
	var changed, reasons []string
	unsure := map[string][]string{}
	doubt := func(why string, runs ...string) {
		if unsure[why] == nil {
			reasons = append(reasons, why)
		}
		unsure[why] = append(unsure[why], runs...)
	}
	for _, cell := range util.Maps(sp["cells"]) {
		attempts := recorded[util.Str(cell["id"])]
		if len(attempts) == 0 {
			continue
		}
		var all, other []string
		if profile := spec.EnvironmentFor(sp, cell); profile != nil && profile["backend"] != "local" {
			for id := range attempts {
				all = append(all, id)
			}
			slices.Sort(all)
			doubt("ajx does not ask for it inside a container", all...)
			continue
		}
		today, err := ask(cell, false)
		if err != nil {
			return err
		}
		for id, versions := range attempts {
			all = append(all, id)
			if !slices.Contains(versions, today) {
				other = append(other, id)
			}
		}
		slices.Sort(all)
		slices.Sort(other)
		if strings.HasPrefix(today, noVersion) {
			doubt("product_version_cmd gives no version here: "+today, all...)
			continue
		}
		if len(other) > 0 {
			second, err := ask(cell, true)
			if err != nil {
				return err
			}
			if second != today {
				doubt("product_version_cmd prints something new each time", all...)
				continue
			}
		}
		for _, id := range other {
			versions := attempts[id]
			switch {
			case strings.HasPrefix(versions[0], noVersion):
				doubt("it gave no version when they were made", id)
			case len(versions) > 1 && versions[0] != versions[1]:
				doubt("it printed two versions while they ran", id)
			default:
				changed = append(changed, id+": "+PyRepr(versions[0])+" -> "+PyRepr(today))
			}
		}
	}
	if len(changed) > 0 {
		return spec.Errorf("the attempts in this output folder were made with another version of the product (%s), so they are no answer "+
			"about today's, and nothing was run or checked again; use a new output directory. If product_version_cmd prints more than the "+
			"version, take it out of the trial file and run again: ajx then says that it cannot compare", spec.InputList(changed))
	}
	for _, why := range reasons {
		log("ajx cannot tell whether the product is still the version of " + spec.InputList(unsure[why]) + ": " + why + ". " + reuse)
	}
	return nil
}

// versionToday runs product_version_cmd for a cell in a scratch copy of the
// starting files: the command may be one of them.
func versionToday(ctx context.Context, sp, cell M, auth plugin.Auth, cmd string) (string, error) {
	place, err := spec.RunnerFor(sp, cell)
	if err != nil {
		return "", err
	}
	tmp, err := os.MkdirTemp("", "ajx-version-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp)
	if _, err := envcheck.ScratchWorkspace(sp, tmp); err != nil {
		return "", err
	}
	pctx := envcheck.PlaceholderCtx(sp, cell, auth, place, tmp)
	var res M
	if managed, ok := place.(plugin.ManagedRunner); ok && spec.EnvironmentFor(sp, cell) != nil {
		if pctx, err = envcheck.EnvironmentCtx(sp, cell, auth, managed, tmp); err != nil {
			return "", err
		}
		res = util.RunShell(ctx, cmd, pctx.Workspace, time.Minute, util.ShellOpts{Env: managed.ChildEnv(pctx.CheckEnv, pctx.UnsetEnv)})
	} else {
		pctx.Go = ctx
		res = plugin.ContextShell(cmd, pctx, 60, "host")
	}
	if ctx.Err() != nil {
		return "", util.ErrInterrupted
	}
	return printedVersion(res), nil
}
