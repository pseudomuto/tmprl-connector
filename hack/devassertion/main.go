// Command devassertion prints a service account assertion: a short-lived JWT
// a service account signs with its certificate's key and sends as a bearer
// token instead of using mTLS (see identity.AssertionVerifier). Never use it
// outside local dev.
//
// Usage:
//
//	devassertion --cert FILE --key FILE --aud URL [--lifetime 1m]
//
// --cert is the client certificate chain (PEM), the leaf followed by its
// issuing CA, as `dev issue-sa` and `dev up` (for the kind cluster) write
// it. Every certificate in it goes into x5c as is, so the server decides
// whether the chain is acceptable. --key is the leaf's private key (PEM: SEC
// 1, PKCS #1, or PKCS #8). --aud must match the server's
// --sa-assertion-audience.
package main

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"

	"github.com/pseudomuto/tmprl-connector/internal/identity"
)

func main() {
	certFile := flag.String("cert", "", "Client certificate chain (PEM): the leaf, then its issuing CA. Required.")
	keyFile := flag.String("key", "", "The leaf's private key (PEM). Required.")
	aud := flag.String("aud", "", "Audience; must match the server's --sa-assertion-audience. Required.")
	lifetime := flag.Duration("lifetime", time.Minute,
		fmt.Sprintf("How long the assertion is valid, at most %s.", identity.MaxAssertionLifetime))
	flag.Parse()

	if *certFile == "" || *keyFile == "" || *aud == "" {
		flag.Usage()
		os.Exit(2)
	}

	token, err := mint(*certFile, *keyFile, *aud, *lifetime)
	if err != nil {
		log.Fatalf("devassertion: %v", err)
	}
	fmt.Println(token)
}

func mint(certFile, keyFile, aud string, lifetime time.Duration) (string, error) {
	x5c, err := loadChain(certFile)
	if err != nil {
		return "", err
	}
	key, err := loadKey(keyFile)
	if err != nil {
		return "", err
	}
	alg, err := algFor(key.Public())
	if err != nil {
		return "", err
	}

	opts := (&jose.SignerOptions{}).
		WithType(identity.ServiceAccountAssertionType).
		WithHeader("x5c", x5c)
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: alg, Key: key}, opts)
	if err != nil {
		return "", fmt.Errorf("creating signer: %w", err)
	}

	now := time.Now()
	token, err := jwt.Signed(signer).Claims(jwt.Claims{
		Audience: jwt.Audience{aud},
		IssuedAt: jwt.NewNumericDate(now),
		Expiry:   jwt.NewNumericDate(now.Add(lifetime)),
	}).Serialize()
	if err != nil {
		return "", fmt.Errorf("signing assertion: %w", err)
	}
	return token, nil
}

// loadChain returns every certificate in file as standard base64 DER, the x5c
// encoding.
func loadChain(file string) ([]string, error) {
	data, err := os.ReadFile(file)
	if err != nil {
		return nil, fmt.Errorf("reading certificate chain: %w", err)
	}

	var x5c []string
	for block, rest := pem.Decode(data); block != nil; block, rest = pem.Decode(rest) {
		if block.Type == "CERTIFICATE" {
			x5c = append(x5c, base64.StdEncoding.EncodeToString(block.Bytes))
		}
	}
	if len(x5c) == 0 {
		return nil, fmt.Errorf("no certificates in %s", file)
	}
	return x5c, nil
}

func loadKey(file string) (crypto.Signer, error) {
	data, err := os.ReadFile(file)
	if err != nil {
		return nil, fmt.Errorf("reading private key: %w", err)
	}
	block, _ := pem.Decode(data)
	if block == nil {
		return nil, fmt.Errorf("no PEM block in %s", file)
	}

	switch block.Type {
	case "EC PRIVATE KEY":
		return x509.ParseECPrivateKey(block.Bytes)
	case "RSA PRIVATE KEY":
		return x509.ParsePKCS1PrivateKey(block.Bytes)
	case "PRIVATE KEY":
		key, err := x509.ParsePKCS8PrivateKey(block.Bytes)
		if err != nil {
			return nil, fmt.Errorf("parsing private key: %w", err)
		}
		signer, ok := key.(crypto.Signer)
		if !ok {
			return nil, fmt.Errorf("unsupported private key type %T", key)
		}
		return signer, nil
	default:
		return nil, fmt.Errorf("unsupported PEM block %q in %s", block.Type, file)
	}
}

// algFor picks the alg the server accepts for the key's type.
func algFor(pub crypto.PublicKey) (jose.SignatureAlgorithm, error) {
	switch k := pub.(type) {
	case *ecdsa.PublicKey:
		switch k.Curve.Params().Name {
		case "P-256":
			return jose.ES256, nil
		case "P-384":
			return jose.ES384, nil
		}
		return "", fmt.Errorf("unsupported ECDSA curve %s", k.Curve.Params().Name)
	case ed25519.PublicKey:
		return jose.EdDSA, nil
	case *rsa.PublicKey:
		return jose.RS256, nil
	}
	return "", errors.New("unsupported key type")
}
