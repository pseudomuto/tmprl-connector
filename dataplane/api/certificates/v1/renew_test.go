package certificates_test

import (
	"errors"
	"testing"

	"buf.build/go/protovalidate"
	"github.com/stretchr/testify/require"

	"github.com/pseudomuto/tmprl-connector/dataplane/api/certificates/v1"
)

func TestRenewRequestValidation(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		req       *certificates.RenewRequest
		wantField string // empty when the request is valid
	}{
		{name: "a valid request", req: certificates.RenewRequest_builder{Csr: []byte("-----BEGIN CERTIFICATE REQUEST-----")}.Build()},
		{name: "no CSR", req: certificates.RenewRequest_builder{}.Build(), wantField: "csr"},
		{name: "an empty CSR", req: certificates.RenewRequest_builder{Csr: []byte{}}.Build(), wantField: "csr"},
		{name: "a CSR over 16 KiB", req: certificates.RenewRequest_builder{Csr: make([]byte, 16385)}.Build(), wantField: "csr"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			err := protovalidate.Validate(tt.req)
			if tt.wantField == "" {
				require.NoError(t, err)
				return
			}

			valErr, ok := errors.AsType[*protovalidate.ValidationError](err)
			require.True(t, ok, "expected a *protovalidate.ValidationError, got: %v", err)
			require.NotEmpty(t, valErr.Violations)
			for _, v := range valErr.Violations {
				elems := v.Proto.GetField().GetElements()
				require.NotEmpty(t, elems, "violation has no field path: %v", v.Proto)
				require.Equal(t, tt.wantField, elems[0].GetFieldName(), "violation: %v", v.Proto)
			}
		})
	}
}
