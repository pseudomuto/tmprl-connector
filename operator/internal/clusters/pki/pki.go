package pki

import (
	"bytes"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"time"
)

const (
	// clockSkew is how far before now a certificate's NotBefore is set, so
	// a node whose clock runs slightly behind still accepts it.
	clockSkew = time.Minute

	certBlock = "CERTIFICATE"
	keyBlock  = "PRIVATE KEY"
)

type (
	// CA is a cluster's certificate authority. It signs leaves only.
	CA struct {
		Cert *x509.Certificate
		Key  crypto.Signer
	}

	// Leaf describes a certificate to issue. At least one of Server and
	// Client must be set.
	Leaf struct {
		CommonName string
		DNSNames   []string
		Server     bool // ExtKeyUsageServerAuth
		Client     bool // ExtKeyUsageClientAuth
	}
)

// NewCA creates a self-signed ECDSA P-256 CA named for cluster, valid 5
// years from now.
func NewCA(cluster string, now time.Time) (*CA, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("generating CA key: %w", err)
	}

	serial, err := newSerial()
	if err != nil {
		return nil, err
	}

	tmpl := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: cluster + " Temporal CA"},
		NotBefore:             now.Add(-clockSkew),
		NotAfter:              now.AddDate(5, 0, 0),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		IsCA:                  true,
		BasicConstraintsValid: true,
		MaxPathLenZero:        true,
	}

	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, key.Public(), key)
	if err != nil {
		return nil, fmt.Errorf("signing CA certificate: %w", err)
	}

	cert, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, fmt.Errorf("parsing new CA certificate: %w", err)
	}

	return &CA{Cert: cert, Key: key}, nil
}

// ParseCA reads a CA from PEM (a Secret's tls.crt and tls.key). It refuses a
// certificate that isn't a CA and a key that isn't the certificate's.
func ParseCA(certPEM, keyPEM []byte) (*CA, error) {
	cert, err := parseCert(certPEM)
	if err != nil {
		return nil, fmt.Errorf("parsing CA certificate: %w", err)
	}

	if !cert.IsCA {
		return nil, errors.New("parsing CA certificate: not a CA certificate")
	}

	block, _ := pem.Decode(keyPEM)
	if block == nil || block.Type != keyBlock {
		return nil, fmt.Errorf("parsing CA key: expected a %q PEM block", keyBlock)
	}

	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("parsing CA key: %w", err)
	}

	key, ok := parsed.(crypto.Signer)
	if !ok {
		return nil, errors.New("parsing CA key: key can't sign")
	}

	pub, ok := key.Public().(interface{ Equal(crypto.PublicKey) bool })
	if !ok || !pub.Equal(cert.PublicKey) {
		return nil, errors.New("parsing CA key: key doesn't match the certificate")
	}

	return &CA{Cert: cert, Key: key}, nil
}

// PEM returns the CA's certificate and key as PEM (the key as PKCS#8).
func (ca *CA) PEM() (certPEM, keyPEM []byte, err error) {
	return encode(ca.Cert.Raw, ca.Key)
}

// Issue signs a new ECDSA P-256 key for leaf, valid 90 days from now.
// It returns the certificate and key as PEM.
func (ca *CA) Issue(leaf Leaf, now time.Time) (certPEM, keyPEM []byte, err error) {
	var usages []x509.ExtKeyUsage
	if leaf.Server {
		usages = append(usages, x509.ExtKeyUsageServerAuth)
	}

	if leaf.Client {
		usages = append(usages, x509.ExtKeyUsageClientAuth)
	}

	if len(usages) == 0 {
		return nil, nil, fmt.Errorf("issuing %q: set Server, Client, or both", leaf.CommonName)
	}

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, fmt.Errorf("generating key for %q: %w", leaf.CommonName, err)
	}

	serial, err := newSerial()
	if err != nil {
		return nil, nil, err
	}

	tmpl := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: leaf.CommonName},
		DNSNames:              leaf.DNSNames,
		NotBefore:             now.Add(-clockSkew),
		NotAfter:              now.AddDate(0, 0, 90),
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           usages,
		IsCA:                  false,
		BasicConstraintsValid: true,
	}

	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca.Cert, key.Public(), ca.Key)
	if err != nil {
		return nil, nil, fmt.Errorf("signing certificate for %q: %w", leaf.CommonName, err)
	}

	return encode(der, key)
}

// Signed reports whether certPEM was signed by ca and is valid at now. It
// returns false for anything it can't parse.
func (ca *CA) Signed(certPEM []byte, now time.Time) bool {
	cert, err := parseCert(certPEM)
	if err != nil {
		return false
	}

	roots := x509.NewCertPool()
	roots.AddCert(ca.Cert)

	_, err = cert.Verify(x509.VerifyOptions{
		Roots:       roots,
		CurrentTime: now,
		KeyUsages:   []x509.ExtKeyUsage{x509.ExtKeyUsageAny},
	})

	return err == nil
}

func parseCert(certPEM []byte) (*x509.Certificate, error) {
	block, _ := pem.Decode(certPEM)
	if block == nil || block.Type != certBlock {
		return nil, fmt.Errorf("expected a %q PEM block", certBlock)
	}

	return x509.ParseCertificate(block.Bytes)
}

func encode(der []byte, key crypto.Signer) (certPEM, keyPEM []byte, err error) {
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, nil, fmt.Errorf("encoding key: %w", err)
	}

	var cert, k bytes.Buffer
	if err := pem.Encode(&cert, &pem.Block{Type: certBlock, Bytes: der}); err != nil {
		return nil, nil, fmt.Errorf("encoding certificate: %w", err)
	}

	if err := pem.Encode(&k, &pem.Block{Type: keyBlock, Bytes: keyDER}); err != nil {
		return nil, nil, fmt.Errorf("encoding key: %w", err)
	}

	return cert.Bytes(), k.Bytes(), nil
}

func newSerial() (*big.Int, error) {
	limit := new(big.Int).Lsh(big.NewInt(1), 128)

	serial, err := rand.Int(rand.Reader, limit)
	if err != nil {
		return nil, fmt.Errorf("generating serial number: %w", err)
	}

	// Serials must be positive.
	return serial.Add(serial, big.NewInt(1)), nil
}
