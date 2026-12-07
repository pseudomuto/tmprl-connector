package task_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/testsuite"

	"github.com/pseudomuto/tmprl-connector/controlplane/internal/store"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/store/storetest"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/workflows/task"
	"github.com/pseudomuto/tmprl-connector/internal/taskstate"
	"github.com/pseudomuto/tmprl-connector/internal/temporal/taskwf"
)

func TestReportsThroughTheWorkflow(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		report taskwf.Report
		err    error
		want   taskstate.State
	}{
		{
			name:   "the owning site's valid report is recorded",
			report: taskwf.Report{SiteID: "gcp-1", State: taskstate.Accepted},
			want:   store.TaskAccepted,
		},
		{
			name:   "another site's report is refused as an unknown task",
			report: taskwf.Report{SiteID: "gcp-2", State: taskstate.Accepted},
			err:    taskwf.ErrUnknownTask,
			want:   store.TaskPending,
		},
		{
			name:   "a move the task's state doesn't allow is refused as an invalid transition",
			report: taskwf.Report{SiteID: "gcp-1", State: taskstate.Running},
			err:    taskwf.ErrInvalidTransition,
			want:   store.TaskPending,
		},
		{
			name:   "a result on a non-final state is refused as an invalid report",
			report: taskwf.Report{SiteID: "gcp-1", State: taskstate.Accepted, Result: []byte(`{"a":1}`)},
			err:    taskwf.ErrInvalidReport,
			want:   store.TaskPending,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			s := storetest.NewStore(t)
			acct, err := s.CreateAccount(t.Context(), "Acme")
			require.NoError(t, err)
			tk := createTask(t, s, acct.ID, "gcp-1")

			// A site that allows the task's image, so the workflow's own
			// evaluation keeps the task PENDING.
			require.NoError(t, s.RecordSiteStatus(t.Context(), acct.ID, "gcp-1", store.SiteStatus{
				LastContactAt:   time.Now().UTC(),
				OperatorVersion: "v1.2.3",
				TasksEnabled:    true,
				AllowedImages:   []string{testImage},
			}))
			_, err = s.SetTaskWaitState(t.Context(), acct.ID, tk.ID, store.TaskPending, "")
			require.NoError(t, err)

			var suite testsuite.WorkflowTestSuite
			env := suite.NewTestWorkflowEnvironment()
			env.SetStartWorkflowOptions(client.StartWorkflowOptions{ID: taskwf.WorkflowID(acct.ID, tk.ID)})
			task.Register(env, &task.Activities{Store: s})

			var (
				done      bool
				updateErr error
			)
			env.RegisterDelayedCallback(func() {
				env.UpdateWorkflow(taskwf.ReportUpdate, "", &testsuite.TestUpdateCallback{
					OnReject:   func(err error) { done, updateErr = true, err },
					OnComplete: func(_ any, err error) { done, updateErr = true, err },
				}, tt.report)
			}, time.Minute)
			env.RegisterDelayedCallback(env.CancelWorkflow, time.Hour)

			env.ExecuteWorkflow(taskwf.WorkflowType)
			require.True(t, env.IsWorkflowCompleted())
			require.True(t, done, "the report update never finished")

			if tt.err == nil {
				require.NoError(t, updateErr)
			} else {
				require.Equal(t, tt.err, taskwf.Rejection(updateErr), "update error: %v", updateErr)
			}

			got, err := s.GetTask(t.Context(), acct.ID, tk.ID)
			require.NoError(t, err)
			require.Equal(t, tt.want, got.State)
		})
	}
}
