package store_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/pseudomuto/tmprl-connector/controlplane/internal/store"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/store/storetest"
)

func TestCreateTask(t *testing.T) {
	t.Parallel()

	s := storetest.NewStore(t)
	acme, _ := twoAccounts(t, s)
	_, err := s.CreateSite(t.Context(), acme.ID, "edge-1", "")
	require.NoError(t, err)
	gone, err := s.CreateAccount(t.Context(), "Gone")
	require.NoError(t, err)
	_, err = s.CreateSite(t.Context(), gone.ID, "edge-1", "")
	require.NoError(t, err)
	_, err = s.DeleteAccount(t.Context(), gone.ID)
	require.NoError(t, err)

	t.Run("a task starts blocked with every field round-tripped", func(t *testing.T) {
		nt := newTask(acme.ID, "edge-1")
		retention := 48 * time.Hour
		nt.Retention = &retention

		task, err := s.CreateTask(t.Context(), nt)
		require.NoError(t, err)
		require.Equal(t, acme.ID, task.AccountID)
		require.Equal(t, "edge-1", task.SiteID)
		require.Regexp(t, `^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`, task.ID)
		require.Equal(t, nt.Kind, task.Kind)
		require.JSONEq(t, string(nt.Params), string(task.Params))
		require.JSONEq(t, string(nt.Manifest), string(task.Manifest))
		require.Equal(t, nt.Images, task.Images)
		require.Equal(t, nt.Permissions, task.Permissions)
		require.Equal(t, store.TaskBlocked, task.State)
		require.Equal(t, "not yet scheduled", task.StateReason)
		require.Equal(t, nt.CreatedBy, task.CreatedBy)
		require.Equal(t, nt.CreatedByEmail, task.CreatedByEmail)
		require.NotNil(t, task.Retention)
		require.Equal(t, retention, *task.Retention)
		require.False(t, task.CreatedAt.IsZero())
		require.Equal(t, task.CreatedAt, task.UpdatedAt)
		require.Nil(t, task.FinishedAt)

		got, err := s.GetTask(t.Context(), acme.ID, task.ID)
		require.NoError(t, err)
		require.Equal(t, task, got)
	})

	t.Run("no retention stays nil", func(t *testing.T) {
		task, err := s.CreateTask(t.Context(), newTask(acme.ID, "edge-1"))
		require.NoError(t, err)
		require.Nil(t, task.Retention)
	})

	t.Run("a site that doesn't exist is not found", func(t *testing.T) {
		_, err := s.CreateTask(t.Context(), newTask(acme.ID, "nope"))
		require.ErrorIs(t, err, store.ErrNotFound)
	})

	t.Run("a deleted account is refused", func(t *testing.T) {
		_, err := s.CreateTask(t.Context(), newTask(gone.ID, "edge-1"))
		require.ErrorIs(t, err, store.ErrAccountDeleted)
	})
}

func TestGetTask(t *testing.T) {
	t.Parallel()

	s := storetest.NewStore(t)
	acme, globex := twoAccounts(t, s)
	task := createTask(t, s, acme.ID, "edge-1")

	t.Run("another account's task is not found", func(t *testing.T) {
		_, err := s.GetTask(t.Context(), globex.ID, task.ID)
		require.ErrorIs(t, err, store.ErrNotFound)
	})

	t.Run("a malformed ID is not found", func(t *testing.T) {
		_, err := s.GetTask(t.Context(), acme.ID, "not-a-uuid")
		require.ErrorIs(t, err, store.ErrNotFound)
	})

	t.Run("an unknown ID is not found", func(t *testing.T) {
		_, err := s.GetTask(t.Context(), acme.ID, "00000000-0000-0000-0000-000000000000")
		require.ErrorIs(t, err, store.ErrNotFound)
	})
}

func TestListTasks(t *testing.T) {
	t.Parallel()

	s := storetest.NewStore(t)
	acme, globex := twoAccounts(t, s)
	empty, err := s.CreateAccount(t.Context(), "Empty")
	require.NoError(t, err)

	first := createTask(t, s, acme.ID, "edge-1")
	second := createTask(t, s, acme.ID, "edge-2")
	third := createTask(t, s, acme.ID, "edge-1")
	createTask(t, s, globex.ID, "edge-1")
	_, err = s.SetTaskWaitState(t.Context(), acme.ID, second.ID, store.TaskPending, "scheduled")
	require.NoError(t, err)

	ids := func(tasks []*store.Task) []string {
		out := make([]string, 0, len(tasks))
		for _, task := range tasks {
			out = append(out, task.ID)
		}

		return out
	}

	t.Run("only the account's tasks, newest first", func(t *testing.T) {
		got, err := s.ListTasks(t.Context(), acme.ID, store.TaskFilter{Limit: 10})
		require.NoError(t, err)
		require.Equal(t, []string{third.ID, second.ID, first.ID}, ids(got))
	})

	t.Run("filtering by site", func(t *testing.T) {
		got, err := s.ListTasks(t.Context(), acme.ID, store.TaskFilter{SiteID: "edge-1", Limit: 10})
		require.NoError(t, err)
		require.Equal(t, []string{third.ID, first.ID}, ids(got))
	})

	t.Run("filtering by state", func(t *testing.T) {
		got, err := s.ListTasks(t.Context(), acme.ID, store.TaskFilter{State: store.TaskPending, Limit: 10})
		require.NoError(t, err)
		require.Equal(t, []string{second.ID}, ids(got))
	})

	t.Run("an account with no tasks gets an empty slice", func(t *testing.T) {
		got, err := s.ListTasks(t.Context(), empty.ID, store.TaskFilter{Limit: 10})
		require.NoError(t, err)
		require.NotNil(t, got)
		require.Empty(t, got)
	})

	t.Run("a limit below one is refused", func(t *testing.T) {
		_, err := s.ListTasks(t.Context(), acme.ID, store.TaskFilter{})
		require.Error(t, err)
	})

	t.Run("paging returns every task once, in order", func(t *testing.T) {
		databaseURL := storetest.NewDatabase(t)
		s := storetest.OpenStore(t, databaseURL)
		_, err := s.Migrate(t.Context())
		require.NoError(t, err)
		acct, err := s.CreateAccount(t.Context(), "Pager")
		require.NoError(t, err)
		_, err = s.CreateSite(t.Context(), acct.ID, "edge-1", "")
		require.NoError(t, err)

		// Two tasks share a transaction, so they share created_at.
		var want []string
		for range 3 {
			want = append([]string{createTask(t, s, acct.ID, "edge-1").ID}, want...)
		}

		sameTime := createTasksInOneTx(t, databaseURL, acct.ID, "edge-1", 2)
		all, err := s.ListTasks(t.Context(), acct.ID, store.TaskFilter{Limit: 10})
		require.NoError(t, err)
		require.Len(t, all, 5)
		require.Equal(t, all[0].CreatedAt, all[1].CreatedAt, "two tasks created together")
		require.ElementsMatch(t, sameTime, ids(all[:2]))

		var got []string
		var after *store.TaskCursor
		for range 10 {
			page, err := s.ListTasks(t.Context(), acct.ID, store.TaskFilter{After: after, Limit: 2})
			require.NoError(t, err)
			if len(page) == 0 {
				break
			}

			got = append(got, ids(page)...)
			last := page[len(page)-1]
			after = &store.TaskCursor{CreatedAt: last.CreatedAt, ID: last.ID}
		}

		require.Equal(t, ids(all), got)
		require.Len(t, got, 5)
		require.Equal(t, want, got[2:])
	})
}

func TestSetTaskWaitState(t *testing.T) {
	t.Parallel()

	s := storetest.NewStore(t)
	acme, globex := twoAccounts(t, s)
	task := createTask(t, s, acme.ID, "edge-1")

	t.Run("blocked to pending and back", func(t *testing.T) {
		got, err := s.SetTaskWaitState(t.Context(), acme.ID, task.ID, store.TaskPending, "")
		require.NoError(t, err)
		require.Equal(t, store.TaskPending, got.State)
		require.Empty(t, got.StateReason)
		require.Nil(t, got.FinishedAt)

		got, err = s.SetTaskWaitState(t.Context(), acme.ID, task.ID, store.TaskBlocked, "site is offline")
		require.NoError(t, err)
		require.Equal(t, store.TaskBlocked, got.State)
		require.Equal(t, "site is offline", got.StateReason)
	})

	t.Run("the same state and reason changes nothing", func(t *testing.T) {
		first, err := s.SetTaskWaitState(t.Context(), acme.ID, task.ID, store.TaskBlocked, "site is offline")
		require.NoError(t, err)

		again, err := s.SetTaskWaitState(t.Context(), acme.ID, task.ID, store.TaskBlocked, "site is offline")
		require.NoError(t, err)
		require.Equal(t, first.UpdatedAt, again.UpdatedAt)
	})

	t.Run("a new reason in the same state is recorded", func(t *testing.T) {
		got, err := s.SetTaskWaitState(t.Context(), acme.ID, task.ID, store.TaskBlocked, "tasks are disabled")
		require.NoError(t, err)
		require.Equal(t, "tasks are disabled", got.StateReason)
	})

	t.Run("a target other than blocked or pending is refused", func(t *testing.T) {
		_, err := s.SetTaskWaitState(t.Context(), acme.ID, task.ID, store.TaskCancelled, "")
		require.ErrorIs(t, err, store.ErrInvalidTransition)

		_, err = s.SetTaskWaitState(t.Context(), acme.ID, task.ID, store.TaskAccepted, "")
		require.ErrorIs(t, err, store.ErrInvalidTransition)
	})

	t.Run("a finished task is refused", func(t *testing.T) {
		done := createTask(t, s, acme.ID, "edge-1")
		_, err := s.CancelTask(t.Context(), acme.ID, done.ID)
		require.NoError(t, err)

		_, err = s.SetTaskWaitState(t.Context(), acme.ID, done.ID, store.TaskPending, "")
		require.ErrorIs(t, err, store.ErrInvalidTransition)
	})

	t.Run("another account's task is not found", func(t *testing.T) {
		_, err := s.SetTaskWaitState(t.Context(), globex.ID, task.ID, store.TaskPending, "")
		require.ErrorIs(t, err, store.ErrNotFound)
	})

	t.Run("a malformed ID is not found", func(t *testing.T) {
		_, err := s.SetTaskWaitState(t.Context(), acme.ID, "not-a-uuid", store.TaskPending, "")
		require.ErrorIs(t, err, store.ErrNotFound)
	})
}

func TestCancelTask(t *testing.T) {
	t.Parallel()

	s := storetest.NewStore(t)
	acme, _ := twoAccounts(t, s)

	t.Run("from blocked", func(t *testing.T) {
		task := createTask(t, s, acme.ID, "edge-1")
		got, err := s.CancelTask(t.Context(), acme.ID, task.ID)
		require.NoError(t, err)
		require.Equal(t, store.TaskCancelled, got.State)
		require.Empty(t, got.StateReason)
		require.NotNil(t, got.FinishedAt)
	})

	t.Run("from pending", func(t *testing.T) {
		task := createTask(t, s, acme.ID, "edge-1")
		_, err := s.SetTaskWaitState(t.Context(), acme.ID, task.ID, store.TaskPending, "")
		require.NoError(t, err)

		got, err := s.CancelTask(t.Context(), acme.ID, task.ID)
		require.NoError(t, err)
		require.Equal(t, store.TaskCancelled, got.State)
		require.NotNil(t, got.FinishedAt)
	})

	t.Run("cancelling again is refused and changes nothing", func(t *testing.T) {
		task := createTask(t, s, acme.ID, "edge-1")
		cancelled, err := s.CancelTask(t.Context(), acme.ID, task.ID)
		require.NoError(t, err)

		_, err = s.CancelTask(t.Context(), acme.ID, task.ID)
		require.ErrorIs(t, err, store.ErrInvalidTransition)

		got, err := s.GetTask(t.Context(), acme.ID, task.ID)
		require.NoError(t, err)
		require.Equal(t, cancelled, got)
	})
}

func TestExpireTask(t *testing.T) {
	t.Parallel()

	s := storetest.NewStore(t)
	acme, _ := twoAccounts(t, s)

	t.Run("before the deadline is refused", func(t *testing.T) {
		task := createTask(t, s, acme.ID, "edge-1")
		_, err := s.ExpireTask(t.Context(), acme.ID, task.ID, task.CreatedAt.Add(store.TaskDeliveryDeadline-time.Second))
		require.ErrorIs(t, err, store.ErrInvalidTransition)

		got, err := s.GetTask(t.Context(), acme.ID, task.ID)
		require.NoError(t, err)
		require.Equal(t, store.TaskBlocked, got.State)
	})

	t.Run("at the deadline the task expires", func(t *testing.T) {
		task := createTask(t, s, acme.ID, "edge-1")
		got, err := s.ExpireTask(t.Context(), acme.ID, task.ID, task.CreatedAt.Add(store.TaskDeliveryDeadline))
		require.NoError(t, err)
		require.Equal(t, store.TaskExpired, got.State)
		require.Equal(t, "not accepted within 7 days", got.StateReason)
		require.NotNil(t, got.FinishedAt)
	})

	t.Run("a pending task expires too", func(t *testing.T) {
		task := createTask(t, s, acme.ID, "edge-1")
		_, err := s.SetTaskWaitState(t.Context(), acme.ID, task.ID, store.TaskPending, "")
		require.NoError(t, err)

		got, err := s.ExpireTask(t.Context(), acme.ID, task.ID, task.CreatedAt.Add(store.TaskDeliveryDeadline))
		require.NoError(t, err)
		require.Equal(t, store.TaskExpired, got.State)
	})

	t.Run("a cancelled task is refused", func(t *testing.T) {
		task := createTask(t, s, acme.ID, "edge-1")
		_, err := s.CancelTask(t.Context(), acme.ID, task.ID)
		require.NoError(t, err)

		_, err = s.ExpireTask(t.Context(), acme.ID, task.ID, task.CreatedAt.Add(store.TaskDeliveryDeadline))
		require.ErrorIs(t, err, store.ErrInvalidTransition)
	})
}

func TestFailTask(t *testing.T) {
	t.Parallel()

	s := storetest.NewStore(t)
	acme, _ := twoAccounts(t, s)

	t.Run("from blocked", func(t *testing.T) {
		task := createTask(t, s, acme.ID, "edge-1")
		got, err := s.FailTask(t.Context(), acme.ID, task.ID, "could not start the workflow")
		require.NoError(t, err)
		require.Equal(t, store.TaskFailed, got.State)
		require.Equal(t, "could not start the workflow", got.StateReason)
		require.NotNil(t, got.FinishedAt)
	})

	t.Run("from pending is refused", func(t *testing.T) {
		task := createTask(t, s, acme.ID, "edge-1")
		_, err := s.SetTaskWaitState(t.Context(), acme.ID, task.ID, store.TaskPending, "")
		require.NoError(t, err)

		_, err = s.FailTask(t.Context(), acme.ID, task.ID, "nope")
		require.ErrorIs(t, err, store.ErrInvalidTransition)
	})
}

func TestListUnfinishedTaskIDs(t *testing.T) {
	t.Parallel()

	s := storetest.NewStore(t)
	acme, _ := twoAccounts(t, s)

	blocked := createTask(t, s, acme.ID, "edge-1")
	pending := createTask(t, s, acme.ID, "edge-1")
	_, err := s.SetTaskWaitState(t.Context(), acme.ID, pending.ID, store.TaskPending, "")
	require.NoError(t, err)
	cancelled := createTask(t, s, acme.ID, "edge-1")
	_, err = s.CancelTask(t.Context(), acme.ID, cancelled.ID)
	require.NoError(t, err)
	createTask(t, s, acme.ID, "edge-2")

	ids, err := s.ListUnfinishedTaskIDs(t.Context(), acme.ID, "edge-1")
	require.NoError(t, err)
	require.ElementsMatch(t, []string{blocked.ID, pending.ID}, ids)
}

func TestTaskStateFinished(t *testing.T) {
	t.Parallel()

	tests := map[store.TaskState]bool{
		store.TaskBlocked:   false,
		store.TaskPending:   false,
		store.TaskAccepted:  false,
		store.TaskRunning:   false,
		store.TaskSucceeded: true,
		store.TaskFailed:    true,
		store.TaskCancelled: true,
		store.TaskExpired:   true,
	}

	for state, want := range tests {
		t.Run(string(state), func(t *testing.T) {
			require.Equal(t, want, state.Finished())
		})
	}
}

// newTask returns a valid NewTask for the site.
func newTask(accountID, siteID string) store.NewTask {
	return store.NewTask{
		AccountID: accountID,
		SiteID:    siteID,
		Kind:      "restart",
		Params:    json.RawMessage(`{"deployment":"web"}`),
		Manifest:  json.RawMessage(`{"kind":"Job"}`),
		Images:    []string{"example.com/restart:1"},
		Permissions: []store.TaskPermission{
			{Verb: "get", Group: "apps", Resource: "deployments", Name: "web"},
			{Verb: "list", Resource: "pods"},
		},
		CreatedBy:      "user-1",
		CreatedByEmail: "admin@example.com",
	}
}

// createTask creates a task, and the site if the account lacks it.
func createTask(t *testing.T, s *store.Store, accountID, siteID string) *store.Task {
	t.Helper()

	ensureSite(t, s, accountID, siteID)

	task, err := s.CreateTask(t.Context(), newTask(accountID, siteID))
	require.NoError(t, err)

	return task
}

// createTasksInOneTx inserts n tasks in a single transaction, so they share a
// created_at, and returns their IDs. The store has no such operation, so this
// goes around it.
func createTasksInOneTx(t *testing.T, databaseURL, accountID, siteID string, n int) []string {
	t.Helper()

	conn, err := pgx.Connect(t.Context(), databaseURL)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close(context.Background()) })

	tx, err := conn.Begin(t.Context())
	require.NoError(t, err)

	var ids []string
	for range n {
		var id string
		require.NoError(t, tx.QueryRow(t.Context(),
			`INSERT INTO tasks (account_id, site_id, kind, params, manifest, images, permissions, state, created_by)
			 VALUES ($1, $2, 'restart', '{}', '{}', '{}', '[]', 'BLOCKED', 'user-1') RETURNING id::text`,
			accountID, siteID).Scan(&id))
		ids = append(ids, id)
	}

	require.NoError(t, tx.Commit(t.Context()))

	return ids
}

// ensureSite creates the site unless the account already has it.
func ensureSite(t *testing.T, s *store.Store, accountID, siteID string) {
	t.Helper()

	if _, err := s.GetSite(t.Context(), accountID, siteID); err == nil {
		return
	}

	_, err := s.CreateSite(t.Context(), accountID, siteID, "")
	require.NoError(t, err)
}
