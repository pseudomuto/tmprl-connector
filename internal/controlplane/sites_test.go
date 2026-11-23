package controlplane_test

import (
	"testing"

	"buf.build/gen/go/bufbuild/protovalidate/protocolbuffers/go/buf/validate"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/pseudomuto/tmprl-connector/controlplane/sites/v1"
	"github.com/pseudomuto/tmprl-connector/internal/controlplane"
)

// The validation rules themselves are tested next to the proto in controlplane/sites/v1. These tests cover what the
// service adds on top: running validation and reporting failures as gRPC errors.

func TestSitesServiceRegister(t *testing.T) {
	svc := &controlplane.SitesService{}

	resp, err := svc.Register(t.Context(), &sites.RegisterRequest{
		Id:       "gcp-us-east1-001",
		Metadata: map[string]string{"region": "us-east1"},
	})

	require.NoError(t, err)
	require.NotNil(t, resp)
}

func TestSitesServiceRegisterReturnsViolationDetails(t *testing.T) {
	svc := &controlplane.SitesService{}

	resp, err := svc.Register(t.Context(), &sites.RegisterRequest{Id: "Not_A_Valid_Name"})
	require.Nil(t, resp)

	st, ok := status.FromError(err)
	require.True(t, ok, "expected a gRPC status error, got: %v", err)
	require.Equal(t, codes.InvalidArgument, st.Code(), "error: %v", err)

	var violations *validate.Violations
	for _, d := range st.Details() {
		if v, ok := d.(*validate.Violations); ok {
			violations = v
		}
	}
	require.NotNil(t, violations, "missing buf.validate.Violations detail; details: %v", st.Details())
	require.NotEmpty(t, violations.GetViolations())
	require.Equal(t, "id", violations.GetViolations()[0].GetField().GetElements()[0].GetFieldName())
}
