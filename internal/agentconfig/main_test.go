package agentconfig_test // outside the package: testenv links it

import (
	"testing"

	"github.com/royosherove/ajx/internal/testenv"
)

// TestMain gives the suite its own HOME, TMPDIR and sign-in variables.
func TestMain(m *testing.M) { testenv.Main(m) }
