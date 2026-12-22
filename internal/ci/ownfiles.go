package ci

import (
	"encoding/xml"
	"regexp"
	"strings"

	"github.com/royosherove/ajx/internal/util"
)

// What shows that ajx ci wrote a file (see render.Foreign). The marks are in
// the files of every released version.

func ownResult(data []byte) bool {
	v, err := util.DecodeJSON(data)
	return err == nil && util.S(util.Get(v, "tool", "name")) == "ajx" && util.Get(v, "schema_version") != nil &&
		util.S(util.Get(v, "decision")) != ""
}

// ownJUnit wants exactly the two suites ajx writes: a file that a later step
// merged other tests into is no longer ajx's.
func ownJUnit(data []byte) bool {
	var doc struct {
		XMLName xml.Name `xml:"testsuites"`
		Name    string   `xml:"name,attr"`
		Suites  []struct {
			Name string `xml:"name,attr"`
		} `xml:"testsuite"`
	}
	if xml.Unmarshal(data, &doc) != nil || len(doc.Suites) != 2 {
		return false
	}
	trial, ok := strings.CutPrefix(doc.Name, "ajx ")
	return ok && doc.Suites[0].Name == "ajx."+trial+".runs" && doc.Suites[1].Name == "ajx."+trial+".acceptance"
}

func ownSummary(data []byte) bool {
	first, _, _ := strings.Cut(string(data), "\n")
	for decision, mark := range decisionMark {
		if first == "## AJX: "+mark+" "+decision {
			return true
		}
	}
	return false
}

// The Go version of a vendor's toolchain can hold spaces: "1.27.5 (Red Hat 1.27.5-1)".
var doctorHead = regexp.MustCompile(`\Ago [^\n]+ \(ajx \S+\)\n`)

func ownDoctor(data []byte) bool { return doctorHead.Match(data) }
