package controlplane_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-logr/logr/funcr"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"github.com/pseudomuto/tmprl-connector/controlplane/accounts/v1"
	"github.com/pseudomuto/tmprl-connector/controlplane/sites/v1"
	"github.com/pseudomuto/tmprl-connector/internal/controlplane"
	"github.com/pseudomuto/tmprl-connector/internal/identity/identitytest"
)

const testAudience = "tmprl-connector"

// tokenEnv is a platform issuer and an issuer for the env's "acmeco" account,
// registered in an issuers file.
type tokenEnv struct {
	platform, acme *identitytest.Issuer
	file           string
}

// The token rules themselves are tested in identity. These tests check that
// the server accepts tokens alongside client certificates and applies the
// right per-service rule to each kind of caller.

func TestServerAuthorizesCallers(t *testing.T) {
	t.Parallel()

	env := newTestEnv(t)
	tokens := newTokenEnv(t)
	addr := startServer(t, tokens.Config(t, env))

	accountUser := tokens.acme.Mint(t, map[string]any{"aud": testAudience, "sub": "u1"})
	accountAdmin := tokens.acme.Mint(t, map[string]any{"aud": testAudience, "sub": "u2", "groups": []string{"tmprl-owners"}})
	globalAdmin := tokens.platform.Mint(t, map[string]any{"aud": testAudience, "sub": "op1", "groups": []string{"tmprl-platform-admins"}})

	tests := []struct {
		name         string
		cert         bool
		token        string
		wantSites    codes.Code
		wantAccounts codes.Code // AccountsService.Create is a stub, so getting through means Unimplemented
	}{
		{name: "a service account", cert: true, wantSites: codes.OK, wantAccounts: codes.PermissionDenied},
		{name: "an account user", token: accountUser, wantSites: codes.OK, wantAccounts: codes.PermissionDenied},
		{name: "an account admin", token: accountAdmin, wantSites: codes.OK, wantAccounts: codes.PermissionDenied},
		{name: "a global admin", token: globalAdmin, wantSites: codes.PermissionDenied, wantAccounts: codes.Unimplemented},
		{name: "neither a certificate nor a token", wantSites: codes.Unauthenticated, wantAccounts: codes.Unauthenticated},
		{name: "both a certificate and a token", cert: true, token: accountUser, wantSites: codes.Unauthenticated, wantAccounts: codes.Unauthenticated},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			clientTLS := env.ClientTLS(nil)
			if tt.cert {
				clientTLS = env.ClientTLS(env.AccountClient(t))
			}
			conn := dial(t, addr, clientTLS)

			ctx := t.Context()
			if tt.token != "" {
				ctx = metadata.AppendToOutgoingContext(ctx, "authorization", "Bearer "+tt.token)
			}

			_, err := sites.NewSitesServiceClient(conn).Register(ctx, &sites.RegisterRequest{Id: "gcp-us-east1-001"})
			require.Equal(t, tt.wantSites, status.Code(err), "SitesService error: %v", err)

			_, err = accounts.NewAccountsServiceClient(conn).Create(ctx, &accounts.CreateRequest{Name: "Acme Corp"})
			require.Equal(t, tt.wantAccounts, status.Code(err), "AccountsService error: %v", err)
		})
	}
}

func TestServerLogsTokenCallers(t *testing.T) {
	t.Parallel()

	env := newTestEnv(t)
	tokens := newTokenEnv(t)

	var (
		mu    sync.Mutex
		lines []string
	)
	cfg := tokens.Config(t, env)
	cfg.Logger = funcr.New(func(prefix, args string) {
		mu.Lock()
		defer mu.Unlock()
		lines = append(lines, args)
	}, funcr.Options{})
	addr := startServer(t, cfg)

	ctx := metadata.AppendToOutgoingContext(t.Context(), "authorization",
		"Bearer "+tokens.acme.Mint(t, map[string]any{"aud": testAudience, "sub": "u1", "groups": []string{"tmprl-owners"}}))
	_, err := sites.NewSitesServiceClient(dial(t, addr, env.ClientTLS(nil))).
		Register(ctx, &sites.RegisterRequest{Id: "gcp-us-east1-001"})
	require.NoError(t, err)

	want := []string{
		`"account"="acmeco"`,
		`"principalKind"="user"`,
		`"principal"="u1"`,
		`"accountAdmin"=true`,
		`"globalAdmin"=false`,
	}
	require.Eventually(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		for _, line := range lines {
			if !strings.Contains(line, "sites.v1.SitesService") {
				continue
			}
			for _, w := range want {
				if !strings.Contains(line, w) {
					return false
				}
			}
			return true
		}
		return false
	}, 2*time.Second, 10*time.Millisecond, "no RPC log line with %v; lines: %v", want, lines)
}

func TestServerWithoutIssuersRequiresCertificates(t *testing.T) {
	t.Parallel()

	env := newTestEnv(t)
	tokens := newTokenEnv(t)
	addr := startServer(t, env.Config(t)) // no OIDCIssuersFile

	ctx := metadata.AppendToOutgoingContext(t.Context(), "authorization",
		"Bearer "+tokens.acme.Mint(t, map[string]any{"aud": testAudience, "sub": "u1"}))
	_, err := sites.NewSitesServiceClient(dial(t, addr, env.ClientTLS(nil))).
		Register(ctx, &sites.RegisterRequest{Id: "gcp-us-east1-001"})

	require.Equal(t, codes.Unavailable, status.Code(err), "want a failed handshake; error: %v", err)
}

func newTokenEnv(t *testing.T) *tokenEnv {
	t.Helper()

	e := &tokenEnv{platform: identitytest.NewIssuer(t), acme: identitytest.NewIssuer(t)}
	e.file = filepath.Join(t.TempDir(), "issuers.yaml")
	config := fmt.Sprintf(`platform:
  issuer: %[1]s
  audience: %[3]s
  requiredClaim: {name: groups, value: tmprl-platform-admins}
accounts:
  - issuer: %[2]s
    account: acmeco
    audience: %[3]s
    accountAdminClaim: {name: groups, value: tmprl-owners}
`, e.platform.URL, e.acme.URL, testAudience)
	require.NoError(t, os.WriteFile(e.file, []byte(config), 0o600))

	return e
}

// Config returns env's server config with bearer tokens from e's issuers
// enabled.
func (e *tokenEnv) Config(t *testing.T, env *testEnv) controlplane.Config {
	cfg := env.Config(t)
	cfg.OIDCIssuersFile = e.file
	cfg.OIDCHTTPClient = identitytest.HTTPClient(e.platform, e.acme)
	return cfg
}

// accountAdmin mints a token for an acmeco account admin.
func (e *tokenEnv) accountAdmin(t *testing.T) string {
	return e.acme.Mint(t, map[string]any{"aud": testAudience, "sub": "owner", "groups": []string{"tmprl-owners"}})
}

// accountUser mints a token for an acmeco user who isn't an account admin.
func (e *tokenEnv) accountUser(t *testing.T) string {
	return e.acme.Mint(t, map[string]any{"aud": testAudience, "sub": "user"})
}

// globalAdmin mints a token for a global admin from the platform issuer.
func (e *tokenEnv) globalAdmin(t *testing.T) string {
	return e.platform.Mint(t, map[string]any{"aud": testAudience, "sub": "op", "groups": []string{"tmprl-platform-admins"}})
}
