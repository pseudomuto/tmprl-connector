package api_test

import (
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/pseudomuto/tmprl-connector/dataplane/api/sites/v1"
	"github.com/pseudomuto/tmprl-connector/internal/identity/identitytest"
	"github.com/pseudomuto/tmprl-connector/internal/server/servertest"
)

// The assertion rules themselves are tested in identity. These tests check
// that assertions are off unless configured, and re-checked on every RPC.

func TestServerWithoutAssertionAudienceRequiresCertificates(t *testing.T) {
	t.Parallel()

	env := servertest.NewEnv(t)
	addr := startServer(t, config(t, env)) // no ServiceAccountAssertionAudience

	ctx := servertest.TokenContext(t, identitytest.SignAssertion(t, *env.AccountClient(t), assertionAudience, nil, nil))
	_, err := sites.NewSitesServiceClient(servertest.Dial(t, addr, env.ClientTLS(nil))).
		Register(ctx, sites.RegisterRequest_builder{Id: new("gcp-us-east1-001")}.Build())

	require.Equal(t, codes.Unavailable, status.Code(err), "want a failed handshake; error: %v", err)
}

func TestServerRechecksDenylistPerRPCForAssertions(t *testing.T) {
	t.Parallel()

	env := servertest.NewEnv(t)
	cfg := config(t, env)
	cfg.ServiceAccountAssertionAudience = assertionAudience
	cfg.TrustReloadInterval = 20 * time.Millisecond
	cfg.DenylistFile = writeFile(t, "denied.txt", "")
	addr := startServer(t, cfg)

	// One connection throughout: unlike mTLS, a denial shouldn't have to wait
	// for the client to reconnect.
	client := sites.NewSitesServiceClient(servertest.Dial(t, addr, env.ClientTLS(nil)))
	register := func() error {
		ctx := servertest.TokenContext(t, identitytest.SignAssertion(t, *env.AccountClient(t), assertionAudience, nil, nil))
		_, err := client.Register(ctx, sites.RegisterRequest_builder{Id: new("gcp-us-east1-001")}.Build())
		return err
	}
	require.NoError(t, register())

	require.NoError(t, os.WriteFile(cfg.DenylistFile, []byte("service-account acmeco/acme\n"), 0o600))
	require.Eventually(t, func() bool {
		return status.Code(register()) == codes.Unauthenticated
	}, 2*time.Second, 20*time.Millisecond)
}
