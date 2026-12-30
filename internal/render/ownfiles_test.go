package render

import (
	"strings"
	"testing"

	"github.com/royosherove/ajx/internal/util"
)

func TestAPageIsKnownByWhatIsInIt(t *testing.T) {
	page := "# AJX matrix: p / t\n\nTask prompt sha256 `0123456789abcdef…`; 2 run(s) across 1 cell(s); order seed 1.\n\n## Runs\n\n| Run | Harness | Model |\n|---|---|---|\n"
	for text, own := range map[string]bool{
		page: true, strings.Replace(page, "# AJX matrix: p / t", "# mine", 1): true, strings.ReplaceAll(page, "\n", "\r"): true, // of v1.2.3: without a mark
		util.MarkPage("# mine\n"): true,
		"# My notes\nthe first line is `# AJX matrix: x`, then \"Task prompt sha256 `\" and so on\n": false, "# AJX matrix: mine\n": false,
	} {
		if ownMatrixMD([]byte(text)) != own {
			t.Errorf("%q: not %v", text, own)
		}
	}
}
