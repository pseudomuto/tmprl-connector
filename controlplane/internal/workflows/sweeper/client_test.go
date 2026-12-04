package sweeper_test

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	enumspb "go.temporal.io/api/enums/v1"
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/mocks"

	"github.com/pseudomuto/tmprl-connector/controlplane/internal/workflows/sweeper"
	"github.com/pseudomuto/tmprl-connector/internal/temporal"
)

func TestClientStart(t *testing.T) {
	t.Parallel()

	t.Run("the sweeper starts with no input, once per namespace", func(t *testing.T) {
		t.Parallel()

		c := mocks.NewClient(t)
		// Exactly three arguments: any workflow input would be a fourth.
		c.On("ExecuteWorkflow", mock.Anything, client.StartWorkflowOptions{
			ID:                       sweeper.WorkflowID,
			TaskQueue:                temporal.TaskQueue,
			WorkflowIDConflictPolicy: enumspb.WORKFLOW_ID_CONFLICT_POLICY_USE_EXISTING,
			WorkflowIDReusePolicy:    enumspb.WORKFLOW_ID_REUSE_POLICY_ALLOW_DUPLICATE,
		}, sweeper.WorkflowType).Return(nil, nil).Once()

		require.NoError(t, sweeper.NewClient(c).Start(t.Context()))
	})

	t.Run("a failed start is wrapped", func(t *testing.T) {
		t.Parallel()

		boom := errors.New("boom")
		c := mocks.NewClient(t)
		c.On("ExecuteWorkflow", mock.Anything, mock.Anything, sweeper.WorkflowType).Return(nil, boom).Once()

		err := sweeper.NewClient(c).Start(t.Context())
		require.ErrorIs(t, err, boom)
		require.ErrorContains(t, err, "starting workflow "+sweeper.WorkflowID)
	})
}
