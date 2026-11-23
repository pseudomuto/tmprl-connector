package controlplane

import (
	"crypto/x509"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/pseudomuto/tmprl-connector/internal/controlplane/pkitest"
)

func TestTenantFromChains(t *testing.T) {
	root := pkitest.NewRoot(t, "root")
	acme := root.NewIntermediate(t, "acme", pkitest.OrgURI("acme-123"))
	globex := root.NewIntermediate(t, "globex", pkitest.OrgURI("globex"))
	acmeLeaf := acme.IssueClient(t, "svc").Leaf
	rootLeaf := root.IssueClient(t, "svc").Leaf

	intermediate := func(uris ...string) *x509.Certificate {
		return root.NewIntermediate(t, "test", uris...).Cert
	}
	chain := func(certs ...*x509.Certificate) []*x509.Certificate { return certs }

	tests := []struct {
		name    string
		chains  [][]*x509.Certificate
		wantOrg string
		wantErr string
	}{
		{
			name:    "org intermediate",
			chains:  [][]*x509.Certificate{chain(acmeLeaf, acme.Cert, root.Cert)},
			wantOrg: "acme-123",
		},
		{
			name:    "extra non-org URI SANs are ignored",
			chains:  [][]*x509.Certificate{chain(acmeLeaf, intermediate("https://example.com", pkitest.OrgURI("acme")), root.Cert)},
			wantOrg: "acme",
		},
		{
			name:    "no chains",
			chains:  nil,
			wantErr: "no verified client certificate chain",
		},
		{
			name:    "leaf issued by root",
			chains:  [][]*x509.Certificate{chain(rootLeaf, root.Cert)},
			wantErr: "got a chain of 2",
		},
		{
			name:    "intermediate without org URI",
			chains:  [][]*x509.Certificate{chain(acmeLeaf, intermediate(), root.Cert)},
			wantErr: "has no tmprl://orgs/<org-id> URI SAN",
		},
		{
			name:    "intermediate with two org URIs",
			chains:  [][]*x509.Certificate{chain(acmeLeaf, intermediate(pkitest.OrgURI("a"), pkitest.OrgURI("b")), root.Cert)},
			wantErr: "has 2 org URI SANs",
		},
		{
			name:    "org URI with nested path",
			chains:  [][]*x509.Certificate{chain(acmeLeaf, intermediate("tmprl://orgs/acme/extra"), root.Cert)},
			wantErr: "malformed org URI",
		},
		{
			name:    "org URI with wrong host",
			chains:  [][]*x509.Certificate{chain(acmeLeaf, intermediate("tmprl://users/acme"), root.Cert)},
			wantErr: "malformed org URI",
		},
		{
			name:    "org URI with empty org ID",
			chains:  [][]*x509.Certificate{chain(acmeLeaf, intermediate("tmprl://orgs/"), root.Cert)},
			wantErr: "malformed org URI",
		},
		{
			name: "chains disagree on org",
			chains: [][]*x509.Certificate{
				chain(acmeLeaf, acme.Cert, root.Cert),
				chain(acmeLeaf, globex.Cert, root.Cert),
			},
			wantErr: "multiple orgs",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tenant, err := tenantFromChains(tt.chains)

			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tt.wantOrg, tenant.OrgID)
		})
	}
}

func TestParseDenylist(t *testing.T) {
	const fp = "4c0a2dcaa6d6fdda061d61440a7ec216e6588af5a49d6c54f2415e4cf10df379"

	tests := []struct {
		name    string
		data    string
		want    []string
		wantErr string
	}{
		{name: "empty file", data: "", want: nil},
		{name: "plain hex", data: fp + "\n", want: []string{fp}},
		{
			name: "openssl -fingerprint output",
			data: "sha256 Fingerprint=4C:0A:2D:CA:A6:D6:FD:DA:06:1D:61:44:0A:7E:C2:16:E6:58:8A:F5:A4:9D:6C:54:F2:41:5E:4C:F1:0D:F3:79\n",
			want: []string{fp},
		},
		{
			name: "comments and blank lines",
			data: "# revoked 2026-11-23: acme offboarded\n\n  " + fp + "  # acme\n",
			want: []string{fp},
		},
		{name: "not hex", data: "not-a-fingerprint\n", wantErr: "line 1"},
		{name: "SHA-1 length", data: "\n" + fp[:40] + "\n", wantErr: "line 2"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			denied, err := parseDenylist([]byte(tt.data))

			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			require.Len(t, denied, len(tt.want))
			for _, w := range tt.want {
				require.Contains(t, denied, w)
			}
		})
	}
}
