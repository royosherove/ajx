package cloudauth_test // outside the package: testenv links it

import (
	"testing"

	"github.com/royosherove/ajx/internal/testenv"
)

// TestMain keeps the suite from starting a real agent program found on PATH.
func TestMain(m *testing.M) { testenv.GuardMain(m) }
