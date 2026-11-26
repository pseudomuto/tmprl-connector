package store_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/pseudomuto/tmprl-connector/controlplane/internal/store"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/store/storetest"
	"github.com/pseudomuto/tmprl-connector/internal/identity"
)

func TestStoreIsAnIssuerSource(t *testing.T) {
	t.Parallel()

	var _ identity.IssuerSource = (*store.Store)(nil)

	s := storetest.NewStore(t)
	acme, err := s.CreateAccount(t.Context(), "Acme")
	require.NoError(t, err)
	globex, err := s.CreateAccount(t.Context(), "Globex")
	require.NoError(t, err)

	acmeSpec := providerSpec("https://idp.acme.example.com", "tmprl")
	globexSpec := store.IdentityProviderSpec{
		Issuer:   "https://idp.globex.example.com",
		Audience: "tmprl",
		RoleClaims: []identity.RoleClaim{
			{Name: "role", Value: "admin", Role: identity.RoleAdmin},
		},
	}
	_, err = s.CreateIdentityProvider(t.Context(), acme.ID, acmeSpec)
	require.NoError(t, err)
	_, err = s.CreateIdentityProvider(t.Context(), globex.ID, globexSpec)
	require.NoError(t, err)

	acmeReg := identity.IssuerRegistration{
		Issuer:           acmeSpec.Issuer,
		Audience:         acmeSpec.Audience,
		AccountID:        acme.ID,
		RequireRoleClaim: acmeSpec.RequireRoleClaim,
		RoleClaims:       acmeSpec.RoleClaims,
	}
	globexReg := identity.IssuerRegistration{
		Issuer:     globexSpec.Issuer,
		Audience:   globexSpec.Audience,
		AccountID:  globex.ID,
		RoleClaims: globexSpec.RoleClaims,
	}

	regs, err := s.IssuerRegistrations(t.Context())
	require.NoError(t, err)
	require.ElementsMatch(t, []identity.IssuerRegistration{acmeReg, globexReg}, regs)

	_, err = s.DeleteAccount(t.Context(), acme.ID)
	require.NoError(t, err)

	regs, err = s.IssuerRegistrations(t.Context())
	require.NoError(t, err)
	require.Equal(t, []identity.IssuerRegistration{globexReg}, regs, "a deleted account's providers are dropped")

	_, err = s.UndeleteAccount(t.Context(), acme.ID)
	require.NoError(t, err)

	regs, err = s.IssuerRegistrations(t.Context())
	require.NoError(t, err)
	require.ElementsMatch(t, []identity.IssuerRegistration{acmeReg, globexReg}, regs)
}

func TestBootstrap(t *testing.T) {
	t.Parallel()

	s := storetest.NewStore(t)
	require.ErrorIs(t, s.CheckBootstrapped(t.Context()), store.ErrNotBootstrapped)

	spec := providerSpec("https://idp.platform.example.com", "tmprl")
	p, err := s.Bootstrap(t.Context(), spec)
	require.NoError(t, err)
	require.Equal(t, identity.PlatformAccountID, p.AccountID)
	require.Equal(t, spec, p.IdentityProviderSpec)
	require.NoError(t, s.CheckBootstrapped(t.Context()))

	changed := spec
	changed.RoleClaims = []identity.RoleClaim{{Name: "groups", Value: "ops", Role: identity.RoleAdmin}}
	again, err := s.Bootstrap(t.Context(), changed)
	require.NoError(t, err)
	require.Equal(t, p.ID, again.ID, "bootstrapping again updates the same provider")
	require.Equal(t, changed.RoleClaims, again.RoleClaims)

	list, err := s.ListIdentityProviders(t.Context(), identity.PlatformAccountID)
	require.NoError(t, err)
	require.Len(t, list, 1)

	_, err = s.DeleteIdentityProvider(t.Context(), identity.PlatformAccountID, p.ID)
	require.ErrorIs(t, err, store.ErrLastPlatformAdmin, "the only platform provider can't be deleted")
	require.NoError(t, s.CheckBootstrapped(t.Context()))
}

func TestCheckBootstrappedNeedsAPlatformProvider(t *testing.T) {
	t.Parallel()

	// The store never leaves the platform account without a provider, so
	// make one by hand.
	databaseURL := storetest.NewDatabase(t)
	s := storetest.OpenStore(t, databaseURL)
	_, err := s.Migrate(t.Context())
	require.NoError(t, err)
	storetest.CreateAccount(t, databaseURL, identity.PlatformAccountID, "Platform")

	require.ErrorIs(t, s.CheckBootstrapped(t.Context()), store.ErrNotBootstrapped,
		"a platform account with no providers isn't bootstrapped")
}

func TestBootstrapRejectsAProviderAnotherAccountHolds(t *testing.T) {
	t.Parallel()

	s := storetest.NewStore(t)
	acct, err := s.CreateAccount(t.Context(), "Acme")
	require.NoError(t, err)

	spec := providerSpec("https://idp.acme.example.com", "tmprl")
	_, err = s.CreateIdentityProvider(t.Context(), acct.ID, spec)
	require.NoError(t, err)

	_, err = s.Bootstrap(t.Context(), spec)
	require.ErrorIs(t, err, store.ErrProviderTaken)
}

func TestDeleteAccountRefusesThePlatformAccount(t *testing.T) {
	t.Parallel()

	s := storetest.NewStore(t)
	_, err := s.Bootstrap(t.Context(), providerSpec("https://idp.platform.example.com", "tmprl"))
	require.NoError(t, err)

	_, err = s.DeleteAccount(t.Context(), identity.PlatformAccountID)
	require.ErrorIs(t, err, store.ErrPlatformAccount)

	require.NoError(t, s.CheckBootstrapped(t.Context()), "the platform account is still active")
}
