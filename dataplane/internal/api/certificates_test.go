package api_test

import (
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/pseudomuto/tmprl-connector/dataplane/api/certificates/v1"
	"github.com/pseudomuto/tmprl-connector/dataplane/api/sites/v1"
	"github.com/pseudomuto/tmprl-connector/internal/identity/identitytest"
	"github.com/pseudomuto/tmprl-connector/internal/server/servertest"
)

// The signing rules themselves are tested in server and identity. These
// tests check that a service account renews into its own identity, and that
// the renewed certificate works.

func TestServerRenewsTheCallersIdentity(t *testing.T) {
	t.Parallel()

	env := servertest.NewEnv(t)
	addr := startServer(t, withIssuance(t, env, config(t, env)))

	csr, key := identitytest.NewCSR(t)
	resp, err := certificates.NewCertificatesServiceClient(servertest.Dial(t, addr, env.ClientTLS(env.AccountClient(t)))).
		Renew(t.Context(), certificates.RenewRequest_builder{Csr: csr}.Build())
	require.NoError(t, err)

	renewed := servertest.IssuedTLSCertificate(t, resp.GetCertificate().GetChain(), key)
	require.Equal(t, []string{"tmprl://accounts/acmeco", "tmprl://service-accounts/acme"}, servertest.URIStrings(renewed.Leaf))
	require.Equal(t, renewed.Leaf.NotAfter, resp.GetCertificate().GetNotAfter().AsTime())

	// The renewed certificate works on its own.
	requireAccepted(t, servertest.Dial(t, addr, env.ClientTLS(&renewed)))
}

func TestServerRenewsTheAssertingServiceAccountsIdentity(t *testing.T) {
	t.Parallel()

	env := servertest.NewEnv(t)
	cfg := withIssuance(t, env, config(t, env))
	cfg.ServiceAccountAssertionAudience = assertionAudience
	addr := startServer(t, cfg)
	conn := servertest.Dial(t, addr, env.ClientTLS(nil))

	csr, key := identitytest.NewCSR(t)
	ctx := servertest.TokenContext(t, identitytest.SignAssertion(t, *env.AccountClient(t), assertionAudience, nil, nil))
	resp, err := certificates.NewCertificatesServiceClient(conn).Renew(ctx, certificates.RenewRequest_builder{Csr: csr}.Build())
	require.NoError(t, err)

	renewed := servertest.IssuedTLSCertificate(t, resp.GetCertificate().GetChain(), key)
	require.Equal(t, []string{"tmprl://accounts/acmeco", "tmprl://service-accounts/acme"}, servertest.URIStrings(renewed.Leaf))

	// The renewed certificate works in an assertion of its own.
	ctx = servertest.TokenContext(t, identitytest.SignAssertion(t, renewed, assertionAudience, nil, nil))
	_, err = sites.NewSitesServiceClient(conn).Register(ctx, sites.RegisterRequest_builder{Id: new("gcp-us-east1-001")}.Build())
	require.NoError(t, err)
}

func TestServerRejectsInvalidCSRs(t *testing.T) {
	t.Parallel()

	env := servertest.NewEnv(t)
	addr := startServer(t, withIssuance(t, env, config(t, env)))

	_, err := certificates.NewCertificatesServiceClient(servertest.Dial(t, addr, env.ClientTLS(env.AccountClient(t)))).
		Renew(t.Context(), certificates.RenewRequest_builder{Csr: []byte("not a csr")}.Build())

	require.Equal(t, codes.InvalidArgument, status.Code(err), "error: %v", err)
}

func TestServerWithoutIssuingCADoesNotRenew(t *testing.T) {
	t.Parallel()

	env := servertest.NewEnv(t)
	addr := startServer(t, config(t, env)) // no issuing CA

	csr, _ := identitytest.NewCSR(t)
	_, err := certificates.NewCertificatesServiceClient(servertest.Dial(t, addr, env.ClientTLS(env.AccountClient(t)))).
		Renew(t.Context(), certificates.RenewRequest_builder{Csr: csr}.Build())

	require.Equal(t, codes.Unimplemented, status.Code(err), "error: %v", err)
}
