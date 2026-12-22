package spec

import (
	"fmt"
	"strings"
	"testing"
)

func TestACommandLocationTheCellCannotGiveIsRefused(t *testing.T) {
	for _, key := range []string{"verify", "setup", "preflight", "teardown"} {
		asks := fmt.Sprintf("[[%s]]\nrun = \"true\"\n[[%s]]\nrun = \"true\"\nlocation = \"environment\"\n", key, key)
		docker := "[runner]\ntype = \"docker\"\nimage = \"i\"\n"
		for name, c := range map[string]struct {
			body, cell string
			refused    bool
		}{
			"docker":          {docker + asks, "", true},
			"wrapper":         {"[runner]\ntype = \"wrapper\"\nprefix = [\"nice\"]\n" + asks, "", true},
			"runner on cell":  {asks, "runner = { type = \"docker\", image = \"i\" }\n", true},
			"written as host": {docker + strings.ReplaceAll(asks, `"environment"`, `"host"`), "", false},
			"not written":     {docker + strings.ReplaceAll(asks, `location = "environment"`, ""), "", false},
			"local runner":    {asks, "", false},
		} {
			path := trialAt(t, t.TempDir(), "[adapters.quick]\nexecute = [\"true\"]\n"+c.body,
				"[[cells]]\nid = \"s\"\nharness = \"quick\"\n"+c.cell)
			if !c.refused {
				mustLoad(t, path)
				continue
			}
			wantSpecError(t, path, `cell s: `+key+`[1].location = "environment" needs an environment profile`)
			if _, err := Load(path, LoadOpts{CleanupOnly: true}); err != nil { // an old run can still be cleaned up and read
				t.Errorf("%s, %s: cleanup refused: %v", key, name, err)
			}
		}
	}
}
