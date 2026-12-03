package store_test

import (
	"testing"
	"time"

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
	require.Nil(t, site.LastContactAt, "no heartbeat has been recorded")
	require.Empty(t, site.OperatorVersion)
	require.False(t, site.TasksEnabled)
	require.NotNil(t, site.AllowedImages)
	require.Empty(t, site.AllowedImages)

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

	deleted, taskIDs, err := s.DeleteSite(t.Context(), acme.ID, "edge-1")
	require.NoError(t, err)
	require.Equal(t, created, deleted)
	require.Empty(t, taskIDs)

	_, err = s.GetSite(t.Context(), acme.ID, "edge-1")
	require.ErrorIs(t, err, store.ErrNotFound)

	_, _, err = s.DeleteSite(t.Context(), acme.ID, "edge-1")
	require.ErrorIs(t, err, store.ErrNotFound, "deleting again")

	other, err := s.GetSite(t.Context(), globex.ID, "edge-1")
	require.NoError(t, err, "another account's site with the same ID survives")
	require.Equal(t, "Globex edge", other.Description)
}

func TestDeleteSiteTasks(t *testing.T) {
	t.Parallel()

	databaseURL := storetest.NewDatabase(t)
	s := storetest.OpenStore(t, databaseURL)
	_, err := s.Migrate(t.Context())
	require.NoError(t, err)
	acme, _ := twoAccounts(t, s)

	blocked := createTask(t, s, acme.ID, "edge-1")
	pending := createTask(t, s, acme.ID, "edge-1")
	_, err = s.SetTaskWaitState(t.Context(), acme.ID, pending.ID, store.TaskPending, "")
	require.NoError(t, err)
	accepted := insertTasks(t, databaseURL, acme.ID, "edge-1", store.TaskAccepted, 1)
	running := insertTasks(t, databaseURL, acme.ID, "edge-1", store.TaskRunning, 1)
	cancelled := createTask(t, s, acme.ID, "edge-1")
	_, err = s.CancelTask(t.Context(), acme.ID, cancelled.ID)
	require.NoError(t, err)
	survivor := createTask(t, s, acme.ID, "edge-2")

	_, taskIDs, err := s.DeleteSite(t.Context(), acme.ID, "edge-1")
	require.NoError(t, err)
	require.ElementsMatch(t, []string{blocked.ID, pending.ID, accepted[0], running[0]}, taskIDs,
		"only the unfinished tasks")

	for _, id := range []string{blocked.ID, pending.ID, accepted[0], running[0], cancelled.ID} {
		_, err := s.GetTask(t.Context(), acme.ID, id)
		require.ErrorIs(t, err, store.ErrNotFound, "task %s goes with its site", id)
	}

	_, err = s.GetTask(t.Context(), acme.ID, survivor.ID)
	require.NoError(t, err, "another site's task survives")
}

func TestCreateSiteAfterDeletingOneWithStatus(t *testing.T) {
	t.Parallel()

	s := storetest.NewStore(t)
	acme, _ := twoAccounts(t, s)

	_, err := s.CreateSite(t.Context(), acme.ID, "edge-1", "")
	require.NoError(t, err)
	require.NoError(t, s.RecordSiteStatus(t.Context(), acme.ID, "edge-1", store.SiteStatus{
		LastContactAt:   time.Now(),
		OperatorVersion: "v1.2.3",
		TasksEnabled:    true,
		AllowedImages:   []string{"a"},
	}))
	_, _, err = s.DeleteSite(t.Context(), acme.ID, "edge-1")
	require.NoError(t, err)

	site, err := s.CreateSite(t.Context(), acme.ID, "edge-1", "")
	require.NoError(t, err)
	require.Nil(t, site.LastContactAt)
	require.Empty(t, site.OperatorVersion)
	require.False(t, site.TasksEnabled)
	require.NotNil(t, site.AllowedImages)
	require.Empty(t, site.AllowedImages)
}

func TestRecordSiteStatus(t *testing.T) {
	t.Parallel()

	s := storetest.NewStore(t)
	acme, globex := twoAccounts(t, s)

	created, err := s.CreateSite(t.Context(), acme.ID, "edge-1", "Edge")
	require.NoError(t, err)

	contact := time.Now().UTC().Truncate(time.Microsecond)
	first := store.SiteStatus{
		LastContactAt:   contact,
		OperatorVersion: "v1.2.3",
		TasksEnabled:    true,
		AllowedImages:   []string{"example.com/a:1", "example.com/b:2"},
	}

	t.Run("recording sets the status and leaves UpdatedAt alone", func(t *testing.T) {
		require.NoError(t, s.RecordSiteStatus(t.Context(), acme.ID, "edge-1", first))

		got, err := s.GetSite(t.Context(), acme.ID, "edge-1")
		require.NoError(t, err)
		require.NotNil(t, got.LastContactAt)
		require.True(t, contact.Equal(*got.LastContactAt))
		require.Equal(t, "v1.2.3", got.OperatorVersion)
		require.True(t, got.TasksEnabled)
		require.Equal(t, first.AllowedImages, got.AllowedImages)
		require.Equal(t, created.UpdatedAt, got.UpdatedAt)

		sites, err := s.ListSites(t.Context(), acme.ID)
		require.NoError(t, err)
		require.Len(t, sites, 1)
		require.Equal(t, got, sites[0])
	})

	t.Run("recording again replaces the status", func(t *testing.T) {
		later := contact.Add(time.Minute)
		require.NoError(t, s.RecordSiteStatus(t.Context(), acme.ID, "edge-1", store.SiteStatus{
			LastContactAt:   later,
			OperatorVersion: "v1.2.4",
			AllowedImages:   []string{"example.com/a:1"},
		}))

		got, err := s.GetSite(t.Context(), acme.ID, "edge-1")
		require.NoError(t, err)
		require.True(t, later.Equal(*got.LastContactAt))
		require.Equal(t, "v1.2.4", got.OperatorVersion)
		require.False(t, got.TasksEnabled)
		require.Equal(t, []string{"example.com/a:1"}, got.AllowedImages)
	})

	t.Run("a nil allowlist reads back as empty, not nil", func(t *testing.T) {
		require.NoError(t, s.RecordSiteStatus(t.Context(), acme.ID, "edge-1", store.SiteStatus{LastContactAt: contact}))

		got, err := s.GetSite(t.Context(), acme.ID, "edge-1")
		require.NoError(t, err)
		require.NotNil(t, got.AllowedImages)
		require.Empty(t, got.AllowedImages)
	})

	t.Run("another account's site is not found", func(t *testing.T) {
		err := s.RecordSiteStatus(t.Context(), globex.ID, "edge-1", first)
		require.ErrorIs(t, err, store.ErrNotFound)
	})

	t.Run("a deleted site is not found", func(t *testing.T) {
		_, _, err := s.DeleteSite(t.Context(), acme.ID, "edge-1")
		require.NoError(t, err)

		err = s.RecordSiteStatus(t.Context(), acme.ID, "edge-1", first)
		require.ErrorIs(t, err, store.ErrNotFound)
	})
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
