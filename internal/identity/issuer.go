package identity

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net/url"
	"time"

	"sigs.k8s.io/controller-runtime/pkg/certwatcher"
)

const (
	// clockSkew backdates NotBefore so a client whose clock runs a little
	// behind can use a certificate right away.
	clockSkew = 5 * time.Minute

	minRSABits = 2048
)

// ErrInvalidCSR marks an Issue failure caused by the certificate signing
// request itself (malformed, a bad signature, or an unsupported key), as
// opposed to a server-side problem. Check for it with errors.Is.
var ErrInvalidCSR = errors.New("invalid certificate signing request")

type (
	// CertificateIssuer signs service account certificates with the issuing
	// CA. It sets every identity field itself: a CSR only contributes its
	// public key, so a caller can't ask for another account, extra SANs, or a
	// CA certificate.
	//
	// The issuing CA's files are watched, so a rotated CA is picked up
	// without a restart once Start is running.
	CertificateIssuer struct {
		ca       *certwatcher.CertWatcher
		lifetime time.Duration
	}

	// IssuedCertificate is a signed service account certificate.
	IssuedCertificate struct {
		// ChainPEM is the leaf followed by the issuing CA, the chain a client
		// presents.
		ChainPEM []byte

		// Serial is the leaf's serial number, for audit logs.
		Serial *big.Int

		// NotAfter is when the leaf expires.
		NotAfter time.Time
	}
)

// NewCertificateIssuer loads the issuing CA's certificate and key (PEM).
// Leaves live for lifetime, capped at the CA's own expiry.
func NewCertificateIssuer(certFile, keyFile string, lifetime time.Duration) (*CertificateIssuer, error) {
	if lifetime <= 0 {
		return nil, fmt.Errorf("certificate lifetime must be positive, got %s", lifetime)
	}

	ca, err := certwatcher.New(certFile, keyFile)
	if err != nil {
		return nil, fmt.Errorf("loading issuing CA: %w", err)
	}

	ci := &CertificateIssuer{ca: ca, lifetime: lifetime}
	if _, _, err := ci.current(); err != nil {
		return nil, err
	}

	return ci, nil
}

// Start watches the issuing CA's files for rotation until ctx is done.
func (ci *CertificateIssuer) Start(ctx context.Context) error {
	return ci.ca.Start(ctx)
}

// Issue signs a certificate for the service account name in accountID, for
// the public key in csrPEM. Errors caused by the CSR wrap ErrInvalidCSR.
//
// Callers must decide whether the caller may have this identity; Issue only
// checks that the identity and CSR are well formed.
func (ci *CertificateIssuer) Issue(csrPEM []byte, accountID, name string) (IssuedCertificate, error) {
	if err := ValidateAccountID(accountID); err != nil {
		return IssuedCertificate{}, err
	}
	if err := ValidateServiceAccountName(name); err != nil {
		return IssuedCertificate{}, err
	}

	pub, err := csrPublicKey(csrPEM)
	if err != nil {
		return IssuedCertificate{}, fmt.Errorf("%w: %w", ErrInvalidCSR, err)
	}

	caCert, caKey, err := ci.current()
	if err != nil {
		return IssuedCertificate{}, err
	}

	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		return IssuedCertificate{}, fmt.Errorf("generating serial number: %w", err)
	}

	now := time.Now()
	notAfter := now.Add(ci.lifetime)
	if notAfter.After(caCert.NotAfter) {
		notAfter = caCert.NotAfter
	}
	if !notAfter.After(now) {
		return IssuedCertificate{}, fmt.Errorf("issuing CA %q has expired", caCert.Subject.CommonName)
	}

	tmpl := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: name},
		NotBefore:             now.Add(-clockSkew),
		NotAfter:              notAfter,
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
		BasicConstraintsValid: true,
		IsCA:                  false,
		URIs: []*url.URL{
			{Scheme: tmprlURIScheme, Host: accountURIHost, Path: "/" + accountID},
			{Scheme: tmprlURIScheme, Host: serviceAccountURIHost, Path: "/" + name},
		},
	}

	der, err := x509.CreateCertificate(rand.Reader, tmpl, caCert, pub, caKey)
	if err != nil {
		return IssuedCertificate{}, fmt.Errorf("signing certificate for %s/%s: %w", accountID, name, err)
	}
	// Report validity from the encoded certificate: X.509 truncates times to
	// whole seconds, so tmpl's NotAfter is slightly later than the real one.
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		return IssuedCertificate{}, fmt.Errorf("parsing issued certificate: %w", err)
	}

	chain := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	chain = append(chain, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caCert.Raw})...)

	return IssuedCertificate{ChainPEM: chain, Serial: leaf.SerialNumber, NotAfter: leaf.NotAfter}, nil
}

// current returns the issuing CA's certificate and key as currently loaded,
// checking that it can actually sign certificates.
func (ci *CertificateIssuer) current() (*x509.Certificate, crypto.Signer, error) {
	pair, err := ci.ca.GetCertificate(nil)
	if err != nil {
		return nil, nil, fmt.Errorf("loading issuing CA: %w", err)
	}

	cert := pair.Leaf
	if cert == nil {
		if cert, err = x509.ParseCertificate(pair.Certificate[0]); err != nil {
			return nil, nil, fmt.Errorf("parsing issuing CA: %w", err)
		}
	}
	if !cert.IsCA || cert.KeyUsage&x509.KeyUsageCertSign == 0 {
		return nil, nil, fmt.Errorf("issuing CA %q isn't a CA that can sign certificates", cert.Subject.CommonName)
	}

	key, ok := pair.PrivateKey.(crypto.Signer)
	if !ok {
		return nil, nil, fmt.Errorf("issuing CA key is a %T, which can't sign", pair.PrivateKey)
	}

	return cert, key, nil
}

// csrPublicKey returns the public key from a PEM-encoded CSR after checking
// its signature (proof the requester holds the private key) and that the key
// is a supported type and strength.
func csrPublicKey(csrPEM []byte) (crypto.PublicKey, error) {
	block, _ := pem.Decode(csrPEM)
	if block == nil {
		return nil, errors.New("no PEM block found")
	}
	if block.Type != "CERTIFICATE REQUEST" {
		return nil, fmt.Errorf("PEM block is %q, want CERTIFICATE REQUEST", block.Type)
	}

	csr, err := x509.ParseCertificateRequest(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("parsing CSR: %w", err)
	}
	if err := csr.CheckSignature(); err != nil {
		return nil, fmt.Errorf("checking CSR signature: %w", err)
	}

	switch pub := csr.PublicKey.(type) {
	case *ecdsa.PublicKey:
		if pub.Curve != elliptic.P256() && pub.Curve != elliptic.P384() {
			return nil, fmt.Errorf("unsupported ECDSA curve %s, want P-256 or P-384", pub.Curve.Params().Name)
		}
	case ed25519.PublicKey:
	case *rsa.PublicKey:
		if pub.N.BitLen() < minRSABits {
			return nil, fmt.Errorf("RSA key is %d bits, want at least %d", pub.N.BitLen(), minRSABits)
		}
	default:
		return nil, fmt.Errorf("unsupported key type %T", csr.PublicKey)
	}

	return csr.PublicKey, nil
}
