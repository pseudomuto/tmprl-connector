//go:debug rsa1024min=0

package identity_test

import (
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"encoding/base64"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/go-logr/logr/testr"
	"github.com/pseudomuto/tmprl-connector/internal/identity"
	"github.com/pseudomuto/tmprl-connector/internal/identity/identitytest"
	"github.com/stretchr/testify/require"
)

const assertionAudience = "https://cp.example.com"

func TestAssertionVerifier(t *testing.T) {
	t.Parallel()

	root := identitytest.NewRoot(t, "root")
	issuing := root.NewIssuingCA(t, "issuing")
	svc := issuing.IssueServiceAccount(t, "acmeco", "svc")
	p384 := issuing.IssueServiceAccountWithKey(t, "acmeco", "svc", newECKey(t, elliptic.P384()))
	ed := issuing.IssueServiceAccountWithKey(t, "acmeco", "svc", newEd25519Key(t))
	rsa2048 := issuing.IssueServiceAccountWithKey(t, "acmeco", "svc", newRSAKey(t, 2048))
	p521 := issuing.IssueServiceAccountWithKey(t, "acmeco", "svc", newECKey(t, elliptic.P521()))
	rsa1024 := issuing.IssueServiceAccountWithKey(t, "acmeco", "svc", newRSAKey(t, 1024))
	now := time.Now()

	// The victim's public chain with an attacker's key.
	stolen := tls.Certificate{Certificate: svc.Certificate, PrivateKey: newECKey(t, elliptic.P256())}

	// The svc assertion's header and signature around another payload.
	tampered := func() string {
		good := strings.Split(identitytest.SignAssertion(t, svc, assertionAudience, nil, nil), ".")
		other := strings.Split(identitytest.SignAssertion(t, svc, "https://other.example.com", nil, nil), ".")
		return good[0] + "." + other[1] + "." + good[2]
	}()

	b64 := base64.StdEncoding.EncodeToString
	b64url := base64.RawURLEncoding.EncodeToString

	// A valid assertion's parts, for hand-built malformed tokens.
	parts := strings.Split(identitytest.SignAssertion(t, svc, assertionAudience, nil, nil), ".")
	jsonSerialized := `{"protected":"` + parts[0] + `","payload":"` + parts[1] + `","signature":"` + parts[2] + `"}`

	// Duplicate alg keys: the last one wins in encoding/json.
	x5cJSON := `["` + b64(svc.Certificate[0]) + `","` + b64(svc.Certificate[1]) + `"]`
	dupAlg := identitytest.SignJWS(t, svc.PrivateKey.(*ecdsa.PrivateKey), "ES256",
		[]byte(`{"alg":"none","alg":"ES256","typ":"tmprl-sa+jwt","x5c":`+x5cJSON+`}`),
		[]byte(`{"aud":"`+assertionAudience+`","iat":`+strconv.FormatInt(now.Unix(), 10)+
			`,"exp":`+strconv.FormatInt(now.Add(time.Minute).Unix(), 10)+`}`))

	deniedIssuing := root.NewIssuingCA(t, "denied issuing")
	viaDeniedIssuing := deniedIssuing.IssueServiceAccount(t, "acmeco", "svc")
	deniedLeaf := issuing.IssueServiceAccount(t, "acmeco", "ci")
	deniedAccount := issuing.IssueServiceAccount(t, "globex", "svc")
	deniedSA := issuing.IssueServiceAccount(t, "acmeco", "revoked")

	otherRoot := identitytest.NewRoot(t, "other root")
	untrusted := otherRoot.NewIssuingCA(t, "other issuing").IssueServiceAccount(t, "acmeco", "svc")
	rootLeaf := root.IssueServiceAccount(t, "acmeco", "svc")
	expired := issuing.IssueExpiredServiceAccount(t, "acmeco", "svc")
	server := issuing.IssueServer(t)
	viaIdentityIntermediate := root.NewIntermediate(t, "claims identity", identitytest.AccountURI("acmeco")).
		IssueServiceAccount(t, "acmeco", "svc")
	noServiceAccount := issuing.IssueClient(t, "svc", identitytest.AccountURI("acmeco"))

	dir := t.TempDir()
	rootsFile := filepath.Join(dir, "roots.pem")
	identitytest.WriteCAs(t, rootsFile, root)
	denyFile := filepath.Join(dir, "denied.txt")
	require.NoError(t, os.WriteFile(denyFile, []byte(strings.Join([]string{
		identitytest.Fingerprint(deniedIssuing.Cert),
		identitytest.Fingerprint(deniedLeaf.Leaf),
		"account globex",
		"service-account acmeco/revoked",
	}, "\n")), 0o600))
	ts, err := identity.NewTrustStore(rootsFile, denyFile, testr.New(t))
	require.NoError(t, err)
	v, err := identity.NewAssertionVerifier(ts, assertionAudience)
	require.NoError(t, err)

	wantSvc := identity.Tenant{
		AccountID: "acmeco",
		Principal: identity.Principal{Kind: identity.PrincipalServiceAccount, Name: "svc"},
	}

	tests := []struct {
		name    string
		token   string
		want    identity.Tenant
		wantErr string
	}{
		{
			name:  "a P-256 leaf signing with ES256 is its service account",
			token: identitytest.SignAssertion(t, svc, assertionAudience, nil, nil),
			want:  wantSvc,
		},
		{
			name:  "a P-384 leaf signing with ES384 is its service account",
			token: identitytest.SignAssertion(t, p384, assertionAudience, nil, nil),
			want:  wantSvc,
		},
		{
			name:  "an Ed25519 leaf signing with EdDSA is its service account",
			token: identitytest.SignAssertion(t, ed, assertionAudience, nil, nil),
			want:  wantSvc,
		},
		{
			name:  "an RSA leaf signing with RS256 is its service account",
			token: identitytest.SignAssertion(t, rsa2048, assertionAudience, nil, nil),
			want:  wantSvc,
		},
		{
			name:  "an RSA leaf signing with PS256 is its service account",
			token: identitytest.SignAssertion(t, rsa2048, assertionAudience, map[string]any{"alg": "PS256"}, nil),
			want:  wantSvc,
		},
		{
			name:  "aud as a one-element array is accepted",
			token: identitytest.SignAssertion(t, svc, assertionAudience, nil, map[string]any{"aud": []string{assertionAudience}}),
			want:  wantSvc,
		},
		{
			name: "typ is case-insensitive with an optional application/ prefix",
			token: identitytest.SignAssertion(t, svc, assertionAudience,
				map[string]any{"typ": "Application/TMPRL-SA+JWT"}, nil),
			want: wantSvc,
		},
		{
			name: "nbf and jti are allowed",
			token: identitytest.SignAssertion(t, svc, assertionAudience, nil,
				map[string]any{"nbf": now.Unix(), "jti": "abc"}),
			want: wantSvc,
		},
		{
			name: "an assertion that expired within the clock skew leeway is accepted",
			token: identitytest.SignAssertion(t, svc, assertionAudience, nil, map[string]any{
				"iat": now.Add(-90 * time.Second).Unix(),
				"exp": now.Add(-30 * time.Second).Unix(),
			}),
			want: wantSvc,
		},
		{
			name:    "alg none is rejected",
			token:   identitytest.SignAssertion(t, svc, assertionAudience, map[string]any{"alg": "none"}, nil),
			wantErr: `alg "none" doesn't match the leaf's key`,
		},
		{
			name:    "HS256 keyed with the leaf's public key is rejected",
			token:   identitytest.SignAssertion(t, svc, assertionAudience, map[string]any{"alg": "HS256"}, nil),
			wantErr: `alg "HS256" doesn't match the leaf's key`,
		},
		{
			name:    "an alg for another curve is rejected",
			token:   identitytest.SignAssertion(t, svc, assertionAudience, map[string]any{"alg": "ES384"}, nil),
			wantErr: `alg "ES384" doesn't match the leaf's key`,
		},
		{
			name:    "an RSA alg on an ECDSA key is rejected",
			token:   identitytest.SignAssertion(t, svc, assertionAudience, map[string]any{"alg": "RS256"}, nil),
			wantErr: `alg "RS256" doesn't match the leaf's key`,
		},
		{
			name:    "a P-521 leaf is rejected",
			token:   identitytest.SignAssertion(t, p521, assertionAudience, nil, nil),
			wantErr: "unsupported ECDSA curve P-521",
		},
		{
			name:    "an RSA key under 2048 bits is rejected",
			token:   identitytest.SignAssertion(t, rsa1024, assertionAudience, nil, nil),
			wantErr: "RSA key is 1024 bits",
		},
		{
			name:    "a stolen chain signed with another key is rejected",
			token:   identitytest.SignAssertion(t, stolen, assertionAudience, nil, nil),
			wantErr: "verifying signature",
		},
		{
			name:    "a tampered payload is rejected",
			token:   tampered,
			wantErr: "verifying signature",
		},
		{
			name:    "a missing x5c is rejected",
			token:   identitytest.SignAssertion(t, svc, assertionAudience, map[string]any{"x5c": nil}, nil),
			wantErr: "want 2 x5c certificates (leaf, issuing CA), got 0",
		},
		{
			name: "an x5c without the issuing CA is rejected",
			token: identitytest.SignAssertion(t, svc, assertionAudience,
				map[string]any{"x5c": []string{b64(svc.Certificate[0])}}, nil),
			wantErr: "got 1",
		},
		{
			name: "an x5c that includes the root is rejected",
			token: identitytest.SignAssertion(t, svc, assertionAudience, map[string]any{"x5c": []string{
				b64(svc.Certificate[0]), b64(svc.Certificate[1]), b64(root.Cert.Raw),
			}}, nil),
			wantErr: "got 3",
		},
		{
			name: "URL-safe base64 in x5c is rejected",
			token: identitytest.SignAssertion(t, svc, assertionAudience, map[string]any{"x5c": []string{
				base64.RawURLEncoding.EncodeToString(svc.Certificate[0]), b64(svc.Certificate[1]),
			}}, nil),
			wantErr: "decoding x5c certificate 0",
		},
		{
			name: "garbage in x5c is rejected",
			token: identitytest.SignAssertion(t, svc, assertionAudience, map[string]any{"x5c": []string{
				b64([]byte("not a certificate")), b64(svc.Certificate[1]),
			}}, nil),
			wantErr: "parsing x5c certificate 0",
		},
		{
			name: "an oversize x5c certificate is rejected",
			token: identitytest.SignAssertion(t, svc, assertionAudience, map[string]any{"x5c": []string{
				b64(svc.Certificate[0]), b64(make([]byte, 8<<10+1)),
			}}, nil),
			wantErr: "x5c certificate 1 is over",
		},
		{
			name: "a token over 16 KiB is rejected before decoding",
			token: identitytest.SignAssertion(t, svc, assertionAudience, nil,
				map[string]any{"pad": strings.Repeat("x", 16<<10)}),
			wantErr: "max 16384",
		},
		{
			name: "a leaf issued by the root is rejected",
			token: identitytest.SignAssertion(t, rootLeaf, assertionAudience, map[string]any{"x5c": []string{
				b64(rootLeaf.Certificate[0]), b64(root.Cert.Raw),
			}}, nil),
			wantErr: "got a chain of 2",
		},
		{
			name:    "a chain to an untrusted root is rejected",
			token:   identitytest.SignAssertion(t, untrusted, assertionAudience, nil, nil),
			wantErr: "verifying client certificate chain",
		},
		{
			name:    "an expired leaf is rejected",
			token:   identitytest.SignAssertion(t, expired, assertionAudience, nil, nil),
			wantErr: "verifying client certificate chain",
		},
		{
			name:    "a leaf without client auth is rejected",
			token:   identitytest.SignAssertion(t, server, assertionAudience, nil, nil),
			wantErr: "verifying client certificate chain",
		},
		{
			name:    "an intermediate that carries identity is rejected",
			token:   identitytest.SignAssertion(t, viaIdentityIntermediate, assertionAudience, nil, nil),
			wantErr: "only leaves carry identity",
		},
		{
			name:    "a leaf without a service account is rejected",
			token:   identitytest.SignAssertion(t, noServiceAccount, assertionAudience, nil, nil),
			wantErr: "no tmprl://service-accounts/<name> URI SAN",
		},
		{
			name:    "a denied leaf is rejected",
			token:   identitytest.SignAssertion(t, deniedLeaf, assertionAudience, nil, nil),
			wantErr: "denied certificate " + identitytest.Fingerprint(deniedLeaf.Leaf),
		},
		{
			name:    "a leaf from a denied issuing CA is rejected",
			token:   identitytest.SignAssertion(t, viaDeniedIssuing, assertionAudience, nil, nil),
			wantErr: "denied certificate " + identitytest.Fingerprint(deniedIssuing.Cert),
		},
		{
			name:    "a denied account is rejected",
			token:   identitytest.SignAssertion(t, deniedAccount, assertionAudience, nil, nil),
			wantErr: `account "globex" is denied`,
		},
		{
			name:    "a denied service account is rejected",
			token:   identitytest.SignAssertion(t, deniedSA, assertionAudience, nil, nil),
			wantErr: `service account "acmeco/revoked" is denied`,
		},
		{
			name:    "another audience is rejected",
			token:   identitytest.SignAssertion(t, svc, "https://other.example.com", nil, nil),
			wantErr: `aud must be "https://cp.example.com"`,
		},
		{
			name:    "a missing aud is rejected",
			token:   identitytest.SignAssertion(t, svc, assertionAudience, nil, map[string]any{"aud": nil}),
			wantErr: "aud must be",
		},
		{
			name: "aud with another audience alongside ours is rejected",
			token: identitytest.SignAssertion(t, svc, assertionAudience, nil,
				map[string]any{"aud": []string{assertionAudience, "https://other.example.com"}}),
			wantErr: "aud must be",
		},
		{
			name:    "a missing iat is rejected",
			token:   identitytest.SignAssertion(t, svc, assertionAudience, nil, map[string]any{"iat": nil}),
			wantErr: "missing iat claim",
		},
		{
			name:    "a missing exp is rejected",
			token:   identitytest.SignAssertion(t, svc, assertionAudience, nil, map[string]any{"exp": nil}),
			wantErr: "missing exp claim",
		},
		{
			name: "a lifetime over 5 minutes is rejected",
			token: identitytest.SignAssertion(t, svc, assertionAudience, nil,
				map[string]any{"iat": now.Unix(), "exp": now.Add(6 * time.Minute).Unix()}),
			wantErr: "lifetime (exp - iat) is 6m0s",
		},
		{
			name: "exp before iat is rejected",
			token: identitytest.SignAssertion(t, svc, assertionAudience, nil,
				map[string]any{"iat": now.Unix(), "exp": now.Add(-time.Second).Unix()}),
			wantErr: "lifetime (exp - iat) is -1s",
		},
		{
			name: "an assertion expired beyond the leeway is rejected",
			token: identitytest.SignAssertion(t, svc, assertionAudience, nil, map[string]any{
				"iat": now.Add(-3 * time.Minute).Unix(),
				"exp": now.Add(-2 * time.Minute).Unix(),
			}),
			wantErr: "token is expired",
		},
		{
			name: "an iat beyond the leeway in the future is rejected",
			token: identitytest.SignAssertion(t, svc, assertionAudience, nil, map[string]any{
				"iat": now.Add(2 * time.Minute).Unix(),
				"exp": now.Add(3 * time.Minute).Unix(),
			}),
			wantErr: "issued in the future",
		},
		{
			name: "an nbf beyond the leeway in the future is rejected",
			token: identitytest.SignAssertion(t, svc, assertionAudience, nil,
				map[string]any{"nbf": now.Add(2 * time.Minute).Unix()}),
			wantErr: "not valid yet",
		},
		{
			name:    "a kid header is rejected",
			token:   identitytest.SignAssertion(t, svc, assertionAudience, map[string]any{"kid": "k1"}, nil),
			wantErr: `unsupported header parameter "kid"`,
		},
		{
			name: "a jwk header is rejected",
			token: identitytest.SignAssertion(t, svc, assertionAudience,
				map[string]any{"jwk": map[string]any{"kty": "EC"}}, nil),
			wantErr: `unsupported header parameter "jwk"`,
		},
		{
			name: "a crit header is rejected",
			token: identitytest.SignAssertion(t, svc, assertionAudience,
				map[string]any{"crit": []string{"b64"}, "b64": false}, nil),
			wantErr: "unsupported header parameter",
		},
		{
			name:    "another typ is rejected",
			token:   identitytest.SignAssertion(t, svc, assertionAudience, map[string]any{"typ": "JWT"}, nil),
			wantErr: `typ "JWT" isn't "tmprl-sa+jwt"`,
		},
		{
			name:    "a missing typ is rejected",
			token:   identitytest.SignAssertion(t, svc, assertionAudience, map[string]any{"typ": nil}, nil),
			wantErr: `typ "" isn't`,
		},
		{
			name:    "a duplicated header parameter is rejected",
			token:   dupAlg,
			wantErr: `duplicate header parameter "alg"`,
		},
		{
			name:    "a header that isn't a JSON object is rejected",
			token:   b64url([]byte(`[]`)) + "." + parts[1] + "." + parts[2],
			wantErr: "header isn't a JSON object",
		},
		{
			name:    "the JWS JSON serialization is rejected",
			token:   jsonSerialized,
			wantErr: "not a compact JWT",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got, err := v.Verify(tt.token)
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tt.want, got)
		})
	}
}

func TestNewAssertionVerifier(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	rootsFile := filepath.Join(dir, "roots.pem")
	identitytest.WriteCAs(t, rootsFile, identitytest.NewRoot(t, "root"))
	ts, err := identity.NewTrustStore(rootsFile, "", testr.New(t))
	require.NoError(t, err)

	tests := []struct {
		name     string
		trust    *identity.TrustStore
		audience string
		wantErr  string
	}{
		{name: "an audience and trust store", trust: ts, audience: assertionAudience},
		{name: "an empty audience is rejected", trust: ts, wantErr: "must be non-empty"},
		{name: "an audience with whitespace is rejected", trust: ts, audience: " aud ", wantErr: "no surrounding whitespace"},
		{name: "a missing trust store is rejected", audience: assertionAudience, wantErr: "needs a trust store"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			v, err := identity.NewAssertionVerifier(tt.trust, tt.audience)
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			require.NotNil(t, v)
		})
	}
}

func newECKey(t *testing.T, curve elliptic.Curve) *ecdsa.PrivateKey {
	t.Helper()

	key, err := ecdsa.GenerateKey(curve, rand.Reader)
	require.NoError(t, err)
	return key
}

func newEd25519Key(t *testing.T) ed25519.PrivateKey {
	t.Helper()

	_, key, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	return key
}

func newRSAKey(t *testing.T, bits int) *rsa.PrivateKey {
	t.Helper()

	key, err := rsa.GenerateKey(rand.Reader, bits)
	require.NoError(t, err)
	return key
}
