package identity_test

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/go-logr/logr/testr"
	"github.com/stretchr/testify/require"

	"github.com/pseudomuto/tmprl-connector/internal/identity"
	"github.com/pseudomuto/tmprl-connector/internal/identity/identitytest"
)

const testAudience = "tmprl-connector"

// issuerEnv is a platform issuer and two account issuers: acme, whose
// registration names an account admin claim, and globex, whose doesn't.
type issuerEnv struct {
	platform, acme, globex *identitytest.Issuer
}

func TestIssuerStoreVerify(t *testing.T) {
	t.Parallel()

	env := newIssuerEnv(t)
	store := env.store(t, env.config())
	rogue := identitytest.NewIssuer(t)

	user := func(account, sub, email string) identity.Tenant {
		return identity.Tenant{
			AccountID: account,
			Principal: identity.Principal{Kind: identity.PrincipalUser, Name: sub, Email: email},
		}
	}
	withAccountAdmin := func(tn identity.Tenant) identity.Tenant { tn.AccountAdmin = true; return tn }
	withGlobalAdmin := func(tn identity.Tenant) identity.Tenant { tn.GlobalAdmin = true; return tn }

	tests := []struct {
		name    string
		token   func(*testing.T) string
		want    identity.Tenant
		wantErr string
	}{
		{
			name: "an account token maps to its issuer's account",
			token: func(t *testing.T) string {
				return env.acme.Mint(t, map[string]any{"aud": testAudience, "sub": "u1", "email": "ada@acme.example"})
			},
			want: user("acmeco", "u1", "ada@acme.example"),
		},
		{
			name: "account and role claims in the token are ignored",
			token: func(t *testing.T) string {
				return env.globex.Mint(t, map[string]any{
					"aud": testAudience, "sub": "u1",
					"account": "acmeco", "globalAdmin": true, "accountAdmin": true, "groups": []string{"tmprl-owners"},
				})
			},
			want: user("globex", "u1", ""),
		},
		{
			name: "the account admin claim in a list grants account admin",
			token: func(t *testing.T) string {
				return env.acme.Mint(t, map[string]any{"aud": testAudience, "sub": "u1", "groups": []string{"eng", "tmprl-owners"}})
			},
			want: withAccountAdmin(user("acmeco", "u1", "")),
		},
		{
			name: "the account admin claim as a string grants account admin",
			token: func(t *testing.T) string {
				return env.acme.Mint(t, map[string]any{"aud": testAudience, "sub": "u1", "groups": "tmprl-owners"})
			},
			want: withAccountAdmin(user("acmeco", "u1", "")),
		},
		{
			name: "a different value for the account admin claim grants nothing",
			token: func(t *testing.T) string {
				return env.acme.Mint(t, map[string]any{"aud": testAudience, "sub": "u1", "groups": []string{"tmprl-platform-admins"}})
			},
			want: user("acmeco", "u1", ""),
		},
		{
			name: "a platform token is a global admin without an account",
			token: func(t *testing.T) string {
				return env.platform.Mint(t, map[string]any{"aud": testAudience, "sub": "op1", "groups": []string{"tmprl-platform-admins"}})
			},
			want: withGlobalAdmin(user("", "op1", "")),
		},
		{
			name: "a platform token without the required claim is rejected",
			token: func(t *testing.T) string {
				return env.platform.Mint(t, map[string]any{"aud": testAudience, "sub": "op1", "groups": []string{"eng"}})
			},
			wantErr: `missing required claim "groups"`,
		},
		{
			name: "the wrong audience is rejected",
			token: func(t *testing.T) string {
				return env.acme.Mint(t, map[string]any{"aud": "some-other-app", "sub": "u1"})
			},
			wantErr: "expected audience",
		},
		{
			name: "an expired token is rejected",
			token: func(t *testing.T) string {
				return env.acme.Mint(t, map[string]any{"aud": testAudience, "sub": "u1", "exp": time.Now().Add(-time.Minute).Unix()})
			},
			wantErr: "token is expired",
		},
		{
			name: "a token without a subject is rejected",
			token: func(t *testing.T) string {
				return env.acme.Mint(t, map[string]any{"aud": testAudience})
			},
			wantErr: "no sub claim",
		},
		{
			name: "an unknown issuer is rejected",
			token: func(t *testing.T) string {
				return rogue.Mint(t, map[string]any{"aud": testAudience, "sub": "u1"})
			},
			wantErr: "unknown issuer",
		},
		{
			name: "a token signed by another issuer's key is rejected",
			token: func(t *testing.T) string {
				return rogue.Mint(t, map[string]any{"iss": env.acme.URL, "aud": testAudience, "sub": "u1"})
			},
			wantErr: "failed to verify signature",
		},
		{
			name:    "a malformed token is rejected",
			token:   func(*testing.T) string { return "not-a-jwt" },
			wantErr: "malformed token",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			tenant, err := store.Verify(t.Context(), tt.token(t))
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tt.want, tenant)
		})
	}
}

func TestNewIssuerStore(t *testing.T) {
	t.Parallel()

	account := func(issuer, id string) string {
		return fmt.Sprintf("  - issuer: %s\n    account: %s\n    audience: %s\n", issuer, id, testAudience)
	}

	tests := []struct {
		name    string
		config  string
		wantErr string
	}{
		{name: "an empty file registers nothing", config: ""},
		{
			name:   "platform and accounts",
			config: "platform:\n  issuer: https://ops.example\n  audience: a\naccounts:\n" + account("https://acme.example", "acmeco"),
		},
		{
			name:    "an unknown field",
			config:  "accounts:\n" + account("https://acme.example", "acmeco") + "    accountAdminClaims: {name: groups, value: x}\n",
			wantErr: "unknown field",
		},
		{
			name:    "a duplicate account issuer",
			config:  "accounts:\n" + account("https://acme.example", "acmeco") + account("https://acme.example", "globex"),
			wantErr: `issuer "https://acme.example" is registered more than once`,
		},
		{
			name:    "the platform issuer reused by an account",
			config:  "platform:\n  issuer: https://acme.example\n  audience: a\naccounts:\n" + account("https://acme.example", "acmeco"),
			wantErr: `issuer "https://acme.example" is registered more than once`,
		},
		{
			name:    "a plain HTTP issuer",
			config:  "accounts:\n" + account("http://acme.example", "acmeco"),
			wantErr: "must be an https URL",
		},
		{
			name:    "an invalid account ID",
			config:  "accounts:\n" + account("https://acme.example", "Acme-Co"),
			wantErr: "invalid account ID",
		},
		{
			name:    "a missing audience",
			config:  "accounts:\n  - issuer: https://acme.example\n    account: acmeco\n",
			wantErr: "audience is required",
		},
		{
			name:    "a claim match without a value",
			config:  "accounts:\n" + account("https://acme.example", "acmeco") + "    accountAdminClaim: {name: groups}\n",
			wantErr: "accountAdminClaim needs a name and a value",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			path := writeTestFile(t, t.TempDir(), "issuers.yaml", tt.config)
			_, err := identity.NewIssuerStore(path, nil, testr.New(t))
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
		})
	}

	t.Run("a missing file", func(t *testing.T) {
		t.Parallel()

		_, err := identity.NewIssuerStore(filepath.Join(t.TempDir(), "missing.yaml"), nil, testr.New(t))
		require.ErrorContains(t, err, "reading OIDC issuers")
	})
}

func TestIssuerStoreRun(t *testing.T) {
	t.Parallel()

	env := newIssuerEnv(t)
	path := writeTestFile(t, t.TempDir(), "issuers.yaml", env.config())
	store, err := identity.NewIssuerStore(path, identitytest.HTTPClient(env.platform, env.acme, env.globex), testr.New(t))
	require.NoError(t, err)
	go store.Run(t.Context(), 10*time.Millisecond)

	acmeToken := env.acme.Mint(t, map[string]any{"aud": testAudience, "sub": "u1"})
	acmeVerifies := func() bool {
		_, err := store.Verify(t.Context(), acmeToken)
		return err == nil
	}
	require.True(t, acmeVerifies())

	// A corrupt file keeps the previous registrations.
	require.NoError(t, os.WriteFile(path, []byte("accounts: [ {"), 0o600))
	require.Never(t, func() bool { return !acmeVerifies() }, 100*time.Millisecond, 10*time.Millisecond)

	// A valid file that drops acme takes effect.
	require.NoError(t, os.WriteFile(path, []byte("accounts: []\n"), 0o600))
	require.Eventually(t, func() bool { return !acmeVerifies() }, 2*time.Second, 10*time.Millisecond)
}

func newIssuerEnv(t *testing.T) *issuerEnv {
	t.Helper()

	return &issuerEnv{
		platform: identitytest.NewIssuer(t),
		acme:     identitytest.NewIssuer(t),
		globex:   identitytest.NewIssuer(t),
	}
}

// config returns an issuers file registering the env's issuers.
func (e *issuerEnv) config() string {
	return fmt.Sprintf(`platform:
  issuer: %[1]s
  audience: %[4]s
  requiredClaim: {name: groups, value: tmprl-platform-admins}
accounts:
  - issuer: %[2]s
    account: acmeco
    audience: %[4]s
    accountAdminClaim: {name: groups, value: tmprl-owners}
  - issuer: %[3]s
    account: globex
    audience: %[4]s
`, e.platform.URL, e.acme.URL, e.globex.URL, testAudience)
}

// store returns an IssuerStore loaded from config that trusts the env's
// issuers' TLS certificates.
func (e *issuerEnv) store(t *testing.T, config string) *identity.IssuerStore {
	t.Helper()

	path := writeTestFile(t, t.TempDir(), "issuers.yaml", config)
	store, err := identity.NewIssuerStore(path, identitytest.HTTPClient(e.platform, e.acme, e.globex), testr.New(t))
	require.NoError(t, err)
	return store
}
