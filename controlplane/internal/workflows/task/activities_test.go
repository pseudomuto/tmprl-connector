package task_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"
	"go.temporal.io/sdk/converter"
	"go.temporal.io/sdk/temporal"

	"github.com/pseudomuto/tmprl-connector/controlplane/internal/store"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/store/storetest"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/workflows/task"
	"github.com/pseudomuto/tmprl-connector/internal/taskresult"
	"github.com/pseudomuto/tmprl-connector/internal/taskstate"
	"github.com/pseudomuto/tmprl-connector/internal/temporal/taskwf"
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
		require.Equal(t, task.Snapshot{
			Found: true, State: taskstate.Blocked, CreatedAt: tk.CreatedAt, SiteID: tk.SiteID,
		}, got)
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
	require.Equal(t, task.Snapshot{Found: true, State: taskstate.Cancelled, CreatedAt: tk.CreatedAt, SiteID: tk.SiteID}, got)
}

func TestLoadTaskDelivered(t *testing.T) {
	t.Parallel()

	databaseURL, s := newStore(t)
	acct, err := s.CreateAccount(t.Context(), "Acme")
	require.NoError(t, err)
	tk := createTask(t, s, acct.ID, "gcp-1")
	reportedAt := time.Date(2026, time.March, 1, 12, 0, 0, 0, time.Local)
	execSQL(t, databaseURL, `UPDATE tasks SET state = 'ACCEPTED', last_reported_at = $2 WHERE id = $1`, tk.ID, reportedAt)

	got, err := (&task.Activities{Store: s}).LoadTask(t.Context(), acct.ID, tk.ID)
	require.NoError(t, err)
	require.Equal(t, task.Snapshot{
		Found: true, State: taskstate.Accepted, CreatedAt: tk.CreatedAt, LastReportedAt: reportedAt, SiteID: tk.SiteID,
	}, got)
}

func TestLoadTaskReported(t *testing.T) {
	t.Parallel()

	s := storetest.NewStore(t)
	acct, err := s.CreateAccount(t.Context(), "Acme")
	require.NoError(t, err)
	tk := createTask(t, s, acct.ID, "gcp-1")
	reported, err := s.ReportTask(t.Context(), acct.ID, tk.ID, "gcp-1", store.TaskReport{State: store.TaskAccepted})
	require.NoError(t, err)

	got, err := (&task.Activities{Store: s}).LoadTask(t.Context(), acct.ID, tk.ID)
	require.NoError(t, err)
	require.Equal(t, task.Snapshot{
		Found:          true,
		State:          taskstate.Accepted,
		CreatedAt:      tk.CreatedAt,
		LastReportedAt: *reported.LastReportedAt,
		SiteID:         "gcp-1",
	}, got)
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

	t.Run("a task whose site is missing is left unchanged", func(t *testing.T) {
		t.Parallel()

		databaseURL, s := newStore(t)
		acct, err := s.CreateAccount(t.Context(), "Acme")
		require.NoError(t, err)
		tk := createTask(t, s, acct.ID, "gcp-1")
		execSQL(t, databaseURL, `UPDATE tasks SET state_reason = 'unchanged' WHERE id = $1`, tk.ID)

		// The foreign key cascades a site's deletion to its tasks, so delete
		// the site with foreign key triggers off to leave the task behind.
		execSQL(t, databaseURL, `DELETE FROM sites WHERE id = $1`, "gcp-1")
		_, err = s.GetSite(t.Context(), acct.ID, "gcp-1")
		require.ErrorIs(t, err, store.ErrNotFound)

		require.NoError(t, (&task.Activities{Store: s}).EvaluateTask(t.Context(), acct.ID, tk.ID))
		requireState(t, s, acct.ID, tk.ID, store.TaskBlocked, "unchanged")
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

func TestRecordReport(t *testing.T) {
	t.Parallel()

	t.Run("an accepted report moves the task", func(t *testing.T) {
		t.Parallel()

		s := storetest.NewStore(t)
		acct, err := s.CreateAccount(t.Context(), "Acme")
		require.NoError(t, err)
		tk := createTask(t, s, acct.ID, "gcp-1")
		a := &task.Activities{Store: s}

		require.NoError(t, a.RecordReport(t.Context(), acct.ID, tk.ID, taskwf.Report{
			SiteID: "gcp-1", State: store.TaskAccepted, Reason: "on it",
		}))
		requireState(t, s, acct.ID, tk.ID, store.TaskAccepted, "on it")
	})

	tests := []struct {
		name    string
		taskID  string
		report  taskwf.Report
		errType string
	}{
		{
			name:    "a missing task is UnknownTask",
			taskID:  testTaskID,
			report:  taskwf.Report{SiteID: "gcp-1", State: store.TaskAccepted},
			errType: taskwf.ErrTypeUnknownTask,
		},
		{
			name:    "another site's task is UnknownTask",
			report:  taskwf.Report{SiteID: "gcp-2", State: store.TaskAccepted},
			errType: taskwf.ErrTypeUnknownTask,
		},
		{
			name:    "an illegal move is InvalidTransition",
			report:  taskwf.Report{SiteID: "gcp-1", State: store.TaskSucceeded},
			errType: taskwf.ErrTypeInvalidTransition,
		},
		{
			name: "a result that isn't an object is InvalidReport",
			report: taskwf.Report{
				SiteID: "gcp-1", State: store.TaskSucceeded, Result: []byte(`[1]`),
			},
			errType: taskwf.ErrTypeInvalidReport,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			s := storetest.NewStore(t)
			acct, err := s.CreateAccount(t.Context(), "Acme")
			require.NoError(t, err)
			tk := createTask(t, s, acct.ID, "gcp-1")
			_, err = s.CreateSite(t.Context(), acct.ID, "gcp-2", "")
			require.NoError(t, err)

			id := tt.taskID
			if id == "" {
				id = tk.ID
			}

			err = (&task.Activities{Store: s}).RecordReport(t.Context(), acct.ID, id, tt.report)
			appErr, ok := errors.AsType[*temporal.ApplicationError](err)
			require.True(t, ok, "want an application error, got %v", err)
			require.Equal(t, tt.errType, appErr.Type())
			require.True(t, appErr.NonRetryable())
			requireState(t, s, acct.ID, tk.ID, tk.State, tk.StateReason)
		})
	}
}

// TestRecordReportThroughTemporal sends a result the operator accepts
// through Temporal's default data converter the way the report update and
// the RecordReport activity carry it, and checks the store takes it: the
// payload must keep the result's bytes, not re-encode them with HTML
// escaping, which would push an '&'-heavy result past the size limit.
func TestRecordReportThroughTemporal(t *testing.T) {
	t.Parallel()

	const limit = 256 * 1024
	prefix, suffix := `{"a":"`, `"}`
	raw := []byte(prefix + strings.Repeat("&<>", (limit-len(prefix)-len(suffix))/3) + suffix)
	_, err := taskresult.Normalize(raw)
	require.NoError(t, err, "the operator must accept the result")
	require.Greater(t, len(raw), limit-3)

	s := storetest.NewStore(t)
	acct, err := s.CreateAccount(t.Context(), "Acme")
	require.NoError(t, err)
	tk := createTask(t, s, acct.ID, "gcp-1")
	a := &task.Activities{Store: s}

	require.NoError(t, a.RecordReport(t.Context(), acct.ID, tk.ID, taskwf.Report{
		SiteID: "gcp-1", State: store.TaskAccepted,
	}))

	dc := converter.GetDefaultDataConverter()

	// The update's one argument is the report.
	payloads, err := dc.ToPayloads(taskwf.Report{SiteID: "gcp-1", State: store.TaskSucceeded, Result: raw})
	require.NoError(t, err)

	var update taskwf.Report
	require.NoError(t, dc.FromPayloads(payloads, &update))

	// The activity's input is the account, the task, and the report.
	payloads, err = dc.ToPayloads(acct.ID, tk.ID, update)
	require.NoError(t, err)

	var (
		accountID, taskID string
		report            taskwf.Report
	)
	require.NoError(t, dc.FromPayloads(payloads, &accountID, &taskID, &report))
	require.Len(t, report.Result, len(raw), "the result must not grow in the payloads")
	require.Equal(t, raw, report.Result, "the result's bytes must survive the payloads")

	require.NoError(t, a.RecordReport(t.Context(), accountID, taskID, report))

	got, err := s.GetTask(t.Context(), acct.ID, tk.ID)
	require.NoError(t, err)
	require.Equal(t, store.TaskSucceeded, got.State)
	require.JSONEq(t, string(raw), string(got.Result))
}

func TestTimeOutTask(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		after  time.Duration
		want   store.TaskState
		reason string
	}{
		{
			name:   "a task silent for 24 hours fails",
			after:  store.TaskReportTimeout,
			want:   store.TaskFailed,
			reason: "site stopped reporting",
		},
		{name: "a task silent for 23 hours doesn't fail", after: 23 * time.Hour, want: store.TaskAccepted},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			s := storetest.NewStore(t)
			acct, err := s.CreateAccount(t.Context(), "Acme")
			require.NoError(t, err)
			tk := createTask(t, s, acct.ID, "gcp-1")
			reported, err := s.ReportTask(t.Context(), acct.ID, tk.ID, "gcp-1",
				store.TaskReport{State: store.TaskAccepted})
			require.NoError(t, err)

			a := &task.Activities{
				Store: s,
				Now:   func() time.Time { return reported.LastReportedAt.Add(tt.after) },
			}
			require.NoError(t, a.TimeOutTask(t.Context(), acct.ID, tk.ID))
			requireState(t, s, acct.ID, tk.ID, tt.want, tt.reason)
		})
	}

	t.Run("a missing task isn't an error", func(t *testing.T) {
		t.Parallel()

		s := storetest.NewStore(t)
		acct, err := s.CreateAccount(t.Context(), "Acme")
		require.NoError(t, err)

		require.NoError(t, (&task.Activities{Store: s}).TimeOutTask(t.Context(), acct.ID, testTaskID))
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

// newStore returns a migrated store on a new database and the database's
// URL, for tests that need to go around the store.
func newStore(t *testing.T) (string, *store.Store) {
	t.Helper()

	databaseURL := storetest.NewDatabase(t)
	s := storetest.OpenStore(t, databaseURL)
	_, err := s.Migrate(t.Context())
	require.NoError(t, err)

	return databaseURL, s
}

// execSQL runs sql on databaseURL with foreign key triggers off
// (session_replication_role replica), to set up rows the store can't
// produce.
func execSQL(t *testing.T, databaseURL, sql string, args ...any) {
	t.Helper()

	conn, err := pgx.Connect(t.Context(), databaseURL)
	require.NoError(t, err)
	defer func() { _ = conn.Close(context.Background()) }()

	_, err = conn.Exec(t.Context(), `SET session_replication_role = replica`)
	require.NoError(t, err)
	tag, err := conn.Exec(t.Context(), sql, args...)
	require.NoError(t, err)
	require.Equal(t, int64(1), tag.RowsAffected())
}

// requireState checks the task's state and reason in the store.
func requireState(t *testing.T, s *store.Store, accountID, id string, state store.TaskState, reason string) {
	t.Helper()

	got, err := s.GetTask(t.Context(), accountID, id)
	require.NoError(t, err)
	require.Equal(t, state, got.State)
	require.Equal(t, reason, got.StateReason)
}
