package api_test

import (
	"crypto/x509"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/pseudomuto/tmprl-connector/controlplane/api/serviceaccounts/v1"
	"github.com/pseudomuto/tmprl-connector/internal/identity/identitytest"
	"github.com/pseudomuto/tmprl-connector/internal/server/servertest"
)

// The signing rules themselves are tested in server and identity. These
// tests check that the control plane issues certificates to account admins,
// and that what it issues is a working service account identity.

func TestServerIssuesServiceAccountCertificates(t *testing.T) {
	t.Parallel()

	env := servertest.NewEnv(t)
	issuers := servertest.NewIssuers(t)
	addr := startServer(t, withIssuance(t, env, config(t, env, issuers)))

	csr, key := identitytest.NewCSR(t)
	resp, err := serviceaccounts.NewServiceAccountsServiceClient(servertest.Dial(t, addr, env.ClientTLS(nil))).
		IssueCertificate(servertest.TokenContext(t, issuers.AccountAdmin(t)),
			serviceaccounts.IssueCertificateRequest_builder{Name: new("ci"), Csr: csr}.Build())
	require.NoError(t, err)

	cert := servertest.IssuedTLSCertificate(t, resp.GetCertificate().GetChain(), key)
	require.Equal(t, []string{"tmprl://accounts/acmeco", "tmprl://service-accounts/ci"}, servertest.URIStrings(cert.Leaf))
	require.Equal(t, cert.Leaf.NotAfter, resp.GetCertificate().GetNotAfter().AsTime())

	// The control plane doesn't accept client certificates, so check the
	// chain is one the data plane would: client auth, through the issuing
	// CA, to the root.
	issuing, err := x509.ParseCertificate(cert.Certificate[1])
	require.NoError(t, err)
	intermediates := x509.NewCertPool()
	intermediates.AddCert(issuing)
	_, err = cert.Leaf.Verify(x509.VerifyOptions{
		Roots:         identitytest.Pool(env.Root),
		Intermediates: intermediates,
		KeyUsages:     []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	})
	require.NoError(t, err)
}

func TestServerRefusesIssuanceForDeniedIdentities(t *testing.T) {
	t.Parallel()

	env := servertest.NewEnv(t)
	issuers := servertest.NewIssuers(t)
	cfg := withIssuance(t, env, config(t, env, issuers))
	cfg.DenylistFile = writeFile(t, "denied.txt", "service-account acmeco/ci\n")
	addr := startServer(t, cfg)

	client := serviceaccounts.NewServiceAccountsServiceClient(servertest.Dial(t, addr, env.ClientTLS(nil)))
	ctx := servertest.TokenContext(t, issuers.AccountAdmin(t))
	csr, _ := identitytest.NewCSR(t)

	_, err := client.IssueCertificate(ctx, serviceaccounts.IssueCertificateRequest_builder{Name: new("ci"), Csr: csr}.Build())
	require.Equal(t, codes.PermissionDenied, status.Code(err), "denied service account: %v", err)

	_, err = client.IssueCertificate(ctx, serviceaccounts.IssueCertificateRequest_builder{Name: new("other"), Csr: csr}.Build())
	require.NoError(t, err, "another service account in the same account")
}

func TestServerReloadsTheDenylistForIssuance(t *testing.T) {
	t.Parallel()

	env := servertest.NewEnv(t)
	issuers := servertest.NewIssuers(t)
	cfg := withIssuance(t, env, config(t, env, issuers))
	cfg.DenylistFile = writeFile(t, "denied.txt", "")
	cfg.TrustReloadInterval = 20 * time.Millisecond
	addr := startServer(t, cfg)

	client := serviceaccounts.NewServiceAccountsServiceClient(servertest.Dial(t, addr, env.ClientTLS(nil)))
	issue := func() error {
		csr, _ := identitytest.NewCSR(t)
		_, err := client.IssueCertificate(servertest.TokenContext(t, issuers.AccountAdmin(t)),
			serviceaccounts.IssueCertificateRequest_builder{Name: new("ci"), Csr: csr}.Build())
		return err
	}
	require.NoError(t, issue())

	require.NoError(t, os.WriteFile(cfg.DenylistFile, []byte("account acmeco\n"), 0o600))
	require.Eventually(t, func() bool {
		return status.Code(issue()) == codes.PermissionDenied
	}, 2*time.Second, 20*time.Millisecond)
}

func TestServerRejectsInvalidCSRs(t *testing.T) {
	t.Parallel()

	env := servertest.NewEnv(t)
	issuers := servertest.NewIssuers(t)
	addr := startServer(t, withIssuance(t, env, config(t, env, issuers)))

	_, err := serviceaccounts.NewServiceAccountsServiceClient(servertest.Dial(t, addr, env.ClientTLS(nil))).
		IssueCertificate(servertest.TokenContext(t, issuers.AccountAdmin(t)),
			serviceaccounts.IssueCertificateRequest_builder{Name: new("ci"), Csr: []byte("not a csr")}.Build())

	require.Equal(t, codes.InvalidArgument, status.Code(err), "error: %v", err)
}

func TestServerWithoutIssuingCADoesNotIssue(t *testing.T) {
	t.Parallel()

	env := servertest.NewEnv(t)
	issuers := servertest.NewIssuers(t)
	addr := startServer(t, config(t, env, issuers)) // no issuing CA

	csr, _ := identitytest.NewCSR(t)
	_, err := serviceaccounts.NewServiceAccountsServiceClient(servertest.Dial(t, addr, env.ClientTLS(nil))).
		IssueCertificate(servertest.TokenContext(t, issuers.AccountAdmin(t)),
			serviceaccounts.IssueCertificateRequest_builder{Name: new("ci"), Csr: csr}.Build())

	require.Equal(t, codes.Unimplemented, status.Code(err), "error: %v", err)
}

// writeFile writes contents to name in a fresh temp dir and returns its path.
func writeFile(t *testing.T, name, contents string) string {
	t.Helper()

	path := filepath.Join(t.TempDir(), name)
	require.NoError(t, os.WriteFile(path, []byte(contents), 0o600))
	return path
}
