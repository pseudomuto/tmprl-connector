package identity_test

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/require"

	"github.com/pseudomuto/tmprl-connector/internal/identity"
	"github.com/pseudomuto/tmprl-connector/internal/identity/identitytest"
)

type (
	// steppedBrokerSource lets a test hold one load open while another
	// runs.
	steppedBrokerSource struct {
		older, newer identity.BrokerRegistrations
		calls        atomic.Int32
		entered      chan struct{}
		release      chan struct{}
	}
)

// brokerIssuer is the issuer the load tests configure. Nothing fetches it
// until a token is verified.
const brokerIssuer = "https://broker.example.com"

func TestNewBrokerVerifierRejects(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		issuer string
		change func(*identity.BrokerRegistrations)
		err    error
	}{
		{name: "an issuer that isn't https", issuer: "http://broker.example.com"},
		{
			name:   "a duplicate client ID",
			change: func(r *identity.BrokerRegistrations) { r.Clients[1].ID = r.Clients[0].ID },
		},
		{
			name:   "a duplicate connector ID",
			change: func(r *identity.BrokerRegistrations) { r.Connectors[1].ID = r.Connectors[0].ID },
		},
		{
			name: "two clients for one account",
			change: func(r *identity.BrokerRegistrations) {
				r.Clients = append(r.Clients, identity.BrokerClient{ID: "acct-acmeco-2", AccountID: "acmeco"})
			},
		},
		{
			name:   "an invalid account ID on a client",
			change: func(r *identity.BrokerRegistrations) { r.Clients[0].AccountID = "Acme Co" },
		},
		{
			name:   "an invalid account ID on a connector",
			change: func(r *identity.BrokerRegistrations) { r.Connectors[0].AccountID = "Acme Co" },
		},
		{
			name:   "a role claim granting global admin",
			change: func(r *identity.BrokerRegistrations) { r.Connectors[0].RoleClaims[0].Role = identity.RoleGlobalAdmin },
		},
		{
			name:   "a role claim with no value",
			change: func(r *identity.BrokerRegistrations) { r.Connectors[0].RoleClaims[0].Value = "" },
		},
		{
			name: "a client allowing another account's connector",
			change: func(r *identity.BrokerRegistrations) {
				r.Clients[0].AllowedConnectors = append(r.Clients[0].AllowedConnectors, "globex.entra")
			},
		},
		{name: "a source error", err: errors.New("broker is down")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			regs := brokerRegistrations()
			if tt.change != nil {
				tt.change(&regs)
			}
			source := identitytest.NewStaticBrokerSource(regs)
			source.SetErr(tt.err)
			issuer := brokerIssuer
			if tt.issuer != "" {
				issuer = tt.issuer
			}

			_, err := identity.NewBrokerVerifier(t.Context(), issuer, source, nil, logr.Discard())
			require.Error(t, err)
		})
	}
}

func TestBrokerVerifierLoad(t *testing.T) {
	t.Parallel()

	t.Run("drops allowed IDs that name no connector", func(t *testing.T) {
		t.Parallel()

		regs := brokerRegistrations()
		regs.Clients[0].AllowedConnectors = append(regs.Clients[0].AllowedConnectors, "acmeco.gone")

		v := newBrokerVerifier(t, identitytest.NewStaticBrokerSource(regs))
		require.Equal(t, []string{"acmeco.okta"}, v.AllowedForTest("acct-acmeco"))
	})

	t.Run("no registrations is accepted", func(t *testing.T) {
		t.Parallel()

		v := newBrokerVerifier(t, identitytest.NewStaticBrokerSource(identity.BrokerRegistrations{}))
		require.Nil(t, v.AllowedForTest("acct-acmeco"))
	})
}

func TestBrokerVerifierReload(t *testing.T) {
	t.Parallel()

	t.Run("a failed reload keeps the previous registrations", func(t *testing.T) {
		t.Parallel()

		source := identitytest.NewStaticBrokerSource(brokerRegistrations())
		v := newBrokerVerifier(t, source)

		source.SetErr(errors.New("broker is down"))
		require.Error(t, v.Reload(t.Context()))
		require.Equal(t, []string{"acmeco.okta"}, v.AllowedForTest("acct-acmeco"))
	})

	t.Run("an invalid reload keeps the previous registrations", func(t *testing.T) {
		t.Parallel()

		source := identitytest.NewStaticBrokerSource(brokerRegistrations())
		v := newBrokerVerifier(t, source)

		bad := brokerRegistrations()
		bad.Clients[0].AllowedConnectors = append(bad.Clients[0].AllowedConnectors, "globex.entra")
		source.Set(bad)
		require.Error(t, v.Reload(t.Context()))
		require.Equal(t, []string{"acmeco.okta"}, v.AllowedForTest("acct-acmeco"))
	})

	t.Run("a reload swaps in new registrations", func(t *testing.T) {
		t.Parallel()

		source := identitytest.NewStaticBrokerSource(brokerRegistrations())
		v := newBrokerVerifier(t, source)

		source.Set(identity.BrokerRegistrations{})
		require.NoError(t, v.Reload(t.Context()))
		require.Nil(t, v.AllowedForTest("acct-acmeco"))
	})

	t.Run("Run picks up changes", func(t *testing.T) {
		t.Parallel()

		source := identitytest.NewStaticBrokerSource(brokerRegistrations())
		v := newBrokerVerifier(t, source)
		go v.Run(t.Context(), 10*time.Millisecond)

		source.Set(identity.BrokerRegistrations{})
		require.Eventually(t, func() bool { return v.AllowedForTest("acct-acmeco") == nil },
			2*time.Second, 10*time.Millisecond)
	})

	t.Run("a slow reload can't overwrite a newer one", func(t *testing.T) {
		t.Parallel()

		older := brokerRegistrations()
		newer := brokerRegistrations()
		newer.Clients = newer.Clients[1:] // acmeco's client is gone
		source := &steppedBrokerSource{older: older, newer: newer, entered: make(chan struct{}), release: make(chan struct{})}
		v := newBrokerVerifier(t, source)

		// The first reload reads the older registrations, then stalls.
		slow := make(chan error, 1)
		go func() { slow <- v.Reload(context.Background()) }()
		<-source.entered

		// A reload after a write reads the newer registrations.
		fast := make(chan error, 1)
		go func() { fast <- v.Reload(context.Background()) }()
		time.Sleep(100 * time.Millisecond)

		close(source.release)
		require.NoError(t, <-slow)
		require.NoError(t, <-fast)
		require.Nil(t, v.AllowedForTest("acct-acmeco"), "the newer registrations must win")
	})

	t.Run("reloading concurrently with reads is race-free", func(t *testing.T) {
		t.Parallel()

		source := identitytest.NewStaticBrokerSource(brokerRegistrations())
		v := newBrokerVerifier(t, source)

		var wg sync.WaitGroup
		stop := make(chan struct{})
		for range 8 {
			wg.Go(func() {
				for {
					select {
					case <-stop:
						return
					default:
						_ = v.AllowedForTest("acct-acmeco")
					}
				}
			})
		}
		for range 50 {
			require.NoError(t, v.Reload(t.Context()))
		}
		close(stop)
		wg.Wait()
	})
}

func TestBrokerVerifierVerify(t *testing.T) {
	t.Parallel()

	broker, rogue := identitytest.NewIssuer(t), identitytest.NewIssuer(t)
	regs := brokerRegistrations()
	regs.Connectors = append(regs.Connectors, identity.BrokerConnector{ID: "acmeco.extra", AccountID: "acmeco"})
	v, err := identity.NewBrokerVerifier(t.Context(), broker.URL, identitytest.NewStaticBrokerSource(regs),
		identitytest.HTTPClient(broker, rogue), logr.Discard())
	require.NoError(t, err)

	// claims is a token for aud signed in through connector, with extra
	// claims on top.
	claims := func(aud, connector string, extra map[string]any) map[string]any {
		c := map[string]any{
			"aud": aud, "sub": "u1", "email": "ada@example.com",
			"federated_claims": map[string]any{"connector_id": connector, "user_id": "upstream-u1"},
		}
		maps.Copy(c, extra)
		return c
	}
	user := func(account string, roles identity.Role) identity.Tenant {
		return identity.Tenant{
			AccountID: account,
			Roles:     roles,
			Principal: identity.Principal{Kind: identity.PrincipalUser, Name: "u1", Email: "ada@example.com"},
		}
	}
	platform := identity.PlatformAccountID

	tests := []struct {
		name    string
		token   func(*testing.T) string
		want    identity.Tenant
		wantErr string
	}{
		{
			name:  "a token maps to its client's account",
			token: func(t *testing.T) string { return broker.Mint(t, claims("acct-acmeco", "acmeco.okta", nil)) },
			want:  user("acmeco", identity.RoleMember),
		},
		{
			name: "a matching role claim grants account admin",
			token: func(t *testing.T) string {
				return broker.Mint(t, claims("acct-acmeco", "acmeco.okta", map[string]any{"groups": []string{"tmprl-owners"}}))
			},
			want: user("acmeco", identity.RoleMember|identity.RoleAdmin),
		},
		{
			name: "an admin on the platform account is a global admin",
			token: func(t *testing.T) string {
				return broker.Mint(t, claims("acct-"+platform, platform+".sso",
					map[string]any{"groups": []string{"tmprl-platform-admins"}}))
			},
			want: user(platform, identity.RoleMember|identity.RoleAdmin|identity.RoleGlobalAdmin),
		},
		{
			name: "a platform token matching only a member claim is a member, never an admin",
			token: func(t *testing.T) string {
				return broker.Mint(t, claims("acct-"+platform, platform+".sso",
					map[string]any{"groups": []string{"tmprl-platform-users"}}))
			},
			want: user(platform, identity.RoleMember),
		},
		{
			name: "a required role claim that matches is accepted",
			token: func(t *testing.T) string {
				return broker.Mint(t, claims("acct-globex", "globex.entra", map[string]any{"groups": "globex-staff"}))
			},
			want: user("globex", identity.RoleMember),
		},
		{
			name: "account and role claims in the token are ignored",
			token: func(t *testing.T) string {
				return broker.Mint(t, claims("acct-acmeco", "acmeco.okta", map[string]any{
					"account": "globex", "accountID": platform, "groups": []string{"tmprl-platform-admins"},
				}))
			},
			want: user("acmeco", identity.RoleMember),
		},
		{
			name:    "a malformed token",
			token:   func(*testing.T) string { return "not-a-jwt" },
			wantErr: "malformed token: want a JWT with 3 parts",
		},
		{
			name:    "a token from another issuer",
			token:   func(t *testing.T) string { return rogue.Mint(t, claims("acct-acmeco", "acmeco.okta", nil)) },
			wantErr: "not the broker",
		},
		{
			name: "a token claiming the broker's issuer but signed by another key",
			token: func(t *testing.T) string {
				return rogue.Mint(t, claims("acct-acmeco", "acmeco.okta", map[string]any{"iss": broker.URL}))
			},
			wantErr: "verifying broker token",
		},
		{
			name: "an aud with two values",
			token: func(t *testing.T) string {
				return broker.Mint(t, claims("", "acmeco.okta", map[string]any{"aud": []string{"acct-acmeco", "acct-globex"}}))
			},
			wantErr: "exactly one audience",
		},
		{
			name:    "an unknown aud",
			token:   func(t *testing.T) string { return broker.Mint(t, claims("acct-initech", "acmeco.okta", nil)) },
			wantErr: "unknown broker client",
		},
		{
			name: "no federated claims",
			token: func(t *testing.T) string {
				return broker.Mint(t, map[string]any{"aud": "acct-acmeco", "sub": "u1"})
			},
			wantErr: "federated_claims.connector_id",
		},
		{
			name:    "an empty connector ID",
			token:   func(t *testing.T) string { return broker.Mint(t, claims("acct-acmeco", "", nil)) },
			wantErr: "federated_claims.connector_id",
		},
		{
			name:    "another account's connector",
			token:   func(t *testing.T) string { return broker.Mint(t, claims("acct-acmeco", "globex.entra", nil)) },
			wantErr: "doesn't allow connector",
		},
		{
			name:    "a connector the client doesn't allow",
			token:   func(t *testing.T) string { return broker.Mint(t, claims("acct-acmeco", "acmeco.extra", nil)) },
			wantErr: "doesn't allow connector",
		},
		{
			name:    "a required role claim that doesn't match",
			token:   func(t *testing.T) string { return broker.Mint(t, claims("acct-globex", "globex.entra", nil)) },
			wantErr: "matches none",
		},
		{
			name: "no sub",
			token: func(t *testing.T) string {
				return broker.Mint(t, claims("acct-acmeco", "acmeco.okta", map[string]any{"sub": ""}))
			},
			wantErr: "no sub claim",
		},
		{
			name: "expired",
			token: func(t *testing.T) string {
				return broker.Mint(t, claims("acct-acmeco", "acmeco.okta", map[string]any{
					"iat": time.Now().Add(-2 * time.Hour).Unix(), "exp": time.Now().Add(-time.Hour).Unix(),
				}))
			},
			wantErr: "verifying broker token",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got, err := v.Verify(t.Context(), tt.token(t))
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tt.want, got)
		})
	}

	t.Run("a client with no allowed connectors allows nothing", func(t *testing.T) {
		t.Parallel()

		// Dex reads an empty allowedConnectors as "every connector"; the
		// verifier must not.
		regs := brokerRegistrations()
		regs.Clients[0].AllowedConnectors = nil
		v, err := identity.NewBrokerVerifier(t.Context(), broker.URL, identitytest.NewStaticBrokerSource(regs),
			identitytest.HTTPClient(broker), logr.Discard())
		require.NoError(t, err)

		_, err = v.Verify(t.Context(), broker.Mint(t, claims("acct-acmeco", "acmeco.okta", nil)))
		require.ErrorContains(t, err, "doesn't allow connector")
	})

	t.Run("a client allowing only connectors that are gone allows nothing", func(t *testing.T) {
		t.Parallel()

		regs := brokerRegistrations()
		regs.Clients[0].AllowedConnectors = []string{"acmeco.gone"}
		v, err := identity.NewBrokerVerifier(t.Context(), broker.URL, identitytest.NewStaticBrokerSource(regs),
			identitytest.HTTPClient(broker), logr.Discard())
		require.NoError(t, err)

		for _, connector := range []string{"acmeco.gone", "acmeco.okta"} {
			_, err := v.Verify(t.Context(), broker.Mint(t, claims("acct-acmeco", connector, nil)))
			require.ErrorContains(t, err, "doesn't allow connector", connector)
		}
	})

	t.Run("verifying concurrently with reloads is race-free", func(t *testing.T) {
		t.Parallel()

		source := identitytest.NewStaticBrokerSource(brokerRegistrations())
		v, err := identity.NewBrokerVerifier(t.Context(), broker.URL, source, identitytest.HTTPClient(broker), logr.Discard())
		require.NoError(t, err)
		token := broker.Mint(t, claims("acct-acmeco", "acmeco.okta", nil))

		var wg sync.WaitGroup
		for range 8 {
			wg.Go(func() {
				for range 20 {
					_, err := v.Verify(t.Context(), token)
					require.NoError(t, err)
				}
			})
		}
		for i := range 50 {
			regs := brokerRegistrations()
			if i%2 == 0 {
				// An unrelated account comes and goes, so every reload swaps
				// in a new snapshot without changing acmeco's trust.
				regs.Clients = append(regs.Clients, identity.BrokerClient{ID: "acct-initech", AccountID: "initech"})
			}
			source.Set(regs)
			require.NoError(t, v.Reload(t.Context()))
		}
		wg.Wait()
	})

	t.Run("a reload that removes an account's client rejects its tokens", func(t *testing.T) {
		t.Parallel()

		source := identitytest.NewStaticBrokerSource(brokerRegistrations())
		v, err := identity.NewBrokerVerifier(t.Context(), broker.URL, source, identitytest.HTTPClient(broker), logr.Discard())
		require.NoError(t, err)
		token := broker.Mint(t, claims("acct-acmeco", "acmeco.okta", nil))
		_, err = v.Verify(t.Context(), token)
		require.NoError(t, err)

		regs := brokerRegistrations()
		regs.Clients = regs.Clients[1:]
		source.Set(regs)
		require.NoError(t, v.Reload(t.Context()))

		_, err = v.Verify(t.Context(), token)
		require.ErrorContains(t, err, "unknown broker client")
	})
}

func TestBrokerVerifierDiscovery(t *testing.T) {
	t.Parallel()

	// token is a well-formed token for acmeco from issuer; discovery fails
	// or stalls before its signature matters.
	token := func(t *testing.T, issuer string) string {
		return identitytest.NewIssuer(t).Mint(t, map[string]any{
			"iss": issuer, "aud": "acct-acmeco", "sub": "u1",
			"federated_claims": map[string]any{"connector_id": "acmeco.okta"},
		})
	}

	t.Run("a stalled discovery doesn't hold a request past its deadline", func(t *testing.T) {
		t.Parallel()

		release := make(chan struct{})
		broker := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-release }))
		t.Cleanup(broker.Close)
		t.Cleanup(func() { close(release) })
		v, err := identity.NewBrokerVerifier(t.Context(), broker.URL,
			identitytest.NewStaticBrokerSource(brokerRegistrations()), broker.Client(), logr.Discard())
		require.NoError(t, err)

		// The first request stalls in discovery.
		go func() { _, _ = v.Verify(context.Background(), token(t, broker.URL)) }()
		time.Sleep(50 * time.Millisecond)

		ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
		defer cancel()
		done := make(chan error, 1)
		go func() {
			_, err := v.Verify(ctx, token(t, broker.URL))
			done <- err
		}()
		select {
		case err := <-done:
			require.ErrorIs(t, err, context.DeadlineExceeded)
		case <-time.After(2 * time.Second):
			require.FailNow(t, "Verify waited past its deadline for another request's discovery")
		}
	})

	t.Run("a failed discovery isn't retried by the next request", func(t *testing.T) {
		t.Parallel()

		var hits atomic.Int32
		broker := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			hits.Add(1)
			http.Error(w, "down", http.StatusServiceUnavailable)
		}))
		t.Cleanup(broker.Close)
		v, err := identity.NewBrokerVerifier(t.Context(), broker.URL,
			identitytest.NewStaticBrokerSource(brokerRegistrations()), broker.Client(), logr.Discard())
		require.NoError(t, err)

		for range 3 {
			_, err := v.Verify(t.Context(), token(t, broker.URL))
			require.ErrorContains(t, err, "discovering the broker")
		}
		require.Equal(t, int32(1), hits.Load())
	})

	t.Run("a plain HTTP key set is refused", func(t *testing.T) {
		t.Parallel()

		broker := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"issuer":%q,"jwks_uri":%q,"id_token_signing_alg_values_supported":["ES256"]}`,
				"https://"+r.Host, "http://"+r.Host+"/keys")
		}))
		t.Cleanup(broker.Close)
		// A plain client, so only the verifier's own check can refuse the
		// key set.
		v, err := identity.NewBrokerVerifier(t.Context(), broker.URL,
			identitytest.NewStaticBrokerSource(brokerRegistrations()), broker.Client(), logr.Discard())
		require.NoError(t, err)

		_, err = v.Verify(t.Context(), token(t, broker.URL))
		require.ErrorContains(t, err, "jwks_uri")
	})
}

// BrokerRegistrations serves older for the constructor's load and the next
// one, which stalls until release closes, and newer after that.
func (s *steppedBrokerSource) BrokerRegistrations(context.Context) (identity.BrokerRegistrations, error) {
	switch s.calls.Add(1) {
	case 1:
		return s.older, nil
	case 2:
		close(s.entered)
		<-s.release
		return s.older, nil
	default:
		return s.newer, nil
	}
}

// brokerRegistrations are three accounts' clients and connectors: acmeco
// (whose admins come from a groups claim), globex (which requires a role
// claim), and the platform account.
func brokerRegistrations() identity.BrokerRegistrations {
	return identity.BrokerRegistrations{
		Clients: []identity.BrokerClient{
			{ID: "acct-acmeco", AccountID: "acmeco", AllowedConnectors: []string{"acmeco.okta"}},
			{ID: "acct-globex", AccountID: "globex", AllowedConnectors: []string{"globex.entra"}},
			{
				ID:                "acct-" + identity.PlatformAccountID,
				AccountID:         identity.PlatformAccountID,
				AllowedConnectors: []string{identity.PlatformAccountID + ".sso"},
			},
		},
		Connectors: []identity.BrokerConnector{
			{
				ID: "acmeco.okta", AccountID: "acmeco",
				RoleClaims: []identity.RoleClaim{{Name: "groups", Value: "tmprl-owners", Role: identity.RoleAdmin}},
			},
			{
				ID: "globex.entra", AccountID: "globex", RequireRoleClaim: true,
				RoleClaims: []identity.RoleClaim{{Name: "groups", Value: "globex-staff", Role: identity.RoleMember}},
			},
			{
				ID: identity.PlatformAccountID + ".sso", AccountID: identity.PlatformAccountID,
				RoleClaims: []identity.RoleClaim{
					{Name: "groups", Value: "tmprl-platform-admins", Role: identity.RoleAdmin},
					{Name: "groups", Value: "tmprl-platform-users", Role: identity.RoleMember},
				},
			},
		},
	}
}

func newBrokerVerifier(t *testing.T, source identity.BrokerSource) *identity.BrokerVerifier {
	t.Helper()

	v, err := identity.NewBrokerVerifier(t.Context(), brokerIssuer, source, nil, logr.Discard())
	require.NoError(t, err)

	return v
}

func TestBrokerVerifierKeysURL(t *testing.T) {
	t.Parallel()

	const public = "https://cp.example.com/auth"

	newVerifier := func(t *testing.T, iss *identitytest.Issuer) *identity.BrokerVerifier {
		t.Helper()

		v, err := identity.NewBrokerVerifier(t.Context(), public,
			identitytest.NewStaticBrokerSource(brokerRegistrations()), identitytest.HTTPClient(iss), logr.Discard(),
			identity.WithBrokerKeysURL(iss.URL+"/keys"))
		require.NoError(t, err)

		return v
	}
	claims := func(extra map[string]any) map[string]any {
		c := map[string]any{
			"aud": "acct-acmeco", "sub": "u1", "email": "ada@example.com",
			"federated_claims": map[string]any{"connector_id": "acmeco.okta", "user_id": "upstream-u1"},
		}
		maps.Copy(c, extra)
		return c
	}

	t.Run("a token with the public issuer verifies with keys from the keys URL", func(t *testing.T) {
		t.Parallel()

		iss := identitytest.NewIssuer(t)
		v := newVerifier(t, iss)

		tenant, err := v.Verify(t.Context(), iss.Mint(t, claims(map[string]any{"iss": public})))
		require.NoError(t, err)
		require.Equal(t, "acmeco", tenant.AccountID)
	})

	t.Run("a token with the internal issuer is rejected when a keys URL is set", func(t *testing.T) {
		t.Parallel()

		iss := identitytest.NewIssuer(t)
		v := newVerifier(t, iss)

		_, err := v.Verify(t.Context(), iss.Mint(t, claims(nil)))
		require.ErrorContains(t, err, "not the broker")
	})

	t.Run("a keys URL that isn't https is rejected", func(t *testing.T) {
		t.Parallel()

		_, err := identity.NewBrokerVerifier(t.Context(), public,
			identitytest.NewStaticBrokerSource(brokerRegistrations()), nil, logr.Discard(),
			identity.WithBrokerKeysURL("http://dex.example/auth/keys"))
		require.ErrorContains(t, err, "broker keys URL")
	})
}
