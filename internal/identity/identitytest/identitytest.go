// Package identitytest builds throwaway X.509 hierarchies for tests of the
// control plane's mTLS: a root CA, account intermediates, and the server and
// client certificates they issue.
//
// It mirrors the production layout: root -> account intermediate (pathlen 0,
// client auth only, account ID in a URI SAN) -> client leaf, plus a server
// certificate issued directly by the root.
package identitytest

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"math/big"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// CA is a certificate authority that can issue certificates. It's either a root
// or an intermediate.
type CA struct {
	// Cert is the CA's certificate.
	Cert *x509.Certificate

	// Key is the CA's private key, which signs the certificates it issues.
	Key *ecdsa.PrivateKey

	parent *CA // nil for roots
}

// AccountURI returns the URI SAN that identifies an account on its intermediate
// certificate.
func AccountURI(accountID string) string {
	return "tmprl://accounts/" + accountID
}

// AdminRoleURI returns the URI SAN that marks an intermediate certificate's
// account as an admin.
func AdminRoleURI() string {
	return "tmprl://roles/admin"
}

// NewRoot creates a self-signed root CA.
func NewRoot(t testing.TB, commonName string) *CA {
	t.Helper()

	key := newKey(t)
	tmpl := &x509.Certificate{
		SerialNumber:          newSerial(t),
		Subject:               pkix.Name{CommonName: commonName},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign,
	}

	return &CA{Cert: sign(t, tmpl, tmpl, &key.PublicKey, key), Key: key}
}

// Pool returns a cert pool trusting the given CAs.
func Pool(cas ...*CA) *x509.CertPool {
	pool := x509.NewCertPool()
	for _, ca := range cas {
		pool.AddCert(ca.Cert)
	}
	return pool
}

// Fingerprint returns the certificate's SHA-256 fingerprint as lowercase hex,
// the format the server's intermediate denylist uses.
func Fingerprint(cert *x509.Certificate) string {
	sum := sha256.Sum256(cert.Raw)
	return hex.EncodeToString(sum[:])
}

// WriteCAs writes the CAs' certificates to a single PEM bundle at path.
func WriteCAs(t testing.TB, path string, cas ...*CA) {
	t.Helper()

	var data []byte
	for _, ca := range cas {
		data = append(data, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ca.Cert.Raw})...)
	}
	writeFile(t, path, data)
}

// WriteKeyPair writes cert's chain and private key as PEM files in dir and
// returns their paths.
func WriteKeyPair(t testing.TB, dir, name string, cert tls.Certificate) (certFile, keyFile string) {
	t.Helper()

	var certPEM []byte
	for _, der := range cert.Certificate {
		certPEM = append(certPEM, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})...)
	}

	key, ok := cert.PrivateKey.(*ecdsa.PrivateKey)
	require.True(t, ok, "unexpected private key type %T", cert.PrivateKey)
	keyDER, err := x509.MarshalECPrivateKey(key)
	require.NoError(t, err)

	certFile = filepath.Join(dir, name+".pem")
	keyFile = filepath.Join(dir, name+"-key.pem")
	writeFile(t, certFile, certPEM)
	writeFile(t, keyFile, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}))

	return certFile, keyFile
}

// NewIntermediate issues an intermediate CA shaped like an account intermediate
// (pathlen 0, client auth only) with the given URI SANs. Use AccountURI for a
// well-formed one; pass none, several, or malformed URIs to test rejection
// paths.
func (ca *CA) NewIntermediate(t testing.TB, commonName string, uris ...string) *CA {
	t.Helper()

	parsed := make([]*url.URL, 0, len(uris))
	for _, u := range uris {
		p, err := url.Parse(u)
		require.NoError(t, err)
		parsed = append(parsed, p)
	}

	key := newKey(t)
	tmpl := &x509.Certificate{
		SerialNumber:          newSerial(t),
		Subject:               pkix.Name{CommonName: commonName},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		MaxPathLen:            0,
		MaxPathLenZero:        true,
		KeyUsage:              x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
		URIs:                  parsed,
	}

	return &CA{Cert: sign(t, tmpl, ca.Cert, &key.PublicKey, ca.Key), Key: key, parent: ca}
}

// IssueServer issues a server certificate valid for localhost and 127.0.0.1.
func (ca *CA) IssueServer(t testing.TB) tls.Certificate {
	t.Helper()

	return ca.issueLeaf(t, &x509.Certificate{
		Subject:     pkix.Name{CommonName: "localhost"},
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)},
		DNSNames:    []string{"localhost"},
	})
}

// IssueClient issues a client certificate. The returned certificate's chain
// includes every intermediate between the leaf and the root, so a TLS client
// sends what the server needs to verify it.
//
// Optional URI SANs go on the leaf. The server ignores leaf URIs, so they're
// only useful to prove that, e.g. an AdminRoleURI on a leaf grants nothing.
func (ca *CA) IssueClient(t testing.TB, commonName string, uris ...string) tls.Certificate {
	t.Helper()

	parsed := make([]*url.URL, 0, len(uris))
	for _, u := range uris {
		p, err := url.Parse(u)
		require.NoError(t, err)
		parsed = append(parsed, p)
	}

	return ca.issueLeaf(t, &x509.Certificate{
		Subject:     pkix.Name{CommonName: commonName},
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
		URIs:        parsed,
	})
}

func (ca *CA) issueLeaf(t testing.TB, tmpl *x509.Certificate) tls.Certificate {
	t.Helper()

	tmpl.SerialNumber = newSerial(t)
	tmpl.NotBefore = time.Now().Add(-time.Hour)
	tmpl.NotAfter = time.Now().Add(time.Hour)
	tmpl.KeyUsage = x509.KeyUsageDigitalSignature

	key := newKey(t)
	leaf := sign(t, tmpl, ca.Cert, &key.PublicKey, ca.Key)

	chain := [][]byte{leaf.Raw}
	for issuer := ca; issuer.parent != nil; issuer = issuer.parent {
		chain = append(chain, issuer.Cert.Raw)
	}

	return tls.Certificate{Certificate: chain, PrivateKey: key, Leaf: leaf}
}

func sign(t testing.TB, tmpl, parent *x509.Certificate, pub *ecdsa.PublicKey, signer *ecdsa.PrivateKey) *x509.Certificate {
	t.Helper()

	der, err := x509.CreateCertificate(rand.Reader, tmpl, parent, pub, signer)
	require.NoError(t, err)
	cert, err := x509.ParseCertificate(der)
	require.NoError(t, err)
	return cert
}

func newKey(t testing.TB) *ecdsa.PrivateKey {
	t.Helper()

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	return key
}

func newSerial(t testing.TB) *big.Int {
	t.Helper()

	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127))
	require.NoError(t, err)
	return serial
}

func writeFile(t testing.TB, path string, data []byte) {
	t.Helper()
	require.NoError(t, os.WriteFile(path, data, 0o600))
}
