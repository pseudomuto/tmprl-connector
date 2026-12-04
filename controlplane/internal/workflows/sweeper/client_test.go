package sweeper_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/go-logr/logr"
	"github.com/go-logr/logr/funcr"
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

func TestClientRun(t *testing.T) {
	t.Parallel()

	t.Run("starts at once and again every interval", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			c := mocks.NewClient(t)
			c.On("ExecuteWorkflow", mock.Anything, mock.Anything, sweeper.WorkflowType).Return(nil, nil)

			stop := runSweeper(t, c, logr.Discard())

			synctest.Wait()
			c.AssertNumberOfCalls(t, "ExecuteWorkflow", 1)

			// Each later start restarts a sweeper that was terminated since
			// the last one (USE_EXISTING, ALLOW_DUPLICATE).
			time.Sleep(time.Minute)
			synctest.Wait()
			c.AssertNumberOfCalls(t, "ExecuteWorkflow", 2)

			time.Sleep(time.Minute)
			synctest.Wait()
			c.AssertNumberOfCalls(t, "ExecuteWorkflow", 3)

			stop()
		})
	})

	t.Run("a failed start is logged and retried next interval", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			c := mocks.NewClient(t)
			c.On("ExecuteWorkflow", mock.Anything, mock.Anything, sweeper.WorkflowType).
				Return(nil, errors.New("boom")).Once()
			c.On("ExecuteWorkflow", mock.Anything, mock.Anything, sweeper.WorkflowType).Return(nil, nil)

			var (
				mu   sync.Mutex
				logs []string
			)
			log := funcr.New(func(prefix, args string) {
				mu.Lock()
				defer mu.Unlock()

				logs = append(logs, args)
			}, funcr.Options{})

			stop := runSweeper(t, c, log)

			synctest.Wait()
			c.AssertNumberOfCalls(t, "ExecuteWorkflow", 1)
			mu.Lock()
			require.Len(t, logs, 1)
			require.Contains(t, logs[0], "boom")
			mu.Unlock()

			time.Sleep(time.Minute)
			synctest.Wait()
			c.AssertNumberOfCalls(t, "ExecuteWorkflow", 2)

			stop()
			mu.Lock()
			require.Len(t, logs, 1)
			mu.Unlock()
		})
	})

	t.Run("canceling the context stops it", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			c := mocks.NewClient(t)
			c.On("ExecuteWorkflow", mock.Anything, mock.Anything, sweeper.WorkflowType).Return(nil, nil)

			stop := runSweeper(t, c, logr.Discard())
			synctest.Wait()

			// stop returns only once Run has; synctest.Test fails if any
			// goroutine it started is still around.
			stop()

			time.Sleep(time.Hour)
			c.AssertNumberOfCalls(t, "ExecuteWorkflow", 1)
		})
	})
}

// runSweeper runs Client.Run on c with a one minute interval in a goroutine
// and returns a function that cancels it and waits for it to return.
func runSweeper(t *testing.T, c *mocks.Client, log logr.Logger) func() {
	t.Helper()

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		sweeper.NewClient(c).Run(ctx, time.Minute, log)
	}()

	return func() {
		cancel()
		<-done
	}
}
