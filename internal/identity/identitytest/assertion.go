package identitytest

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"maps"
	"testing"
	"time"

	"github.com/pseudomuto/tmprl-connector/internal/identity"
	"github.com/stretchr/testify/require"
)

// SignAssertion returns a service account assertion for cert, signed with its
// private key. By default the header has alg (matching the key), typ
// (identity.ServiceAccountAssertionType), and x5c (cert's chain), and the
// claims have aud, iat (now), and exp (a minute from now).
//
// header and claims are merged over those defaults, and a key set to nil is
// removed, so a test can build an assertion that's malformed in any one way.
// Signing follows the final alg, including "none" and "HS256" (keyed with the
// leaf's DER public key, the classic key confusion attack).
func SignAssertion(t testing.TB, cert tls.Certificate, audience string, header, claims map[string]any) string {
	t.Helper()

	key, ok := cert.PrivateKey.(crypto.Signer)
	require.True(t, ok, "private key %T isn't a crypto.Signer", cert.PrivateKey)

	x5c := make([]string, len(cert.Certificate))
	for i, der := range cert.Certificate {
		x5c[i] = base64.StdEncoding.EncodeToString(der)
	}

	now := time.Now()
	h := merge(map[string]any{
		"alg": defaultAlg(t, key.Public()),
		"typ": identity.ServiceAccountAssertionType,
		"x5c": x5c,
	}, header)
	c := merge(map[string]any{
		"aud": audience,
		"iat": now.Unix(),
		"exp": now.Add(time.Minute).Unix(),
	}, claims)

	alg, _ := h["alg"].(string)
	return SignJWS(t, key, alg, marshal(t, h), marshal(t, c))
}

// SignJWS returns the compact JWS base64url(header).base64url(payload).sig,
// with header and payload used byte for byte (so a test can send duplicate
// keys or invalid JSON) and signed with key using alg: ES256, ES384, ES512,
// EdDSA, RS256, PS256, HS256 (keyed with key's DER public key), or none.
func SignJWS(t testing.TB, key crypto.Signer, alg string, header, payload []byte) string {
	t.Helper()

	input := base64.RawURLEncoding.EncodeToString(header) + "." + base64.RawURLEncoding.EncodeToString(payload)
	return input + "." + base64.RawURLEncoding.EncodeToString(signJWS(t, key, alg, []byte(input)))
}

func defaultAlg(t testing.TB, pub crypto.PublicKey) string {
	t.Helper()

	switch k := pub.(type) {
	case *ecdsa.PublicKey:
		switch k.Curve.Params().BitSize {
		case 256:
			return "ES256"
		case 384:
			return "ES384"
		case 521:
			return "ES512"
		}
	case ed25519.PublicKey:
		return "EdDSA"
	case *rsa.PublicKey:
		return "RS256"
	}
	require.FailNow(t, "no default alg", "unsupported key %T", pub)
	return ""
}

func signJWS(t testing.TB, key crypto.Signer, alg string, input []byte) []byte {
	t.Helper()

	hashes := map[string]crypto.Hash{
		"ES256": crypto.SHA256, "ES384": crypto.SHA384, "ES512": crypto.SHA512,
		"RS256": crypto.SHA256, "PS256": crypto.SHA256, "HS256": crypto.SHA256,
	}

	switch alg {
	case "none":
		return nil
	case "EdDSA":
		sig, err := key.Sign(rand.Reader, input, crypto.Hash(0))
		require.NoError(t, err)
		return sig
	case "HS256":
		secret, err := x509.MarshalPKIXPublicKey(key.Public())
		require.NoError(t, err)
		mac := hmac.New(crypto.SHA256.New, secret)
		mac.Write(input)
		return mac.Sum(nil)
	}

	hash, ok := hashes[alg]
	require.True(t, ok, "unsupported alg %q", alg)
	h := hash.New()
	h.Write(input)
	digest := h.Sum(nil)

	switch k := key.(type) {
	case *ecdsa.PrivateKey:
		// JWS wants r || s, each padded to the curve's size, not ASN.1.
		r, s, err := ecdsa.Sign(rand.Reader, k, digest)
		require.NoError(t, err)
		size := (k.Curve.Params().BitSize + 7) / 8
		sig := make([]byte, 2*size)
		r.FillBytes(sig[:size])
		s.FillBytes(sig[size:])
		return sig
	case *rsa.PrivateKey:
		var opts crypto.SignerOpts = hash
		if alg == "PS256" {
			opts = &rsa.PSSOptions{SaltLength: rsa.PSSSaltLengthEqualsHash, Hash: hash}
		}
		sig, err := k.Sign(rand.Reader, digest, opts)
		require.NoError(t, err)
		return sig
	}

	require.FailNow(t, "can't sign", "alg %q with key %T", alg, key)
	return nil
}

// merge returns base with overrides applied; a nil override removes the key.
func merge(base, overrides map[string]any) map[string]any {
	maps.Copy(base, overrides)
	for k, v := range base {
		if v == nil {
			delete(base, k)
		}
	}
	return base
}

func marshal(t testing.TB, v any) []byte {
	t.Helper()

	b, err := json.Marshal(v)
	require.NoError(t, err)
	return b
}
