package apiservertest

import (
	"crypto"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"testing"

	"github.com/stretchr/testify/require"
)

// IssuedTLSCertificate pairs a PEM chain a server issued with the CSR's key.
// The chain must be the leaf, then the issuing CA.
func IssuedTLSCertificate(t testing.TB, chainPEM []byte, key crypto.Signer) tls.Certificate {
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

// URIStrings returns cert's URI SANs as strings.
func URIStrings(cert *x509.Certificate) []string {
	out := make([]string, 0, len(cert.URIs))
	for _, u := range cert.URIs {
		out = append(out, u.String())
	}
	return out
}
