package runner

import (
	"os"
	"testing"

	"github.com/royosherove/ajx/internal/testenv"
)

// TestMain keeps the suite offline: identity checks would otherwise run the
// caller's real `aws` (an inherit profile with CLAUDE_CODE_USE_BEDROCK in the
// caller's env does), and a default reporter would start the caller's real
// agent CLI. The shared guard shadows both for every test.
func TestMain(m *testing.M) {
	for _, v := range []string{"CLAUDE_CODE_USE_BEDROCK", "CLAUDE_CODE_USE_VERTEX", "CLAUDE_CODE_USE_FOUNDRY"} {
		os.Unsetenv(v)
	}
	testenv.GuardMain(m)
}
