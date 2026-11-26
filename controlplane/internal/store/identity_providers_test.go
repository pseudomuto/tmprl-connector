package store_test

import (
	"fmt"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/pseudomuto/tmprl-connector/controlplane/internal/store"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/store/storetest"
	"github.com/pseudomuto/tmprl-connector/internal/identity"
)

func providerSpec(issuer, audience string) store.IdentityProviderSpec {
	return store.IdentityProviderSpec{
		Issuer:           issuer,
		Audience:         audience,
		RequireRoleClaim: true,
		RoleClaims: []identity.RoleClaim{
			{Name: "groups", Value: "staff", Role: identity.RoleMember},
			{Name: "groups", Value: "owners", Role: identity.RoleAdmin},
		},
	}
}

func TestCreateIdentityProvider(t *testing.T) {
	t.Parallel()

	s := storetest.NewStore(t)
	acct, err := s.CreateAccount(t.Context(), "Acme")
	require.NoError(t, err)

	spec := providerSpec("https://idp.acme.example.com", "tmprl")
	p, err := s.CreateIdentityProvider(t.Context(), acct.ID, spec)
	require.NoError(t, err)
	require.NotEmpty(t, p.ID)
	require.Equal(t, acct.ID, p.AccountID)
	require.Equal(t, spec, p.IdentityProviderSpec)
	require.False(t, p.CreatedAt.IsZero())
	require.Equal(t, p.CreatedAt, p.UpdatedAt)

	got, err := s.GetIdentityProvider(t.Context(), acct.ID, p.ID)
	require.NoError(t, err)
	require.Equal(t, p, got)

	other, err := s.CreateIdentityProvider(t.Context(), acct.ID, providerSpec("https://idp.acme.example.com", "other"))
	require.NoError(t, err, "a different audience is a different provider")
	require.NotEqual(t, p.ID, other.ID)
}

func TestCreateIdentityProviderRejects(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		target  func(t *testing.T, s *store.Store, other *store.Account) string
		spec    store.IdentityProviderSpec
		wantErr error
	}{
		{
			name:    "the same issuer and audience in another account",
			spec:    providerSpec("https://idp.example.com", "tmprl"),
			wantErr: store.ErrProviderTaken,
		},
		{
			name: "an unknown account",
			target: func(*testing.T, *store.Store, *store.Account) string {
				return "nosuchacct"
			},
			spec:    providerSpec("https://idp2.example.com", "tmprl"),
			wantErr: store.ErrNotFound,
		},
		{
			name: "a deleted account",
			target: func(t *testing.T, s *store.Store, other *store.Account) string {
				_, err := s.DeleteAccount(t.Context(), other.ID)
				require.NoError(t, err)
				return other.ID
			},
			spec:    providerSpec("https://idp2.example.com", "tmprl"),
			wantErr: store.ErrAccountDeleted,
		},
		{
			name: "the same issuer with a different audience in another account succeeds",
			spec: providerSpec("https://idp.example.com", "different"),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			s := storetest.NewStore(t)
			owner, err := s.CreateAccount(t.Context(), "Owner")
			require.NoError(t, err)
			other, err := s.CreateAccount(t.Context(), "Other")
			require.NoError(t, err)
			_, err = s.CreateIdentityProvider(t.Context(), owner.ID, providerSpec("https://idp.example.com", "tmprl"))
			require.NoError(t, err)

			target := other.ID
			if tt.target != nil {
				target = tt.target(t, s, other)
			}

			_, err = s.CreateIdentityProvider(t.Context(), target, tt.spec)
			if tt.wantErr == nil {
				require.NoError(t, err)
				return
			}
			require.ErrorIs(t, err, tt.wantErr)
		})
	}
}

func TestGetIdentityProviderIsScopedToTheAccount(t *testing.T) {
	t.Parallel()

	s := storetest.NewStore(t)
	a, err := s.CreateAccount(t.Context(), "A")
	require.NoError(t, err)
	b, err := s.CreateAccount(t.Context(), "B")
	require.NoError(t, err)
	p, err := s.CreateIdentityProvider(t.Context(), a.ID, providerSpec("https://idp.example.com", "tmprl"))
	require.NoError(t, err)

	_, err = s.GetIdentityProvider(t.Context(), b.ID, p.ID)
	require.ErrorIs(t, err, store.ErrNotFound)

	_, err = s.GetIdentityProvider(t.Context(), a.ID, p.ID+1)
	require.ErrorIs(t, err, store.ErrNotFound)
}

func TestListIdentityProviders(t *testing.T) {
	t.Parallel()

	s := storetest.NewStore(t)
	a, err := s.CreateAccount(t.Context(), "A")
	require.NoError(t, err)
	b, err := s.CreateAccount(t.Context(), "B")
	require.NoError(t, err)
	empty, err := s.CreateAccount(t.Context(), "Empty")
	require.NoError(t, err)

	first, err := s.CreateIdentityProvider(t.Context(), a.ID, providerSpec("https://one.example.com", "tmprl"))
	require.NoError(t, err)
	second, err := s.CreateIdentityProvider(t.Context(), a.ID, providerSpec("https://two.example.com", "tmprl"))
	require.NoError(t, err)
	_, err = s.CreateIdentityProvider(t.Context(), b.ID, providerSpec("https://three.example.com", "tmprl"))
	require.NoError(t, err)

	got, err := s.ListIdentityProviders(t.Context(), a.ID)
	require.NoError(t, err)
	require.Equal(t, []*store.IdentityProvider{first, second}, got)

	got, err = s.ListIdentityProviders(t.Context(), empty.ID)
	require.NoError(t, err)
	require.Empty(t, got)
}

func TestUpdateIdentityProvider(t *testing.T) {
	t.Parallel()

	s := storetest.NewStore(t)
	acct, err := s.CreateAccount(t.Context(), "Acme")
	require.NoError(t, err)
	other, err := s.CreateAccount(t.Context(), "Other")
	require.NoError(t, err)
	p, err := s.CreateIdentityProvider(t.Context(), acct.ID, providerSpec("https://idp.example.com", "tmprl"))
	require.NoError(t, err)
	taken, err := s.CreateIdentityProvider(t.Context(), other.ID, providerSpec("https://taken.example.com", "tmprl"))
	require.NoError(t, err)

	t.Run("replaces every spec field", func(t *testing.T) {
		spec := store.IdentityProviderSpec{
			Issuer:     "https://new.example.com",
			Audience:   "new-aud",
			RoleClaims: []identity.RoleClaim{{Name: "roles", Value: "root", Role: identity.RoleAdmin}},
		}
		got, err := s.UpdateIdentityProvider(t.Context(), acct.ID, p.ID, spec)
		require.NoError(t, err)
		require.Equal(t, p.ID, got.ID)
		require.Equal(t, acct.ID, got.AccountID)
		require.Equal(t, spec, got.IdentityProviderSpec)
		require.Equal(t, p.CreatedAt, got.CreatedAt)
		require.True(t, got.UpdatedAt.After(p.UpdatedAt))
	})

	t.Run("another account's issuer and audience is taken", func(t *testing.T) {
		_, err := s.UpdateIdentityProvider(t.Context(), acct.ID, p.ID, taken.IdentityProviderSpec)
		require.ErrorIs(t, err, store.ErrProviderTaken)
	})

	t.Run("another account's provider isn't found", func(t *testing.T) {
		_, err := s.UpdateIdentityProvider(t.Context(), other.ID, p.ID, providerSpec("https://x.example.com", "a"))
		require.ErrorIs(t, err, store.ErrNotFound)
	})

	t.Run("a deleted account's provider can't change", func(t *testing.T) {
		gone, err := s.CreateAccount(t.Context(), "Gone")
		require.NoError(t, err)
		gp, err := s.CreateIdentityProvider(t.Context(), gone.ID, providerSpec("https://gone.example.com", "tmprl"))
		require.NoError(t, err)
		_, err = s.DeleteAccount(t.Context(), gone.ID)
		require.NoError(t, err)

		_, err = s.UpdateIdentityProvider(t.Context(), gone.ID, gp.ID, providerSpec("https://gone2.example.com", "tmprl"))
		require.ErrorIs(t, err, store.ErrAccountDeleted)
	})
}

func TestDeleteIdentityProvider(t *testing.T) {
	t.Parallel()

	s := storetest.NewStore(t)
	acct, err := s.CreateAccount(t.Context(), "Acme")
	require.NoError(t, err)
	p, err := s.CreateIdentityProvider(t.Context(), acct.ID, providerSpec("https://idp.example.com", "tmprl"))
	require.NoError(t, err)

	deleted, err := s.DeleteIdentityProvider(t.Context(), acct.ID, p.ID)
	require.NoError(t, err)
	require.Equal(t, p, deleted)

	_, err = s.DeleteIdentityProvider(t.Context(), acct.ID, p.ID)
	require.ErrorIs(t, err, store.ErrNotFound)

	t.Run("works on a deleted account's provider", func(t *testing.T) {
		gone, err := s.CreateAccount(t.Context(), "Gone")
		require.NoError(t, err)
		gp, err := s.CreateIdentityProvider(t.Context(), gone.ID, providerSpec("https://gone.example.com", "tmprl"))
		require.NoError(t, err)
		_, err = s.DeleteAccount(t.Context(), gone.ID)
		require.NoError(t, err)

		_, err = s.DeleteIdentityProvider(t.Context(), gone.ID, gp.ID)
		require.NoError(t, err)
	})
}

func TestIdentityProviderRoleClaimsRejectOtherRoles(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		role identity.Role
	}{
		{name: "the global admin role", role: identity.RoleGlobalAdmin},
		{name: "a role combining member and admin", role: identity.RoleMember | identity.RoleAdmin},
		{name: "the zero role", role: 0},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			s := storetest.NewStore(t)
			acct, err := s.CreateAccount(t.Context(), "Acme")
			require.NoError(t, err)

			bad := providerSpec("https://bad.example.com", "tmprl")
			bad.RoleClaims = []identity.RoleClaim{{Name: "groups", Value: "x", Role: tt.role}}

			_, err = s.CreateIdentityProvider(t.Context(), acct.ID, bad)
			require.ErrorIs(t, err, store.ErrInvalidProvider, "create must reject the role")

			listed, err := s.ListIdentityProviders(t.Context(), acct.ID)
			require.NoError(t, err)
			require.Empty(t, listed, "a rejected create must not leave a row")

			existing, err := s.CreateIdentityProvider(t.Context(), acct.ID, providerSpec("https://ok.example.com", "tmprl"))
			require.NoError(t, err)

			_, err = s.UpdateIdentityProvider(t.Context(), acct.ID, existing.ID, bad)
			require.ErrorIs(t, err, store.ErrInvalidProvider, "update must reject the role")

			got, err := s.GetIdentityProvider(t.Context(), acct.ID, existing.ID)
			require.NoError(t, err)
			require.Equal(t, existing, got, "a rejected update must leave the provider unchanged")
		})
	}
}

// The issuer store loads every provider or none, so a row it can't load
// would stop every account's providers from reloading. Writes must reject
// anything the load would.
func TestIdentityProviderWritesRejectWhatTheIssuerStoreCantLoad(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		change func(spec *store.IdentityProviderSpec)
	}{
		{
			name:   "a percent-escaped host",
			change: func(spec *store.IdentityProviderSpec) { spec.Issuer = "https://%41" },
		},
		{
			name:   "an issuer with user info",
			change: func(spec *store.IdentityProviderSpec) { spec.Issuer = "https://user@idp.example.com" },
		},
		{
			name:   "a plain HTTP issuer",
			change: func(spec *store.IdentityProviderSpec) { spec.Issuer = "http://idp.example.com" },
		},
		{
			name:   "an empty audience",
			change: func(spec *store.IdentityProviderSpec) { spec.Audience = "" },
		},
		{
			name: "a role claim granting global admin",
			change: func(spec *store.IdentityProviderSpec) {
				spec.RoleClaims = []identity.RoleClaim{{Name: "groups", Value: "ops", Role: identity.RoleGlobalAdmin}}
			},
		},
	}

	for _, tt := range tests {
		bad := providerSpec("https://bad.example.com", "tmprl")
		tt.change(&bad)

		t.Run("create rejects "+tt.name, func(t *testing.T) {
			t.Parallel()

			s := storetest.NewStore(t)
			acct, err := s.CreateAccount(t.Context(), "Acme")
			require.NoError(t, err)

			_, err = s.CreateIdentityProvider(t.Context(), acct.ID, bad)
			require.ErrorIs(t, err, store.ErrInvalidProvider)

			listed, err := s.ListIdentityProviders(t.Context(), acct.ID)
			require.NoError(t, err)
			require.Empty(t, listed, "a rejected create must not leave a row")
		})

		t.Run("update rejects "+tt.name, func(t *testing.T) {
			t.Parallel()

			s := storetest.NewStore(t)
			acct, err := s.CreateAccount(t.Context(), "Acme")
			require.NoError(t, err)
			existing, err := s.CreateIdentityProvider(t.Context(), acct.ID, providerSpec("https://ok.example.com", "tmprl"))
			require.NoError(t, err)

			_, err = s.UpdateIdentityProvider(t.Context(), acct.ID, existing.ID, bad)
			require.ErrorIs(t, err, store.ErrInvalidProvider)

			got, err := s.GetIdentityProvider(t.Context(), acct.ID, existing.ID)
			require.NoError(t, err)
			require.Equal(t, existing, got, "a rejected update must leave the provider unchanged")
		})

		t.Run("bootstrap rejects "+tt.name, func(t *testing.T) {
			t.Parallel()

			s := storetest.NewStore(t)

			_, err := s.Bootstrap(t.Context(), bad)
			require.ErrorIs(t, err, store.ErrInvalidProvider)

			listed, err := s.ListIdentityProviders(t.Context(), identity.PlatformAccountID)
			require.NoError(t, err)
			require.Empty(t, listed, "a rejected bootstrap must not leave a row")
			require.ErrorIs(t, s.CheckBootstrapped(t.Context()), store.ErrNotBootstrapped)
		})
	}
}

func TestExclusiveIssuer(t *testing.T) {
	t.Parallel()

	const issuer = "https://idp.example.com"

	tests := []struct {
		name string
		// write writes a provider for issuer and returns the error. owner
		// already has one for issuer; target has none.
		write   func(t *testing.T, s *store.Store, owner, target *store.Account) error
		setup   func(t *testing.T, s *store.Store, owner *store.Account)
		wantErr error
	}{
		{
			name: "creating with another active account's issuer is refused",
			write: func(t *testing.T, s *store.Store, _, target *store.Account) error {
				_, err := s.CreateIdentityProvider(t.Context(), target.ID, providerSpec(issuer, "mine"), store.ExclusiveIssuer())
				return err
			},
			wantErr: store.ErrIssuerInUse,
		},
		{
			name: "creating with a deleted account's issuer is refused",
			setup: func(t *testing.T, s *store.Store, owner *store.Account) {
				_, err := s.DeleteAccount(t.Context(), owner.ID)
				require.NoError(t, err)
			},
			write: func(t *testing.T, s *store.Store, _, target *store.Account) error {
				_, err := s.CreateIdentityProvider(t.Context(), target.ID, providerSpec(issuer, "mine"), store.ExclusiveIssuer())
				return err
			},
			wantErr: store.ErrIssuerInUse,
		},
		{
			name: "updating to another account's issuer is refused",
			write: func(t *testing.T, s *store.Store, _, target *store.Account) error {
				p, err := s.CreateIdentityProvider(t.Context(), target.ID,
					providerSpec("https://mine.example.com", "mine"), store.ExclusiveIssuer())
				require.NoError(t, err)

				_, err = s.UpdateIdentityProvider(t.Context(), target.ID, p.ID, providerSpec(issuer, "mine"), store.ExclusiveIssuer())
				return err
			},
			wantErr: store.ErrIssuerInUse,
		},
		{
			name: "the same account can register its issuer for a second audience",
			write: func(t *testing.T, s *store.Store, owner, _ *store.Account) error {
				_, err := s.CreateIdentityProvider(t.Context(), owner.ID, providerSpec(issuer, "second"), store.ExclusiveIssuer())
				return err
			},
		},
		{
			name: "the same account can update its own provider in place",
			write: func(t *testing.T, s *store.Store, owner, _ *store.Account) error {
				ps, err := s.ListIdentityProviders(t.Context(), owner.ID)
				require.NoError(t, err)

				spec := providerSpec(issuer, "tmprl")
				spec.RequireRoleClaim = false
				_, err = s.UpdateIdentityProvider(t.Context(), owner.ID, ps[0].ID, spec, store.ExclusiveIssuer())
				return err
			},
		},
		{
			name: "the owner can still edit its provider after a global admin shares the issuer",
			setup: func(t *testing.T, s *store.Store, _ *store.Account) {
				other, err := s.CreateAccount(t.Context(), "Shared with")
				require.NoError(t, err)
				_, err = s.CreateIdentityProvider(t.Context(), other.ID, providerSpec(issuer, "shared"))
				require.NoError(t, err)
			},
			write: func(t *testing.T, s *store.Store, owner, _ *store.Account) error {
				ps, err := s.ListIdentityProviders(t.Context(), owner.ID)
				require.NoError(t, err)

				spec := providerSpec(issuer, "renamed")
				spec.RoleClaims = []identity.RoleClaim{{Name: "groups", Value: "admins", Role: identity.RoleAdmin}}
				_, err = s.UpdateIdentityProvider(t.Context(), owner.ID, ps[0].ID, spec, store.ExclusiveIssuer())
				return err
			},
		},
		{
			name: "without the option another account's issuer is allowed",
			write: func(t *testing.T, s *store.Store, _, target *store.Account) error {
				_, err := s.CreateIdentityProvider(t.Context(), target.ID, providerSpec(issuer, "mine"))
				return err
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			s := storetest.NewStore(t)
			owner, err := s.CreateAccount(t.Context(), "Owner")
			require.NoError(t, err)
			target, err := s.CreateAccount(t.Context(), "Target")
			require.NoError(t, err)
			_, err = s.CreateIdentityProvider(t.Context(), owner.ID, providerSpec(issuer, "tmprl"))
			require.NoError(t, err)
			if tt.setup != nil {
				tt.setup(t, s, owner)
			}

			err = tt.write(t, s, owner, target)

			if tt.wantErr == nil {
				require.NoError(t, err)
				return
			}
			require.ErrorIs(t, err, tt.wantErr)
		})
	}
}

func TestExclusiveIssuerIsAtomic(t *testing.T) {
	t.Parallel()

	const writers = 8
	s := storetest.NewStore(t)
	accounts := make([]*store.Account, writers)
	for i := range accounts {
		acct, err := s.CreateAccount(t.Context(), fmt.Sprintf("Acct %d", i))
		require.NoError(t, err)
		accounts[i] = acct
	}

	errs := make([]error, writers)
	var wg sync.WaitGroup
	for i, acct := range accounts {
		wg.Go(func() {
			_, errs[i] = s.CreateIdentityProvider(t.Context(), acct.ID,
				providerSpec("https://race.example.com", fmt.Sprintf("aud-%d", i)), store.ExclusiveIssuer())
		})
	}
	wg.Wait()

	var created int
	for _, err := range errs {
		if err == nil {
			created++
			continue
		}
		require.ErrorIs(t, err, store.ErrIssuerInUse)
	}
	require.Equal(t, 1, created, "exactly one account gets the issuer")
}

func TestThePlatformKeepsAnAdminCapableProvider(t *testing.T) {
	t.Parallel()

	memberOnly := store.IdentityProviderSpec{
		Issuer:     "https://platform.invalid",
		Audience:   "tmprl-connector",
		RoleClaims: []identity.RoleClaim{{Name: "groups", Value: "platform-admins", Role: identity.RoleMember}},
	}

	tests := []struct {
		name string
		// write changes the platform's bootstrapped provider, first, and
		// returns the error. A refused write must leave first unchanged.
		write      func(t *testing.T, s *store.Store, first *store.IdentityProvider) error
		withSecond bool // whether the platform has a second admin-capable provider
		wantErr    error
	}{
		{
			name: "deleting the last admin-capable provider is refused",
			write: func(t *testing.T, s *store.Store, first *store.IdentityProvider) error {
				_, err := s.DeleteIdentityProvider(t.Context(), identity.PlatformAccountID, first.ID)
				return err
			},
			wantErr: store.ErrLastPlatformAdmin,
		},
		{
			name: "stripping the last provider's admin claim is refused",
			write: func(t *testing.T, s *store.Store, first *store.IdentityProvider) error {
				_, err := s.UpdateIdentityProvider(t.Context(), identity.PlatformAccountID, first.ID, memberOnly)
				return err
			},
			wantErr: store.ErrLastPlatformAdmin,
		},
		{
			name: "with another admin-capable provider, deleting one works",
			write: func(t *testing.T, s *store.Store, first *store.IdentityProvider) error {
				_, err := s.DeleteIdentityProvider(t.Context(), identity.PlatformAccountID, first.ID)
				return err
			},
			withSecond: true,
		},
		{
			name: "with another admin-capable provider, stripping one works",
			write: func(t *testing.T, s *store.Store, first *store.IdentityProvider) error {
				_, err := s.UpdateIdentityProvider(t.Context(), identity.PlatformAccountID, first.ID, memberOnly)
				return err
			},
			withSecond: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			s := storetest.NewStore(t)
			storetest.Bootstrap(t, s)
			ps, err := s.ListIdentityProviders(t.Context(), identity.PlatformAccountID)
			require.NoError(t, err)
			require.Len(t, ps, 1)
			first := ps[0]
			if tt.withSecond {
				_, err := s.CreateIdentityProvider(t.Context(), identity.PlatformAccountID,
					providerSpec("https://platform2.invalid", "tmprl-connector"))
				require.NoError(t, err)
			}

			err = tt.write(t, s, first)

			if tt.wantErr == nil {
				require.NoError(t, err)
				return
			}
			require.ErrorIs(t, err, tt.wantErr)
			got, err := s.GetIdentityProvider(t.Context(), identity.PlatformAccountID, first.ID)
			require.NoError(t, err)
			require.Equal(t, first, got)
		})
	}
}
