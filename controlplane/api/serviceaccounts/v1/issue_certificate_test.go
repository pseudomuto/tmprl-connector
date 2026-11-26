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
		{name: "issue: a valid request", req: serviceaccounts.IssueCertificateRequest_builder{Name: new("ci"), Csr: csr}.Build()},
		{name: "issue: a CSR at 16 KiB", req: serviceaccounts.IssueCertificateRequest_builder{Name: new("ci"), Csr: big[:16384]}.Build()},
		{name: "issue: an invalid name", req: serviceaccounts.IssueCertificateRequest_builder{Name: new("CI_1"), Csr: csr}.Build(), wantField: "name"},
		{name: "issue: an unset name", req: serviceaccounts.IssueCertificateRequest_builder{Csr: csr}.Build(), wantField: "name"},
		{name: "issue: an empty name", req: serviceaccounts.IssueCertificateRequest_builder{Name: new(""), Csr: csr}.Build(), wantField: "name"},
		{name: "issue: no CSR", req: serviceaccounts.IssueCertificateRequest_builder{Name: new("ci")}.Build(), wantField: "csr"},
		{name: "issue: an empty CSR", req: serviceaccounts.IssueCertificateRequest_builder{Name: new("ci"), Csr: []byte{}}.Build(), wantField: "csr"},
		{name: "issue: a CSR over 16 KiB", req: serviceaccounts.IssueCertificateRequest_builder{Name: new("ci"), Csr: big}.Build(), wantField: "csr"},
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
