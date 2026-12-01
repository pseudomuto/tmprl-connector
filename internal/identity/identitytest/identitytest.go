package identitytest

import (
	"crypto"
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

// AccountURI returns the URI SAN that names a client leaf's account.
func AccountURI(accountID string) string {
	return "tmprl://accounts/" + accountID
}

// SiteURI returns the URI SAN that names a client leaf's site.
func SiteURI(id string) string {
	return "tmprl://sites/" + id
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

// KeyPairPEM returns cert's chain and its ECDSA private key as PEM, the way a
// kubernetes.io/tls Secret's tls.crt and tls.key hold them.
func KeyPairPEM(t testing.TB, cert tls.Certificate) (certPEM, keyPEM []byte) {
	t.Helper()

	for _, der := range cert.Certificate {
		certPEM = append(certPEM, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})...)
	}

	key, ok := cert.PrivateKey.(*ecdsa.PrivateKey)
	require.True(t, ok, "unexpected private key type %T", cert.PrivateKey)
	keyDER, err := x509.MarshalECPrivateKey(key)
	require.NoError(t, err)

	return certPEM, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
}

// WriteKeyPair writes cert's chain and private key as PEM files in dir and
// returns their paths.
func WriteKeyPair(t testing.TB, dir, name string, cert tls.Certificate) (certFile, keyFile string) {
	t.Helper()

	certPEM, keyPEM := KeyPairPEM(t, cert)
	certFile = filepath.Join(dir, name+".pem")
	keyFile = filepath.Join(dir, name+"-key.pem")
	writeFile(t, certFile, certPEM)
	writeFile(t, keyFile, keyPEM)

	return certFile, keyFile
}

// NewIssuingCA issues an intermediate CA shaped like the production issuing
// CA: pathlen 0, client auth only, and no identity URIs.
func (ca *CA) NewIssuingCA(t testing.TB, commonName string) *CA {
	t.Helper()

	return ca.NewIntermediate(t, commonName)
}

// NewIntermediate issues an intermediate CA shaped like the issuing CA
// (pathlen 0, client auth only) with the given URI SANs. The server rejects
// intermediates with identity URIs, so pass URIs only to test that.
func (ca *CA) NewIntermediate(t testing.TB, commonName string, uris ...string) *CA {
	t.Helper()

	parsed := parseURIs(t, uris...)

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

// TLSCertificate returns the CA's certificate and key as a tls.Certificate,
// e.g. to write the issuing CA's files with WriteKeyPair.
func (ca *CA) TLSCertificate() tls.Certificate {
	return tls.Certificate{Certificate: [][]byte{ca.Cert.Raw}, PrivateKey: ca.Key, Leaf: ca.Cert}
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
// The leaf gets exactly the given URI SANs, so it has no site unless one is
// passed. Use IssueSite for a leaf the server accepts;
// use this to test rejection paths.
func (ca *CA) IssueClient(t testing.TB, commonName string, uris ...string) tls.Certificate {
	t.Helper()

	parsed := parseURIs(t, uris...)

	return ca.issueLeaf(t, &x509.Certificate{
		Subject:     pkix.Name{CommonName: commonName},
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
		URIs:        parsed,
	})
}

// IssueSite issues a client certificate for site siteID in accountID (an
// AccountURI and a SiteURI SAN on the leaf), which is the shape the server
// accepts.
func (ca *CA) IssueSite(t testing.TB, accountID, siteID string) tls.Certificate {
	t.Helper()

	return ca.IssueClient(t, siteID, AccountURI(accountID), SiteURI(siteID))
}

// IssueSiteWithKey is IssueSite for a leaf with the given key, e.g. an
// Ed25519 or RSA key where IssueSite always uses ECDSA P-256.
func (ca *CA) IssueSiteWithKey(t testing.TB, accountID, siteID string, key crypto.Signer) tls.Certificate {
	t.Helper()

	return ca.issueLeafWithKey(t, siteTemplate(t, accountID, siteID), key)
}

// IssueSiteValidFor is IssueSite for a certificate valid from notBefore to
// notAfter, e.g. one that's due for renewal.
func (ca *CA) IssueSiteValidFor(t testing.TB, accountID, siteID string, notBefore, notAfter time.Time) tls.Certificate {
	t.Helper()

	tmpl := siteTemplate(t, accountID, siteID)
	tmpl.NotBefore, tmpl.NotAfter = notBefore, notAfter
	return ca.issueLeaf(t, tmpl)
}

// IssueExpiredSite is IssueSite for a certificate that expired a minute ago,
// as a client whose renewal lapsed would present.
func (ca *CA) IssueExpiredSite(t testing.TB, accountID, siteID string) tls.Certificate {
	t.Helper()

	tmpl := siteTemplate(t, accountID, siteID)
	tmpl.NotBefore = time.Now().Add(-time.Hour)
	tmpl.NotAfter = time.Now().Add(-time.Minute)
	return ca.issueLeaf(t, tmpl)
}

func (ca *CA) issueLeaf(t testing.TB, tmpl *x509.Certificate) tls.Certificate {
	t.Helper()

	return ca.issueLeafWithKey(t, tmpl, newKey(t))
}

func (ca *CA) issueLeafWithKey(t testing.TB, tmpl *x509.Certificate, key crypto.Signer) tls.Certificate {
	t.Helper()

	tmpl.SerialNumber = newSerial(t)
	if tmpl.NotBefore.IsZero() {
		tmpl.NotBefore = time.Now().Add(-time.Hour)
	}
	if tmpl.NotAfter.IsZero() {
		tmpl.NotAfter = time.Now().Add(time.Hour)
	}
	tmpl.KeyUsage = x509.KeyUsageDigitalSignature

	leaf := sign(t, tmpl, ca.Cert, key.Public(), ca.Key)

	chain := [][]byte{leaf.Raw}
	for issuer := ca; issuer.parent != nil; issuer = issuer.parent {
		chain = append(chain, issuer.Cert.Raw)
	}

	return tls.Certificate{Certificate: chain, PrivateKey: key, Leaf: leaf}
}

func sign(t testing.TB, tmpl, parent *x509.Certificate, pub crypto.PublicKey, signer crypto.Signer) *x509.Certificate {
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

// siteTemplate is the leaf template IssueSite uses.
func siteTemplate(t testing.TB, accountID, siteID string) *x509.Certificate {
	t.Helper()

	return &x509.Certificate{
		Subject:     pkix.Name{CommonName: siteID},
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
		URIs:        parseURIs(t, AccountURI(accountID), SiteURI(siteID)),
	}
}

func parseURIs(t testing.TB, uris ...string) []*url.URL {
	t.Helper()

	parsed := make([]*url.URL, 0, len(uris))
	for _, u := range uris {
		p, err := url.Parse(u)
		require.NoError(t, err)
		parsed = append(parsed, p)
	}
	return parsed
}
