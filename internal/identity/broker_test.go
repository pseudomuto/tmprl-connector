package identity_test

import (
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/require"

	"github.com/pseudomuto/tmprl-connector/internal/identity"
	"github.com/pseudomuto/tmprl-connector/internal/identity/identitytest"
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
				RoleClaims: []identity.RoleClaim{{Name: "groups", Value: "tmprl-platform-admins", Role: identity.RoleAdmin}},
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
