package dataplane

import (
	"crypto"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"time"

	"github.com/pseudomuto/tmprl-connector/internal/identity"
)

// Credentials is a site's client certificate and key, as stored in a
// kubernetes.io/tls Secret.
type Credentials struct {
	// Certificate is the chain (leaf, then issuing CA) and private key,
	// with Leaf set.
	Certificate tls.Certificate

	// AccountID and SiteID are the identity the leaf carries.
	AccountID string
	SiteID    string

	// CertPEM and KeyPEM are the Secret's tls.crt and tls.key.
	CertPEM []byte
	KeyPEM  []byte

	// Version is the Secret's resourceVersion, so the client knows when to
	// reconnect. Credentials from Renew have none until they're stored.
	Version string
}

// ParseCredentials parses a site's certificate chain and key. It fails
// unless the chain is exactly the leaf then the CA that issued it, the key
// matches the leaf, the leaf hasn't expired, and the leaf carries a valid
// site identity (see identity.SiteFromLeaf).
func ParseCredentials(certPEM, keyPEM []byte, version string) (*Credentials, error) {
	switch {
	case len(certPEM) == 0:
		return nil, errors.New("tls.crt is empty")
	case len(keyPEM) == 0:
		return nil, errors.New("tls.key is empty")
	}

	var chain [][]byte
	for rest := certPEM; ; {
		var block *pem.Block
		if block, rest = pem.Decode(rest); block == nil {
			break
		}
		if block.Type == "CERTIFICATE" {
			chain = append(chain, block.Bytes)
		}
	}
	if len(chain) != 2 {
		return nil, fmt.Errorf("tls.crt has %d certificates; want the leaf, then the issuing CA", len(chain))
	}

	leaf, err := x509.ParseCertificate(chain[0])
	if err != nil {
		return nil, fmt.Errorf("parsing the leaf certificate in tls.crt: %w", err)
	}

	issuer, err := x509.ParseCertificate(chain[1])
	if err != nil {
		return nil, fmt.Errorf("parsing the issuing CA certificate in tls.crt: %w", err)
	}
	if !issuer.IsCA {
		return nil, errors.New("the second certificate in tls.crt isn't a CA; want the leaf, then the issuing CA")
	}
	if err := leaf.CheckSignatureFrom(issuer); err != nil {
		return nil, fmt.Errorf("the second certificate in tls.crt (%q) didn't issue the leaf; "+
			"want the issuing CA, not the root: %w", issuer.Subject.CommonName, err)
	}

	key, err := parsePrivateKey(keyPEM)
	if err != nil {
		return nil, fmt.Errorf("parsing tls.key: %w", err)
	}

	if pub, ok := leaf.PublicKey.(interface{ Equal(crypto.PublicKey) bool }); !ok || !pub.Equal(key.Public()) {
		return nil, errors.New("tls.key doesn't match the certificate in tls.crt")
	}

	cert := tls.Certificate{Certificate: chain, PrivateKey: key, Leaf: leaf}

	if now := time.Now(); now.After(cert.Leaf.NotAfter) {
		return nil, fmt.Errorf("the certificate expired at %s", cert.Leaf.NotAfter.Format(time.RFC3339))
	}

	accountID, siteID, err := identity.SiteFromLeaf(cert.Leaf)
	if err != nil {
		return nil, fmt.Errorf("reading the site's identity: %w", err)
	}

	return &Credentials{
		Certificate: cert,
		AccountID:   accountID,
		SiteID:      siteID,
		CertPEM:     certPEM,
		KeyPEM:      keyPEM,
		Version:     version,
	}, nil
}

// RenewDue returns when the certificate should be renewed: once two thirds
// of its lifetime have passed.
func (c *Credentials) RenewDue() time.Time {
	leaf := c.Certificate.Leaf
	return leaf.NotBefore.Add(leaf.NotAfter.Sub(leaf.NotBefore) * 2 / 3)
}

// parsePrivateKey parses a PEM private key in PKCS #8, SEC 1 (EC), or
// PKCS #1 (RSA) form.
func parsePrivateKey(keyPEM []byte) (crypto.Signer, error) {
	block, _ := pem.Decode(keyPEM)
	if block == nil {
		return nil, errors.New("no PEM block found")
	}

	if key, err := x509.ParsePKCS8PrivateKey(block.Bytes); err == nil {
		signer, ok := key.(crypto.Signer)
		if !ok {
			return nil, fmt.Errorf("unsupported private key type %T", key)
		}
		return signer, nil
	}

	if key, err := x509.ParseECPrivateKey(block.Bytes); err == nil {
		return key, nil
	}

	if key, err := x509.ParsePKCS1PrivateKey(block.Bytes); err == nil {
		return key, nil
	}

	return nil, fmt.Errorf("unsupported %q block: want a PKCS #8, EC, or RSA private key", block.Type)
}
