package identity_test

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"encoding/pem"
	"errors"
	"net/url"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/pseudomuto/tmprl-connector/internal/identity"
	"github.com/pseudomuto/tmprl-connector/internal/identity/identitytest"
)

func TestCertificateIssuerIssue(t *testing.T) {
	t.Parallel()

	root := identitytest.NewRoot(t, "root")
	issuing := root.NewIssuingCA(t, "issuing")
	issuer := newCertificateIssuer(t, issuing, 30*time.Minute)

	csr, key := identitytest.NewCSR(t)
	before := time.Now()
	got, err := issuer.Issue(csr, "acmeco", "ci")
	require.NoError(t, err)

	chain := parseChain(t, got.ChainPEM)
	require.Len(t, chain, 2, "chain should be the leaf, then the issuing CA")
	leaf := chain[0]
	require.True(t, chain[1].Equal(issuing.Cert))

	t.Run("the leaf carries exactly the requested identity", func(t *testing.T) {
		t.Parallel()

		require.Equal(t, []string{"tmprl://accounts/acmeco", "tmprl://service-accounts/ci"}, uriStrings(leaf.URIs))
		require.Equal(t, "ci", leaf.Subject.CommonName)

		tenant, err := identity.TenantFromPeer(peerWithChains(t.Context(), []*x509.Certificate{leaf, issuing.Cert, root.Cert}))
		require.NoError(t, err)
		require.Equal(t, identity.Tenant{
			AccountID: "acmeco",
			Principal: identity.Principal{Kind: identity.PrincipalServiceAccount, Name: "ci"},
		}, tenant)
	})

	t.Run("the leaf is a client certificate for the CSR's key", func(t *testing.T) {
		t.Parallel()

		require.False(t, leaf.IsCA)
		require.Equal(t, []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}, leaf.ExtKeyUsage)
		require.Equal(t, x509.KeyUsageDigitalSignature, leaf.KeyUsage)
		require.True(t, key.Public().(*ecdsa.PublicKey).Equal(leaf.PublicKey))
		require.Equal(t, 0, leaf.SerialNumber.Cmp(got.Serial))

		_, err := leaf.Verify(x509.VerifyOptions{
			Roots:         identitytest.Pool(root),
			Intermediates: identitytest.Pool(issuing),
			KeyUsages:     []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
		})
		require.NoError(t, err)
	})

	t.Run("the leaf lives for the configured lifetime", func(t *testing.T) {
		t.Parallel()

		require.Equal(t, leaf.NotAfter, got.NotAfter)
		require.WithinDuration(t, before.Add(30*time.Minute), leaf.NotAfter, 5*time.Second)
		require.True(t, leaf.NotBefore.Before(before), "NotBefore should allow for clock skew")
	})
}

func TestCertificateIssuerIgnoresCSRRequests(t *testing.T) {
	t.Parallel()

	root := identitytest.NewRoot(t, "root")
	issuing := root.NewIssuingCA(t, "issuing")
	issuer := newCertificateIssuer(t, issuing, time.Minute)

	caTrue, err := asn1.Marshal(struct {
		IsCA bool `asn1:"optional"`
	}{IsCA: true})
	require.NoError(t, err)

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	csr := identitytest.CSR(t, key, &x509.CertificateRequest{
		Subject:  pkix.Name{CommonName: "admin", Organization: []string{"evil"}},
		DNSNames: []string{"localhost"},
		URIs:     []*url.URL{mustParseURL(t, "tmprl://accounts/globex"), mustParseURL(t, "tmprl://roles/admin")},
		ExtraExtensions: []pkix.Extension{
			{Id: asn1.ObjectIdentifier{2, 5, 29, 19}, Critical: true, Value: caTrue}, // basicConstraints CA:true
		},
	})

	got, err := issuer.Issue(csr, "acmeco", "ci")
	require.NoError(t, err)
	leaf := parseChain(t, got.ChainPEM)[0]

	require.Equal(t, []string{"tmprl://accounts/acmeco", "tmprl://service-accounts/ci"}, uriStrings(leaf.URIs))
	require.Empty(t, leaf.DNSNames)
	require.False(t, leaf.IsCA)
	require.Equal(t, "ci", leaf.Subject.CommonName)
	require.Empty(t, leaf.Subject.Organization)
}

func TestCertificateIssuerKeyTypes(t *testing.T) {
	t.Parallel()

	root := identitytest.NewRoot(t, "root")
	issuer := newCertificateIssuer(t, root.NewIssuingCA(t, "issuing"), time.Minute)

	newECDSA := func(c elliptic.Curve) crypto.Signer {
		k, err := ecdsa.GenerateKey(c, rand.Reader)
		require.NoError(t, err)
		return k
	}
	newRSA := func(bits int) crypto.Signer {
		k, err := rsa.GenerateKey(rand.Reader, bits)
		require.NoError(t, err)
		return k
	}
	_, ed, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)

	tests := []struct {
		name    string
		key     crypto.Signer
		wantErr bool
	}{
		{name: "ECDSA P-256", key: newECDSA(elliptic.P256())},
		{name: "ECDSA P-384", key: newECDSA(elliptic.P384())},
		{name: "Ed25519", key: ed},
		{name: "RSA 2048", key: newRSA(2048)},
		{name: "ECDSA P-224 is too weak", key: newECDSA(elliptic.P224()), wantErr: true},
		{name: "RSA 1024 is too weak", key: newRSA(1024), wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			_, err := issuer.Issue(identitytest.CSR(t, tt.key, &x509.CertificateRequest{}), "acmeco", "ci")
			if tt.wantErr {
				require.ErrorIs(t, err, identity.ErrInvalidCSR)
				return
			}
			require.NoError(t, err)
		})
	}
}

func TestCertificateIssuerRejects(t *testing.T) {
	t.Parallel()

	root := identitytest.NewRoot(t, "root")
	issuer := newCertificateIssuer(t, root.NewIssuingCA(t, "issuing"), time.Minute)
	csr, _ := identitytest.NewCSR(t)

	// Flip a bit in the signature, the last thing in the DER.
	block, _ := pem.Decode(csr)
	der := append([]byte(nil), block.Bytes...)
	der[len(der)-1] ^= 0x01
	tampered := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: der})

	tests := []struct {
		name       string
		csr        []byte
		account    string
		sa         string
		wantErr    string
		invalidCSR bool
	}{
		{name: "a tampered signature", csr: tampered, account: "acmeco", sa: "ci", wantErr: "signature", invalidCSR: true},
		{name: "not PEM", csr: []byte("nope"), account: "acmeco", sa: "ci", wantErr: "PEM", invalidCSR: true},
		{
			name: "the wrong PEM type", account: "acmeco", sa: "ci", wantErr: "CERTIFICATE REQUEST", invalidCSR: true,
			csr: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: block.Bytes}),
		},
		{name: "an invalid account ID", csr: csr, account: "Acme-Co", sa: "ci", wantErr: "invalid account ID"},
		{name: "an invalid service account name", csr: csr, account: "acmeco", sa: "CI_1", wantErr: "invalid service account name"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			_, err := issuer.Issue(tt.csr, tt.account, tt.sa)
			require.ErrorContains(t, err, tt.wantErr)
			require.Equal(t, tt.invalidCSR, errors.Is(err, identity.ErrInvalidCSR), "ErrInvalidCSR: %v", err)
		})
	}
}

func TestCertificateIssuerCapsLifetimeAtTheCA(t *testing.T) {
	t.Parallel()

	// identitytest CAs expire an hour from now, well before a 24h lifetime.
	root := identitytest.NewRoot(t, "root")
	issuing := root.NewIssuingCA(t, "issuing")
	issuer := newCertificateIssuer(t, issuing, 24*time.Hour)

	csr, _ := identitytest.NewCSR(t)
	got, err := issuer.Issue(csr, "acmeco", "ci")
	require.NoError(t, err)

	require.Equal(t, issuing.Cert.NotAfter, got.NotAfter)
}

func TestNewCertificateIssuer(t *testing.T) {
	t.Parallel()

	root := identitytest.NewRoot(t, "root")
	dir := t.TempDir()
	leafCert, leafKey := identitytest.WriteKeyPair(t, dir, "leaf", root.NewIssuingCA(t, "issuing").IssueServiceAccount(t, "acmeco", "ci"))

	tests := []struct {
		name     string
		certFile string
		keyFile  string
		lifetime time.Duration
		wantErr  string
	}{
		{name: "missing files", certFile: filepath.Join(dir, "nope.pem"), keyFile: filepath.Join(dir, "nope-key.pem"), lifetime: time.Hour, wantErr: "loading issuing CA"},
		{name: "a certificate that isn't a CA", certFile: leafCert, keyFile: leafKey, lifetime: time.Hour, wantErr: "isn't a CA"},
		{name: "a non-positive lifetime", certFile: leafCert, keyFile: leafKey, lifetime: 0, wantErr: "lifetime must be positive"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			_, err := identity.NewCertificateIssuer(tt.certFile, tt.keyFile, tt.lifetime)
			require.ErrorContains(t, err, tt.wantErr)
		})
	}
}

// newCertificateIssuer writes ca's key pair to disk and returns an issuer
// that signs with it.
func newCertificateIssuer(t *testing.T, ca *identitytest.CA, lifetime time.Duration) *identity.CertificateIssuer {
	t.Helper()

	certFile, keyFile := identitytest.WriteKeyPair(t, t.TempDir(), "issuing-ca", ca.TLSCertificate())
	issuer, err := identity.NewCertificateIssuer(certFile, keyFile, lifetime)
	require.NoError(t, err)
	return issuer
}

func parseChain(t *testing.T, chainPEM []byte) []*x509.Certificate {
	t.Helper()

	var certs []*x509.Certificate
	for rest := chainPEM; ; {
		var block *pem.Block
		block, rest = pem.Decode(rest)
		if block == nil {
			break
		}
		require.Equal(t, "CERTIFICATE", block.Type)
		cert, err := x509.ParseCertificate(block.Bytes)
		require.NoError(t, err)
		certs = append(certs, cert)
	}
	return certs
}

func uriStrings(uris []*url.URL) []string {
	out := make([]string, 0, len(uris))
	for _, u := range uris {
		out = append(out, u.String())
	}
	return out
}

func mustParseURL(t *testing.T, s string) *url.URL {
	t.Helper()

	u, err := url.Parse(s)
	require.NoError(t, err)
	return u
}
