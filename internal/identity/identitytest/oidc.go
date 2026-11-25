package identitytest

import (
	"crypto/ecdsa"
	"crypto/rand"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/coreos/go-oidc/v3/oidc/oidctest"
	"github.com/stretchr/testify/require"
)

// Issuer is an OpenID Connect issuer served over TLS: discovery at
// /.well-known/openid-configuration and its signing key at /keys.
type Issuer struct {
	// URL is the issuer URL, which is also its tokens' iss claim.
	URL string

	server *httptest.Server
	key    *ecdsa.PrivateKey
	keyID  string
}

// HTTPClient returns an HTTP client that trusts the given issuers' TLS
// certificates, for the server to fetch their discovery documents and keys.
func HTTPClient(issuers ...*Issuer) *http.Client {
	pool := x509.NewCertPool()
	for _, iss := range issuers {
		pool.AddCert(iss.server.Certificate())
	}

	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.TLSClientConfig.RootCAs = pool
	return &http.Client{Transport: transport, Timeout: 5 * time.Second}
}

// CAFile writes the issuers' TLS certificates to a PEM file in a temp dir and
// returns its path: HTTPClient's trust, for code that loads OIDC CAs from a
// file.
func CAFile(t testing.TB, issuers ...*Issuer) string {
	t.Helper()

	var buf []byte
	for _, iss := range issuers {
		buf = append(buf, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: iss.server.Certificate().Raw})...)
	}

	path := filepath.Join(t.TempDir(), "oidc-ca.pem")
	require.NoError(t, os.WriteFile(path, buf, 0o600))

	return path
}

// NewIssuer starts an issuer that signs tokens with a fresh ES256 key. It's
// shut down when the test ends.
func NewIssuer(t testing.TB) *Issuer {
	t.Helper()

	key := newKey(t)
	kid := make([]byte, 8)
	_, _ = rand.Read(kid)
	keyID := hex.EncodeToString(kid)

	handler := &oidctest.Server{
		PublicKeys: []oidctest.PublicKey{{PublicKey: &key.PublicKey, KeyID: keyID, Algorithm: "ES256"}},
		Algorithms: []string{"ES256"},
	}
	server := httptest.NewTLSServer(handler)
	t.Cleanup(server.Close)
	handler.SetIssuer(server.URL)

	return &Issuer{URL: server.URL, server: server, key: key, keyID: keyID}
}

// Mint returns a token signed by the issuer. It sets iss to the issuer's URL,
// iat to now, and exp to an hour from now; claims are added on top and
// override those, so a test can mint an expired token or one that claims to
// be from another issuer.
func (iss *Issuer) Mint(t testing.TB, claims map[string]any) string {
	t.Helper()

	now := time.Now()
	all := map[string]any{
		"iss": iss.URL,
		"iat": now.Unix(),
		"exp": now.Add(time.Hour).Unix(),
	}
	maps.Copy(all, claims)

	payload, err := json.Marshal(all)
	require.NoError(t, err)
	return oidctest.SignIDToken(iss.key, iss.keyID, "ES256", string(payload))
}

// MintWithHeader is Mint with extra protected header parameters (alg ES256
// and kid are always set), e.g. a typ or x5c to check that the server doesn't
// mistake an IdP's token for a service account assertion.
func (iss *Issuer) MintWithHeader(t testing.TB, header, claims map[string]any) string {
	t.Helper()

	now := time.Now()
	all := map[string]any{
		"iss": iss.URL,
		"iat": now.Unix(),
		"exp": now.Add(time.Hour).Unix(),
	}
	maps.Copy(all, claims)

	h := map[string]any{}
	maps.Copy(h, header)
	h["alg"] = "ES256"
	h["kid"] = iss.keyID
	return SignJWS(t, iss.key, "ES256", marshal(t, h), marshal(t, all))
}
