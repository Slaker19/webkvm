package user

import (
	"os"
	"testing"
)

func TestMain(m *testing.M) {
	// Cost 4 keeps the package suite fast; tests that assert the production
	// cost set WEBKVM_TEST_BCRYPT_COST=12 themselves.
	_ = os.Setenv("WEBKVM_TEST_BCRYPT_COST", "4")
	os.Exit(m.Run())
}
