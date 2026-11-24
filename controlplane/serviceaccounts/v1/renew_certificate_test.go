package serviceaccounts_test

import (
	"testing"

	"buf.build/go/protovalidate"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"

	"github.com/pseudomuto/tmprl-connector/controlplane/serviceaccounts/v1"
)

func TestRenewCertificateValidation(t *testing.T) {
	t.Parallel()

	csr := []byte("-----BEGIN CERTIFICATE REQUEST-----")
	big := make([]byte, 16385)

	tests := []struct {
		name      string
		req       proto.Message
		wantField string // empty when the request is valid
	}{
		{name: "renew: a valid request", req: &serviceaccounts.RenewCertificateRequest{Csr: csr}},
		{name: "renew: no CSR", req: &serviceaccounts.RenewCertificateRequest{}, wantField: "csr"},
		{name: "renew: a CSR over 16 KiB", req: &serviceaccounts.RenewCertificateRequest{Csr: big}, wantField: "csr"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			err := protovalidate.Validate(tt.req)
			if tt.wantField == "" {
				require.NoError(t, err)
				return
			}
			requireViolationsOn(t, err, tt.wantField)
		})
	}
}
