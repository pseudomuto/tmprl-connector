package sitewf_test

import (
	"errors"
	"reflect"
	"testing"

	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/mocks"
	sdktemporal "go.temporal.io/sdk/temporal"

	"github.com/pseudomuto/tmprl-connector/internal/temporal/sitewf"
)

func TestClientHeartbeat(t *testing.T) {
	t.Parallel()

	hb := sitewf.Heartbeat{OperatorVersion: "v1.2.3", TasksEnabled: true}

	// newClient returns a Client whose heartbeat update completes with
	// result, or fails with getErr.
	newClient := func(t *testing.T, result sitewf.HeartbeatResult, getErr error) *sitewf.Client {
		t.Helper()

		handle := mocks.NewWorkflowUpdateHandle(t)
		handle.On("Get", mock.Anything, mock.Anything).Run(func(args mock.Arguments) {
			*args.Get(1).(*sitewf.HeartbeatResult) = result
		}).Return(getErr).Once()

		c := mocks.NewClient(t)
		c.On("NewWithStartWorkflowOperation", mock.Anything, sitewf.WorkflowType).Return(nil).Once()
		c.On("UpdateWithStartWorkflow", mock.Anything, mock.MatchedBy(func(o client.UpdateWithStartWorkflowOptions) bool {
			return o.UpdateOptions.UpdateName == sitewf.HeartbeatUpdate &&
				reflect.DeepEqual(o.UpdateOptions.Args, []any{hb})
		})).Return(handle, nil).Once()

		return sitewf.NewClient(c)
	}

	t.Run("a heartbeat returns the update's result", func(t *testing.T) {
		t.Parallel()

		want := sitewf.HeartbeatResult{
			Tasks:  []sitewf.Delivery{{ID: "task-1", Kind: "restart"}},
			Cancel: []string{"task-0"},
		}

		got, err := newClient(t, want, nil).Heartbeat(t.Context(), "acmeco", "gcp-1", hb)
		require.NoError(t, err)
		require.Equal(t, &want, got)
	})

	t.Run("an unknown site is ErrUnknownSite", func(t *testing.T) {
		t.Parallel()

		unknown := sdktemporal.NewNonRetryableApplicationError("gone", sitewf.ErrTypeUnknownSite, nil)

		got, err := newClient(t, sitewf.HeartbeatResult{}, unknown).Heartbeat(t.Context(), "acmeco", "gcp-1", hb)
		require.ErrorIs(t, err, sitewf.ErrUnknownSite)
		require.Nil(t, got)
	})

	t.Run("another failure is wrapped", func(t *testing.T) {
		t.Parallel()

		boom := errors.New("boom")

		got, err := newClient(t, sitewf.HeartbeatResult{}, boom).Heartbeat(t.Context(), "acmeco", "gcp-1", hb)
		require.ErrorIs(t, err, boom)
		require.ErrorContains(t, err, "site/acmeco/gcp-1")
		require.Nil(t, got)
	})
}
