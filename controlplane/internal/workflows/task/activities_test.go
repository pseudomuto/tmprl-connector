package task_test

import (
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/pseudomuto/tmprl-connector/controlplane/internal/store"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/store/storetest"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/workflows/task"
)

const testImage = "example.com/restart:1"

func TestMain(m *testing.M) {
	os.Exit(storetest.Run(m))
}

func TestLoadTask(t *testing.T) {
	t.Parallel()

	s := storetest.NewStore(t)
	acct, err := s.CreateAccount(t.Context(), "Acme")
	require.NoError(t, err)
	tk := createTask(t, s, acct.ID, "gcp-1")

	a := &task.Activities{Store: s}

	t.Run("an unfinished task is found", func(t *testing.T) {
		t.Parallel()

		got, err := a.LoadTask(t.Context(), acct.ID, tk.ID)
		require.NoError(t, err)
		require.Equal(t, task.Snapshot{Found: true, CreatedAt: tk.CreatedAt}, got)
	})

	t.Run("a missing task isn't found", func(t *testing.T) {
		t.Parallel()

		got, err := a.LoadTask(t.Context(), acct.ID, testTaskID)
		require.NoError(t, err)
		require.Equal(t, task.Snapshot{}, got)
	})

	t.Run("another account's task isn't found", func(t *testing.T) {
		t.Parallel()

		got, err := a.LoadTask(t.Context(), "othercorp", tk.ID)
		require.NoError(t, err)
		require.False(t, got.Found)
	})
}

func TestLoadTaskFinished(t *testing.T) {
	t.Parallel()

	s := storetest.NewStore(t)
	acct, err := s.CreateAccount(t.Context(), "Acme")
	require.NoError(t, err)
	tk := createTask(t, s, acct.ID, "gcp-1")
	_, err = s.CancelTask(t.Context(), acct.ID, tk.ID)
	require.NoError(t, err)

	got, err := (&task.Activities{Store: s}).LoadTask(t.Context(), acct.ID, tk.ID)
	require.NoError(t, err)
	require.Equal(t, task.Snapshot{Found: true, Finished: true, CreatedAt: tk.CreatedAt}, got)
}

func TestEvaluateTask(t *testing.T) {
	t.Parallel()

	t.Run("a task follows its site from blocked to pending", func(t *testing.T) {
		t.Parallel()

		s := storetest.NewStore(t)
		acct, err := s.CreateAccount(t.Context(), "Acme")
		require.NoError(t, err)
		tk := createTask(t, s, acct.ID, "gcp-1")
		a := &task.Activities{Store: s}

		require.NoError(t, a.EvaluateTask(t.Context(), acct.ID, tk.ID))
		requireState(t, s, acct.ID, tk.ID, store.TaskBlocked, "site hasn't reported yet")

		require.NoError(t, s.RecordSiteStatus(t.Context(), acct.ID, "gcp-1", store.SiteStatus{
			LastContactAt:   time.Now().UTC(),
			OperatorVersion: "v1.2.3",
			TasksEnabled:    true,
			AllowedImages:   []string{testImage},
		}))

		require.NoError(t, a.EvaluateTask(t.Context(), acct.ID, tk.ID))
		requireState(t, s, acct.ID, tk.ID, store.TaskPending, "")
	})

	t.Run("a cancelled task stays cancelled", func(t *testing.T) {
		t.Parallel()

		s := storetest.NewStore(t)
		acct, err := s.CreateAccount(t.Context(), "Acme")
		require.NoError(t, err)
		tk := createTask(t, s, acct.ID, "gcp-1")
		_, err = s.CancelTask(t.Context(), acct.ID, tk.ID)
		require.NoError(t, err)

		require.NoError(t, (&task.Activities{Store: s}).EvaluateTask(t.Context(), acct.ID, tk.ID))
		requireState(t, s, acct.ID, tk.ID, store.TaskCancelled, "")
	})

	t.Run("a missing task isn't an error", func(t *testing.T) {
		t.Parallel()

		s := storetest.NewStore(t)
		acct, err := s.CreateAccount(t.Context(), "Acme")
		require.NoError(t, err)

		require.NoError(t, (&task.Activities{Store: s}).EvaluateTask(t.Context(), acct.ID, testTaskID))
	})
}

func TestExpireTask(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		after time.Duration
		want  store.TaskState
	}{
		{name: "a task 7 days old expires", after: store.TaskDeliveryDeadline, want: store.TaskExpired},
		{name: "a task 1 day old doesn't expire", after: 24 * time.Hour, want: store.TaskBlocked},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			s := storetest.NewStore(t)
			acct, err := s.CreateAccount(t.Context(), "Acme")
			require.NoError(t, err)
			tk := createTask(t, s, acct.ID, "gcp-1")

			a := &task.Activities{
				Store: s,
				Now:   func() time.Time { return tk.CreatedAt.Add(tt.after) },
			}
			require.NoError(t, a.ExpireTask(t.Context(), acct.ID, tk.ID))

			got, err := s.GetTask(t.Context(), acct.ID, tk.ID)
			require.NoError(t, err)
			require.Equal(t, tt.want, got.State)
		})
	}

	t.Run("a missing task isn't an error", func(t *testing.T) {
		t.Parallel()

		s := storetest.NewStore(t)
		acct, err := s.CreateAccount(t.Context(), "Acme")
		require.NoError(t, err)

		require.NoError(t, (&task.Activities{Store: s}).ExpireTask(t.Context(), acct.ID, testTaskID))
	})
}

// createTask creates the site and a BLOCKED task for it that needs
// testImage.
func createTask(t *testing.T, s *store.Store, accountID, siteID string) *store.Task {
	t.Helper()

	_, err := s.CreateSite(t.Context(), accountID, siteID, "")
	require.NoError(t, err)

	tk, err := s.CreateTask(t.Context(), store.NewTask{
		AccountID: accountID,
		SiteID:    siteID,
		Kind:      "noop",
		Params:    json.RawMessage(`{}`),
		Manifest:  json.RawMessage(`{"kind":"Job"}`),
		Images:    []string{testImage},
		CreatedBy: "user-1",
	})
	require.NoError(t, err)

	return tk
}

// requireState checks the task's state and reason in the store.
func requireState(t *testing.T, s *store.Store, accountID, id string, state store.TaskState, reason string) {
	t.Helper()

	got, err := s.GetTask(t.Context(), accountID, id)
	require.NoError(t, err)
	require.Equal(t, state, got.State)
	require.Equal(t, reason, got.StateReason)
}
