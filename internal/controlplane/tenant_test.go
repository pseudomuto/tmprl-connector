package controlplane

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"

	"github.com/pseudomuto/tmprl-connector/internal/controlplane/pkitest"
)

func TestAuthenticateSetsTenant(t *testing.T) {
	root := pkitest.NewRoot(t, "root")
	acme := root.NewIntermediate(t, "acme", pkitest.OrgURI("acme"))
	leaf := acme.IssueClient(t, "svc").Leaf

	ctx := peer.NewContext(t.Context(), &peer.Peer{AuthInfo: credentials.TLSInfo{State: tls.ConnectionState{
		VerifiedChains: [][]*x509.Certificate{{leaf, acme.Cert, root.Cert}},
	}}})

	ctx, err := authenticate(ctx)
	require.NoError(t, err)

	tenant, ok := TenantFromContext(ctx)
	require.True(t, ok, "tenant missing from context")
	require.Equal(t, Tenant{OrgID: "acme"}, tenant)
}

func TestAuthenticateRejectsMissingIdentity(t *testing.T) {
	tests := []struct {
		name string
		ctx  context.Context
	}{
		{name: "no peer", ctx: t.Context()},
		{name: "not TLS", ctx: peer.NewContext(t.Context(), &peer.Peer{})},
		{
			name: "TLS without verified chains",
			ctx:  peer.NewContext(t.Context(), &peer.Peer{AuthInfo: credentials.TLSInfo{}}),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx, err := authenticate(tt.ctx)

			require.Nil(t, ctx)
			require.Equal(t, codes.Unauthenticated, status.Code(err), "error: %v", err)
		})
	}
}
