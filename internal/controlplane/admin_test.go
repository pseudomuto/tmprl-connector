package controlplane_test

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"

	"github.com/pseudomuto/tmprl-connector/internal/controlplane"
	"github.com/pseudomuto/tmprl-connector/internal/identity"
	"github.com/pseudomuto/tmprl-connector/internal/identity/identitytest"
)

// fakeStream is a grpc.ServerStream that only carries a context.
type fakeStream struct {
	grpc.ServerStream
	ctx context.Context
}

func (s fakeStream) Context() context.Context { return s.ctx }

// Unary admin enforcement is covered end to end in
// TestServerRequiresAdminForAccounts. No admin-only service streams yet, so the
// streaming check is tested directly.
func TestRequireAdminStream(t *testing.T) {
	t.Parallel()

	root := identitytest.NewRoot(t, "root")
	admin := root.NewIntermediate(t, "ops", identitytest.AccountURI("opsadm"), identitytest.AdminRoleURI())
	acme := root.NewIntermediate(t, "acme", identitytest.AccountURI("acmeco"))

	tests := []struct {
		name        string
		ca          *identitytest.CA
		wantCode    codes.Code
		wantHandled bool
	}{
		{name: "admin stream reaches the handler", ca: admin, wantCode: codes.OK, wantHandled: true},
		{name: "non-admin stream is denied", ca: acme, wantCode: codes.PermissionDenied},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			ctx := peer.NewContext(t.Context(), &peer.Peer{AuthInfo: credentials.TLSInfo{State: tls.ConnectionState{
				VerifiedChains: [][]*x509.Certificate{{tt.ca.IssueClient(t, "svc").Leaf, tt.ca.Cert, root.Cert}},
			}}})
			ctx, err := identity.Authenticate(ctx)
			require.NoError(t, err)

			handled := false
			err = controlplane.RequireAdminStream(nil, fakeStream{ctx: ctx}, &grpc.StreamServerInfo{},
				func(any, grpc.ServerStream) error {
					handled = true
					return nil
				})

			require.Equal(t, tt.wantCode, status.Code(err), "error: %v", err)
			require.Equal(t, tt.wantHandled, handled)
		})
	}
}
