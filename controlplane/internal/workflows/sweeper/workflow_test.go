package sweeper_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/testsuite"
	"go.temporal.io/sdk/workflow"

	"github.com/pseudomuto/tmprl-connector/controlplane/internal/workflows/sweeper"
)

// harness runs the sweeper workflow in a test environment with SweepTasks
// mocked, recording when each attempt ran.
type harness struct {
	env *testsuite.TestWorkflowEnvironment

	mu sync.Mutex
	// sweeps are the times SweepTasks ran, by the test clock.
	sweeps []time.Time
	// fail is what the nth SweepTasks call (from 1) returns.
	fail func(n int) error
}

func TestWorkflow(t *testing.T) {
	t.Parallel()

	t.Run("sweeps at once and then every five minutes", func(t *testing.T) {
		t.Parallel()

		h := newHarness()
		h.run(12 * time.Minute)

		require.True(t, temporal.IsCanceledError(h.env.GetWorkflowError()),
			"want canceled, got %v", h.env.GetWorkflowError())
		require.Len(t, h.sweeps, 3)
		require.Equal(t, 5*time.Minute, h.sweeps[1].Sub(h.sweeps[0]))
		require.Equal(t, 5*time.Minute, h.sweeps[2].Sub(h.sweeps[1]))
	})

	t.Run("a failed sweep isn't retried and sweeping goes on", func(t *testing.T) {
		t.Parallel()

		h := newHarness()
		h.fail = func(n int) error {
			if n == 1 {
				return errors.New("boom")
			}

			return nil
		}
		h.run(7 * time.Minute)

		require.True(t, temporal.IsCanceledError(h.env.GetWorkflowError()),
			"want canceled, got %v", h.env.GetWorkflowError())
		require.Len(t, h.sweeps, 2)
		require.Equal(t, 5*time.Minute, h.sweeps[1].Sub(h.sweeps[0]))
	})

	t.Run("continues as new with no input when suggested", func(t *testing.T) {
		t.Parallel()

		h := newHarness()
		h.env.RegisterDelayedCallback(func() {
			h.env.SetContinueAsNewSuggested(true)
		}, time.Minute)
		h.run(time.Hour)

		canErr, ok := errors.AsType[*workflow.ContinueAsNewError](h.env.GetWorkflowError())
		require.True(t, ok, "want continue-as-new, got %v", h.env.GetWorkflowError())
		require.Equal(t, sweeper.WorkflowType, canErr.WorkflowType.Name)
		require.Nil(t, canErr.Input)
		// It finishes the interval it's in rather than sweeping again early.
		require.Len(t, h.sweeps, 1)
	})
}

// newHarness returns a harness whose sweeps all succeed until the test sets
// fail.
func newHarness() *harness {
	var suite testsuite.WorkflowTestSuite
	env := suite.NewTestWorkflowEnvironment()
	env.SetStartWorkflowOptions(client.StartWorkflowOptions{ID: sweeper.WorkflowID})

	h := &harness{env: env, fail: func(int) error { return nil }}
	a := &sweeper.Activities{}
	sweeper.Register(env, a)

	env.OnActivity(a.SweepTasks, mock.Anything).Return(func(context.Context) error {
		h.mu.Lock()
		defer h.mu.Unlock()

		h.sweeps = append(h.sweeps, h.env.Now())

		return h.fail(len(h.sweeps))
	})

	return h
}

// run executes the workflow, canceling it after d if it's still running.
func (h *harness) run(d time.Duration) {
	h.env.RegisterDelayedCallback(h.env.CancelWorkflow, d)
	h.env.ExecuteWorkflow(sweeper.WorkflowType)
}
