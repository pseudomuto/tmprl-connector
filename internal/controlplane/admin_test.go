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

	"github.com/pseudomuto/tmprl-connector/controlplane/accounts/v1"
	"github.com/pseudomuto/tmprl-connector/controlplane/serviceaccounts/v1"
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

// Unary authorization is covered end to end by the server tests. No control
// plane service streams yet, so the streaming check is tested directly.
func TestAuthorizeStream(t *testing.T) {
	t.Parallel()

	root := identitytest.NewRoot(t, "root")
	issuing := root.NewIssuingCA(t, "issuing")

	tests := []struct {
		name        string
		method      string
		wantCode    codes.Code
		wantHandled bool
	}{
		{
			name:        "a service account reaches a tenant-scoped stream",
			method:      "/sites.v1.SitesService/Watch",
			wantCode:    codes.OK,
			wantHandled: true,
		},
		{
			name:     "a method without a rule on a service with per-method rules is denied",
			method:   "/" + serviceaccounts.ServiceAccountsService_ServiceDesc.ServiceName + "/Watch",
			wantCode: codes.PermissionDenied,
		},
		{
			name:     "a service account is denied a global-admin-only stream",
			method:   "/" + accounts.AccountsService_ServiceDesc.ServiceName + "/Watch",
			wantCode: codes.PermissionDenied,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			ctx := peer.NewContext(t.Context(), &peer.Peer{AuthInfo: credentials.TLSInfo{State: tls.ConnectionState{
				VerifiedChains: [][]*x509.Certificate{{issuing.IssueServiceAccount(t, "acmeco", "svc").Leaf, issuing.Cert, root.Cert}},
			}}})
			ctx, err := identity.NewAuthenticator(nil, nil).Authenticate(ctx)
			require.NoError(t, err)

			handled := false
			err = controlplane.AuthorizeStream(nil, fakeStream{ctx: ctx}, &grpc.StreamServerInfo{FullMethod: tt.method},
				func(any, grpc.ServerStream) error {
					handled = true
					return nil
				})

			require.Equal(t, tt.wantCode, status.Code(err), "error: %v", err)
			require.Equal(t, tt.wantHandled, handled)
		})
	}
}
