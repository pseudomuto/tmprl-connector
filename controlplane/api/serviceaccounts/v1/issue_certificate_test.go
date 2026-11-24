package serviceaccounts_test

import (
	"testing"

	"buf.build/go/protovalidate"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"

	"github.com/pseudomuto/tmprl-connector/controlplane/api/serviceaccounts/v1"
)

func TestIssueCertificateValidation(t *testing.T) {
	t.Parallel()

	csr := []byte("-----BEGIN CERTIFICATE REQUEST-----")
	big := make([]byte, 16385)

	tests := []struct {
		name      string
		req       proto.Message
		wantField string // empty when the request is valid
	}{
		{name: "issue: a valid request", req: &serviceaccounts.IssueCertificateRequest{Name: "ci", Csr: csr}},
		{name: "issue: a CSR at 16 KiB", req: &serviceaccounts.IssueCertificateRequest{Name: "ci", Csr: big[:16384]}},
		{name: "issue: an invalid name", req: &serviceaccounts.IssueCertificateRequest{Name: "CI_1", Csr: csr}, wantField: "name"},
		{name: "issue: an empty name", req: &serviceaccounts.IssueCertificateRequest{Csr: csr}, wantField: "name"},
		{name: "issue: no CSR", req: &serviceaccounts.IssueCertificateRequest{Name: "ci"}, wantField: "csr"},
		{name: "issue: a CSR over 16 KiB", req: &serviceaccounts.IssueCertificateRequest{Name: "ci", Csr: big}, wantField: "csr"},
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
