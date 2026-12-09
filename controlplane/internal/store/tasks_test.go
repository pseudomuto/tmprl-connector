package store_test

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/require"

	"github.com/pseudomuto/tmprl-connector/controlplane/internal/store"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/store/storetest"
	"github.com/pseudomuto/tmprl-connector/internal/taskstate"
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

	t.Run("a created task keeps its Temporal access", func(t *testing.T) {
		nt := newTask(acme.ID, "edge-1")
		nt.TemporalAccess = true

		task, err := s.CreateTask(t.Context(), nt)
		require.NoError(t, err)
		require.True(t, task.TemporalAccess)

		got, err := s.GetTask(t.Context(), acme.ID, task.ID)
		require.NoError(t, err)
		require.True(t, got.TemporalAccess)

		plain, err := s.CreateTask(t.Context(), newTask(acme.ID, "edge-1"))
		require.NoError(t, err)
		require.False(t, plain.TemporalAccess)

		_, err = s.SetTaskWaitState(t.Context(), acme.ID, task.ID, store.TaskPending, "")
		require.NoError(t, err)
		deliveries, err := s.ListDeliveries(t.Context(), acme.ID, "edge-1", 10)
		require.NoError(t, err)
		require.NotEmpty(t, deliveries)
		require.True(t, deliveries[0].TemporalAccess)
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

	t.Run("an ID with the wrong separators is not found", func(t *testing.T) {
		_, err := s.GetTask(t.Context(), acme.ID, "12345678x1234x1234x1234x123456789012")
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

	t.Run("paging returns every task once, in order, across tied created_at", func(t *testing.T) {
		databaseURL := storetest.NewDatabase(t)
		s := storetest.OpenStore(t, databaseURL)
		_, err := s.Migrate(t.Context())
		require.NoError(t, err)
		acct, err := s.CreateAccount(t.Context(), "Pager")
		require.NoError(t, err)
		_, err = s.CreateSite(t.Context(), acct.ID, "edge-1", "")
		require.NoError(t, err)

		// The two tasks created in one transaction share created_at and sit
		// in the middle, so with a limit of 2 they straddle the page
		// boundary, and with 1 every boundary falls inside or next to them.
		oldest := createTask(t, s, acct.ID, "edge-1")
		tied := insertTasks(t, databaseURL, acct.ID, "edge-1", store.TaskBlocked, 2)
		newest := createTask(t, s, acct.ID, "edge-1")

		all, err := s.ListTasks(t.Context(), acct.ID, store.TaskFilter{Limit: 10})
		require.NoError(t, err)
		require.Len(t, all, 4)
		require.Equal(t, newest.ID, all[0].ID)
		require.Equal(t, oldest.ID, all[3].ID)
		require.Equal(t, all[1].CreatedAt, all[2].CreatedAt, "two tasks created together")
		require.ElementsMatch(t, tied, ids(all[1:3]))
		require.Greater(t, all[1].ID, all[2].ID, "ties break by ID, descending")

		for _, limit := range []int{1, 2, 3} {
			var got []string
			var after *store.TaskCursor
			for range 10 {
				page, err := s.ListTasks(t.Context(), acct.ID, store.TaskFilter{After: after, Limit: limit})
				require.NoError(t, err)
				if len(page) == 0 {
					break
				}

				got = append(got, ids(page)...)
				last := page[len(page)-1]
				after = &store.TaskCursor{CreatedAt: last.CreatedAt, ID: last.ID}
			}

			require.Equal(t, ids(all), got, "limit %d", limit)
		}
	})

	t.Run("a cursor whose ID isn't a canonical UUID is refused", func(t *testing.T) {
		for _, id := range []string{"", "not-a-uuid", "12345678x1234x1234x1234x123456789012"} {
			_, err := s.ListTasks(t.Context(), acme.ID, store.TaskFilter{
				After: &store.TaskCursor{CreatedAt: first.CreatedAt, ID: id},
				Limit: 10,
			})
			require.ErrorIs(t, err, store.ErrInvalidCursor, "ID %q", id)
		}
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

	t.Run("an ID with the wrong separators is not found", func(t *testing.T) {
		_, err := s.SetTaskWaitState(t.Context(), acme.ID, "12345678x1234x1234x1234x123456789012",
			store.TaskPending, "")
		require.ErrorIs(t, err, store.ErrNotFound)
	})
}

func TestCancelTask(t *testing.T) {
	t.Parallel()

	databaseURL := storetest.NewDatabase(t)
	s := storetest.OpenStore(t, databaseURL)
	_, err := s.Migrate(t.Context())
	require.NoError(t, err)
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

	for _, state := range []store.TaskState{store.TaskAccepted, store.TaskRunning} {
		t.Run("a "+string(state)+" task keeps its state and records the request", func(t *testing.T) {
			ensureSite(t, s, acme.ID, "edge-1")
			id := insertTasks(t, databaseURL, acme.ID, "edge-1", state, 1)[0]
			orig, err := s.GetTask(t.Context(), acme.ID, id)
			require.NoError(t, err)

			got, err := s.CancelTask(t.Context(), acme.ID, id)
			require.NoError(t, err)
			require.Equal(t, state, got.State)
			require.NotNil(t, got.CancelRequestedAt)
			require.Nil(t, got.FinishedAt)

			again, err := s.CancelTask(t.Context(), acme.ID, id)
			require.NoError(t, err)
			require.Equal(t, got, again)

			require.NotNil(t, orig.LastReportedAt)
			require.Equal(t, orig.UpdatedAt, got.UpdatedAt)
			require.Equal(t, orig.LastReportedAt, got.LastReportedAt)
		})
	}

	t.Run("a finished task is refused", func(t *testing.T) {
		ensureSite(t, s, acme.ID, "edge-1")
		id := insertTasks(t, databaseURL, acme.ID, "edge-1", store.TaskSucceeded, 1)[0]

		_, err := s.CancelTask(t.Context(), acme.ID, id)
		require.ErrorIs(t, err, store.ErrInvalidTransition)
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

func TestReportTask(t *testing.T) {
	t.Parallel()

	databaseURL := storetest.NewDatabase(t)
	s := storetest.OpenStore(t, databaseURL)
	_, err := s.Migrate(t.Context())
	require.NoError(t, err)
	acme, _ := twoAccounts(t, s)
	ensureSite(t, s, acme.ID, "edge-1")
	ensureSite(t, s, acme.ID, "edge-2")

	// start puts a task for edge-1 in the state.
	start := func(t *testing.T, state store.TaskState) string {
		t.Helper()

		return insertTasks(t, databaseURL, acme.ID, "edge-1", state, 1)[0]
	}

	result := json.RawMessage(`{"ok":true}`)

	legal := []struct {
		from, to store.TaskState
		result   json.RawMessage
	}{
		{store.TaskBlocked, store.TaskAccepted, nil},
		{store.TaskPending, store.TaskAccepted, nil},
		{store.TaskAccepted, store.TaskRunning, nil},
		{store.TaskAccepted, store.TaskSucceeded, result},
		{store.TaskAccepted, store.TaskFailed, result},
		{store.TaskAccepted, store.TaskFailed, nil},
		{store.TaskRunning, store.TaskSucceeded, result},
		{store.TaskRunning, store.TaskFailed, nil},
	}
	for _, tt := range legal {
		t.Run(string(tt.from)+" to "+string(tt.to)+" is recorded", func(t *testing.T) {
			id := start(t, tt.from)

			got, err := s.ReportTask(t.Context(), acme.ID, id, "edge-1",
				store.TaskReport{State: tt.to, Reason: "because", Result: tt.result})
			require.NoError(t, err)
			require.Equal(t, tt.to, got.State)
			require.Equal(t, "because", got.StateReason)

			read, err := s.GetTask(t.Context(), acme.ID, id)
			require.NoError(t, err)
			require.Equal(t, got, read)

			if tt.to.Phase() == taskstate.Finished {
				require.NotNil(t, got.FinishedAt)
			} else {
				require.Nil(t, got.FinishedAt)
			}

			if tt.result != nil {
				require.JSONEq(t, string(tt.result), string(got.Result))
			} else {
				require.Nil(t, got.Result)
			}
		})
	}

	illegal := []struct{ from, to store.TaskState }{
		{store.TaskPending, store.TaskRunning},
		{store.TaskBlocked, store.TaskSucceeded},
		{store.TaskPending, store.TaskFailed},
		{store.TaskPending, store.TaskCancelled},
		{store.TaskRunning, store.TaskAccepted},
		{store.TaskAccepted, store.TaskPending},
		{store.TaskAccepted, store.TaskExpired},
		{store.TaskSucceeded, store.TaskFailed},
		{store.TaskFailed, store.TaskRunning},
		{store.TaskCancelled, store.TaskAccepted},
		{store.TaskExpired, store.TaskAccepted},
	}
	for _, tt := range illegal {
		t.Run(string(tt.from)+" to "+string(tt.to)+" is refused", func(t *testing.T) {
			id := start(t, tt.from)

			_, err := s.ReportTask(t.Context(), acme.ID, id, "edge-1", store.TaskReport{State: tt.to})
			if tt.to == store.TaskPending || tt.to == store.TaskExpired {
				// A state no site can report is refused before the task is read.
				require.ErrorIs(t, err, store.ErrInvalidReport)
			} else {
				require.ErrorIs(t, err, store.ErrInvalidTransition)
			}

			read, err := s.GetTask(t.Context(), acme.ID, id)
			require.NoError(t, err)
			require.Equal(t, tt.from, read.State)
		})
	}

	t.Run("repeating a final state keeps the first result and reason", func(t *testing.T) {
		id := start(t, store.TaskRunning)
		first, err := s.ReportTask(t.Context(), acme.ID, id, "edge-1",
			store.TaskReport{State: store.TaskSucceeded, Reason: "done", Result: result})
		require.NoError(t, err)

		again, err := s.ReportTask(t.Context(), acme.ID, id, "edge-1",
			store.TaskReport{State: store.TaskSucceeded, Reason: "other", Result: json.RawMessage(`{"ok":false}`)})
		require.NoError(t, err)
		require.True(t, again.LastReportedAt.After(*first.LastReportedAt))

		again.LastReportedAt = first.LastReportedAt
		require.Equal(t, first, again)
	})

	t.Run("repeating a non-final state changes nothing", func(t *testing.T) {
		id := start(t, store.TaskAccepted)
		first, err := s.ReportTask(t.Context(), acme.ID, id, "edge-1", store.TaskReport{State: store.TaskRunning})
		require.NoError(t, err)

		again, err := s.ReportTask(t.Context(), acme.ID, id, "edge-1",
			store.TaskReport{State: store.TaskRunning, Reason: "later"})
		require.NoError(t, err)

		again.LastReportedAt = first.LastReportedAt
		require.Equal(t, first, again)
	})

	t.Run("a task re-blocked after delivery can still be accepted", func(t *testing.T) {
		id := start(t, store.TaskBlocked)

		got, err := s.ReportTask(t.Context(), acme.ID, id, "edge-1", store.TaskReport{State: store.TaskAccepted})
		require.NoError(t, err)
		require.Equal(t, store.TaskAccepted, got.State)
	})

	for _, from := range []store.TaskState{store.TaskAccepted, store.TaskRunning} {
		t.Run("cancelled from "+string(from)+" needs a request", func(t *testing.T) {
			id := start(t, from)

			_, err := s.ReportTask(t.Context(), acme.ID, id, "edge-1", store.TaskReport{State: store.TaskCancelled})
			require.ErrorIs(t, err, store.ErrInvalidTransition)

			_, err = s.CancelTask(t.Context(), acme.ID, id)
			require.NoError(t, err)

			got, err := s.ReportTask(t.Context(), acme.ID, id, "edge-1", store.TaskReport{State: store.TaskCancelled})
			require.NoError(t, err)
			require.Equal(t, store.TaskCancelled, got.State)
			require.NotNil(t, got.FinishedAt)
			require.NotNil(t, got.CancelRequestedAt)
		})
	}

	t.Run("another site's task is not found and unchanged", func(t *testing.T) {
		id := start(t, store.TaskAccepted)

		_, err := s.ReportTask(t.Context(), acme.ID, id, "edge-2", store.TaskReport{State: store.TaskRunning})
		require.ErrorIs(t, err, store.ErrNotFound)

		read, err := s.GetTask(t.Context(), acme.ID, id)
		require.NoError(t, err)
		require.Equal(t, store.TaskAccepted, read.State)
	})

	t.Run("another site gets not found whatever it reports", func(t *testing.T) {
		id := start(t, store.TaskSucceeded)

		_, err := s.ReportTask(t.Context(), acme.ID, id, "edge-2", store.TaskReport{State: store.TaskAccepted})
		require.ErrorIs(t, err, store.ErrNotFound)
	})

	t.Run("another account's task is not found", func(t *testing.T) {
		_, globex := twoAccounts(t, s)
		id := start(t, store.TaskAccepted)

		_, err := s.ReportTask(t.Context(), globex.ID, id, "edge-1", store.TaskReport{State: store.TaskRunning})
		require.ErrorIs(t, err, store.ErrNotFound)
	})

	t.Run("unknown and malformed IDs are not found", func(t *testing.T) {
		for _, id := range []string{"00000000-0000-0000-0000-000000000000", "nope"} {
			_, err := s.ReportTask(t.Context(), acme.ID, id, "edge-1", store.TaskReport{State: store.TaskRunning})
			require.ErrorIs(t, err, store.ErrNotFound)
		}
	})

	invalid := map[string]store.TaskReport{
		"a result that is an array":            {State: store.TaskSucceeded, Result: json.RawMessage(`[1,2]`)},
		"a result with a non-final state":      {State: store.TaskRunning, Result: result},
		"a result with a cancelled state":      {State: store.TaskCancelled, Result: result},
		"a reason over 1024 characters":        {State: store.TaskFailed, Reason: strings.Repeat("x", 1025)},
		"a reason over 1024 multibyte letters": {State: store.TaskFailed, Reason: strings.Repeat("é", 1025)},
	}
	for name, r := range invalid {
		t.Run(name+" is invalid", func(t *testing.T) {
			id := start(t, store.TaskRunning)

			_, err := s.ReportTask(t.Context(), acme.ID, id, "edge-1", r)
			require.ErrorIs(t, err, store.ErrInvalidReport)

			read, err := s.GetTask(t.Context(), acme.ID, id)
			require.NoError(t, err)
			require.Equal(t, store.TaskRunning, read.State)
		})
	}

	t.Run("a result of exactly 256 KiB and a 1024 character reason are accepted", func(t *testing.T) {
		id := start(t, store.TaskRunning)

		got, err := s.ReportTask(t.Context(), acme.ID, id, "edge-1", store.TaskReport{
			State: store.TaskSucceeded, Reason: strings.Repeat("é", 1024), Result: bigObject(262144),
		})
		require.NoError(t, err)
		require.JSONEq(t, string(bigObject(262144)), string(got.Result)) // jsonb adds a space
	})

	t.Run("a repeated report moves LastReportedAt and nothing else, postponing the timeout", func(t *testing.T) {
		id := start(t, store.TaskRunning)
		first, err := s.GetTask(t.Context(), acme.ID, id)
		require.NoError(t, err)

		time.Sleep(10 * time.Millisecond)
		again, err := s.ReportTask(t.Context(), acme.ID, id, "edge-1",
			store.TaskReport{State: store.TaskRunning, Reason: "ignored"})
		require.NoError(t, err)
		require.True(t, again.LastReportedAt.After(*first.LastReportedAt))

		want := *first
		want.LastReportedAt = again.LastReportedAt
		require.Equal(t, want, *again)

		_, err = s.TimeOutTask(t.Context(), acme.ID, id, first.LastReportedAt.Add(store.TaskReportTimeout))
		require.ErrorIs(t, err, store.ErrInvalidTransition)
	})

	t.Run("every accepted report sets LastReportedAt", func(t *testing.T) {
		id := start(t, store.TaskPending)

		got, err := s.ReportTask(t.Context(), acme.ID, id, "edge-1", store.TaskReport{State: store.TaskAccepted})
		require.NoError(t, err)
		require.NotNil(t, got.LastReportedAt)

		done, err := s.ReportTask(t.Context(), acme.ID, id, "edge-1", store.TaskReport{State: store.TaskFailed})
		require.NoError(t, err)
		require.True(t, done.LastReportedAt.After(*got.LastReportedAt))
	})

	t.Run("a refused report doesn't set LastReportedAt", func(t *testing.T) {
		id := start(t, store.TaskRunning)
		before, err := s.GetTask(t.Context(), acme.ID, id)
		require.NoError(t, err)

		_, err = s.ReportTask(t.Context(), acme.ID, id, "edge-1", store.TaskReport{State: store.TaskAccepted})
		require.ErrorIs(t, err, store.ErrInvalidTransition)

		after, err := s.GetTask(t.Context(), acme.ID, id)
		require.NoError(t, err)
		require.Equal(t, before, after)
	})

	t.Run("a NUL byte in the reason is invalid, not a database error", func(t *testing.T) {
		id := start(t, store.TaskRunning)

		_, err := s.ReportTask(t.Context(), acme.ID, id, "edge-1",
			store.TaskReport{State: store.TaskFailed, Reason: "bad\x00reason"})
		require.ErrorIs(t, err, store.ErrInvalidReport)
	})

	t.Run("invalid UTF-8 in the reason is invalid, not a database error", func(t *testing.T) {
		id := start(t, store.TaskRunning)

		_, err := s.ReportTask(t.Context(), acme.ID, id, "edge-1",
			store.TaskReport{State: store.TaskFailed, Reason: "bad\xffreason"})
		require.ErrorIs(t, err, store.ErrInvalidReport)
	})

	// pgJSON is what Postgres itself makes of raw as jsonb, so a test can tell
	// the store changed nothing Postgres wouldn't.
	pgJSON := func(t *testing.T, raw string) string {
		t.Helper()

		conn, err := pgx.Connect(t.Context(), databaseURL)
		require.NoError(t, err)
		t.Cleanup(func() { _ = conn.Close(context.Background()) })

		var out string
		require.NoError(t, conn.QueryRow(t.Context(), `SELECT $1::jsonb::text`, raw).Scan(&out))

		return out
	}

	for _, raw := range []string{
		`{"n":9007199254740993}`,
		`{"n":1.7976931348623157e308}`,
		`{"n":4.9e-324}`,
		`{"n":0e-16383}`,
		`{"a":"\\u0000"}`,
		`{"n":1.50,"m":-0.0,"big":123456789012345678901234567890.123456789}`,
	} {
		t.Run("the result "+raw+" is stored as Postgres would store them", func(t *testing.T) {
			id := start(t, store.TaskRunning)

			got, err := s.ReportTask(t.Context(), acme.ID, id, "edge-1",
				store.TaskReport{State: store.TaskSucceeded, Result: json.RawMessage(raw)})
			require.NoError(t, err)
			require.Equal(t, pgJSON(t, raw), string(got.Result))
		})
	}

	t.Run("a result nested exactly 64 levels deep is stored", func(t *testing.T) {
		id := start(t, store.TaskRunning)

		// 64 levels: 63 objects around an empty object at the 64th level.
		raw := strings.Repeat(`{"a":`, 63) + `{}` + strings.Repeat(`}`, 63)
		require.True(t, json.Valid([]byte(raw)))

		got, err := s.ReportTask(t.Context(), acme.ID, id, "edge-1",
			store.TaskReport{State: store.TaskSucceeded, Result: json.RawMessage(raw)})
		require.NoError(t, err)
		require.Equal(t, pgJSON(t, raw), string(got.Result))
	})

	// Postgres refuses these numbers ("value overflows numeric format"), which
	// would be a retryable internal error, so they are refused up front.
	for _, raw := range []string{`{"n":1e-16384}`, `{"n":1e-400}`, `{"n":0e-16384}`, `{"n":0e1073741824}`} {
		t.Run("the unstorable number in "+raw+" is invalid and changes nothing", func(t *testing.T) {
			id := start(t, store.TaskRunning)

			_, err := s.ReportTask(t.Context(), acme.ID, id, "edge-1",
				store.TaskReport{State: store.TaskSucceeded, Result: json.RawMessage(raw)})
			require.ErrorIs(t, err, store.ErrInvalidReport)

			read, err := s.GetTask(t.Context(), acme.ID, id)
			require.NoError(t, err)
			require.Equal(t, store.TaskRunning, read.State)
			require.Nil(t, read.Result)
		})
	}

	t.Run("a lone surrogate in a result value is stored as U+FFFD", func(t *testing.T) {
		id := start(t, store.TaskRunning)

		got, err := s.ReportTask(t.Context(), acme.ID, id, "edge-1",
			store.TaskReport{State: store.TaskSucceeded, Result: json.RawMessage(`{"a":"x\ud800y"}`)})
		require.NoError(t, err)
		require.JSONEq(t, "{\"a\":\"x\ufffdy\"}", string(got.Result))

		read, err := s.GetTask(t.Context(), acme.ID, id)
		require.NoError(t, err)
		require.JSONEq(t, "{\"a\":\"x\ufffdy\"}", string(read.Result))
	})

	t.Run("an empty result is no result", func(t *testing.T) {
		id := start(t, store.TaskRunning)

		got, err := s.ReportTask(t.Context(), acme.ID, id, "edge-1",
			store.TaskReport{State: store.TaskSucceeded, Result: json.RawMessage{}})
		require.NoError(t, err)
		require.Nil(t, got.Result)
	})
}

func TestListDeliveries(t *testing.T) {
	t.Parallel()

	databaseURL := storetest.NewDatabase(t)
	s := storetest.OpenStore(t, databaseURL)
	_, err := s.Migrate(t.Context())
	require.NoError(t, err)
	acme, globex := twoAccounts(t, s)
	ensureSite(t, s, acme.ID, "edge-1")
	ensureSite(t, s, acme.ID, "edge-2")

	var want []string
	for range 3 {
		task := createTask(t, s, acme.ID, "edge-1")
		_, err := s.SetTaskWaitState(t.Context(), acme.ID, task.ID, store.TaskPending, "")
		require.NoError(t, err)
		want = append(want, task.ID)
	}

	createTask(t, s, acme.ID, "edge-1") // BLOCKED
	insertTasks(t, databaseURL, acme.ID, "edge-1", store.TaskAccepted, 1)
	other := createTask(t, s, acme.ID, "edge-2")
	_, err = s.SetTaskWaitState(t.Context(), acme.ID, other.ID, store.TaskPending, "")
	require.NoError(t, err)

	ids := func(tasks []*store.Task) []string {
		out := make([]string, 0, len(tasks))
		for _, task := range tasks {
			out = append(out, task.ID)
		}

		return out
	}

	t.Run("only the site's pending tasks, oldest first", func(t *testing.T) {
		got, err := s.ListDeliveries(t.Context(), acme.ID, "edge-1", 10)
		require.NoError(t, err)
		require.Equal(t, want, ids(got))
		require.Equal(t, newTask(acme.ID, "edge-1").Images, got[0].Images)
		require.NotEmpty(t, got[0].Manifest)
		require.NotEmpty(t, got[0].Permissions)
	})

	t.Run("the limit caps the page", func(t *testing.T) {
		got, err := s.ListDeliveries(t.Context(), acme.ID, "edge-1", 2)
		require.NoError(t, err)
		require.Equal(t, want[:2], ids(got))
	})

	t.Run("another account sees nothing, as an empty slice", func(t *testing.T) {
		got, err := s.ListDeliveries(t.Context(), globex.ID, "edge-1", 10)
		require.NoError(t, err)
		require.NotNil(t, got)
		require.Empty(t, got)
	})

	t.Run("a limit below 1 is refused", func(t *testing.T) {
		_, err := s.ListDeliveries(t.Context(), acme.ID, "edge-1", 0)
		require.Error(t, err)
	})
}

func TestListCancellations(t *testing.T) {
	t.Parallel()

	databaseURL := storetest.NewDatabase(t)
	s := storetest.OpenStore(t, databaseURL)
	_, err := s.Migrate(t.Context())
	require.NoError(t, err)
	acme, globex := twoAccounts(t, s)
	ensureSite(t, s, acme.ID, "edge-1")
	ensureSite(t, s, acme.ID, "edge-2")

	accepted := insertTasks(t, databaseURL, acme.ID, "edge-1", store.TaskAccepted, 1)[0]
	running := insertTasks(t, databaseURL, acme.ID, "edge-1", store.TaskRunning, 1)[0]
	insertTasks(t, databaseURL, acme.ID, "edge-1", store.TaskRunning, 1) // no request
	elsewhere := insertTasks(t, databaseURL, acme.ID, "edge-2", store.TaskRunning, 1)[0]
	finished := insertTasks(t, databaseURL, acme.ID, "edge-1", store.TaskRunning, 1)[0]
	pending := createTask(t, s, acme.ID, "edge-1")

	for _, id := range []string{running, accepted, elsewhere, finished} {
		_, err := s.CancelTask(t.Context(), acme.ID, id)
		require.NoError(t, err)
	}

	_, err = s.ReportTask(t.Context(), acme.ID, finished, "edge-1", store.TaskReport{State: store.TaskCancelled})
	require.NoError(t, err)
	_, err = s.CancelTask(t.Context(), acme.ID, pending.ID) // cancelled outright, not delivered
	require.NoError(t, err)

	t.Run("only the site's delivered tasks with a request, oldest request first", func(t *testing.T) {
		got, err := s.ListCancellations(t.Context(), acme.ID, "edge-1", 10)
		require.NoError(t, err)
		require.Equal(t, []string{running, accepted}, got)
	})

	t.Run("the limit caps the list", func(t *testing.T) {
		got, err := s.ListCancellations(t.Context(), acme.ID, "edge-1", 1)
		require.NoError(t, err)
		require.Equal(t, []string{running}, got)
	})

	t.Run("another account sees nothing, as an empty slice", func(t *testing.T) {
		got, err := s.ListCancellations(t.Context(), globex.ID, "edge-1", 10)
		require.NoError(t, err)
		require.NotNil(t, got)
		require.Empty(t, got)
	})

	t.Run("a limit below 1 is refused", func(t *testing.T) {
		_, err := s.ListCancellations(t.Context(), acme.ID, "edge-1", 0)
		require.Error(t, err)
	})
}

func TestTimeOutTask(t *testing.T) {
	t.Parallel()

	databaseURL := storetest.NewDatabase(t)
	s := storetest.OpenStore(t, databaseURL)
	_, err := s.Migrate(t.Context())
	require.NoError(t, err)
	acme, _ := twoAccounts(t, s)
	ensureSite(t, s, acme.ID, "edge-1")

	for _, state := range []store.TaskState{store.TaskAccepted, store.TaskRunning} {
		t.Run("a "+string(state)+" task fails once the silence reaches the timeout", func(t *testing.T) {
			id := insertTasks(t, databaseURL, acme.ID, "edge-1", state, 1)[0]
			task, err := s.GetTask(t.Context(), acme.ID, id)
			require.NoError(t, err)

			require.NotNil(t, task.LastReportedAt)
			last := *task.LastReportedAt

			_, err = s.TimeOutTask(t.Context(), acme.ID, id, last.Add(store.TaskReportTimeout-time.Second))
			require.ErrorIs(t, err, store.ErrInvalidTransition)

			got, err := s.TimeOutTask(t.Context(), acme.ID, id, last.Add(store.TaskReportTimeout))
			require.NoError(t, err)
			require.Equal(t, store.TaskFailed, got.State)
			require.Equal(t, "site stopped reporting", got.StateReason)
			require.NotNil(t, got.FinishedAt)
		})
	}

	for _, state := range []store.TaskState{store.TaskBlocked, store.TaskPending, store.TaskSucceeded, store.TaskExpired} {
		t.Run("a "+string(state)+" task is refused", func(t *testing.T) {
			id := insertTasks(t, databaseURL, acme.ID, "edge-1", state, 1)[0]

			_, err := s.TimeOutTask(t.Context(), acme.ID, id, time.Now().Add(100*store.TaskReportTimeout))
			require.ErrorIs(t, err, store.ErrInvalidTransition)
		})
	}

	t.Run("an unknown task is not found", func(t *testing.T) {
		_, err := s.TimeOutTask(t.Context(), acme.ID, "00000000-0000-0000-0000-000000000000", time.Now())
		require.ErrorIs(t, err, store.ErrNotFound)
	})
}

func TestListUnfinishedTaskIDs(t *testing.T) {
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
	insertTasks(t, databaseURL, acme.ID, "edge-1", store.TaskSucceeded, 1)
	createTask(t, s, acme.ID, "edge-2")

	ids, err := s.ListUnfinishedTaskIDs(t.Context(), acme.ID, "edge-1")
	require.NoError(t, err)
	require.ElementsMatch(t, []string{blocked.ID, pending.ID, accepted[0], running[0]}, ids)
}

func TestListUnfinishedTasks(t *testing.T) {
	t.Parallel()

	databaseURL := storetest.NewDatabase(t)
	s := storetest.OpenStore(t, databaseURL)
	_, err := s.Migrate(t.Context())
	require.NoError(t, err)
	acme, globex := twoAccounts(t, s)

	var want []store.TaskKey
	for _, acct := range []string{acme.ID, globex.ID} {
		blocked := createTask(t, s, acct, "edge-1")
		pending := createTask(t, s, acct, "edge-1")
		_, err = s.SetTaskWaitState(t.Context(), acct, pending.ID, store.TaskPending, "")
		require.NoError(t, err)
		accepted := insertTasks(t, databaseURL, acct, "edge-1", store.TaskAccepted, 1)
		running := insertTasks(t, databaseURL, acct, "edge-1", store.TaskRunning, 1)

		cancelled := createTask(t, s, acct, "edge-1")
		_, err = s.CancelTask(t.Context(), acct, cancelled.ID)
		require.NoError(t, err)
		for _, state := range []store.TaskState{store.TaskSucceeded, store.TaskFailed, store.TaskExpired} {
			insertTasks(t, databaseURL, acct, "edge-1", state, 1)
		}

		for _, id := range []string{blocked.ID, pending.ID, accepted[0], running[0]} {
			want = append(want, store.TaskKey{AccountID: acct, ID: id})
		}
	}

	// The order the sweeper pages in: account, then task ID.
	slices.SortFunc(want, func(a, b store.TaskKey) int {
		return cmp.Or(cmp.Compare(a.AccountID, b.AccountID), cmp.Compare(a.ID, b.ID))
	})

	// 8 tasks are unfinished, so limits 4 and 8 end on an exact multiple.
	for _, limit := range []int{3, 4, 8} {
		t.Run(fmt.Sprintf("pages of %d cover every unfinished task in order", limit), func(t *testing.T) {
			t.Parallel()

			var (
				got   []store.TaskKey
				after *store.TaskKey
			)
			for {
				page, err := s.ListUnfinishedTasks(t.Context(), after, limit)
				require.NoError(t, err)
				require.LessOrEqual(t, len(page), limit)
				got = append(got, page...)
				if len(page) < limit {
					break
				}

				after = &page[len(page)-1]
			}

			require.Equal(t, want, got)
		})
	}

	t.Run("a page after the last task is empty", func(t *testing.T) {
		t.Parallel()

		got, err := s.ListUnfinishedTasks(t.Context(), &want[len(want)-1], 10)
		require.NoError(t, err)
		require.Empty(t, got)
	})

	t.Run("a cursor ID that isn't a task ID is refused", func(t *testing.T) {
		t.Parallel()

		_, err := s.ListUnfinishedTasks(t.Context(), &store.TaskKey{AccountID: acme.ID, ID: "nope"}, 10)
		require.ErrorIs(t, err, store.ErrInvalidCursor)
	})

	t.Run("a limit out of range is refused", func(t *testing.T) {
		t.Parallel()

		_, err := s.ListUnfinishedTasks(t.Context(), nil, 0)
		require.ErrorContains(t, err, "limit must be from 1")
	})
}

func TestTaskStatesMatchTheSchema(t *testing.T) {
	t.Parallel()

	databaseURL := storetest.NewDatabase(t)
	s := storetest.OpenStore(t, databaseURL)
	_, err := s.Migrate(t.Context())
	require.NoError(t, err)
	acme, _ := twoAccounts(t, s)
	ensureSite(t, s, acme.ID, "edge-1")

	for _, state := range taskstate.All() {
		t.Run(string(state)+" is accepted by the schema", func(t *testing.T) {
			require.Len(t, insertTasks(t, databaseURL, acme.ID, "edge-1", state, 1), 1)
		})
	}

	t.Run("a state taskstate doesn't know is refused by the schema", func(t *testing.T) {
		conn, err := pgx.Connect(t.Context(), databaseURL)
		require.NoError(t, err)
		t.Cleanup(func() { _ = conn.Close(context.Background()) })

		_, err = conn.Exec(t.Context(),
			`INSERT INTO tasks (account_id, site_id, kind, params, manifest, images, permissions, state, created_by)
			 VALUES ($1, 'edge-1', 'restart', '{}', '{}', '{}', '[]', 'BOGUS', 'user-1')`, acme.ID)

		var pgErr *pgconn.PgError
		require.ErrorAs(t, err, &pgErr)
		require.Equal(t, "23514", pgErr.Code)
		require.Equal(t, "tasks_state_check", pgErr.ConstraintName)
	})
}

func TestListingsFollowPhases(t *testing.T) {
	t.Parallel()

	databaseURL := storetest.NewDatabase(t)
	s := storetest.OpenStore(t, databaseURL)
	_, err := s.Migrate(t.Context())
	require.NoError(t, err)
	acme, _ := twoAccounts(t, s)
	ensureSite(t, s, acme.ID, "edge-1")

	idsByState := map[taskstate.State]string{}
	for _, state := range taskstate.All() {
		idsByState[state] = insertTasks(t, databaseURL, acme.ID, "edge-1", state, 1)[0]
	}

	var unfinished, delivered []string
	for state, id := range idsByState {
		if state.Phase() != taskstate.Finished {
			unfinished = append(unfinished, id)
		}

		if state.Phase() == taskstate.Delivered {
			delivered = append(delivered, id)
		}
	}

	t.Run("deliveries are exactly the pending task", func(t *testing.T) {
		tasks, err := s.ListDeliveries(t.Context(), acme.ID, "edge-1", 100)
		require.NoError(t, err)
		require.Len(t, tasks, 1)
		require.Equal(t, idsByState[taskstate.Pending], tasks[0].ID)
	})

	t.Run("cancellations are exactly the delivered tasks once cancelled", func(t *testing.T) {
		// Mark every task of the site as cancel-requested, so only the
		// query's state filter can narrow the listing to delivered tasks.
		conn, err := pgx.Connect(t.Context(), databaseURL)
		require.NoError(t, err)
		t.Cleanup(func() { _ = conn.Close(context.Background()) })

		_, err = conn.Exec(t.Context(),
			`UPDATE tasks SET cancel_requested_at = now() WHERE account_id = $1 AND site_id = 'edge-1'`, acme.ID)
		require.NoError(t, err)

		ids, err := s.ListCancellations(t.Context(), acme.ID, "edge-1", 100)
		require.NoError(t, err)
		require.ElementsMatch(t, delivered, ids)
	})

	t.Run("unfinished listings are exactly the tasks not in a finished phase", func(t *testing.T) {
		ids, err := s.ListUnfinishedTaskIDs(t.Context(), acme.ID, "edge-1")
		require.NoError(t, err)
		require.ElementsMatch(t, unfinished, ids)

		keys, err := s.ListUnfinishedTasks(t.Context(), nil, 100)
		require.NoError(t, err)

		var got []string
		for _, k := range keys {
			got = append(got, k.ID)
		}

		require.ElementsMatch(t, unfinished, got)
	})
}

func TestReportTaskFollowsAllowed(t *testing.T) {
	t.Parallel()

	databaseURL := storetest.NewDatabase(t)
	s := storetest.OpenStore(t, databaseURL)
	_, err := s.Migrate(t.Context())
	require.NoError(t, err)
	acme, _ := twoAccounts(t, s)
	ensureSite(t, s, acme.ID, "edge-1")

	for _, from := range taskstate.All() {
		for _, to := range taskstate.All() {
			for _, requested := range []bool{false, true} {
				if requested && from.Phase() != taskstate.Delivered {
					continue
				}

				name := string(from) + " to " + string(to)
				if requested {
					name += " after a cancel request"
				}

				t.Run(name+" follows taskstate", func(t *testing.T) {
					id := insertTasks(t, databaseURL, acme.ID, "edge-1", from, 1)[0]
					if requested {
						_, err := s.CancelTask(t.Context(), acme.ID, id)
						require.NoError(t, err)
					}

					before, err := s.GetTask(t.Context(), acme.ID, id)
					require.NoError(t, err)

					want := taskstate.Report{State: to}
					_, wantErr := want.Validate()
					if wantErr == nil {
						wantErr = want.Allowed(from, requested)
					}

					got, err := s.ReportTask(t.Context(), acme.ID, id, "edge-1", store.TaskReport{State: to})
					after, readErr := s.GetTask(t.Context(), acme.ID, id)
					require.NoError(t, readErr)

					if wantErr == nil {
						require.NoError(t, err)
						require.Equal(t, to, got.State)

						return
					}

					// Same sentinel as taskstate returns.
					sentinel := taskstate.ErrInvalidTransition
					if errors.Is(wantErr, taskstate.ErrInvalidReport) {
						sentinel = taskstate.ErrInvalidReport
					}

					require.ErrorIs(t, err, sentinel)
					require.Equal(t, before, after)
				})
			}
		}
	}

	t.Run("repeating a final state with another result keeps the first result", func(t *testing.T) {
		id := insertTasks(t, databaseURL, acme.ID, "edge-1", taskstate.Running, 1)[0]
		first, err := s.ReportTask(t.Context(), acme.ID, id, "edge-1",
			store.TaskReport{State: store.TaskSucceeded, Result: json.RawMessage(`{"ok":true}`)})
		require.NoError(t, err)

		time.Sleep(10 * time.Millisecond)

		again, err := s.ReportTask(t.Context(), acme.ID, id, "edge-1",
			store.TaskReport{State: store.TaskSucceeded, Result: json.RawMessage(`{"ok":false}`)})
		require.NoError(t, err)
		require.True(t, again.LastReportedAt.After(*first.LastReportedAt))

		want := *first
		want.LastReportedAt = again.LastReportedAt
		require.Equal(t, want, *again)
	})
}

// bigObject returns a JSON object of exactly n bytes.
func bigObject(n int) json.RawMessage {
	const wrap = len(`{"a":""}`)

	return json.RawMessage(`{"a":"` + strings.Repeat("x", n-wrap) + `"}`)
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

func TestDeliveredTasksNeedAReportTime(t *testing.T) {
	t.Parallel()

	databaseURL := storetest.NewDatabase(t)
	s := storetest.OpenStore(t, databaseURL)
	_, err := s.Migrate(t.Context())
	require.NoError(t, err)
	acme, _ := twoAccounts(t, s)
	ensureSite(t, s, acme.ID, "edge-1")

	// insert adds a task in state with no report time, using its own
	// connection so the subtests can run in parallel.
	insert := func(t *testing.T, state store.TaskState) error {
		t.Helper()

		conn, err := pgx.Connect(t.Context(), databaseURL)
		require.NoError(t, err)
		t.Cleanup(func() { _ = conn.Close(context.Background()) })

		_, err = conn.Exec(t.Context(),
			`INSERT INTO tasks (account_id, site_id, kind, params, manifest, images, permissions, state, created_by,
			                    last_reported_at)
			 VALUES ($1, $2, 'restart', '{}', '{}', '{}', '[]', $3, 'user-1', NULL)`,
			acme.ID, "edge-1", string(state))

		return err
	}

	for _, state := range []store.TaskState{store.TaskAccepted, store.TaskRunning} {
		t.Run("a "+strings.ToLower(string(state))+" task with no report time is refused", func(t *testing.T) {
			t.Parallel()

			var pgErr *pgconn.PgError
			require.ErrorAs(t, insert(t, state), &pgErr)
			require.Equal(t, "23514", pgErr.Code)
			require.Equal(t, "tasks_delivered_have_report_time", pgErr.ConstraintName)
		})
	}

	for _, state := range []store.TaskState{
		store.TaskBlocked, store.TaskPending, store.TaskSucceeded, store.TaskFailed, store.TaskCancelled, store.TaskExpired,
	} {
		t.Run("a "+strings.ToLower(string(state))+" task with no report time is allowed", func(t *testing.T) {
			t.Parallel()

			require.NoError(t, insert(t, state))
		})
	}
}

// insertTasks inserts n tasks in the given state in a single transaction, so
// they share a created_at, and returns their IDs. The store has no such
// operation (and can't create ACCEPTED or RUNNING tasks), so this goes around
// it.
func insertTasks(t *testing.T, databaseURL, accountID, siteID string, state store.TaskState, n int) []string {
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
			`INSERT INTO tasks (account_id, site_id, kind, params, manifest, images, permissions, state, created_by,
			                    last_reported_at)
			 VALUES ($1, $2, 'restart', '{}', '{}', '{}', '[]', $3, 'user-1',
			         CASE WHEN $3 IN ('ACCEPTED', 'RUNNING') THEN now() END) RETURNING id::text`,
			accountID, siteID, string(state)).Scan(&id))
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
