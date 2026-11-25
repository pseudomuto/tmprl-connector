package store_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/pseudomuto/tmprl-connector/controlplane/internal/store"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/store/storetest"
	"github.com/pseudomuto/tmprl-connector/internal/identity"
)

func TestCreateAccount(t *testing.T) {
	t.Parallel()

	s := storetest.NewStore(t)

	acct, err := s.CreateAccount(t.Context(), "Acme")
	require.NoError(t, err)
	require.NoError(t, identity.ValidateAccountID(acct.ID))
	require.Equal(t, "Acme", acct.Name)
	require.False(t, acct.CreatedAt.IsZero())
	require.Equal(t, acct.CreatedAt, acct.UpdatedAt)
	require.Nil(t, acct.DeletedAt)

	other, err := s.CreateAccount(t.Context(), "Acme")
	require.NoError(t, err, "names aren't unique")
	require.NotEqual(t, acct.ID, other.ID)
}

func TestDeleteAccount(t *testing.T) {
	t.Parallel()

	s := storetest.NewStore(t)
	acct, err := s.CreateAccount(t.Context(), "Acme")
	require.NoError(t, err)

	deleted, err := s.DeleteAccount(t.Context(), acct.ID)
	require.NoError(t, err)
	require.Equal(t, acct.ID, deleted.ID)
	require.NotNil(t, deleted.DeletedAt)
	require.Equal(t, *deleted.DeletedAt, deleted.UpdatedAt)

	again, err := s.DeleteAccount(t.Context(), acct.ID)
	require.NoError(t, err, "deleting a deleted account is a no-op")
	require.Equal(t, deleted, again)

	_, err = s.DeleteAccount(t.Context(), "nosuchacct")
	require.ErrorIs(t, err, store.ErrNotFound)
}

func TestUndeleteAccount(t *testing.T) {
	t.Parallel()

	s := storetest.NewStore(t)
	acct, err := s.CreateAccount(t.Context(), "Acme")
	require.NoError(t, err)

	same, err := s.UndeleteAccount(t.Context(), acct.ID)
	require.NoError(t, err, "undeleting an active account is a no-op")
	require.Equal(t, acct, same)

	deleted, err := s.DeleteAccount(t.Context(), acct.ID)
	require.NoError(t, err)

	restored, err := s.UndeleteAccount(t.Context(), acct.ID)
	require.NoError(t, err)
	require.Nil(t, restored.DeletedAt)
	require.False(t, restored.UpdatedAt.Before(deleted.UpdatedAt))
	require.Equal(t, acct.CreatedAt, restored.CreatedAt)

	_, err = s.UndeleteAccount(t.Context(), "nosuchacct")
	require.ErrorIs(t, err, store.ErrNotFound)
}

func TestUpdateAccountName(t *testing.T) {
	t.Parallel()

	s := storetest.NewStore(t)
	acct, err := s.CreateAccount(t.Context(), "Acme")
	require.NoError(t, err)

	t.Run("an active account is renamed", func(t *testing.T) {
		updated, err := s.UpdateAccountName(t.Context(), acct.ID, "Acme Corp")
		require.NoError(t, err)
		require.Equal(t, acct.ID, updated.ID)
		require.Equal(t, "Acme Corp", updated.Name)
		require.Equal(t, acct.CreatedAt, updated.CreatedAt)
		require.False(t, updated.UpdatedAt.Before(acct.UpdatedAt))
	})

	t.Run("a deleted account can't be renamed", func(t *testing.T) {
		gone, err := s.CreateAccount(t.Context(), "Gone")
		require.NoError(t, err)
		_, err = s.DeleteAccount(t.Context(), gone.ID)
		require.NoError(t, err)

		_, err = s.UpdateAccountName(t.Context(), gone.ID, "Back")
		require.ErrorIs(t, err, store.ErrAccountDeleted)
	})

	t.Run("an unknown account isn't found", func(t *testing.T) {
		_, err := s.UpdateAccountName(t.Context(), "nosuchacct", "Nope")
		require.ErrorIs(t, err, store.ErrNotFound)
	})
}
