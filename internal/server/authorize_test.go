package server_test

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"testing"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"

	"github.com/pseudomuto/tmprl-connector/internal/identity"
	"github.com/pseudomuto/tmprl-connector/internal/identity/identitytest"
	"github.com/pseudomuto/tmprl-connector/internal/server"
)

// fakeStream is a grpc.ServerStream that only carries a context.
type fakeStream struct {
	grpc.ServerStream
	ctx context.Context
}

func (s fakeStream) Context() context.Context { return s.ctx }

// Unary authorization is covered end to end by each plane's server tests. No
// service streams yet, so the streaming check is tested directly.
func TestPolicyStreamInterceptor(t *testing.T) {
	t.Parallel()

	root := identitytest.NewRoot(t, "root")
	issuing := root.NewIssuingCA(t, "issuing")

	allow := func(context.Context) error { return nil }
	deny := func(context.Context) error { return status.Error(codes.PermissionDenied, "denied by tenant rule") }
	policy := func(tenant func(context.Context) error) server.Policy {
		return server.Policy{
			GlobalAdminOnly: []string{"admin.v1.AdminService"},
			Tenant:          tenant,
			MethodRules: map[string]map[string]func(context.Context) error{
				"rules.v1.RulesService": {"/rules.v1.RulesService/Allowed": allow},
			},
		}
	}

	tests := []struct {
		name        string
		policy      server.Policy
		method      string
		wantCode    codes.Code
		wantHandled bool
	}{
		{
			name:        "a tenant reaches a tenant-scoped stream",
			policy:      policy(identity.RequireAccount),
			method:      "/sites.v1.SitesService/Watch",
			wantHandled: true,
		},
		{
			name:        "a method with a rule on a service with per-method rules is allowed",
			policy:      policy(identity.RequireAccount),
			method:      "/rules.v1.RulesService/Allowed",
			wantHandled: true,
		},
		{
			name:     "a method without a rule on a service with per-method rules is denied",
			policy:   policy(identity.RequireAccount),
			method:   "/rules.v1.RulesService/Watch",
			wantCode: codes.PermissionDenied,
		},
		{
			name:     "a global-admin-only stream denies a service account",
			policy:   policy(identity.RequireAccount),
			method:   "/admin.v1.AdminService/Watch",
			wantCode: codes.PermissionDenied,
		},
		{
			name:     "a tenant rule failure denies the stream",
			policy:   policy(deny),
			method:   "/sites.v1.SitesService/Watch",
			wantCode: codes.PermissionDenied,
		},
		{
			name:        "infrastructure streams only need authentication",
			policy:      policy(deny),
			method:      "/grpc.health.v1.Health/Watch",
			wantHandled: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			ctx := peer.NewContext(t.Context(), &peer.Peer{AuthInfo: credentials.TLSInfo{State: tls.ConnectionState{
				VerifiedChains: [][]*x509.Certificate{{issuing.IssueServiceAccount(t, "acmeco", "svc").Leaf, issuing.Cert, root.Cert}},
			}}})
			ctx, err := identity.NewServiceAccountAuthenticator(nil, logr.Discard()).Authenticate(ctx)
			require.NoError(t, err)

			handled := false
			err = server.StreamInterceptor(tt.policy)(nil, fakeStream{ctx: ctx}, &grpc.StreamServerInfo{FullMethod: tt.method},
				func(any, grpc.ServerStream) error {
					handled = true
					return nil
				})

			require.Equal(t, tt.wantCode, status.Code(err), "error: %v", err)
			require.Equal(t, tt.wantHandled, handled)
		})
	}
}
