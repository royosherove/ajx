package cli

import (
	"github.com/royosherove/ajx/internal/runner"
	"github.com/royosherove/ajx/internal/spec"
)

func cmdPutBack(ns *Namespace) (int, error) {
	said, err := runner.PutBackReports(ns.Str("folder"))
	if said == "" && err == nil {
		said, err = spec.PutBack(ns.Str("folder"))
	}
	if said == "" {
		return 2, usageErr(ns, err.Error())
	}
	outf("%s\n", said)
	if err != nil {
		return 1, err
	}
	return 0, nil
}
