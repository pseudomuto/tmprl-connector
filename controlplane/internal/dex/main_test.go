package dex_test

import (
	"os"
	"testing"

	"github.com/pseudomuto/tmprl-connector/controlplane/internal/dex/dextest"
)

func TestMain(m *testing.M) {
	os.Exit(dextest.Run(m))
}
