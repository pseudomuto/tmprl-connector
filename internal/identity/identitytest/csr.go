package identitytest

import (
	"crypto"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"testing"

	"github.com/stretchr/testify/require"
)

// NewCSR returns a PEM-encoded certificate signing request signed by a new
// P-256 key, and the key. It asks for nothing beyond a placeholder subject,
// which the server ignores anyway.
func NewCSR(t testing.TB) ([]byte, crypto.Signer) {
	t.Helper()

	key := newKey(t)
	return CSR(t, key, &x509.CertificateRequest{}), key
}

// CSR returns a PEM-encoded certificate signing request for key, built from
// tmpl. Set SANs or ExtraExtensions on tmpl to test that the server ignores
// whatever a CSR asks for.
func CSR(t testing.TB, key crypto.Signer, tmpl *x509.CertificateRequest) []byte {
	t.Helper()

	if tmpl.Subject.CommonName == "" {
		tmpl.Subject = pkix.Name{CommonName: "csr"}
	}
	der, err := x509.CreateCertificateRequest(rand.Reader, tmpl, key)
	require.NoError(t, err)
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: der})
}
