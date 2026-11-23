package controlplane_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/pseudomuto/tmprl-connector/controlplane/sites/v1"
	"github.com/pseudomuto/tmprl-connector/internal/controlplane"
)

// Validation rules are tested next to the proto in controlplane/sites/v1, and
// the Server's interceptors (validation, recovery, mTLS) in server_test.go.
// These tests cover the handlers themselves.

func TestSitesServiceRegister(t *testing.T) {
	t.Parallel()

	svc := &controlplane.SitesService{}

	resp, err := svc.Register(t.Context(), &sites.RegisterRequest{
		Id:       "gcp-us-east1-001",
		Metadata: map[string]string{"region": "us-east1"},
	})

	require.NoError(t, err)
	require.NotNil(t, resp)
}
