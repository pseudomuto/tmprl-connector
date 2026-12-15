package pki_test

import (
	"crypto/x509"
	"encoding/pem"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/pseudomuto/tmprl-connector/operator/internal/clusters/pki"
)

var now = time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)

func parseCert(t *testing.T, certPEM []byte) *x509.Certificate {
	t.Helper()

	block, _ := pem.Decode(certPEM)
	require.NotNil(t, block)
	cert, err := x509.ParseCertificate(block.Bytes)
	require.NoError(t, err)

	return cert
}

func pool(ca *pki.CA) *x509.CertPool {
	p := x509.NewCertPool()
	p.AddCert(ca.Cert)

	return p
}

func TestNewCA(t *testing.T) {
	t.Parallel()

	ca, err := pki.NewCA("demo", now)
	require.NoError(t, err)

	require.Equal(t, "demo Temporal CA", ca.Cert.Subject.CommonName)
	require.True(t, ca.Cert.IsCA)
	require.True(t, ca.Cert.MaxPathLenZero)
	require.NotZero(t, ca.Cert.KeyUsage&x509.KeyUsageCertSign)
	require.True(t, ca.Cert.NotAfter.Equal(now.AddDate(5, 0, 0)))
	require.True(t, ca.Cert.NotBefore.Before(now))

	t.Run("round-trips through PEM and ParseCA", func(t *testing.T) {
		t.Parallel()

		certPEM, keyPEM, err := ca.PEM()
		require.NoError(t, err)

		block, _ := pem.Decode(keyPEM)
		require.NotNil(t, block)
		require.Equal(t, "PRIVATE KEY", block.Type)

		parsed, err := pki.ParseCA(certPEM, keyPEM)
		require.NoError(t, err)
		require.True(t, ca.Cert.Equal(parsed.Cert))
	})
}

func TestParseCA(t *testing.T) {
	t.Parallel()

	ca, err := pki.NewCA("a", now)
	require.NoError(t, err)
	other, err := pki.NewCA("b", now)
	require.NoError(t, err)
	certPEM, _, err := ca.PEM()
	require.NoError(t, err)
	_, otherKey, err := other.PEM()
	require.NoError(t, err)

	t.Run("rejects a key that doesn't match the certificate", func(t *testing.T) {
		t.Parallel()

		_, err := pki.ParseCA(certPEM, otherKey)
		require.Error(t, err)
	})

	t.Run("rejects a certificate that isn't a CA", func(t *testing.T) {
		t.Parallel()

		leafCert, leafKey, err := ca.Issue(pki.Leaf{CommonName: "x", Server: true}, now)
		require.NoError(t, err)

		_, err = pki.ParseCA(leafCert, leafKey)
		require.Error(t, err)
	})

	t.Run("rejects garbage", func(t *testing.T) {
		t.Parallel()

		_, err := pki.ParseCA([]byte("nope"), []byte("nope"))
		require.Error(t, err)
	})
}

func TestIssue(t *testing.T) {
	t.Parallel()

	ca, err := pki.NewCA("demo", now)
	require.NoError(t, err)

	tests := []struct {
		name  string
		leaf  pki.Leaf
		usage x509.ExtKeyUsage
		other x509.ExtKeyUsage
	}{
		{
			"a server leaf is valid for server auth only",
			pki.Leaf{CommonName: "frontend", DNSNames: []string{"a.svc", "b.svc"}, Server: true},
			x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth,
		},
		{
			"a client leaf is valid for client auth only",
			pki.Leaf{CommonName: "ui", DNSNames: []string{"ui.svc"}, Client: true},
			x509.ExtKeyUsageClientAuth, x509.ExtKeyUsageServerAuth,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			certPEM, keyPEM, err := ca.Issue(tt.leaf, now)
			require.NoError(t, err)
			require.NotEmpty(t, keyPEM)

			cert := parseCert(t, certPEM)
			require.False(t, cert.IsCA)
			require.Equal(t, tt.leaf.CommonName, cert.Subject.CommonName)
			require.Equal(t, tt.leaf.DNSNames, cert.DNSNames)
			require.True(t, cert.NotAfter.Equal(now.AddDate(0, 0, 90)))

			_, err = cert.Verify(x509.VerifyOptions{
				Roots: pool(ca), CurrentTime: now,
				KeyUsages: []x509.ExtKeyUsage{tt.usage},
			})
			require.NoError(t, err)

			_, err = cert.Verify(x509.VerifyOptions{
				Roots: pool(ca), CurrentTime: now,
				KeyUsages: []x509.ExtKeyUsage{tt.other},
			})
			require.Error(t, err)
		})
	}

	t.Run("neither Server nor Client is an error", func(t *testing.T) {
		t.Parallel()

		_, _, err := ca.Issue(pki.Leaf{CommonName: "x"}, now)
		require.Error(t, err)
	})
}

func TestSigned(t *testing.T) {
	t.Parallel()

	ca, err := pki.NewCA("demo", now)
	require.NoError(t, err)
	other, err := pki.NewCA("demo", now)
	require.NoError(t, err)

	leaf := pki.Leaf{CommonName: "x", DNSNames: []string{"x.svc"}, Server: true}
	own, _, err := ca.Issue(leaf, now)
	require.NoError(t, err)
	foreign, _, err := other.Issue(leaf, now)
	require.NoError(t, err)

	tests := []struct {
		name string
		pem  []byte
		at   time.Time
		want bool
	}{
		{"its own leaf is signed", own, now, true},
		{"another CA's leaf is not", foreign, now, false},
		{"an expired leaf is not", own, now.AddDate(0, 0, 91), false},
		{"garbage is not", []byte("garbage"), now, false},
		{"empty is not", nil, now, false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			require.Equal(t, tt.want, ca.Signed(tt.pem, tt.at))
		})
	}
}
