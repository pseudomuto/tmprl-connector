package identity_test

import (
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/go-logr/logr/testr"
	"github.com/stretchr/testify/require"

	"github.com/pseudomuto/tmprl-connector/internal/identity"
	"github.com/pseudomuto/tmprl-connector/internal/identity/identitytest"
)

const testAudience = "tmprl-connector"

// issuerEnv is a platform issuer, two account issuers (acme, whose
// registration has an admin claim, and globex, whose has none), and a shared
// issuer, like Google, that two accounts register with different audiences.
type issuerEnv struct {
	platform, acme, globex, shared *identitytest.Issuer
}

func TestIssuerStoreVerify(t *testing.T) {
	t.Parallel()

	env := newIssuerEnv(t)
	store := env.store(t, identitytest.NewStaticIssuerSource(env.registrations()...))
	rogue := identitytest.NewIssuer(t)

	user := func(account, sub, email string, roles identity.Role) identity.Tenant {
		return identity.Tenant{
			AccountID: account,
			Roles:     roles,
			Principal: identity.Principal{Kind: identity.PrincipalUser, Name: sub, Email: email},
		}
	}
	member := identity.RoleMember
	admin := identity.RoleMember | identity.RoleAdmin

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
			want: user("acmeco", "u1", "ada@acme.example", member),
		},
		{
			name: "account and role claims in the token are ignored",
			token: func(t *testing.T) string {
				return env.globex.Mint(t, map[string]any{
					"aud": testAudience, "sub": "u1",
					"account": "acmeco", "accountID": identity.PlatformAccountID,
					"globalAdmin": true, "accountAdmin": true, "roles": []string{"admin", "globalAdmin"},
					"groups": []string{"tmprl-owners", "tmprl-platform-admins"},
				})
			},
			want: user("globex", "u1", "", member),
		},
		{
			name: "the account admin claim in a list grants account admin",
			token: func(t *testing.T) string {
				return env.acme.Mint(t, map[string]any{"aud": testAudience, "sub": "u1", "groups": []string{"eng", "tmprl-owners"}})
			},
			want: user("acmeco", "u1", "", admin),
		},
		{
			name: "the account admin claim as a string grants account admin",
			token: func(t *testing.T) string {
				return env.acme.Mint(t, map[string]any{"aud": testAudience, "sub": "u1", "groups": "tmprl-owners"})
			},
			want: user("acmeco", "u1", "", admin),
		},
		{
			name: "a different value for the account admin claim grants nothing",
			token: func(t *testing.T) string {
				return env.acme.Mint(t, map[string]any{"aud": testAudience, "sub": "u1", "groups": []string{"tmprl-platform-admins"}})
			},
			want: user("acmeco", "u1", "", member),
		},
		{
			name: "an admin on the platform account is a global admin",
			token: func(t *testing.T) string {
				return env.platform.Mint(t, map[string]any{"aud": testAudience, "sub": "op1", "groups": []string{"tmprl-platform-admins"}})
			},
			want: user(identity.PlatformAccountID, "op1", "", identity.RoleMember|identity.RoleAdmin|identity.RoleGlobalAdmin),
		},
		{
			name: "a platform token matching no role claim is rejected",
			token: func(t *testing.T) string {
				return env.platform.Mint(t, map[string]any{"aud": testAudience, "sub": "op1", "groups": []string{"eng"}})
			},
			wantErr: "matches none of its registration's role claims",
		},
		{
			name: "a shared issuer's token maps to the account registered for its audience",
			token: func(t *testing.T) string {
				return env.shared.Mint(t, map[string]any{"aud": "aud-a", "sub": "u1", "hd": "a.example"})
			},
			want: user("accta", "u1", "", member),
		},
		{
			name: "a shared issuer's token for another audience maps to that account",
			token: func(t *testing.T) string {
				return env.shared.Mint(t, map[string]any{"aud": "aud-b", "sub": "u1", "hd": "b.example"})
			},
			want: user("acctb", "u1", "", member),
		},
		{
			name: "a token whose audiences match two registrations is ambiguous",
			token: func(t *testing.T) string {
				return env.shared.Mint(t, map[string]any{"aud": []string{"aud-a", "aud-b"}, "sub": "u1", "hd": "a.example"})
			},
			wantErr: "ambiguous",
		},
		{
			name: "a shared issuer's token for an unregistered audience is rejected",
			token: func(t *testing.T) string {
				return env.shared.Mint(t, map[string]any{"aud": "aud-c", "sub": "u1", "hd": "a.example"})
			},
			wantErr: `has no registration for audience`,
		},
		{
			name: "a shared issuer's token without its required claim is rejected",
			token: func(t *testing.T) string {
				return env.shared.Mint(t, map[string]any{"aud": "aud-a", "sub": "u1"})
			},
			wantErr: "matches none of its registration's role claims",
		},
		{
			name: "the wrong audience is rejected",
			token: func(t *testing.T) string {
				return env.acme.Mint(t, map[string]any{"aud": "some-other-app", "sub": "u1"})
			},
			wantErr: `has no registration for audience`,
		},
		{
			name: "a token without an audience is rejected",
			token: func(t *testing.T) string {
				return env.acme.Mint(t, map[string]any{"sub": "u1"})
			},
			wantErr: `has no registration for audience`,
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

func TestNewIssuerStoreRejects(t *testing.T) {
	t.Parallel()

	reg := func(issuer, audience, account string, claims ...identity.RoleClaim) identity.IssuerRegistration {
		return identity.IssuerRegistration{Issuer: issuer, Audience: audience, AccountID: account, RoleClaims: claims}
	}
	claim := func(name, value string, role identity.Role) identity.RoleClaim {
		return identity.RoleClaim{Name: name, Value: value, Role: role}
	}

	tests := []struct {
		name    string
		regs    []identity.IssuerRegistration
		err     error
		wantErr string
	}{
		{
			name:    "a plain HTTP issuer",
			regs:    []identity.IssuerRegistration{reg("http://acme.example", testAudience, "acmeco")},
			wantErr: "must be an https URL",
		},
		{
			name:    "an empty audience",
			regs:    []identity.IssuerRegistration{reg("https://acme.example", "", "acmeco")},
			wantErr: "audience is required",
		},
		{
			name:    "an invalid account ID",
			regs:    []identity.IssuerRegistration{reg("https://acme.example", testAudience, "Acme-Co")},
			wantErr: "invalid account ID",
		},
		{
			name: "an issuer and audience registered to two accounts",
			regs: []identity.IssuerRegistration{
				reg("https://acme.example", testAudience, "acmeco"),
				reg("https://acme.example", testAudience, "globex"),
			},
			wantErr: "is registered more than once",
		},
		{
			name: "a role claim without a name",
			regs: []identity.IssuerRegistration{
				reg("https://acme.example", testAudience, "acmeco", claim("", "tmprl-owners", identity.RoleAdmin)),
			},
			wantErr: "needs a name and a value",
		},
		{
			name: "a role claim without a value",
			regs: []identity.IssuerRegistration{
				reg("https://acme.example", testAudience, "acmeco", claim("groups", "", identity.RoleAdmin)),
			},
			wantErr: "needs a name and a value",
		},
		{
			name: "a role claim granting global admin",
			regs: []identity.IssuerRegistration{
				reg("https://ops.example", testAudience, identity.PlatformAccountID, claim("groups", "ops", identity.RoleGlobalAdmin)),
			},
			wantErr: "must grant exactly one of member or admin",
		},
		{
			name: "a role claim granting several roles",
			regs: []identity.IssuerRegistration{
				reg("https://acme.example", testAudience, "acmeco", claim("groups", "ops", identity.RoleMember|identity.RoleAdmin)),
			},
			wantErr: "must grant exactly one of member or admin",
		},
		{
			name: "a role claim granting no role",
			regs: []identity.IssuerRegistration{
				reg("https://acme.example", testAudience, "acmeco", claim("groups", "ops", 0)),
			},
			wantErr: "must grant exactly one of member or admin",
		},
		{
			name:    "a source that fails",
			err:     errors.New("database is down"),
			wantErr: "database is down",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			source := identitytest.NewStaticIssuerSource(tt.regs...)
			source.SetErr(tt.err)
			_, err := identity.NewIssuerStore(t.Context(), source, nil, testr.New(t))
			require.ErrorContains(t, err, tt.wantErr)
		})
	}

	t.Run("one issuer registered with different audiences is accepted", func(t *testing.T) {
		t.Parallel()

		source := identitytest.NewStaticIssuerSource(
			reg("https://accounts.example", "aud-a", "accta"),
			reg("https://accounts.example", "aud-b", "acctb"),
		)
		_, err := identity.NewIssuerStore(t.Context(), source, nil, testr.New(t))
		require.NoError(t, err)
	})

	t.Run("no registrations is accepted", func(t *testing.T) {
		t.Parallel()

		_, err := identity.NewIssuerStore(t.Context(), identitytest.NewStaticIssuerSource(), nil, testr.New(t))
		require.NoError(t, err)
	})
}

func TestIssuerStoreRun(t *testing.T) {
	t.Parallel()

	env := newIssuerEnv(t)
	regs := env.registrations()
	source := identitytest.NewStaticIssuerSource(regs...)
	logs := &logRecorder{}
	store, err := identity.NewIssuerStore(t.Context(), source, env.httpClient(), logs.logger())
	require.NoError(t, err)
	go store.Run(t.Context(), 10*time.Millisecond)

	verifies := func(token string) func() bool {
		return func() bool {
			_, err := store.Verify(t.Context(), token)
			return err == nil
		}
	}
	acmeVerifies := verifies(env.acme.Mint(t, map[string]any{"aud": testAudience, "sub": "u1"}))
	globexVerifies := verifies(env.globex.Mint(t, map[string]any{"aud": testAudience, "sub": "u1"}))
	require.True(t, acmeVerifies())
	require.True(t, globexVerifies())

	// Dropping a registration (e.g. its account was deleted) takes effect.
	withoutAcme := make([]identity.IssuerRegistration, 0, len(regs))
	for _, r := range regs {
		if r.AccountID != "acmeco" {
			withoutAcme = append(withoutAcme, r)
		}
	}
	source.Set(withoutAcme...)
	require.Eventually(t, func() bool { return !acmeVerifies() }, 2*time.Second, 10*time.Millisecond)
	require.True(t, globexVerifies())

	// A source that fails keeps the previous registrations, and the error is
	// logged once however many reloads fail.
	source.SetErr(errors.New("database is down"))
	require.Eventually(t, func() bool { return logs.count("database is down") == 1 }, 2*time.Second, 10*time.Millisecond)
	require.Never(t, func() bool { return !globexVerifies() || logs.count("database is down") != 1 },
		100*time.Millisecond, 10*time.Millisecond)

	// An invalid registration rejects the whole load and keeps the previous
	// registrations.
	source.SetErr(nil)
	source.Set(append(withoutAcme, identity.IssuerRegistration{
		Issuer: "http://acme.example", Audience: testAudience, AccountID: "acmeco",
	})...)
	require.Eventually(t, func() bool { return logs.count("must be an https URL") == 1 }, 2*time.Second, 10*time.Millisecond)
	require.Never(t, func() bool { return !globexVerifies() || logs.count("must be an https URL") != 1 },
		100*time.Millisecond, 10*time.Millisecond)
	require.False(t, acmeVerifies())
}

func newIssuerEnv(t *testing.T) *issuerEnv {
	t.Helper()

	return &issuerEnv{
		platform: identitytest.NewIssuer(t),
		acme:     identitytest.NewIssuer(t),
		globex:   identitytest.NewIssuer(t),
		shared:   identitytest.NewIssuer(t),
	}
}

// registrations returns the registrations for the env's issuers.
func (e *issuerEnv) registrations() []identity.IssuerRegistration {
	domainClaims := []identity.RoleClaim{
		{Name: "hd", Value: "a.example", Role: identity.RoleMember},
		{Name: "hd", Value: "b.example", Role: identity.RoleMember},
	}

	return []identity.IssuerRegistration{
		{
			Issuer:           e.platform.URL,
			Audience:         testAudience,
			AccountID:        identity.PlatformAccountID,
			RequireRoleClaim: true,
			RoleClaims:       []identity.RoleClaim{{Name: "groups", Value: "tmprl-platform-admins", Role: identity.RoleAdmin}},
		},
		{
			Issuer:     e.acme.URL,
			Audience:   testAudience,
			AccountID:  "acmeco",
			RoleClaims: []identity.RoleClaim{{Name: "groups", Value: "tmprl-owners", Role: identity.RoleAdmin}},
		},
		{Issuer: e.globex.URL, Audience: testAudience, AccountID: "globex"},
		{Issuer: e.shared.URL, Audience: "aud-a", AccountID: "accta", RequireRoleClaim: true, RoleClaims: domainClaims},
		{Issuer: e.shared.URL, Audience: "aud-b", AccountID: "acctb", RequireRoleClaim: true, RoleClaims: domainClaims},
	}
}

// httpClient trusts the env's issuers' TLS certificates.
func (e *issuerEnv) httpClient() *http.Client {
	return identitytest.HTTPClient(e.platform, e.acme, e.globex, e.shared)
}

// store returns an IssuerStore that loads its registrations from source and
// trusts the env's issuers' TLS certificates.
func (e *issuerEnv) store(t *testing.T, source identity.IssuerSource) *identity.IssuerStore {
	t.Helper()

	store, err := identity.NewIssuerStore(t.Context(), source, e.httpClient(), testr.New(t))
	require.NoError(t, err)
	return store
}
