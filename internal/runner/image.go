package runner

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/royosherove/ajx/internal/builtin"
	"github.com/royosherove/ajx/internal/spec"
	"github.com/royosherove/ajx/internal/util"
)

type recordedImage struct {
	cell         M
	runID        string
	conf         M // of the runner today
	image, wasID string
	older        bool // spec.Versions.Older
}

type dockerCell struct{ cell, conf M }

// dockerCells are the cells of the plan with the docker runner, by id.
func dockerCells(sp M) map[string]dockerCell {
	cells := map[string]dockerCell{}
	for _, c := range util.Maps(sp["cells"]) {
		if spec.EnvironmentFor(sp, c) != nil {
			continue
		}
		if r, err := spec.RunnerFor(sp, c); err == nil {
			if d, ok := r.(*builtin.DockerRunner); ok {
				cells[util.Str(c["id"])] = dockerCell{c, d.Conf}
			}
		}
	}
	return cells
}

// recordedImages are the workers that ran in the docker runner; wasID is ""
// when the image's id is not known.
func recordedImages(sp M) []recordedImage {
	cells := dockerCells(sp)
	var out []recordedImage
	for _, a := range spec.Attempts(util.S(util.Get(sp, "trial", "output_dir"))) {
		d, ok := cells[a.Cell]
		if _, executed := util.MapOr(a.State["stages"])["execute"]; !ok || !executed {
			continue
		}
		record := util.ReadMap(filepath.Join(a.Dir, builtin.ImageRecord))
		_, asked := util.ReadMap(filepath.Join(a.Dir, "environment.json"))["product_version_outside"]
		out = append(out, recordedImage{d.cell, filepath.Base(a.Dir), d.conf, util.S(record["image"]), util.S(record["id"]), !asked})
	}
	return out
}

// Images are the docker runner's images in which the recorded attempts ran.
func Images(sp M) []string {
	var out []string
	for _, r := range recordedImages(sp) {
		if r.wasID != "" {
			out = append(out, r.image+" ("+r.wasID+")")
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// ImageLine is what a command that starts nothing says about them; "" for none.
func ImageLine(images []string) string {
	if len(images) == 0 {
		return ""
	}
	return "Image when these attempts ran: " + spec.InputList(images) + ". `ajx run` compares it with today's."
}

// ImageRefused: a run would refuse the folder because of the docker runner's
// image. What a person is told to type asks it, too. It starts nothing, and a
// Docker that is silent holds no answer up.
func ImageRefused(sp M) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	return refuseImage(ctx, sp, func(string) {}, false) != nil && ctx.Err() == nil
}

// refuseImage is an error when the docker runner's image name leads to another
// image today than when the recorded attempts ran.
func refuseImage(ctx context.Context, sp M, log func(string), sure bool) error {
	type answer struct{ id, why string }
	known := map[string]answer{}
	var changed, reasons []string
	unsure, unfit := map[string][]string{}, map[string]bool{}
	doubt := func(why, id string) {
		if unsure[why] == nil {
			reasons = append(reasons, why)
		}
		unsure[why] = append(unsure[why], id)
	}
	recorded := recordedImages(sp)
	folder := metIn(sp)
	for _, r := range recorded {
		if r.wasID == "" {
			unfit[r.runID] = r.older
			doubt("its id was not recorded (an older ajx, or docker did not name it)", r.runID)
			continue
		}
		auth, err := spec.AuthFor(sp, r.cell, "")
		if err != nil {
			return err
		}
		image, env := util.Str(r.conf["image"]), spec.WorkerEnv(sp, r.cell, auth)
		key := util.PyJSON([]any{image, util.AnyMap(env), strings.Join(auth.Unset(), "\x00")})
		today, ok := known[key]
		if !ok {
			today.id, today.why = builtin.ImageID(ctx, util.ChildEnv(env, auth.Unset()), image)
			if ctx.Err() != nil {
				return util.ErrInterrupted
			}
			known[key] = today
		}
		if today.id == "" {
			doubt("docker does not name it now: "+strings.Join(strings.Fields(today.why), " "), r.runID)
		} else if today.id != r.wasID && len(folder.cutImages) > 0 {
			doubt(image+" was "+util.Clip(r.wasID, 19)+" then and is "+util.Clip(today.id, 19)+" now, and an attempt in this folder that was cut or "+
				"failed after its setup began may be why", r.runID)
		} else if today.id != r.wasID && folder.images[image+"\x00"+today.id] {
			doubt(image+" was "+util.Clip(r.wasID, 19)+" then and is "+util.Clip(today.id, 19)+" now, and attempts in this folder ran in both: "+
				"the trial itself may build them", r.runID)
		} else if today.id != r.wasID {
			changed = append(changed, r.runID+": "+image+" "+util.Clip(r.wasID, 19)+" -> "+util.Clip(today.id, 19))
		}
	}
	if len(changed) > 0 {
		return spec.Errorf("the attempts in this output folder ran in another image (%s), so they are no answer about today's, and nothing "+
			"was run or checked again; use a new output directory, or give the name back to the old image", spec.InputList(changed))
	}
	if left := unfitFor(reasons, unsure, unfit); sure && left != "" {
		return spec.Errorf("ajx cannot tell whether the image is still the one of %s, so they are no answer about today's image, "+
			"and nothing was run or checked again. Use a new output directory", left)
	}
	for _, why := range reasons {
		log("ajx cannot tell whether the image is still the one in which " + spec.InputList(unsure[why]) + " ran: " + why + ". " + reuse)
	}
	return nil
}
