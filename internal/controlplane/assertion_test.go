package controlplane_test

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/pseudomuto/tmprl-connector/controlplane/accounts/v1"
	"github.com/pseudomuto/tmprl-connector/controlplane/serviceaccounts/v1"
	"github.com/pseudomuto/tmprl-connector/controlplane/sites/v1"
	"github.com/pseudomuto/tmprl-connector/internal/identity/identitytest"
)

// The assertion rules themselves are tested in identity. These tests check
// that the server accepts assertions without a client certificate, treats
// them as the service account, and re-checks them on every RPC.

const assertionAudience = "https://cp.example.com"

func TestServerAcceptsServiceAccountAssertions(t *testing.T) {
	t.Parallel()

	env := newTestEnv(t)
	cfg := env.Config(t)
	cfg.ServiceAccountAssertionAudience = assertionAudience
	addr := startServer(t, cfg)

	conn := dial(t, addr, env.ClientTLS(nil))
	ctx := tokenContext(t, identitytest.SignAssertion(t, *env.AccountClient(t), assertionAudience, nil, nil))

	_, err := sites.NewSitesServiceClient(conn).Register(ctx, &sites.RegisterRequest{Id: "gcp-us-east1-001"})
	require.NoError(t, err)

	// Like a service account over mTLS, it isn't a global admin.
	_, err = accounts.NewAccountsServiceClient(conn).Create(ctx, &accounts.CreateRequest{Name: "Acme Corp"})
	require.Equal(t, codes.PermissionDenied, status.Code(err), "error: %v", err)
}

func TestServerWithoutAssertionAudienceRequiresCertificates(t *testing.T) {
	t.Parallel()

	env := newTestEnv(t)
	addr := startServer(t, env.Config(t)) // no ServiceAccountAssertionAudience

	ctx := tokenContext(t, identitytest.SignAssertion(t, *env.AccountClient(t), assertionAudience, nil, nil))
	_, err := sites.NewSitesServiceClient(dial(t, addr, env.ClientTLS(nil))).
		Register(ctx, &sites.RegisterRequest{Id: "gcp-us-east1-001"})

	require.Equal(t, codes.Unavailable, status.Code(err), "want a failed handshake; error: %v", err)
}

func TestServerRechecksDenylistPerRPCForAssertions(t *testing.T) {
	t.Parallel()

	env := newTestEnv(t)
	cfg := env.Config(t)
	cfg.ServiceAccountAssertionAudience = assertionAudience
	cfg.TrustReloadInterval = 20 * time.Millisecond
	cfg.DenylistFile = filepath.Join(t.TempDir(), "denied.txt")
	require.NoError(t, os.WriteFile(cfg.DenylistFile, nil, 0o600))
	addr := startServer(t, cfg)

	// One connection throughout: unlike mTLS, a denial shouldn't have to wait
	// for the client to reconnect.
	client := sites.NewSitesServiceClient(dial(t, addr, env.ClientTLS(nil)))
	register := func() error {
		ctx := tokenContext(t, identitytest.SignAssertion(t, *env.AccountClient(t), assertionAudience, nil, nil))
		_, err := client.Register(ctx, &sites.RegisterRequest{Id: "gcp-us-east1-001"})
		return err
	}
	require.NoError(t, register())

	require.NoError(t, os.WriteFile(cfg.DenylistFile, []byte("service-account acmeco/acme\n"), 0o600))
	require.Eventually(t, func() bool {
		return status.Code(register()) == codes.Unauthenticated
	}, 2*time.Second, 20*time.Millisecond)
}

func TestServerRenewsTheAssertingServiceAccountsIdentity(t *testing.T) {
	t.Parallel()

	env := newTestEnv(t)
	cfg := withIssuance(t, env, env.Config(t))
	cfg.ServiceAccountAssertionAudience = assertionAudience
	addr := startServer(t, cfg)
	conn := dial(t, addr, env.ClientTLS(nil))

	csr, key := identitytest.NewCSR(t)
	ctx := tokenContext(t, identitytest.SignAssertion(t, *env.AccountClient(t), assertionAudience, nil, nil))
	resp, err := serviceaccounts.NewServiceAccountsServiceClient(conn).
		RenewCertificate(ctx, &serviceaccounts.RenewCertificateRequest{Csr: csr})
	require.NoError(t, err)

	renewed := issuedTLSCertificate(t, resp.GetCertificate().GetChain(), key)
	require.Equal(t, []string{"tmprl://accounts/acmeco", "tmprl://service-accounts/acme"}, uriStrings(renewed.Leaf))

	// The renewed certificate works in an assertion of its own.
	ctx = tokenContext(t, identitytest.SignAssertion(t, renewed, assertionAudience, nil, nil))
	_, err = sites.NewSitesServiceClient(conn).Register(ctx, &sites.RegisterRequest{Id: "gcp-us-east1-001"})
	require.NoError(t, err)
}
