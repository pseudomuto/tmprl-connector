package identity_test

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"path/filepath"
	"testing"

	"github.com/go-logr/logr/testr"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"

	"github.com/pseudomuto/tmprl-connector/internal/identity"
	"github.com/pseudomuto/tmprl-connector/internal/identity/identitytest"
)

func TestAuthenticator(t *testing.T) {
	t.Parallel()

	root := identitytest.NewRoot(t, "root")
	issuing := root.NewIssuingCA(t, "issuing")
	svc := issuing.IssueServiceAccount(t, "acmeco", "svc")
	leaf := svc.Leaf
	chains := [][]*x509.Certificate{{leaf, issuing.Cert, root.Cert}}

	env := newIssuerEnv(t)
	tokens := env.store(t, env.config())
	token := env.acme.Mint(t, map[string]any{"aud": testAudience, "sub": "u1"})

	rootsFile := filepath.Join(t.TempDir(), "roots.pem")
	identitytest.WriteCAs(t, rootsFile, root)
	ts, err := identity.NewTrustStore(rootsFile, "", testr.New(t))
	require.NoError(t, err)
	assertions, err := identity.NewAssertionVerifier(ts, assertionAudience)
	require.NoError(t, err)
	assertion := identitytest.SignAssertion(t, svc, assertionAudience, nil, nil)

	// IdP-signed tokens that look like assertions in one way or another.
	idpTyped := env.acme.MintWithHeader(t, map[string]any{"typ": identity.ServiceAccountAssertionType},
		map[string]any{"aud": testAudience, "sub": "u1"})
	idpWithX5C := env.acme.MintWithHeader(t, map[string]any{"x5c": []string{
		base64.StdEncoding.EncodeToString(svc.Certificate[0]),
		base64.StdEncoding.EncodeToString(svc.Certificate[1]),
	}}, map[string]any{"aud": testAudience, "sub": "u1"})

	wantSvc := identity.Tenant{
		AccountID: "acmeco",
		Principal: identity.Principal{Kind: identity.PrincipalServiceAccount, Name: "svc"},
	}
	wantUser := identity.Tenant{
		AccountID: "acmeco",
		Roles:     identity.RoleMember,
		Principal: identity.Principal{Kind: identity.PrincipalUser, Name: "u1"},
	}

	tlsPeer := func(ctx context.Context, chains [][]*x509.Certificate) context.Context {
		return peer.NewContext(ctx, &peer.Peer{AuthInfo: credentials.TLSInfo{State: tls.ConnectionState{VerifiedChains: chains}}})
	}
	withAuth := func(ctx context.Context, value string) context.Context {
		return metadata.NewIncomingContext(ctx, metadata.Pairs("authorization", value))
	}

	tests := []struct {
		name       string
		authn      *identity.Authenticator // when set, used instead of NewAuthenticator(tokens, assertions)
		tokens     *identity.IssuerStore
		assertions *identity.AssertionVerifier
		ctx        func(*testing.T) context.Context
		want       identity.Tenant
		wantErr    string
	}{
		{
			name:   "a client certificate is a service account",
			tokens: tokens,
			ctx:    func(t *testing.T) context.Context { return tlsPeer(t.Context(), chains) },
			want: identity.Tenant{
				AccountID: "acmeco",
				Principal: identity.Principal{Kind: identity.PrincipalServiceAccount, Name: "svc"},
			},
		},
		{
			name:   "a bearer token is a user",
			tokens: tokens,
			ctx:    func(t *testing.T) context.Context { return withAuth(tlsPeer(t.Context(), nil), "Bearer "+token) },
			want: identity.Tenant{
				AccountID: "acmeco",
				Roles:     identity.RoleMember,
				Principal: identity.Principal{Kind: identity.PrincipalUser, Name: "u1"},
			},
		},
		{
			name:    "a client certificate and a bearer token together are rejected",
			tokens:  tokens,
			ctx:     func(t *testing.T) context.Context { return withAuth(tlsPeer(t.Context(), chains), "Bearer "+token) },
			wantErr: "both a client certificate and an authorization header",
		},
		{
			name:    "a bearer token without an issuer store is rejected",
			ctx:     func(t *testing.T) context.Context { return withAuth(tlsPeer(t.Context(), nil), "Bearer "+token) },
			wantErr: "bearer tokens aren't accepted",
		},
		{
			name:    "an invalid bearer token is rejected",
			tokens:  tokens,
			ctx:     func(t *testing.T) context.Context { return withAuth(tlsPeer(t.Context(), nil), "Bearer not-a-jwt") },
			wantErr: "malformed bearer token",
		},
		{
			name:    "a non-bearer authorization scheme is rejected",
			tokens:  tokens,
			ctx:     func(t *testing.T) context.Context { return withAuth(tlsPeer(t.Context(), nil), "Basic dTpw") },
			wantErr: "authorization scheme",
		},
		{
			name:    "no certificate and no token is rejected",
			tokens:  tokens,
			ctx:     func(t *testing.T) context.Context { return tlsPeer(t.Context(), nil) },
			wantErr: "no client certificate or bearer token",
		},
		{
			name:    "no peer is rejected",
			tokens:  tokens,
			ctx:     func(t *testing.T) context.Context { return withAuth(t.Context(), "Bearer "+token) },
			wantErr: "no peer information",
		},
		{
			name:   "a connection without TLS is rejected",
			tokens: tokens,
			ctx: func(t *testing.T) context.Context {
				return withAuth(peer.NewContext(t.Context(), &peer.Peer{}), "Bearer "+token)
			},
			wantErr: "not using TLS",
		},
		{
			name:       "an assertion is a service account with no roles",
			tokens:     tokens,
			assertions: assertions,
			ctx:        func(t *testing.T) context.Context { return withAuth(tlsPeer(t.Context(), nil), "Bearer "+assertion) },
			want:       wantSvc,
		},
		{
			name:       "a user's token is still a user when assertions are accepted",
			tokens:     tokens,
			assertions: assertions,
			ctx:        func(t *testing.T) context.Context { return withAuth(tlsPeer(t.Context(), nil), "Bearer "+token) },
			want:       wantUser,
		},
		{
			name:    "an assertion is rejected when assertions aren't accepted",
			tokens:  tokens,
			ctx:     func(t *testing.T) context.Context { return withAuth(tlsPeer(t.Context(), nil), "Bearer "+assertion) },
			wantErr: "service account assertions aren't accepted",
		},
		{
			name:       "a user's token is rejected when only assertions are accepted",
			assertions: assertions,
			ctx:        func(t *testing.T) context.Context { return withAuth(tlsPeer(t.Context(), nil), "Bearer "+token) },
			wantErr:    "user bearer tokens aren't accepted",
		},
		{
			name:       "a client certificate and an assertion together are rejected",
			tokens:     tokens,
			assertions: assertions,
			ctx:        func(t *testing.T) context.Context { return withAuth(tlsPeer(t.Context(), chains), "Bearer "+assertion) },
			wantErr:    "both a client certificate and an authorization header",
		},
		{
			name:       "an IdP token with the assertion typ is verified as an assertion and rejected",
			tokens:     tokens,
			assertions: assertions,
			ctx:        func(t *testing.T) context.Context { return withAuth(tlsPeer(t.Context(), nil), "Bearer "+idpTyped) },
			wantErr:    "service account assertion: unsupported header parameter",
		},
		{
			name:       "an IdP token carrying a service account's x5c is still a user",
			tokens:     tokens,
			assertions: assertions,
			ctx:        func(t *testing.T) context.Context { return withAuth(tlsPeer(t.Context(), nil), "Bearer "+idpWithX5C) },
			want:       wantUser,
		},
		{
			name:  "a user authenticator accepts a user's token",
			authn: identity.NewUserAuthenticator(tokens),
			ctx:   func(t *testing.T) context.Context { return withAuth(tlsPeer(t.Context(), nil), "Bearer "+token) },
			want:  wantUser,
		},
		{
			name:    "a user authenticator rejects a client certificate",
			authn:   identity.NewUserAuthenticator(tokens),
			ctx:     func(t *testing.T) context.Context { return tlsPeer(t.Context(), chains) },
			wantErr: "client certificates aren't accepted",
		},
		{
			name:    "a user authenticator rejects a client certificate even with a valid token",
			authn:   identity.NewUserAuthenticator(tokens),
			ctx:     func(t *testing.T) context.Context { return withAuth(tlsPeer(t.Context(), chains), "Bearer "+token) },
			wantErr: "client certificates aren't accepted",
		},
		{
			name:    "a user authenticator rejects a service account assertion",
			authn:   identity.NewUserAuthenticator(tokens),
			ctx:     func(t *testing.T) context.Context { return withAuth(tlsPeer(t.Context(), nil), "Bearer "+assertion) },
			wantErr: "service account assertions aren't accepted",
		},
		{
			name:  "a service account authenticator accepts a client certificate",
			authn: identity.NewServiceAccountAuthenticator(assertions),
			ctx:   func(t *testing.T) context.Context { return tlsPeer(t.Context(), chains) },
			want:  wantSvc,
		},
		{
			name:  "a service account authenticator accepts an assertion",
			authn: identity.NewServiceAccountAuthenticator(assertions),
			ctx:   func(t *testing.T) context.Context { return withAuth(tlsPeer(t.Context(), nil), "Bearer "+assertion) },
			want:  wantSvc,
		},
		{
			name:    "a service account authenticator rejects a user's token",
			authn:   identity.NewServiceAccountAuthenticator(assertions),
			ctx:     func(t *testing.T) context.Context { return withAuth(tlsPeer(t.Context(), nil), "Bearer "+token) },
			wantErr: "user bearer tokens aren't accepted",
		},
		{
			name:    "a service account authenticator without assertions rejects assertions",
			authn:   identity.NewServiceAccountAuthenticator(nil),
			ctx:     func(t *testing.T) context.Context { return withAuth(tlsPeer(t.Context(), nil), "Bearer "+assertion) },
			wantErr: "service account assertions aren't accepted",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			authn := tt.authn
			if authn == nil {
				authn = identity.NewAuthenticator(tt.tokens, tt.assertions)
			}
			ctx, err := authn.Authenticate(tt.ctx(t))
			if tt.wantErr != "" {
				require.Nil(t, ctx)
				require.Equal(t, codes.Unauthenticated, status.Code(err), "error: %v", err)
				require.ErrorContains(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)

			tenant, ok := identity.TenantFromContext(ctx)
			require.True(t, ok, "tenant missing from context")
			require.Equal(t, tt.want, tenant)
		})
	}
}

func TestTenantIs(t *testing.T) {
	t.Parallel()

	admin := identity.Tenant{Roles: identity.RoleMember | identity.RoleAdmin}

	tests := []struct {
		name   string
		tenant identity.Tenant
		role   identity.Role
		want   bool
	}{
		{name: "a held role matches", tenant: admin, role: identity.RoleAdmin, want: true},
		{name: "a role that isn't held doesn't match", tenant: admin, role: identity.RoleGlobalAdmin, want: false},
		{name: "several roles match only if all are held", tenant: admin, role: identity.RoleAdmin | identity.RoleGlobalAdmin, want: false},
		{name: "no role never matches", tenant: admin, role: 0, want: false},
		{name: "a tenant without roles matches nothing", tenant: identity.Tenant{}, role: identity.RoleMember, want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			require.Equal(t, tt.want, tt.tenant.Is(tt.role))
		})
	}
}

func TestRoleString(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		role identity.Role
		want string
	}{
		{name: "no roles", role: 0, want: ""},
		{name: "one role", role: identity.RoleGlobalAdmin, want: "globalAdmin"},
		{name: "several roles", role: identity.RoleMember | identity.RoleAdmin, want: "member|admin"},
		{name: "unknown bits are shown", role: identity.RoleMember | 1<<7, want: "member|0x80"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			require.Equal(t, tt.want, tt.role.String())
		})
	}
}

func TestRequireGlobalAdmin(t *testing.T) {
	t.Parallel()

	env := newIssuerEnv(t)
	tokens := env.store(t, env.config())

	tests := []struct {
		name     string
		ctx      func(*testing.T) context.Context
		wantCode codes.Code
	}{
		{
			name:     "a platform user is allowed",
			ctx:      func(t *testing.T) context.Context { return platformUserContext(t, env, tokens) },
			wantCode: codes.OK,
		},
		{
			name:     "an account admin is denied",
			ctx:      func(t *testing.T) context.Context { return accountAdminContext(t, env, tokens) },
			wantCode: codes.PermissionDenied,
		},
		{
			name:     "a service account is denied",
			ctx:      serviceAccountContext,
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

			err := identity.RequireGlobalAdmin(tt.ctx(t))
			require.Equal(t, tt.wantCode, status.Code(err), "error: %v", err)
		})
	}
}

func TestRequireAccount(t *testing.T) {
	t.Parallel()

	env := newIssuerEnv(t)
	tokens := env.store(t, env.config())

	tests := []struct {
		name     string
		ctx      func(*testing.T) context.Context
		wantCode codes.Code
	}{
		{
			name:     "an account user is allowed",
			ctx:      func(t *testing.T) context.Context { return accountAdminContext(t, env, tokens) },
			wantCode: codes.OK,
		},
		{
			name:     "a platform user without an account is denied",
			ctx:      func(t *testing.T) context.Context { return platformUserContext(t, env, tokens) },
			wantCode: codes.PermissionDenied,
		},
		{
			name:     "a service account is allowed",
			ctx:      serviceAccountContext,
			wantCode: codes.OK,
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

			err := identity.RequireAccount(tt.ctx(t))
			require.Equal(t, tt.wantCode, status.Code(err), "error: %v", err)
		})
	}
}

func TestRequireAccountAdmin(t *testing.T) {
	t.Parallel()

	env := newIssuerEnv(t)
	tokens := env.store(t, env.config())

	tests := []struct {
		name     string
		ctx      func(*testing.T) context.Context
		wantCode codes.Code
	}{
		{
			name:     "an account admin is allowed",
			ctx:      func(t *testing.T) context.Context { return accountAdminContext(t, env, tokens) },
			wantCode: codes.OK,
		},
		{
			name:     "an account user is denied",
			ctx:      func(t *testing.T) context.Context { return accountUserContext(t, env, tokens) },
			wantCode: codes.PermissionDenied,
		},
		{
			name:     "a global admin is denied",
			ctx:      func(t *testing.T) context.Context { return platformUserContext(t, env, tokens) },
			wantCode: codes.PermissionDenied,
		},
		{
			name:     "a service account is denied",
			ctx:      serviceAccountContext,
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

			err := identity.RequireAccountAdmin(tt.ctx(t))
			require.Equal(t, tt.wantCode, status.Code(err), "error: %v", err)
		})
	}
}

func TestRequireServiceAccount(t *testing.T) {
	t.Parallel()

	env := newIssuerEnv(t)
	tokens := env.store(t, env.config())

	tests := []struct {
		name     string
		ctx      func(*testing.T) context.Context
		wantCode codes.Code
	}{
		{
			name:     "a service account is allowed",
			ctx:      serviceAccountContext,
			wantCode: codes.OK,
		},
		{
			name:     "an account admin is denied",
			ctx:      func(t *testing.T) context.Context { return accountAdminContext(t, env, tokens) },
			wantCode: codes.PermissionDenied,
		},
		{
			name:     "a global admin is denied",
			ctx:      func(t *testing.T) context.Context { return platformUserContext(t, env, tokens) },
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

			err := identity.RequireServiceAccount(tt.ctx(t))
			require.Equal(t, tt.wantCode, status.Code(err), "error: %v", err)
		})
	}
}

// serviceAccountContext returns a context authenticated as an mTLS service
// account.
func serviceAccountContext(t *testing.T) context.Context {
	t.Helper()

	root := identitytest.NewRoot(t, "root")
	issuing := root.NewIssuingCA(t, "issuing")
	ctx := peer.NewContext(t.Context(), &peer.Peer{AuthInfo: credentials.TLSInfo{State: tls.ConnectionState{
		VerifiedChains: [][]*x509.Certificate{{issuing.IssueServiceAccount(t, "acmeco", "svc").Leaf, issuing.Cert, root.Cert}},
	}}})
	ctx, err := identity.NewAuthenticator(nil, nil).Authenticate(ctx)
	require.NoError(t, err)
	return ctx
}

// platformUserContext returns a context authenticated as a global admin from
// env's platform issuer.
func platformUserContext(t *testing.T, env *issuerEnv, tokens *identity.IssuerStore) context.Context {
	t.Helper()

	return userContext(t, tokens, env.platform.Mint(t, map[string]any{
		"aud": testAudience, "sub": "op1", "groups": []string{"tmprl-platform-admins"},
	}))
}

// accountAdminContext returns a context authenticated as an account admin of
// acmeco.
func accountAdminContext(t *testing.T, env *issuerEnv, tokens *identity.IssuerStore) context.Context {
	t.Helper()

	return userContext(t, tokens, env.acme.Mint(t, map[string]any{
		"aud": testAudience, "sub": "u1", "groups": []string{"tmprl-owners"},
	}))
}

func userContext(t *testing.T, tokens *identity.IssuerStore, token string) context.Context {
	t.Helper()

	ctx := peer.NewContext(t.Context(), &peer.Peer{AuthInfo: credentials.TLSInfo{}})
	ctx = metadata.NewIncomingContext(ctx, metadata.Pairs("authorization", "Bearer "+token))
	ctx, err := identity.NewAuthenticator(tokens, nil).Authenticate(ctx)
	require.NoError(t, err)
	return ctx
}

// accountUserContext returns a context authenticated as an acmeco user who
// isn't an account admin.
func accountUserContext(t *testing.T, env *issuerEnv, tokens *identity.IssuerStore) context.Context {
	t.Helper()

	return userContext(t, tokens, env.acme.Mint(t, map[string]any{"aud": testAudience, "sub": "u2"}))
}
