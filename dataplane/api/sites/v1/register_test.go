package sites_test

import (
	"errors"
	"strings"
	"testing"

	"buf.build/go/protovalidate"
	"github.com/stretchr/testify/require"

	"github.com/pseudomuto/tmprl-connector/dataplane/api/sites/v1"
)

func TestRegisterRequestValidationAccepts(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		req  *sites.RegisterRequest
	}{
		{
			name: "typical site",
			req: &sites.RegisterRequest{
				Id:       "gcp-us-east1-001",
				Metadata: map[string]string{"region": "us-east1"},
			},
		},
		{name: "single character id", req: &sites.RegisterRequest{Id: "a"}},
		{name: "dotted id", req: &sites.RegisterRequest{Id: "gcp.us-east1.001"}},
		{name: "id at 253 chars", req: &sites.RegisterRequest{Id: strings.Repeat("a", 253)}},
		{name: "no metadata", req: &sites.RegisterRequest{Id: "gcp", Metadata: nil}},
		{name: "empty metadata value", req: &sites.RegisterRequest{Id: "gcp", Metadata: map[string]string{"k": ""}}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			require.NoError(t, protovalidate.Validate(tt.req))
		})
	}
}

func TestRegisterRequestValidationRejects(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		req        *sites.RegisterRequest
		wantField  string // top-level field every violation should be on
		wantForKey bool   // whether the violation is on a map key rather than a value
	}{
		{name: "empty id", req: &sites.RegisterRequest{Id: ""}, wantField: "id"},
		{name: "uppercase id", req: &sites.RegisterRequest{Id: "GCP-us-east1"}, wantField: "id"},
		{name: "underscore in id", req: &sites.RegisterRequest{Id: "gcp_us_east1"}, wantField: "id"},
		{name: "id starts with hyphen", req: &sites.RegisterRequest{Id: "-gcp"}, wantField: "id"},
		{name: "id ends with dot", req: &sites.RegisterRequest{Id: "gcp."}, wantField: "id"},
		{name: "id over 253 chars", req: &sites.RegisterRequest{Id: strings.Repeat("a", 254)}, wantField: "id"},
		{
			name:       "empty metadata key",
			req:        &sites.RegisterRequest{Id: "gcp", Metadata: map[string]string{"": "v"}},
			wantField:  "metadata",
			wantForKey: true,
		},
		{
			name:       "whitespace metadata key",
			req:        &sites.RegisterRequest{Id: "gcp", Metadata: map[string]string{" \t ": "v"}},
			wantField:  "metadata",
			wantForKey: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			err := protovalidate.Validate(tt.req)

			valErr, ok := errors.AsType[*protovalidate.ValidationError](err)
			require.True(t, ok, "expected a *protovalidate.ValidationError, got: %v", err)
			require.NotEmpty(t, valErr.Violations)

			for _, v := range valErr.Violations {
				elems := v.Proto.GetField().GetElements()
				require.NotEmpty(t, elems, "violation has no field path: %v", v.Proto)
				require.Equal(t, tt.wantField, elems[0].GetFieldName(), "violation: %v", v.Proto)
				require.Equal(t, tt.wantForKey, v.Proto.GetForKey(), "violation: %v", v.Proto)
			}
		})
	}
}
