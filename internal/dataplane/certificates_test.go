package dataplane_test

import (
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/pseudomuto/tmprl-connector/dataplane/certificates/v1"
	"github.com/pseudomuto/tmprl-connector/dataplane/sites/v1"
	"github.com/pseudomuto/tmprl-connector/internal/apiserver/apiservertest"
	"github.com/pseudomuto/tmprl-connector/internal/identity/identitytest"
)

// The signing rules themselves are tested in apiserver and identity. These
// tests check that a service account renews into its own identity, and that
// the renewed certificate works.

func TestServerRenewsTheCallersIdentity(t *testing.T) {
	t.Parallel()

	env := apiservertest.NewEnv(t)
	addr := startServer(t, withIssuance(t, env, config(t, env)))

	csr, key := identitytest.NewCSR(t)
	resp, err := certificates.NewCertificatesServiceClient(apiservertest.Dial(t, addr, env.ClientTLS(env.AccountClient(t)))).
		Renew(t.Context(), &certificates.RenewRequest{Csr: csr})
	require.NoError(t, err)

	renewed := apiservertest.IssuedTLSCertificate(t, resp.GetCertificate().GetChain(), key)
	require.Equal(t, []string{"tmprl://accounts/acmeco", "tmprl://service-accounts/acme"}, apiservertest.URIStrings(renewed.Leaf))
	require.Equal(t, renewed.Leaf.NotAfter, resp.GetCertificate().GetNotAfter().AsTime())

	// The renewed certificate works on its own.
	requireAccepted(t, apiservertest.Dial(t, addr, env.ClientTLS(&renewed)))
}

func TestServerRenewsTheAssertingServiceAccountsIdentity(t *testing.T) {
	t.Parallel()

	env := apiservertest.NewEnv(t)
	cfg := withIssuance(t, env, config(t, env))
	cfg.ServiceAccountAssertionAudience = assertionAudience
	addr := startServer(t, cfg)
	conn := apiservertest.Dial(t, addr, env.ClientTLS(nil))

	csr, key := identitytest.NewCSR(t)
	ctx := apiservertest.TokenContext(t, identitytest.SignAssertion(t, *env.AccountClient(t), assertionAudience, nil, nil))
	resp, err := certificates.NewCertificatesServiceClient(conn).Renew(ctx, &certificates.RenewRequest{Csr: csr})
	require.NoError(t, err)

	renewed := apiservertest.IssuedTLSCertificate(t, resp.GetCertificate().GetChain(), key)
	require.Equal(t, []string{"tmprl://accounts/acmeco", "tmprl://service-accounts/acme"}, apiservertest.URIStrings(renewed.Leaf))

	// The renewed certificate works in an assertion of its own.
	ctx = apiservertest.TokenContext(t, identitytest.SignAssertion(t, renewed, assertionAudience, nil, nil))
	_, err = sites.NewSitesServiceClient(conn).Register(ctx, &sites.RegisterRequest{Id: "gcp-us-east1-001"})
	require.NoError(t, err)
}

func TestServerRejectsInvalidCSRs(t *testing.T) {
	t.Parallel()

	env := apiservertest.NewEnv(t)
	addr := startServer(t, withIssuance(t, env, config(t, env)))

	_, err := certificates.NewCertificatesServiceClient(apiservertest.Dial(t, addr, env.ClientTLS(env.AccountClient(t)))).
		Renew(t.Context(), &certificates.RenewRequest{Csr: []byte("not a csr")})

	require.Equal(t, codes.InvalidArgument, status.Code(err), "error: %v", err)
}

func TestServerWithoutIssuingCADoesNotRenew(t *testing.T) {
	t.Parallel()

	env := apiservertest.NewEnv(t)
	addr := startServer(t, config(t, env)) // no issuing CA

	csr, _ := identitytest.NewCSR(t)
	_, err := certificates.NewCertificatesServiceClient(apiservertest.Dial(t, addr, env.ClientTLS(env.AccountClient(t)))).
		Renew(t.Context(), &certificates.RenewRequest{Csr: csr})

	require.Equal(t, codes.Unimplemented, status.Code(err), "error: %v", err)
}
