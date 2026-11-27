package store_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/pseudomuto/tmprl-connector/controlplane/internal/store"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/store/storetest"
	"github.com/pseudomuto/tmprl-connector/internal/identity"
)

func TestBootstrap(t *testing.T) {
	t.Parallel()

	t.Run("it creates the platform account", func(t *testing.T) {
		t.Parallel()

		s := storetest.NewStore(t)
		require.ErrorIs(t, s.CheckBootstrapped(t.Context()), store.ErrNotBootstrapped)

		require.NoError(t, s.Bootstrap(t.Context()))
		require.NoError(t, s.CheckBootstrapped(t.Context()))

		ids, err := s.ListActiveAccountIDs(t.Context())
		require.NoError(t, err)
		require.Equal(t, []string{identity.PlatformAccountID}, ids)
	})

	t.Run("it is idempotent", func(t *testing.T) {
		t.Parallel()

		s := storetest.NewStore(t)
		require.NoError(t, s.Bootstrap(t.Context()))
		require.NoError(t, s.Bootstrap(t.Context()))
		require.NoError(t, s.CheckBootstrapped(t.Context()))

		ids, err := s.ListActiveAccountIDs(t.Context())
		require.NoError(t, err)
		require.Equal(t, []string{identity.PlatformAccountID}, ids)
	})
}

func TestCheckBootstrappedNeedsThePlatformAccount(t *testing.T) {
	t.Parallel()

	s := storetest.NewStore(t)
	_, err := s.CreateAccount(t.Context(), "Acme")
	require.NoError(t, err)

	require.ErrorIs(t, s.CheckBootstrapped(t.Context()), store.ErrNotBootstrapped,
		"other accounts don't make the store bootstrapped")
}

func TestDeleteAccountRefusesThePlatformAccount(t *testing.T) {
	t.Parallel()

	s := storetest.NewStore(t)
	require.NoError(t, s.Bootstrap(t.Context()))

	_, err := s.DeleteAccount(t.Context(), identity.PlatformAccountID)
	require.ErrorIs(t, err, store.ErrPlatformAccount)

	require.NoError(t, s.CheckBootstrapped(t.Context()), "the platform account is still active")
}
