package identity

import (
	"bytes"
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
)

const (
	// ServiceAccountAssertionType is the JWT typ header that marks a bearer
	// token as a service account assertion. Any other bearer token is a user's.
	ServiceAccountAssertionType = "tmprl-sa+jwt"

	// MaxAssertionLifetime is the longest an assertion may live (exp - iat).
	// It bounds how long a leaked assertion can be replayed.
	MaxAssertionLifetime = 5 * time.Minute

	// assertionLeeway is the clock skew allowed on exp, iat, and nbf.
	assertionLeeway = time.Minute

	// maxAssertionBytes caps a whole assertion, and the header segment of any
	// bearer token, before anything is decoded.
	maxAssertionBytes = 16 << 10

	// maxX5CCertBytes caps each decoded x5c certificate.
	maxX5CCertBytes = 8 << 10

	minRSAKeyBits = 2048
)

type (
	// AssertionVerifier verifies service account assertions: compact JWTs a
	// service account signs with its certificate's key and sends as a bearer
	// token, for when mTLS isn't possible (e.g. behind a TLS-terminating
	// proxy).
	//
	// An assertion's protected header has exactly alg, typ
	// (ServiceAccountAssertionType), and x5c: the leaf and its issuing CA. The
	// chain gets the checks a TLS client chain gets (the current roots, the
	// chain shape and identity rules, and the denylist) before its key is used
	// to check the signature, with alg bound to the key's type. The claims must
	// have the verifier's audience as aud and iat and exp at most
	// MaxAssertionLifetime apart. Identity comes only from the leaf; no claim
	// carries any.
	AssertionVerifier struct {
		trust    *TrustStore
		audience string
	}

	assertionHeader struct {
		Alg string   `json:"alg"`
		Typ string   `json:"typ"`
		X5C []string `json:"x5c"`
	}
)

// NewAssertionVerifier returns a verifier that checks chains against trust
// and requires audience as the aud claim. The audience should be unique to the
// control plane (e.g. its public URL), so an assertion minted for one
// deployment can't be replayed against another that shares its roots.
func NewAssertionVerifier(trust *TrustStore, audience string) (*AssertionVerifier, error) {
	if trust == nil {
		return nil, errors.New("assertion verifier needs a trust store")
	}
	if audience == "" || strings.TrimSpace(audience) != audience {
		return nil, fmt.Errorf("assertion audience %q must be non-empty with no surrounding whitespace", audience)
	}
	return &AssertionVerifier{trust: trust, audience: audience}, nil
}

// Verify checks rawToken and returns the service account it authenticates.
// The Tenant is the same one an mTLS connection with the leaf would get: a
// service account with no roles.
func (v *AssertionVerifier) Verify(rawToken string) (Tenant, error) {
	t, err := v.verify(rawToken, time.Now())
	if err != nil {
		return Tenant{}, fmt.Errorf("service account assertion: %w", err)
	}
	return t, nil
}

// verify runs each check in order. Nothing from a later step (the key, the
// payload) is used until every step before it has passed.
func (v *AssertionVerifier) verify(rawToken string, now time.Time) (Tenant, error) {
	if len(rawToken) > maxAssertionBytes {
		return Tenant{}, fmt.Errorf("token is %d bytes, max %d", len(rawToken), maxAssertionBytes)
	}

	h, err := peekHeader(rawToken)
	if err != nil {
		return Tenant{}, err
	}
	if !isAssertionType(h.Typ) {
		return Tenant{}, fmt.Errorf("typ %q isn't %q", h.Typ, ServiceAccountAssertionType)
	}

	leaf, issuing, err := parseX5C(h.X5C)
	if err != nil {
		return Tenant{}, err
	}

	tenant, err := v.trust.verifyClientChain(leaf, issuing, now)
	if err != nil {
		return Tenant{}, err
	}
	if leaf.KeyUsage != 0 && leaf.KeyUsage&x509.KeyUsageDigitalSignature == 0 {
		return Tenant{}, errors.New("leaf certificate's key usage doesn't allow digital signatures")
	}

	algs, err := algsForKey(leaf.PublicKey)
	if err != nil {
		return Tenant{}, err
	}
	alg := jose.SignatureAlgorithm(h.Alg)
	if !slices.Contains(algs, alg) {
		return Tenant{}, fmt.Errorf("alg %q doesn't match the leaf's key, want one of %v", h.Alg, algs)
	}

	payload, err := verifySignature(rawToken, h, alg, leaf.PublicKey)
	if err != nil {
		return Tenant{}, err
	}

	if err := v.checkClaims(payload, now); err != nil {
		return Tenant{}, err
	}
	return tenant, nil
}

func (v *AssertionVerifier) checkClaims(payload []byte, now time.Time) error {
	var c jwt.Claims
	if err := json.Unmarshal(payload, &c); err != nil {
		return fmt.Errorf("decoding claims: %w", err)
	}

	if len(c.Audience) != 1 || c.Audience[0] != v.audience {
		return fmt.Errorf("aud must be %q", v.audience)
	}
	if c.IssuedAt == nil {
		return errors.New("missing iat claim")
	}
	if c.Expiry == nil {
		return errors.New("missing exp claim")
	}
	if life := c.Expiry.Time().Sub(c.IssuedAt.Time()); life <= 0 || life > MaxAssertionLifetime {
		return fmt.Errorf("lifetime (exp - iat) is %s, want more than 0 and at most %s", life, MaxAssertionLifetime)
	}

	if err := c.ValidateWithLeeway(jwt.Expected{Time: now}, assertionLeeway); err != nil {
		return fmt.Errorf("validating claims: %w", err)
	}
	return nil
}

// isAssertionType reports whether typ marks a service account assertion. Per
// RFC 7515 section 4.1.9 it's compared case-insensitively, with an optional
// "application/" prefix.
func isAssertionType(typ string) bool {
	if len(typ) >= len("application/") && strings.EqualFold(typ[:len("application/")], "application/") {
		typ = typ[len("application/"):]
	}
	return strings.EqualFold(typ, ServiceAccountAssertionType)
}

// peekType returns a bearer token's typ header without verifying anything, to
// choose which verifier it goes to. It's deliberately lenient about the rest
// of the header, since IdPs send parameters assertions can't (kid, etc.). The
// chosen verifier then checks the token in full.
func peekType(rawToken string) (string, error) {
	seg, _, ok := strings.Cut(rawToken, ".")
	if !ok || strings.Count(rawToken, ".") != 2 {
		return "", errors.New("not a compact JWT")
	}
	if len(seg) > maxAssertionBytes {
		return "", fmt.Errorf("header is %d bytes, max %d", len(seg), maxAssertionBytes)
	}

	raw, err := base64.RawURLEncoding.DecodeString(seg)
	if err != nil {
		return "", fmt.Errorf("decoding header: %w", err)
	}

	var h struct {
		Typ string `json:"typ"`
	}
	if err := json.Unmarshal(raw, &h); err != nil {
		return "", fmt.Errorf("decoding header: %w", err)
	}
	return h.Typ, nil
}

// peekHeader decodes an assertion's protected header, allowing only alg, typ,
// and x5c, each at most once. Rejecting everything else rules out kid, jwk,
// jku, x5u, crit, b64, and anything else that could change how the token is
// verified.
func peekHeader(rawToken string) (assertionHeader, error) {
	parts := strings.Split(rawToken, ".")
	if len(parts) != 3 {
		return assertionHeader{}, errors.New("not a compact JWT")
	}

	raw, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return assertionHeader{}, fmt.Errorf("decoding header: %w", err)
	}
	if err := checkHeaderKeys(raw); err != nil {
		return assertionHeader{}, err
	}

	var h assertionHeader
	if err := json.Unmarshal(raw, &h); err != nil {
		return assertionHeader{}, fmt.Errorf("decoding header: %w", err)
	}
	return h, nil
}

// checkHeaderKeys rejects a header that isn't a JSON object, or that has a key
// other than alg, typ, and x5c, or any key more than once. encoding/json would
// silently keep the last of a duplicated key, and go-jose parses the header
// separately, so duplicates could otherwise mean different things to each.
func checkHeaderKeys(raw []byte) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return errors.New("header isn't a JSON object")
	}

	seen := make(map[string]bool, 3)
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return fmt.Errorf("decoding header: %w", err)
		}
		key, _ := tok.(string)
		switch {
		case key != "alg" && key != "typ" && key != "x5c":
			return fmt.Errorf("unsupported header parameter %q", key)
		case seen[key]:
			return fmt.Errorf("duplicate header parameter %q", key)
		}
		seen[key] = true

		var skip json.RawMessage
		if err := dec.Decode(&skip); err != nil {
			return fmt.Errorf("decoding header: %w", err)
		}
	}
	return nil
}

// parseX5C parses an x5c header that must hold exactly the leaf and its
// issuing CA, each standard (not URL-safe) base64 DER per RFC 7515 section
// 4.1.6. The root is never sent; it has to come from the trust store.
func parseX5C(x5c []string) (leaf, issuing *x509.Certificate, err error) {
	if len(x5c) != 2 {
		return nil, nil, fmt.Errorf("want 2 x5c certificates (leaf, issuing CA), got %d", len(x5c))
	}

	certs := make([]*x509.Certificate, 2)
	for i, enc := range x5c {
		if base64.StdEncoding.DecodedLen(len(enc)) > maxX5CCertBytes {
			return nil, nil, fmt.Errorf("x5c certificate %d is over %d bytes", i, maxX5CCertBytes)
		}
		der, err := base64.StdEncoding.DecodeString(enc)
		if err != nil {
			return nil, nil, fmt.Errorf("decoding x5c certificate %d: %w", i, err)
		}
		if certs[i], err = x509.ParseCertificate(der); err != nil {
			return nil, nil, fmt.Errorf("parsing x5c certificate %d: %w", i, err)
		}
	}
	return certs[0], certs[1], nil
}

// algsForKey returns the algorithms an assertion signed by pub may use. alg
// has to be bound to the key here because go-jose's ECDSA verifier takes the
// curve size from alg without checking it against the key.
func algsForKey(pub crypto.PublicKey) ([]jose.SignatureAlgorithm, error) {
	switch k := pub.(type) {
	case *ecdsa.PublicKey:
		switch k.Curve {
		case elliptic.P256():
			return []jose.SignatureAlgorithm{jose.ES256}, nil
		case elliptic.P384():
			return []jose.SignatureAlgorithm{jose.ES384}, nil
		default:
			return nil, fmt.Errorf("unsupported ECDSA curve %s", k.Curve.Params().Name)
		}
	case ed25519.PublicKey:
		return []jose.SignatureAlgorithm{jose.EdDSA}, nil
	case *rsa.PublicKey:
		if k.N.BitLen() < minRSAKeyBits {
			return nil, fmt.Errorf("RSA key is %d bits, want at least %d", k.N.BitLen(), minRSAKeyBits)
		}
		return []jose.SignatureAlgorithm{jose.RS256, jose.PS256}, nil
	default:
		return nil, fmt.Errorf("unsupported key type %T", pub)
	}
}

// verifySignature checks rawToken's signature with pub, allowing only alg,
// and returns the payload. go-jose parses the header again, so it also checks
// that it reads the same alg and typ we did.
func verifySignature(rawToken string, h assertionHeader, alg jose.SignatureAlgorithm, pub crypto.PublicKey) ([]byte, error) {
	jws, err := jose.ParseSignedCompact(rawToken, []jose.SignatureAlgorithm{alg})
	if err != nil {
		return nil, fmt.Errorf("parsing token: %w", err)
	}
	if len(jws.Signatures) != 1 {
		return nil, fmt.Errorf("want 1 signature, got %d", len(jws.Signatures))
	}

	protected := jws.Signatures[0].Protected
	typ, _ := protected.ExtraHeaders[jose.HeaderType].(string)
	if protected.Algorithm != h.Alg || typ != h.Typ {
		return nil, errors.New("header parsed inconsistently")
	}

	payload, err := jws.Verify(pub)
	if err != nil {
		return nil, fmt.Errorf("verifying signature: %w", err)
	}
	return payload, nil
}
