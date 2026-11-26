package identity_test

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/go-logr/logr/testr"
	"github.com/stretchr/testify/require"

	"github.com/pseudomuto/tmprl-connector/internal/identity"
	"github.com/pseudomuto/tmprl-connector/internal/identity/identitytest"
)

const testAudience = "tmprl-connector"

type (
	// issuerEnv is a platform issuer, two account issuers (acme, whose
	// registration has an admin claim, and globex, whose has none), and a
	// shared issuer, like Google, that two accounts register with different
	// audiences.
	issuerEnv struct {
		platform, acme, globex, shared *identitytest.Issuer
	}

	// hangingSource returns no registrations the first time and then hangs
	// until its context ends, counting the calls that ended by deadline.
	hangingSource struct {
		mu        sync.Mutex
		calls     int
		deadlines int
	}
)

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
			name: "a platform token matching only a member claim is a member, never an admin",
			token: func(t *testing.T) string {
				return env.platform.Mint(t, map[string]any{"aud": testAudience, "sub": "op1", "groups": []string{"tmprl-platform-users"}})
			},
			want: user(identity.PlatformAccountID, "op1", "", member),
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
			name: "an aud list with one registered and one unregistered audience resolves to the registered one",
			token: func(t *testing.T) string {
				return env.shared.Mint(t, map[string]any{"aud": []string{"aud-c", "aud-a"}, "sub": "u1", "hd": "a.example"})
			},
			want: user("accta", "u1", "", member),
		},
		{
			name: "a shared issuer's token for one account with another account's domain is rejected",
			token: func(t *testing.T) string {
				return env.shared.Mint(t, map[string]any{"aud": "aud-a", "sub": "u1", "hd": "b.example"})
			},
			wantErr: "matches none of its registration's role claims",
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

func TestValidateIssuerRegistration(t *testing.T) {
	t.Parallel()

	valid := func() identity.IssuerRegistration {
		return identity.IssuerRegistration{
			Issuer:           "https://idp.example.com/tenant",
			Audience:         testAudience,
			AccountID:        "acmeco",
			RequireRoleClaim: true,
			RoleClaims: []identity.RoleClaim{
				{Name: "groups", Value: "staff", Role: identity.RoleMember},
				{Name: "groups", Value: "owners", Role: identity.RoleAdmin},
			},
		}
	}

	tests := []struct {
		name    string
		change  func(r *identity.IssuerRegistration)
		wantErr string
	}{
		{
			name:   "a valid registration is accepted",
			change: func(*identity.IssuerRegistration) {},
		},
		{
			name:    "a plain HTTP issuer is rejected",
			change:  func(r *identity.IssuerRegistration) { r.Issuer = "http://idp.example.com" },
			wantErr: "must be an https URL",
		},
		{
			name:    "an issuer with a percent-escaped host is rejected",
			change:  func(r *identity.IssuerRegistration) { r.Issuer = "https://%41" },
			wantErr: "must be an https URL",
		},
		{
			name:    "an issuer with user info is rejected",
			change:  func(r *identity.IssuerRegistration) { r.Issuer = "https://user@idp.example.com" },
			wantErr: "must be an https URL",
		},
		{
			name:    "an empty audience is rejected",
			change:  func(r *identity.IssuerRegistration) { r.Audience = "" },
			wantErr: "audience is required",
		},
		{
			name:    "an invalid account ID is rejected",
			change:  func(r *identity.IssuerRegistration) { r.AccountID = "Acme-Co" },
			wantErr: "invalid account ID",
		},
		{
			name:    "a role claim without a name is rejected",
			change:  func(r *identity.IssuerRegistration) { r.RoleClaims[0].Name = "" },
			wantErr: "needs a name and a value",
		},
		{
			name:    "a role claim without a value is rejected",
			change:  func(r *identity.IssuerRegistration) { r.RoleClaims[0].Value = "" },
			wantErr: "needs a name and a value",
		},
		{
			name:    "a role claim granting global admin is rejected",
			change:  func(r *identity.IssuerRegistration) { r.RoleClaims[1].Role = identity.RoleGlobalAdmin },
			wantErr: "must grant exactly one of member or admin",
		},
		{
			name: "a role claim granting several roles is rejected",
			change: func(r *identity.IssuerRegistration) {
				r.RoleClaims[1].Role = identity.RoleMember | identity.RoleAdmin
			},
			wantErr: "must grant exactly one of member or admin",
		},
		{
			name:    "a role claim granting no role is rejected",
			change:  func(r *identity.IssuerRegistration) { r.RoleClaims[1].Role = 0 },
			wantErr: "must grant exactly one of member or admin",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			r := valid()
			tt.change(&r)

			err := identity.ValidateIssuerRegistration(r)
			if tt.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, tt.wantErr)
		})
	}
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
	return []identity.IssuerRegistration{
		{
			Issuer:           e.platform.URL,
			Audience:         testAudience,
			AccountID:        identity.PlatformAccountID,
			RequireRoleClaim: true,
			RoleClaims: []identity.RoleClaim{
				{Name: "groups", Value: "tmprl-platform-admins", Role: identity.RoleAdmin},
				{Name: "groups", Value: "tmprl-platform-users", Role: identity.RoleMember},
			},
		},
		{
			Issuer:     e.acme.URL,
			Audience:   testAudience,
			AccountID:  "acmeco",
			RoleClaims: []identity.RoleClaim{{Name: "groups", Value: "tmprl-owners", Role: identity.RoleAdmin}},
		},
		{Issuer: e.globex.URL, Audience: testAudience, AccountID: "globex"},
		// Each account of the shared issuer admits only its own domain.
		{
			Issuer: e.shared.URL, Audience: "aud-a", AccountID: "accta", RequireRoleClaim: true,
			RoleClaims: []identity.RoleClaim{{Name: "hd", Value: "a.example", Role: identity.RoleMember}},
		},
		{
			Issuer: e.shared.URL, Audience: "aud-b", AccountID: "acctb", RequireRoleClaim: true,
			RoleClaims: []identity.RoleClaim{{Name: "hd", Value: "b.example", Role: identity.RoleMember}},
		},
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

func TestIssuerStoreRequiresAnHTTPSKeySet(t *testing.T) {
	t.Parallel()

	signer := identitytest.NewIssuer(t) // its key signs; the iss is overridden
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		base := "https://" + r.Host
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"issuer":%q,"jwks_uri":%q,"id_token_signing_alg_values_supported":["ES256"]}`,
			base, "http://"+r.Host+"/keys")
	}))
	t.Cleanup(srv.Close)

	// A plain client, so only the store's own check can refuse the key set.
	pool := x509.NewCertPool()
	pool.AddCert(srv.Certificate())
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: pool}
	store, err := identity.NewIssuerStore(t.Context(),
		identitytest.NewStaticIssuerSource(identity.IssuerRegistration{
			Issuer: srv.URL, Audience: testAudience, AccountID: "acmeco",
		}),
		&http.Client{Transport: transport},
		testr.New(t))
	require.NoError(t, err)

	_, err = store.Verify(t.Context(), signer.Mint(t, map[string]any{"iss": srv.URL, "aud": testAudience, "sub": "u1"}))

	require.ErrorContains(t, err, "jwks_uri")
}

func TestIssuerStoreRunBoundsEachReload(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		source := &hangingSource{}
		store, err := identity.NewIssuerStore(t.Context(), source, nil, testr.New(t))
		require.NoError(t, err)

		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() {
			defer close(done)
			store.Run(ctx, time.Second)
		}()

		// Hung reloads end at their deadline, so Run keeps ticking.
		time.Sleep(2 * time.Minute)
		synctest.Wait()
		require.GreaterOrEqual(t, source.deadlinesHit(), 2)

		cancel()
		<-done
	})
}

func (s *hangingSource) IssuerRegistrations(ctx context.Context) ([]identity.IssuerRegistration, error) {
	s.mu.Lock()
	s.calls++
	first := s.calls == 1
	s.mu.Unlock()
	if first {
		return nil, nil
	}

	<-ctx.Done()
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		s.mu.Lock()
		s.deadlines++
		s.mu.Unlock()
	}
	return nil, ctx.Err()
}

func (s *hangingSource) deadlinesHit() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.deadlines
}

func TestValidateIssuerURL(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		issuer  string
		wantErr bool
	}{
		{name: "an https URL is accepted", issuer: "https://accounts.google.com"},
		{name: "an https URL with a path is accepted", issuer: "https://idp.example.com/tenant"},
		{name: "an empty issuer is rejected", issuer: "", wantErr: true},
		{name: "a plain HTTP issuer is rejected", issuer: "http://idp.example.com", wantErr: true},
		{name: "an issuer without a host is rejected", issuer: "https:///tenant", wantErr: true},
		{name: "an issuer with a percent-escaped host is rejected", issuer: "https://%41", wantErr: true},
		{name: "an issuer with user info is rejected", issuer: "https://user@idp.example.com", wantErr: true},
		{name: "an issuer with a query is rejected", issuer: "https://idp.example.com?a=b", wantErr: true},
		{name: "an issuer with a fragment is rejected", issuer: "https://idp.example.com#a", wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			err := identity.ValidateIssuerURL(tt.issuer)
			if !tt.wantErr {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, "must be an https URL")
		})
	}
}
