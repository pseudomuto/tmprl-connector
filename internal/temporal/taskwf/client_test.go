package taskwf_test

import (
	"encoding/json"
	"errors"
	"reflect"
	"testing"

	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	enumspb "go.temporal.io/api/enums/v1"
	"go.temporal.io/api/serviceerror"
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/mocks"
	sdktemporal "go.temporal.io/sdk/temporal"

	"github.com/pseudomuto/tmprl-connector/internal/temporal"
	"github.com/pseudomuto/tmprl-connector/internal/temporal/taskwf"
)

func TestClientStart(t *testing.T) {
	t.Parallel()

	t.Run("the task's workflow starts with no input", func(t *testing.T) {
		t.Parallel()

		c := mocks.NewClient(t)
		// Exactly three arguments: any workflow input would be a fourth.
		c.On("ExecuteWorkflow", mock.Anything, client.StartWorkflowOptions{
			ID:                       "task/acmeco/" + taskID,
			TaskQueue:                temporal.TaskQueue,
			WorkflowIDConflictPolicy: enumspb.WORKFLOW_ID_CONFLICT_POLICY_USE_EXISTING,
			WorkflowIDReusePolicy:    enumspb.WORKFLOW_ID_REUSE_POLICY_ALLOW_DUPLICATE,
		}, taskwf.WorkflowType).Return(nil, nil).Once()

		require.NoError(t, taskwf.NewClient(c).Start(t.Context(), "acmeco", taskID))
	})

	t.Run("a failed start is wrapped", func(t *testing.T) {
		t.Parallel()

		boom := errors.New("boom")
		c := mocks.NewClient(t)
		c.On("ExecuteWorkflow", mock.Anything, mock.Anything, taskwf.WorkflowType).Return(nil, boom).Once()

		err := taskwf.NewClient(c).Start(t.Context(), "acmeco", taskID)
		require.ErrorIs(t, err, boom)
		require.ErrorContains(t, err, "starting workflow task/acmeco/"+taskID)
	})
}

func TestClientNudge(t *testing.T) {
	t.Parallel()

	boom := errors.New("boom")

	tests := []struct {
		name    string
		err     error
		wantErr error
	}{
		{name: "a nudge is sent with no payload"},
		{
			name: "a workflow that isn't running isn't an error",
			err:  serviceerror.NewNotFound("workflow execution already completed"),
		},
		{name: "another failure is wrapped", err: boom, wantErr: boom},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			c := mocks.NewClient(t)
			c.On("SignalWorkflow", mock.Anything, "task/acmeco/"+taskID, "", taskwf.NudgeSignal, nil).
				Return(tt.err).Once()

			err := taskwf.NewClient(c).Nudge(t.Context(), "acmeco", taskID)
			if tt.wantErr == nil {
				require.NoError(t, err)
				return
			}

			require.ErrorIs(t, err, tt.wantErr)
			require.ErrorContains(t, err, "nudging workflow task/acmeco/"+taskID)
		})
	}
}

func TestClientReport(t *testing.T) {
	t.Parallel()

	r := taskwf.Report{
		SiteID: "gcp-1",
		State:  "SUCCEEDED",
		Reason: "done",
		Result: json.RawMessage(`{"restarted":3}`),
	}

	// newClient returns a Client whose report update fails with getErr.
	newClient := func(t *testing.T, getErr error) *taskwf.Client {
		t.Helper()

		handle := mocks.NewWorkflowUpdateHandle(t)
		handle.On("Get", mock.Anything, nil).Return(getErr).Once()

		c := mocks.NewClient(t)
		c.On("NewWithStartWorkflowOperation", client.StartWorkflowOptions{
			ID:                       "task/acmeco/" + taskID,
			TaskQueue:                temporal.TaskQueue,
			WorkflowIDConflictPolicy: enumspb.WORKFLOW_ID_CONFLICT_POLICY_USE_EXISTING,
			WorkflowIDReusePolicy:    enumspb.WORKFLOW_ID_REUSE_POLICY_ALLOW_DUPLICATE,
		}, taskwf.WorkflowType).Return(nil).Once()
		c.On("UpdateWithStartWorkflow", mock.Anything, mock.MatchedBy(func(o client.UpdateWithStartWorkflowOptions) bool {
			return o.UpdateOptions.UpdateName == taskwf.ReportUpdate &&
				o.UpdateOptions.WaitForStage == client.WorkflowUpdateStageCompleted &&
				reflect.DeepEqual(o.UpdateOptions.Args, []any{r})
		})).Return(handle, nil).Once()

		return taskwf.NewClient(c)
	}

	t.Run("a report is sent as an update with start", func(t *testing.T) {
		t.Parallel()

		require.NoError(t, newClient(t, nil).Report(t.Context(), "acmeco", taskID, r))
	})

	tests := []struct {
		name    string
		errType string
		want    error
	}{
		{name: "an unknown task is ErrUnknownTask", errType: taskwf.ErrTypeUnknownTask, want: taskwf.ErrUnknownTask},
		{
			name:    "an invalid transition is ErrInvalidTransition",
			errType: taskwf.ErrTypeInvalidTransition,
			want:    taskwf.ErrInvalidTransition,
		},
		{
			name:    "an invalid report is ErrInvalidReport",
			errType: taskwf.ErrTypeInvalidReport,
			want:    taskwf.ErrInvalidReport,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			appErr := sdktemporal.NewNonRetryableApplicationError("rejected", tt.errType, nil)

			err := newClient(t, appErr).Report(t.Context(), "acmeco", taskID, r)
			require.ErrorIs(t, err, tt.want)
		})
	}

	t.Run("another failure is wrapped", func(t *testing.T) {
		t.Parallel()

		boom := errors.New("boom")

		err := newClient(t, boom).Report(t.Context(), "acmeco", taskID, r)
		require.ErrorIs(t, err, boom)
		require.ErrorContains(t, err, "task/acmeco/"+taskID)
		for _, sentinel := range []error{taskwf.ErrUnknownTask, taskwf.ErrInvalidTransition, taskwf.ErrInvalidReport} {
			require.NotErrorIs(t, err, sentinel)
		}
	})

	t.Run("a failed update request is wrapped", func(t *testing.T) {
		t.Parallel()

		boom := errors.New("boom")
		c := mocks.NewClient(t)
		c.On("NewWithStartWorkflowOperation", mock.Anything, taskwf.WorkflowType).Return(nil).Once()
		c.On("UpdateWithStartWorkflow", mock.Anything, mock.Anything).Return(nil, boom).Once()

		err := taskwf.NewClient(c).Report(t.Context(), "acmeco", taskID, r)
		require.ErrorIs(t, err, boom)
		require.ErrorContains(t, err, "task/acmeco/"+taskID)
	})
}
