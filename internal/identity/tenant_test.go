package identity_test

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

	"github.com/pseudomuto/tmprl-connector/internal/identity"
	"github.com/pseudomuto/tmprl-connector/internal/identity/identitytest"
)

func TestAuthenticateSetsTenant(t *testing.T) {
	t.Parallel()

	root := identitytest.NewRoot(t, "root")
	acme := root.NewIntermediate(t, "acme", identitytest.AccountURI("acmeco"))
	leaf := acme.IssueClient(t, "svc").Leaf

	ctx := peer.NewContext(t.Context(), &peer.Peer{AuthInfo: credentials.TLSInfo{State: tls.ConnectionState{
		VerifiedChains: [][]*x509.Certificate{{leaf, acme.Cert, root.Cert}},
	}}})

	ctx, err := identity.Authenticate(ctx)
	require.NoError(t, err)

	tenant, ok := identity.TenantFromContext(ctx)
	require.True(t, ok, "tenant missing from context")
	require.Equal(t, identity.Tenant{AccountID: "acmeco"}, tenant)
}

func TestAuthenticateRejectsMissingIdentity(t *testing.T) {
	t.Parallel()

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
			t.Parallel()

			ctx, err := identity.Authenticate(tt.ctx)

			require.Nil(t, ctx)
			require.Equal(t, codes.Unauthenticated, status.Code(err), "error: %v", err)
		})
	}
}

func TestRequireAdmin(t *testing.T) {
	t.Parallel()

	root := identitytest.NewRoot(t, "root")
	admin := root.NewIntermediate(t, "ops", identitytest.AccountURI("opsadm"), identitytest.AdminRoleURI())
	acme := root.NewIntermediate(t, "acme", identitytest.AccountURI("acmeco"))

	authenticated := func(t *testing.T, ca *identitytest.CA) context.Context {
		t.Helper()

		ctx := peer.NewContext(t.Context(), &peer.Peer{AuthInfo: credentials.TLSInfo{State: tls.ConnectionState{
			VerifiedChains: [][]*x509.Certificate{{ca.IssueClient(t, "svc").Leaf, ca.Cert, root.Cert}},
		}}})
		ctx, err := identity.Authenticate(ctx)
		require.NoError(t, err)
		return ctx
	}

	tests := []struct {
		name     string
		ctx      func(*testing.T) context.Context
		wantCode codes.Code
	}{
		{
			name:     "admin tenant is allowed",
			ctx:      func(t *testing.T) context.Context { return authenticated(t, admin) },
			wantCode: codes.OK,
		},
		{
			name:     "non-admin tenant is denied",
			ctx:      func(t *testing.T) context.Context { return authenticated(t, acme) },
			wantCode: codes.PermissionDenied,
		},
		{
			name:     "missing tenant is unauthenticated",
			ctx:      func(t *testing.T) context.Context { return t.Context() },
			wantCode: codes.Unauthenticated,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			err := identity.RequireAdmin(tt.ctx(t))
			require.Equal(t, tt.wantCode, status.Code(err), "error: %v", err)
		})
	}
}
