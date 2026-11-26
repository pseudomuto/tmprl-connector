package api_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/pseudomuto/tmprl-connector/dataplane/api/sites/v1"
	"github.com/pseudomuto/tmprl-connector/dataplane/internal/api"
)

// Validation rules are tested next to the proto in dataplane/sites/v1, and
// the Server's interceptors (validation, recovery, mTLS) in server_test.go.
// These tests cover the handlers themselves.

func TestSitesServiceRegister(t *testing.T) {
	t.Parallel()

	svc := &api.SitesService{}

	resp, err := svc.Register(t.Context(), sites.RegisterRequest_builder{
		Id:       new("gcp-us-east1-001"),
		Metadata: map[string]string{"region": "us-east1"},
	}.Build())

	require.NoError(t, err)
	require.NotNil(t, resp)
}
