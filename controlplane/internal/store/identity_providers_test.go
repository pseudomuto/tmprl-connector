package store_test

import (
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
			require.Error(t, err, "create must reject the role")

			listed, err := s.ListIdentityProviders(t.Context(), acct.ID)
			require.NoError(t, err)
			require.Empty(t, listed, "a rejected create must not leave a row")

			existing, err := s.CreateIdentityProvider(t.Context(), acct.ID, providerSpec("https://ok.example.com", "tmprl"))
			require.NoError(t, err)

			_, err = s.UpdateIdentityProvider(t.Context(), acct.ID, existing.ID, bad)
			require.Error(t, err, "update must reject the role")

			got, err := s.GetIdentityProvider(t.Context(), acct.ID, existing.ID)
			require.NoError(t, err)
			require.Equal(t, existing, got, "a rejected update must leave the provider unchanged")
		})
	}
}
