package identity_test

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/go-logr/logr"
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

type (
	// verifierFunc adapts a function to identity.UserTokenVerifier.
	verifierFunc func(ctx context.Context, rawToken string) (identity.Tenant, error)

	// brokerEnv is a broker and a verifier that trusts it with
	// brokerRegistrations: acmeco, globex, and the platform account.
	brokerEnv struct {
		broker *identitytest.Issuer
		tokens *identity.BrokerVerifier
	}
)

func TestAuthenticator(t *testing.T) {
	t.Parallel()

	root := identitytest.NewRoot(t, "root")
	issuing := root.NewIssuingCA(t, "issuing")
	svc := issuing.IssueSite(t, "acmeco", "svc")
	leaf := svc.Leaf
	chains := [][]*x509.Certificate{{leaf, issuing.Cert, root.Cert}}

	env := newBrokerEnv(t)
	tokens := env.tokens
	token := env.broker.Mint(t, brokerClaims("acmeco", "acmeco.okta", "u1", nil))

	rootsFile := filepath.Join(t.TempDir(), "roots.pem")
	identitytest.WriteCAs(t, rootsFile, root)
	ts, err := identity.NewTrustStore(rootsFile, "", testr.New(t))
	require.NoError(t, err)
	assertions, err := identity.NewAssertionVerifier(ts, assertionAudience)
	require.NoError(t, err)
	assertion := identitytest.SignAssertion(t, svc, assertionAudience, nil, nil)
	// Signed like an assertion, but with the typ service accounts used
	// before they were sites. Only typ decides the kind, so it's a user's.
	oldTyped := identitytest.SignAssertion(t, svc, assertionAudience, map[string]any{"typ": "tmprl-sa+jwt"}, nil)

	// Broker-signed tokens that look like assertions in one way or another.
	idpTyped := env.broker.MintWithHeader(t, map[string]any{"typ": identity.SiteAssertionType},
		brokerClaims("acmeco", "acmeco.okta", "u1", nil))
	idpWithX5C := env.broker.MintWithHeader(t, map[string]any{"x5c": []string{
		base64.StdEncoding.EncodeToString(svc.Certificate[0]),
		base64.StdEncoding.EncodeToString(svc.Certificate[1]),
	}}, brokerClaims("acmeco", "acmeco.okta", "u1", nil))

	wantSvc := identity.Tenant{
		AccountID: "acmeco",
		Principal: identity.Principal{Kind: identity.PrincipalSite, Name: "svc"},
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
		name    string
		authn   *identity.Authenticator
		ctx     func(*testing.T) context.Context
		want    identity.Tenant
		wantErr string
	}{
		{
			name:    "a client certificate and a bearer token together are rejected",
			authn:   identity.NewSiteAuthenticator(assertions, logr.Discard()),
			ctx:     func(t *testing.T) context.Context { return withAuth(tlsPeer(t.Context(), chains), "Bearer "+token) },
			wantErr: "both a client certificate and an authorization header",
		},
		{
			name:    "a client certificate and an assertion together are rejected",
			authn:   identity.NewSiteAuthenticator(assertions, logr.Discard()),
			ctx:     func(t *testing.T) context.Context { return withAuth(tlsPeer(t.Context(), chains), "Bearer "+assertion) },
			wantErr: "both a client certificate and an authorization header",
		},
		{
			name:    "a user authenticator without issuers rejects tokens",
			authn:   identity.NewUserAuthenticator(nil, logr.Discard()),
			ctx:     func(t *testing.T) context.Context { return withAuth(tlsPeer(t.Context(), nil), "Bearer "+token) },
			wantErr: "user bearer tokens aren't accepted",
		},
		{
			name:    "an invalid bearer token is rejected",
			authn:   identity.NewUserAuthenticator(tokens, logr.Discard()),
			ctx:     func(t *testing.T) context.Context { return withAuth(tlsPeer(t.Context(), nil), "Bearer not-a-jwt") },
			wantErr: "malformed bearer token",
		},
		{
			name:    "a non-bearer authorization scheme is rejected",
			authn:   identity.NewUserAuthenticator(tokens, logr.Discard()),
			ctx:     func(t *testing.T) context.Context { return withAuth(tlsPeer(t.Context(), nil), "Basic dTpw") },
			wantErr: "authorization scheme",
		},
		{
			name:    "no certificate and no token is rejected",
			authn:   identity.NewUserAuthenticator(tokens, logr.Discard()),
			ctx:     func(t *testing.T) context.Context { return tlsPeer(t.Context(), nil) },
			wantErr: "no client certificate or bearer token",
		},
		{
			name:    "no peer is rejected",
			authn:   identity.NewUserAuthenticator(tokens, logr.Discard()),
			ctx:     func(t *testing.T) context.Context { return withAuth(t.Context(), "Bearer "+token) },
			wantErr: "no peer information",
		},
		{
			name:  "a connection without TLS is rejected",
			authn: identity.NewUserAuthenticator(tokens, logr.Discard()),
			ctx: func(t *testing.T) context.Context {
				return withAuth(peer.NewContext(t.Context(), &peer.Peer{}), "Bearer "+token)
			},
			wantErr: "not using TLS",
		},
		{
			name:    "an IdP token with the assertion typ is verified as an assertion and rejected",
			authn:   identity.NewSiteAuthenticator(assertions, logr.Discard()),
			ctx:     func(t *testing.T) context.Context { return withAuth(tlsPeer(t.Context(), nil), "Bearer "+idpTyped) },
			wantErr: "invalid site assertion",
		},
		{
			name:  "an IdP token carrying a site's x5c is still a user",
			authn: identity.NewUserAuthenticator(tokens, logr.Discard()),
			ctx:   func(t *testing.T) context.Context { return withAuth(tlsPeer(t.Context(), nil), "Bearer "+idpWithX5C) },
			want:  wantUser,
		},
		{
			name:  "a user authenticator accepts a user's token",
			authn: identity.NewUserAuthenticator(tokens, logr.Discard()),
			ctx:   func(t *testing.T) context.Context { return withAuth(tlsPeer(t.Context(), nil), "Bearer "+token) },
			want:  wantUser,
		},
		{
			name:    "a user authenticator rejects a client certificate",
			authn:   identity.NewUserAuthenticator(tokens, logr.Discard()),
			ctx:     func(t *testing.T) context.Context { return tlsPeer(t.Context(), chains) },
			wantErr: "client certificates aren't accepted",
		},
		{
			name:    "a user authenticator rejects a client certificate even with a valid token",
			authn:   identity.NewUserAuthenticator(tokens, logr.Discard()),
			ctx:     func(t *testing.T) context.Context { return withAuth(tlsPeer(t.Context(), chains), "Bearer "+token) },
			wantErr: "client certificates aren't accepted",
		},
		{
			name:    "a user authenticator rejects a site assertion",
			authn:   identity.NewUserAuthenticator(tokens, logr.Discard()),
			ctx:     func(t *testing.T) context.Context { return withAuth(tlsPeer(t.Context(), nil), "Bearer "+assertion) },
			wantErr: "site assertions aren't accepted",
		},
		{
			name:  "a site authenticator accepts a client certificate",
			authn: identity.NewSiteAuthenticator(assertions, logr.Discard()),
			ctx:   func(t *testing.T) context.Context { return tlsPeer(t.Context(), chains) },
			want:  wantSvc,
		},
		{
			name:  "a site authenticator accepts an assertion",
			authn: identity.NewSiteAuthenticator(assertions, logr.Discard()),
			ctx:   func(t *testing.T) context.Context { return withAuth(tlsPeer(t.Context(), nil), "Bearer "+assertion) },
			want:  wantSvc,
		},
		{
			name:    "a site authenticator rejects a user's token",
			authn:   identity.NewSiteAuthenticator(assertions, logr.Discard()),
			ctx:     func(t *testing.T) context.Context { return withAuth(tlsPeer(t.Context(), nil), "Bearer "+token) },
			wantErr: "user bearer tokens aren't accepted",
		},
		{
			name:    "a site authenticator rejects the old tmprl-sa+jwt typ as a user's token",
			authn:   identity.NewSiteAuthenticator(assertions, logr.Discard()),
			ctx:     func(t *testing.T) context.Context { return withAuth(tlsPeer(t.Context(), nil), "Bearer "+oldTyped) },
			wantErr: "user bearer tokens aren't accepted",
		},
		{
			name:    "a site authenticator without assertions rejects assertions",
			authn:   identity.NewSiteAuthenticator(nil, logr.Discard()),
			ctx:     func(t *testing.T) context.Context { return withAuth(tlsPeer(t.Context(), nil), "Bearer "+assertion) },
			wantErr: "site assertions aren't accepted",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			ctx, err := tt.authn.Authenticate(tt.ctx(t))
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

	env := newBrokerEnv(t)

	tests := []struct {
		name     string
		ctx      func(*testing.T) context.Context
		wantCode codes.Code
	}{
		{
			name:     "a platform user is allowed",
			ctx:      func(t *testing.T) context.Context { return platformUserContext(t, env) },
			wantCode: codes.OK,
		},
		{
			name:     "an account admin is denied",
			ctx:      func(t *testing.T) context.Context { return accountAdminContext(t, env) },
			wantCode: codes.PermissionDenied,
		},
		{
			name:     "a site is denied",
			ctx:      siteContext,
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

	env := newBrokerEnv(t)

	tests := []struct {
		name     string
		ctx      func(*testing.T) context.Context
		wantCode codes.Code
	}{
		{
			name:     "an account user is allowed",
			ctx:      func(t *testing.T) context.Context { return accountAdminContext(t, env) },
			wantCode: codes.OK,
		},
		{
			name:     "a global admin belongs to the platform account",
			ctx:      func(t *testing.T) context.Context { return platformUserContext(t, env) },
			wantCode: codes.OK,
		},
		{
			name:     "a site is allowed",
			ctx:      siteContext,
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

	env := newBrokerEnv(t)

	tests := []struct {
		name     string
		ctx      func(*testing.T) context.Context
		wantCode codes.Code
	}{
		{
			name:     "an account admin is allowed",
			ctx:      func(t *testing.T) context.Context { return accountAdminContext(t, env) },
			wantCode: codes.OK,
		},
		{
			name:     "an account user is denied",
			ctx:      func(t *testing.T) context.Context { return accountUserContext(t, env) },
			wantCode: codes.PermissionDenied,
		},
		{
			name:     "a global admin is an admin of the platform account",
			ctx:      func(t *testing.T) context.Context { return platformUserContext(t, env) },
			wantCode: codes.OK,
		},
		{
			name:     "a site is denied",
			ctx:      siteContext,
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

func TestPrincipalKinds(t *testing.T) {
	t.Parallel()

	// The kinds appear in logs and errors, so their values are part of the
	// wire format.
	require.Equal(t, identity.PrincipalKind("site"), identity.PrincipalSite)
	require.Equal(t, identity.PrincipalKind("user"), identity.PrincipalUser)
}

func TestRequireSite(t *testing.T) {
	t.Parallel()

	env := newBrokerEnv(t)

	tests := []struct {
		name     string
		ctx      func(*testing.T) context.Context
		wantCode codes.Code
	}{
		{
			name:     "a site is allowed",
			ctx:      siteContext,
			wantCode: codes.OK,
		},
		{
			name:     "an account admin is denied",
			ctx:      func(t *testing.T) context.Context { return accountAdminContext(t, env) },
			wantCode: codes.PermissionDenied,
		},
		{
			name:     "a global admin is denied",
			ctx:      func(t *testing.T) context.Context { return platformUserContext(t, env) },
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

			err := identity.RequireSite(tt.ctx(t))
			require.Equal(t, tt.wantCode, status.Code(err), "error: %v", err)
		})
	}
}

// siteContext returns a context authenticated as an mTLS site.
func siteContext(t *testing.T) context.Context {
	t.Helper()

	root := identitytest.NewRoot(t, "root")
	issuing := root.NewIssuingCA(t, "issuing")
	ctx := peer.NewContext(t.Context(), &peer.Peer{AuthInfo: credentials.TLSInfo{State: tls.ConnectionState{
		VerifiedChains: [][]*x509.Certificate{{issuing.IssueSite(t, "acmeco", "svc").Leaf, issuing.Cert, root.Cert}},
	}}})
	ctx, err := identity.NewSiteAuthenticator(nil, logr.Discard()).Authenticate(ctx)
	require.NoError(t, err)
	return ctx
}

// platformUserContext returns a context authenticated as a global admin, an
// admin of the platform account.
func platformUserContext(t *testing.T, env *brokerEnv) context.Context {
	t.Helper()

	return userContext(t, env.tokens, env.broker.Mint(t, brokerClaims(identity.PlatformAccountID,
		identity.PlatformAccountID+".sso", "op1", map[string]any{"groups": []string{"tmprl-platform-admins"}})))
}

// accountAdminContext returns a context authenticated as an account admin of
// acmeco.
func accountAdminContext(t *testing.T, env *brokerEnv) context.Context {
	t.Helper()

	return userContext(t, env.tokens, env.broker.Mint(t, brokerClaims("acmeco", "acmeco.okta", "u1",
		map[string]any{"groups": []string{"tmprl-owners"}})))
}

// accountUserContext returns a context authenticated as an acmeco user who
// isn't an account admin.
func accountUserContext(t *testing.T, env *brokerEnv) context.Context {
	t.Helper()

	return userContext(t, env.tokens, env.broker.Mint(t, brokerClaims("acmeco", "acmeco.okta", "u2", nil)))
}

func userContext(t *testing.T, tokens identity.UserTokenVerifier, token string) context.Context {
	t.Helper()

	ctx := peer.NewContext(t.Context(), &peer.Peer{AuthInfo: credentials.TLSInfo{}})
	ctx = metadata.NewIncomingContext(ctx, metadata.Pairs("authorization", "Bearer "+token))
	ctx, err := identity.NewUserAuthenticator(tokens, logr.Discard()).Authenticate(ctx)
	require.NoError(t, err)
	return ctx
}

func TestNewUserAuthenticatorAcceptsAnyVerifier(t *testing.T) {
	t.Parallel()

	want := identity.Tenant{
		AccountID: "acmeco",
		Roles:     identity.RoleMember,
		Principal: identity.Principal{Kind: identity.PrincipalUser, Name: "u1"},
	}
	// Authenticate reads the JWT header to tell users from sites before any
	// verifier runs, so the tokens must be JWT-shaped.
	const (
		good = "eyJhbGciOiJFUzI1NiJ9.eyJzdWIiOiJ1MSJ9.Z29vZA"
		bad  = "eyJhbGciOiJFUzI1NiJ9.eyJzdWIiOiJ1MSJ9.YmFk"
	)
	verify := verifierFunc(func(_ context.Context, raw string) (identity.Tenant, error) {
		if raw == good {
			return want, nil
		}
		return identity.Tenant{}, errors.New("not good")
	})
	authn := identity.NewUserAuthenticator(verify, logr.Discard())

	withToken := func(t *testing.T, token string) context.Context {
		ctx := peer.NewContext(t.Context(), &peer.Peer{AuthInfo: credentials.TLSInfo{}})
		return metadata.NewIncomingContext(ctx, metadata.Pairs("authorization", "Bearer "+token))
	}

	ctx, err := authn.Authenticate(withToken(t, good))
	require.NoError(t, err)
	got, ok := identity.TenantFromContext(ctx)
	require.True(t, ok)
	require.Equal(t, want, got)

	_, err = authn.Authenticate(withToken(t, bad))
	require.ErrorContains(t, err, "invalid bearer token")
	require.NotContains(t, err.Error(), "not good")
}

func TestAuthenticatorKeepsVerificationErrorsFromCallers(t *testing.T) {
	t.Parallel()

	const secret = "secret-internal-body"
	signer := identitytest.NewIssuer(t) // its key signs; the iss is overridden

	tests := []struct {
		name string
		// handler serves the issuer at base, its own URL.
		handler func(base string) http.Handler
	}{
		{
			name: "a JWKS endpoint that fails with a body",
			handler: func(base string) http.Handler {
				mux := http.NewServeMux()
				mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					_, _ = fmt.Fprintf(w, `{"issuer":%q,"jwks_uri":%q,"id_token_signing_alg_values_supported":["ES256"]}`,
						base, base+"/keys")
				})
				mux.HandleFunc("/keys", func(w http.ResponseWriter, _ *http.Request) {
					http.Error(w, secret, http.StatusInternalServerError)
				})
				return mux
			},
		},
		{
			name: "a discovery endpoint that fails with a body",
			handler: func(string) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					http.Error(w, secret, http.StatusInternalServerError)
				})
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				tt.handler("https://"+r.Host).ServeHTTP(w, r)
			}))
			t.Cleanup(srv.Close)
			base := srv.URL

			pool := x509.NewCertPool()
			pool.AddCert(srv.Certificate())
			tokens, err := identity.NewBrokerVerifier(t.Context(), base,
				identitytest.NewStaticBrokerSource(brokerRegistrations()),
				identity.NewOIDCHTTPClient(identity.OIDCClientConfig{
					RootCAs: pool, AllowedPrivateHosts: []string{hostOf(t, base)},
				}),
				testr.New(t))
			require.NoError(t, err)
			claims := brokerClaims("acmeco", "acmeco.okta", "u1", map[string]any{"iss": base})
			token := signer.Mint(t, claims)

			ctx := metadata.NewIncomingContext(
				peer.NewContext(t.Context(), &peer.Peer{AuthInfo: credentials.TLSInfo{}}),
				metadata.Pairs("authorization", "Bearer "+token))
			_, err = identity.NewUserAuthenticator(tokens, testr.New(t)).Authenticate(ctx)

			st, ok := status.FromError(err)
			require.True(t, ok, "not a status error: %v", err)
			require.Equal(t, codes.Unauthenticated, st.Code())
			require.Equal(t, "invalid bearer token", st.Message())
			require.NotContains(t, st.Message(), secret)
		})
	}
}

func (f verifierFunc) Verify(ctx context.Context, rawToken string) (identity.Tenant, error) {
	return f(ctx, rawToken)
}

// newBrokerEnv starts a broker and returns a verifier that trusts it with
// brokerRegistrations.
func newBrokerEnv(t *testing.T) *brokerEnv {
	t.Helper()

	broker := identitytest.NewIssuer(t)
	tokens, err := identity.NewBrokerVerifier(t.Context(), broker.URL,
		identitytest.NewStaticBrokerSource(brokerRegistrations()), identitytest.HTTPClient(broker), logr.Discard())
	require.NoError(t, err)

	return &brokerEnv{broker: broker, tokens: tokens}
}

// brokerClaims returns the claims of a token the broker issues to
// accountID's client for subject, who signed in through connectorID, with
// extra claims on top.
func brokerClaims(accountID, connectorID, subject string, extra map[string]any) map[string]any {
	claims := map[string]any{
		"aud": "acct-" + accountID, "sub": subject,
		"federated_claims": map[string]any{"connector_id": connectorID},
	}
	maps.Copy(claims, extra)

	return claims
}
