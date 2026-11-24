package controlplane_test

import (
	"context"
	"crypto"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"github.com/pseudomuto/tmprl-connector/controlplane/serviceaccounts/v1"
	"github.com/pseudomuto/tmprl-connector/internal/controlplane"
	"github.com/pseudomuto/tmprl-connector/internal/identity/identitytest"
)

// The issuance rules themselves are tested in identity. These tests check
// who the server lets issue and renew, and that what it issues works.

func TestServerIssuesServiceAccountCertificates(t *testing.T) {
	t.Parallel()

	env := newTestEnv(t)
	tokens := newTokenEnv(t)
	addr := startServer(t, withIssuance(t, env, tokens.Config(t, env)))

	csr, key := identitytest.NewCSR(t)
	resp, err := serviceaccounts.NewServiceAccountsServiceClient(dial(t, addr, env.ClientTLS(nil))).
		IssueCertificate(tokenContext(t, tokens.accountAdmin(t)), &serviceaccounts.IssueCertificateRequest{Name: "ci", Csr: csr})
	require.NoError(t, err)

	cert := issuedTLSCertificate(t, resp.GetCertificate().GetChain(), key)
	require.Equal(t, cert.Leaf.NotAfter, resp.GetCertificate().GetNotAfter().AsTime())
	require.WithinDuration(t, time.Now().Add(time.Hour), cert.Leaf.NotAfter, time.Minute,
		"capped by the test issuing CA's expiry")

	requireAccepted(t, dial(t, addr, env.ClientTLS(&cert)))
}

func TestServerAuthorizesIssuance(t *testing.T) {
	t.Parallel()

	env := newTestEnv(t)
	tokens := newTokenEnv(t)
	addr := startServer(t, withIssuance(t, env, tokens.Config(t, env)))

	tests := []struct {
		name      string
		cert      bool
		token     func(*testing.T) string
		wantIssue codes.Code
		wantRenew codes.Code
	}{
		{name: "an account admin", token: tokens.accountAdmin, wantIssue: codes.OK, wantRenew: codes.PermissionDenied},
		{name: "an account user", token: tokens.accountUser, wantIssue: codes.PermissionDenied, wantRenew: codes.PermissionDenied},
		{name: "a global admin", token: tokens.globalAdmin, wantIssue: codes.PermissionDenied, wantRenew: codes.PermissionDenied},
		{name: "a service account", cert: true, wantIssue: codes.PermissionDenied, wantRenew: codes.OK},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			clientTLS, ctx := env.ClientTLS(nil), t.Context()
			if tt.cert {
				clientTLS = env.ClientTLS(env.AccountClient(t))
			} else {
				ctx = tokenContext(t, tt.token(t))
			}
			client := serviceaccounts.NewServiceAccountsServiceClient(dial(t, addr, clientTLS))
			csr, _ := identitytest.NewCSR(t)

			_, err := client.IssueCertificate(ctx, &serviceaccounts.IssueCertificateRequest{Name: "ci", Csr: csr})
			require.Equal(t, tt.wantIssue, status.Code(err), "IssueCertificate: %v", err)

			_, err = client.RenewCertificate(ctx, &serviceaccounts.RenewCertificateRequest{Csr: csr})
			require.Equal(t, tt.wantRenew, status.Code(err), "RenewCertificate: %v", err)
		})
	}
}

func TestServerRenewsTheCallersIdentity(t *testing.T) {
	t.Parallel()

	env := newTestEnv(t)
	addr := startServer(t, withIssuance(t, env, env.Config(t)))

	csr, key := identitytest.NewCSR(t)
	resp, err := serviceaccounts.NewServiceAccountsServiceClient(dial(t, addr, env.ClientTLS(env.AccountClient(t)))).
		RenewCertificate(t.Context(), &serviceaccounts.RenewCertificateRequest{Csr: csr})
	require.NoError(t, err)

	renewed := issuedTLSCertificate(t, resp.GetCertificate().GetChain(), key)
	require.Equal(t, []string{"tmprl://accounts/acmeco", "tmprl://service-accounts/acme"}, uriStrings(renewed.Leaf))

	// The renewed certificate works on its own.
	requireAccepted(t, dial(t, addr, env.ClientTLS(&renewed)))
}

func TestServerRefusesIssuanceForDeniedIdentities(t *testing.T) {
	t.Parallel()

	env := newTestEnv(t)
	tokens := newTokenEnv(t)
	cfg := withIssuance(t, env, tokens.Config(t, env))
	cfg.DenylistFile = filepath.Join(t.TempDir(), "denied.txt")
	require.NoError(t, os.WriteFile(cfg.DenylistFile, []byte("service-account acmeco/ci\n"), 0o600))
	addr := startServer(t, cfg)

	client := serviceaccounts.NewServiceAccountsServiceClient(dial(t, addr, env.ClientTLS(nil)))
	ctx := tokenContext(t, tokens.accountAdmin(t))
	csr, _ := identitytest.NewCSR(t)

	_, err := client.IssueCertificate(ctx, &serviceaccounts.IssueCertificateRequest{Name: "ci", Csr: csr})
	require.Equal(t, codes.PermissionDenied, status.Code(err), "denied service account: %v", err)

	_, err = client.IssueCertificate(ctx, &serviceaccounts.IssueCertificateRequest{Name: "other", Csr: csr})
	require.NoError(t, err, "another service account in the same account")
}

func TestServerRejectsInvalidCSRs(t *testing.T) {
	t.Parallel()

	env := newTestEnv(t)
	addr := startServer(t, withIssuance(t, env, env.Config(t)))

	_, err := serviceaccounts.NewServiceAccountsServiceClient(dial(t, addr, env.ClientTLS(env.AccountClient(t)))).
		RenewCertificate(t.Context(), &serviceaccounts.RenewCertificateRequest{Csr: []byte("not a CSR")})

	require.Equal(t, codes.InvalidArgument, status.Code(err), "error: %v", err)
}

func TestServerWithoutIssuingCADoesNotIssue(t *testing.T) {
	t.Parallel()

	env := newTestEnv(t)
	addr := startServer(t, env.Config(t))
	csr, _ := identitytest.NewCSR(t)

	_, err := serviceaccounts.NewServiceAccountsServiceClient(dial(t, addr, env.ClientTLS(env.AccountClient(t)))).
		RenewCertificate(t.Context(), &serviceaccounts.RenewCertificateRequest{Csr: csr})

	require.Equal(t, codes.Unimplemented, status.Code(err), "error: %v", err)
}

func TestNewServerRequiresBothIssuingCAFiles(t *testing.T) {
	t.Parallel()

	env := newTestEnv(t)
	cfg := withIssuance(t, env, env.Config(t))
	cfg.ServiceAccountCAKeyFile = ""

	srv, err := controlplane.NewServer(cfg)

	require.Nil(t, srv)
	require.ErrorContains(t, err, "ServiceAccountCACertFile and ServiceAccountCAKeyFile must be set together")
}

// withIssuance returns cfg with the env's issuing CA configured for issuing
// service account certificates.
func withIssuance(t *testing.T, env *testEnv, cfg controlplane.Config) controlplane.Config {
	t.Helper()

	cfg.ServiceAccountCACertFile, cfg.ServiceAccountCAKeyFile = identitytest.WriteKeyPair(
		t, t.TempDir(), "issuing-ca", env.Issuing.TLSCertificate())
	return cfg
}

func tokenContext(t *testing.T, token string) context.Context {
	t.Helper()

	return metadata.AppendToOutgoingContext(t.Context(), "authorization", "Bearer "+token)
}

// issuedTLSCertificate pairs an issued PEM chain with the CSR's key.
func issuedTLSCertificate(t *testing.T, chainPEM []byte, key crypto.Signer) tls.Certificate {
	t.Helper()

	var cert tls.Certificate
	for rest := chainPEM; ; {
		var block *pem.Block
		block, rest = pem.Decode(rest)
		if block == nil {
			break
		}
		cert.Certificate = append(cert.Certificate, block.Bytes)
	}
	require.Len(t, cert.Certificate, 2, "chain should be the leaf, then the issuing CA")

	leaf, err := x509.ParseCertificate(cert.Certificate[0])
	require.NoError(t, err)
	cert.Leaf, cert.PrivateKey = leaf, key
	return cert
}

func uriStrings(cert *x509.Certificate) []string {
	out := make([]string, 0, len(cert.URIs))
	for _, u := range cert.URIs {
		out = append(out, u.String())
	}
	return out
}
