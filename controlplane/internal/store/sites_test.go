package store_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/pseudomuto/tmprl-connector/controlplane/internal/store"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/store/storetest"
)

func TestCreateSite(t *testing.T) {
	t.Parallel()

	s := storetest.NewStore(t)
	acme, err := s.CreateAccount(t.Context(), "Acme")
	require.NoError(t, err)
	globex, err := s.CreateAccount(t.Context(), "Globex")
	require.NoError(t, err)
	gone, err := s.CreateAccount(t.Context(), "Gone")
	require.NoError(t, err)
	_, err = s.DeleteAccount(t.Context(), gone.ID)
	require.NoError(t, err)

	site, err := s.CreateSite(t.Context(), acme.ID, "edge-1", "Edge cluster")
	require.NoError(t, err)
	require.Equal(t, acme.ID, site.AccountID)
	require.Equal(t, "edge-1", site.ID)
	require.Equal(t, "Edge cluster", site.Description)
	require.False(t, site.CreatedAt.IsZero())
	require.Equal(t, site.CreatedAt, site.UpdatedAt)

	tests := []struct {
		name      string
		accountID string
		wantErr   error
	}{
		{name: "an existing ID in the same account", accountID: acme.ID, wantErr: store.ErrAlreadyExists},
		{name: "the same ID in another account", accountID: globex.ID},
		{name: "an unknown account", accountID: "nosuchacct", wantErr: store.ErrNotFound},
		{name: "a deleted account", accountID: gone.ID, wantErr: store.ErrAccountDeleted},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := s.CreateSite(t.Context(), tt.accountID, "edge-1", "")
			if tt.wantErr != nil {
				require.ErrorIs(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
		})
	}
}

func TestGetSite(t *testing.T) {
	t.Parallel()

	s := storetest.NewStore(t)
	acme, globex := twoAccounts(t, s)

	created, err := s.CreateSite(t.Context(), acme.ID, "edge-1", "Edge")
	require.NoError(t, err)

	got, err := s.GetSite(t.Context(), acme.ID, "edge-1")
	require.NoError(t, err)
	require.Equal(t, created, got)

	_, err = s.GetSite(t.Context(), globex.ID, "edge-1")
	require.ErrorIs(t, err, store.ErrNotFound, "another account's site")
}

func TestListSites(t *testing.T) {
	t.Parallel()

	s := storetest.NewStore(t)
	acme, globex := twoAccounts(t, s)

	for _, id := range []string{"b", "a"} {
		_, err := s.CreateSite(t.Context(), acme.ID, id, "")
		require.NoError(t, err)
	}
	_, err := s.CreateSite(t.Context(), globex.ID, "a", "")
	require.NoError(t, err)

	sites, err := s.ListSites(t.Context(), acme.ID)
	require.NoError(t, err)
	ids := make([]string, 0, len(sites))
	for _, site := range sites {
		require.Equal(t, acme.ID, site.AccountID)
		ids = append(ids, site.ID)
	}
	require.Equal(t, []string{"a", "b"}, ids)

	none, err := s.CreateAccount(t.Context(), "None")
	require.NoError(t, err)
	sites, err = s.ListSites(t.Context(), none.ID)
	require.NoError(t, err)
	require.Empty(t, sites)
}

func TestUpdateSiteDescription(t *testing.T) {
	t.Parallel()

	s := storetest.NewStore(t)
	acme, globex := twoAccounts(t, s)

	created, err := s.CreateSite(t.Context(), acme.ID, "edge-1", "Edge")
	require.NoError(t, err)

	updated, err := s.UpdateSiteDescription(t.Context(), acme.ID, "edge-1", "Edge, us-east-1")
	require.NoError(t, err)
	require.Equal(t, "Edge, us-east-1", updated.Description)
	require.Equal(t, created.CreatedAt, updated.CreatedAt)
	require.False(t, updated.UpdatedAt.Before(created.UpdatedAt))

	cleared, err := s.UpdateSiteDescription(t.Context(), acme.ID, "edge-1", "")
	require.NoError(t, err)
	require.Empty(t, cleared.Description)

	_, err = s.UpdateSiteDescription(t.Context(), globex.ID, "edge-1", "hijacked")
	require.ErrorIs(t, err, store.ErrNotFound, "another account's site")
}

func TestDeleteSite(t *testing.T) {
	t.Parallel()

	s := storetest.NewStore(t)
	acme, globex := twoAccounts(t, s)

	created, err := s.CreateSite(t.Context(), acme.ID, "edge-1", "Edge")
	require.NoError(t, err)
	_, err = s.CreateSite(t.Context(), globex.ID, "edge-1", "Globex edge")
	require.NoError(t, err)

	deleted, err := s.DeleteSite(t.Context(), acme.ID, "edge-1")
	require.NoError(t, err)
	require.Equal(t, created, deleted)

	_, err = s.GetSite(t.Context(), acme.ID, "edge-1")
	require.ErrorIs(t, err, store.ErrNotFound)

	_, err = s.DeleteSite(t.Context(), acme.ID, "edge-1")
	require.ErrorIs(t, err, store.ErrNotFound, "deleting again")

	other, err := s.GetSite(t.Context(), globex.ID, "edge-1")
	require.NoError(t, err, "another account's site with the same ID survives")
	require.Equal(t, "Globex edge", other.Description)
}

// twoAccounts creates two active accounts.
func twoAccounts(t *testing.T, s *store.Store) (*store.Account, *store.Account) {
	t.Helper()

	acme, err := s.CreateAccount(t.Context(), "Acme")
	require.NoError(t, err)
	globex, err := s.CreateAccount(t.Context(), "Globex")
	require.NoError(t, err)

	return acme, globex
}
