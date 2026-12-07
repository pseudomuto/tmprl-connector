package task_test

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

	"github.com/pseudomuto/tmprl-connector/controlplane/internal/store"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/workflows/task"
	"github.com/pseudomuto/tmprl-connector/internal/taskstate"
	"github.com/pseudomuto/tmprl-connector/internal/temporal/taskwf"
)

const testTaskID = "0b7c9f6e-3a52-4d1e-9c2a-6f1e8d4b5a73"

type (
	// harness runs the task workflow in a test environment with its
	// activities mocked, recording when each was called.
	harness struct {
		t   *testing.T
		env *testsuite.TestWorkflowEnvironment

		mu sync.Mutex
		// load answers the nth LoadTask call (from 1), given the time of the
		// call and how many ExpireTask calls came before it. It's called
		// holding mu, so it can read the other calls.
		load      func(n int, now time.Time, expires int) task.Snapshot
		loads     []call
		evaluates []call
		expires   []call
		timeouts  []call
		reports   []reportCall

		// reportErr is what RecordReport returns, and reportDelay how long
		// each attempt takes.
		reportErr   error
		reportDelay time.Duration
	}

	// reportCall is one RecordReport invocation.
	reportCall struct {
		call
		report taskwf.Report
	}

	// sent is the outcome of a report update, filled in once it's done.
	sent struct {
		done bool
		err  error
		// at is when the update finished, by the test clock.
		at time.Time
	}

	// call is one activity invocation and when it happened.
	call struct {
		accountID string
		taskID    string
		at        time.Time
	}
)

func TestWorkflow(t *testing.T) {
	t.Parallel()

	t.Run("no row ends without evaluating", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t, taskwf.WorkflowID("acmeco", testTaskID))
		h.load = func(int, time.Time, int) task.Snapshot { return task.Snapshot{} }
		h.run()

		require.True(t, h.env.IsWorkflowCompleted())
		require.NoError(t, h.env.GetWorkflowError())
		require.Len(t, h.loads, 1)
		require.Equal(t, "acmeco", h.loads[0].accountID)
		require.Equal(t, testTaskID, h.loads[0].taskID)
		require.Empty(t, h.evaluates)
		require.Empty(t, h.expires)
	})

	t.Run("a finished task ends", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t, taskwf.WorkflowID("acmeco", testTaskID))
		h.load = func(_ int, now time.Time, _ int) task.Snapshot {
			return task.Snapshot{Found: true, State: taskstate.Succeeded, CreatedAt: now}
		}
		h.run()

		require.True(t, h.env.IsWorkflowCompleted())
		require.NoError(t, h.env.GetWorkflowError())
		require.Len(t, h.loads, 1)
		require.Empty(t, h.evaluates)
		require.Empty(t, h.expires)
	})

	t.Run("a task in an unknown state fails the workflow", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t, taskwf.WorkflowID("acmeco", testTaskID))
		h.load = func(_ int, now time.Time, _ int) task.Snapshot {
			return task.Snapshot{Found: true, CreatedAt: now}
		}
		h.run()

		require.True(t, h.env.IsWorkflowCompleted())
		require.ErrorContains(t, h.env.GetWorkflowError(), "unknown state")
		require.Len(t, h.loads, 1)
		require.Empty(t, h.evaluates)
		require.Empty(t, h.expires)
		require.Empty(t, h.timeouts)
	})

	t.Run("each nudge re-evaluates", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t, taskwf.WorkflowID("acmeco", testTaskID))
		var created time.Time
		h.load = func(n int, now time.Time, _ int) task.Snapshot {
			if n == 1 {
				created = now
			}

			state := taskstate.Pending
			if n > 3 {
				state = taskstate.Succeeded
			}

			return task.Snapshot{Found: true, State: state, CreatedAt: created}
		}
		h.nudge(time.Minute)
		h.nudge(2 * time.Minute)
		h.nudge(3 * time.Minute)
		h.run()

		require.True(t, h.env.IsWorkflowCompleted())
		require.NoError(t, h.env.GetWorkflowError())
		require.Len(t, h.loads, 4)
		require.Len(t, h.evaluates, 3)
		for _, c := range h.evaluates {
			require.Equal(t, "acmeco", c.accountID)
			require.Equal(t, testTaskID, c.taskID)
		}
		require.Empty(t, h.expires)
	})

	t.Run("nudges that arrive together re-evaluate once", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t, taskwf.WorkflowID("acmeco", testTaskID))
		var created time.Time
		h.load = func(n int, now time.Time, _ int) task.Snapshot {
			if n == 1 {
				created = now
			}

			state := taskstate.Pending
			if n > 2 {
				state = taskstate.Succeeded
			}

			return task.Snapshot{Found: true, State: state, CreatedAt: created}
		}
		h.env.RegisterDelayedCallback(func() {
			// Buffer two nudges, then deliver all three in one workflow task.
			h.env.SignalWorkflowSkippingWorkflowTask(taskwf.NudgeSignal, nil)
			h.env.SignalWorkflowSkippingWorkflowTask(taskwf.NudgeSignal, nil)
			h.env.SignalWorkflow(taskwf.NudgeSignal, nil)
		}, time.Minute)
		// Ends the workflow if the extra nudges weren't drained.
		h.nudge(2 * time.Minute)
		h.run()

		require.True(t, h.env.IsWorkflowCompleted())
		require.NoError(t, h.env.GetWorkflowError())
		require.Len(t, h.evaluates, 2)
		require.Equal(t, created.Add(2*time.Minute), h.loads[2].at)
	})

	t.Run("the deadline expires the task", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t, taskwf.WorkflowID("acmeco", testTaskID))
		var created time.Time
		h.load = func(n int, now time.Time, expires int) task.Snapshot {
			if n == 1 {
				created = now
			}

			state := taskstate.Pending
			if expires > 0 {
				state = taskstate.Succeeded
			}

			return task.Snapshot{Found: true, State: state, CreatedAt: created}
		}
		h.run()

		require.True(t, h.env.IsWorkflowCompleted())
		require.NoError(t, h.env.GetWorkflowError())
		require.Len(t, h.expires, 1)
		require.Equal(t, created.Add(store.TaskDeliveryDeadline+time.Minute), h.expires[0].at)
		require.Equal(t, "acmeco", h.expires[0].accountID)
		require.Equal(t, testTaskID, h.expires[0].taskID)
		require.Len(t, h.loads, 2)
		require.Len(t, h.evaluates, 1)
	})

	t.Run("too early to expire waits a minute", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t, taskwf.WorkflowID("acmeco", testTaskID))
		var created time.Time
		h.load = func(n int, now time.Time, expires int) task.Snapshot {
			if n == 1 {
				created = now
			}

			// The first expiry finds the task not yet due; the second
			// expires it.
			state := taskstate.Pending
			if expires > 1 {
				state = taskstate.Succeeded
			}

			return task.Snapshot{Found: true, State: state, CreatedAt: created}
		}
		h.run()

		require.True(t, h.env.IsWorkflowCompleted())
		require.NoError(t, h.env.GetWorkflowError())
		require.Len(t, h.expires, 2)
		require.Equal(t, time.Minute, h.expires[1].at.Sub(h.expires[0].at))
		require.Len(t, h.loads, 3)
		require.Len(t, h.evaluates, 2)
	})

	t.Run("a delivered task is neither evaluated nor expired", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t, taskwf.WorkflowID("acmeco", testTaskID))
		var start time.Time
		h.load = func(n int, now time.Time, _ int) task.Snapshot {
			if n == 1 {
				start = now
			}

			state := taskstate.Running
			if n > 2 {
				state = taskstate.Succeeded
			}

			// Accepted by the site, past its delivery deadline, and reported
			// on just now, until it finishes on the third load.
			return task.Snapshot{
				Found:          true,
				State:          state,
				CreatedAt:      start.Add(-8 * 24 * time.Hour),
				LastReportedAt: now,
			}
		}
		h.nudge(time.Hour)
		h.nudge(20 * time.Hour)
		h.run()

		require.True(t, h.env.IsWorkflowCompleted())
		require.NoError(t, h.env.GetWorkflowError())
		require.Empty(t, h.evaluates)
		require.Empty(t, h.expires)
		require.Empty(t, h.timeouts)
		// Only the nudges woke it: no timer re-loaded it in between.
		require.Len(t, h.loads, 3)
		require.Equal(t, start.Add(time.Hour), h.loads[1].at)
		require.Equal(t, start.Add(20*time.Hour), h.loads[2].at)
	})

	t.Run("a report is recorded and wakes the loop", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t, taskwf.WorkflowID("acmeco", testTaskID))
		var start time.Time
		h.load = func(n int, now time.Time, _ int) task.Snapshot {
			if n == 1 {
				start = now
			}

			state := taskstate.Running
			if n > 1 {
				state = taskstate.Succeeded
			}

			return task.Snapshot{
				Found: true, State: state, CreatedAt: start, LastReportedAt: start,
				SiteID: "gcp-1",
			}
		}
		r := taskwf.Report{
			SiteID: "gcp-1", State: store.TaskSucceeded, Result: []byte(`{"restarted":3}`),
		}
		sent := h.report(time.Hour, r)
		h.run()

		require.True(t, h.env.IsWorkflowCompleted())
		require.NoError(t, h.env.GetWorkflowError())
		require.True(t, sent.done)
		require.NoError(t, sent.err)
		require.Len(t, h.reports, 1)
		require.Equal(t, "acmeco", h.reports[0].accountID)
		require.Equal(t, testTaskID, h.reports[0].taskID)
		require.Equal(t, r, h.reports[0].report)
		// The report, not a timer, woke the loop to re-load the task.
		require.Len(t, h.loads, 2)
		require.Equal(t, start.Add(time.Hour), h.loads[1].at)
		require.Empty(t, h.timeouts)
	})

	t.Run("a rejected report fails the update and keeps the workflow running", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t, taskwf.WorkflowID("acmeco", testTaskID))
		h.reportErr = temporal.NewNonRetryableApplicationError(
			"store said no", taskwf.ErrTypeInvalidTransition, nil,
		)
		var start time.Time
		h.load = func(n int, now time.Time, _ int) task.Snapshot {
			if n == 1 {
				start = now
			}

			state := taskstate.Running
			if n > 1 {
				state = taskstate.Succeeded
			}

			return task.Snapshot{
				Found: true, State: state, CreatedAt: start, LastReportedAt: start,
				SiteID: "gcp-1",
			}
		}
		sent := h.report(time.Hour, taskwf.Report{SiteID: "gcp-1", State: store.TaskSucceeded})
		h.nudge(2 * time.Hour)
		h.run()

		require.True(t, sent.done)
		appErr, ok := errors.AsType[*temporal.ApplicationError](sent.err)
		require.True(t, ok, "want an application error, got %v", sent.err)
		require.Equal(t, taskwf.ErrTypeInvalidTransition, appErr.Type())
		require.Len(t, h.reports, 1)

		// The nudge, not the rejected report, woke the loop, and the
		// workflow was still running to receive it.
		require.True(t, h.env.IsWorkflowCompleted())
		require.NoError(t, h.env.GetWorkflowError())
		require.Len(t, h.loads, 2)
		require.Equal(t, start.Add(2*time.Hour), h.loads[1].at)
	})

	t.Run("a report that keeps failing fails the update within its bound", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t, taskwf.WorkflowID("acmeco", testTaskID))
		// Each attempt hangs most of its StartToClose before failing, like a
		// database that's down.
		h.reportErr = errors.New("database is down")
		h.reportDelay = 8 * time.Second
		var start time.Time
		h.load = func(n int, now time.Time, _ int) task.Snapshot {
			if n == 1 {
				start = now
			}

			state := taskstate.Running
			if n > 1 {
				state = taskstate.Succeeded
			}

			return task.Snapshot{
				Found: true, State: state, CreatedAt: start, LastReportedAt: start,
				SiteID: "gcp-1",
			}
		}
		sent := h.report(time.Hour, taskwf.Report{SiteID: "gcp-1", State: store.TaskRunning})
		h.nudge(2 * time.Hour)
		h.run()

		require.True(t, sent.done)
		require.ErrorContains(t, sent.err, "recording report")
		// The test environment lets a running attempt finish past the 10
		// second ScheduleToClose (the server would cut it short), so the
		// bound here is that plus one 10 second StartToClose. Unbounded, the
		// environment's 10 attempts take about 90 seconds.
		require.LessOrEqual(t, sent.at.Sub(start), time.Hour+20*time.Second)
		require.Greater(t, len(h.reports), 1, "a retryable failure is retried")

		// With the update finished, the workflow ends when its task does.
		require.True(t, h.env.IsWorkflowCompleted())
		require.NoError(t, h.env.GetWorkflowError())
		require.Len(t, h.loads, 2)
		require.Equal(t, start.Add(2*time.Hour), h.loads[1].at)
	})

	t.Run("a report for a finished task still completes", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t, taskwf.WorkflowID("acmeco", testTaskID))
		h.load = func(_ int, now time.Time, _ int) task.Snapshot {
			return task.Snapshot{Found: true, State: taskstate.Succeeded, CreatedAt: now, SiteID: "gcp-1"}
		}
		// As update-with-start delivers it: with the workflow's start.
		r := taskwf.Report{SiteID: "gcp-1", State: store.TaskSucceeded}
		sent := h.report(0, r)
		h.run()

		require.True(t, h.env.IsWorkflowCompleted())
		require.NoError(t, h.env.GetWorkflowError())
		require.True(t, sent.done)
		require.NoError(t, sent.err)
		require.Len(t, h.reports, 1)
		require.Equal(t, r, h.reports[0].report)
		require.Len(t, h.loads, 1)
	})

	t.Run("another site's report is rejected without reaching the store", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t, taskwf.WorkflowID("acmeco", testTaskID))
		var start time.Time
		h.load = func(n int, now time.Time, _ int) task.Snapshot {
			if n == 1 {
				start = now
			}

			state := taskstate.Running
			if n > 1 {
				state = taskstate.Succeeded
			}

			return task.Snapshot{
				Found: true, State: state, CreatedAt: start, LastReportedAt: start,
				SiteID: "gcp-1",
			}
		}
		sent := h.report(time.Hour, taskwf.Report{SiteID: "gcp-2", State: store.TaskSucceeded})
		h.nudge(2 * time.Hour)
		h.run()

		require.True(t, sent.done)
		appErr, ok := errors.AsType[*temporal.ApplicationError](sent.err)
		require.True(t, ok, "want an application error, got %v", sent.err)
		require.Equal(t, taskwf.ErrTypeUnknownTask, appErr.Type())
		require.True(t, appErr.NonRetryable())
		require.Empty(t, h.reports)

		// The rejection didn't wake the loop; the nudge did.
		require.True(t, h.env.IsWorkflowCompleted())
		require.NoError(t, h.env.GetWorkflowError())
		require.Len(t, h.loads, 2)
		require.Equal(t, start.Add(2*time.Hour), h.loads[1].at)
	})

	t.Run("another site's report before the first load is left to the store", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t, taskwf.WorkflowID("acmeco", testTaskID))
		h.reportErr = temporal.NewNonRetryableApplicationError(
			"store said no", taskwf.ErrTypeUnknownTask, nil,
		)
		h.load = func(_ int, now time.Time, _ int) task.Snapshot {
			return task.Snapshot{Found: true, State: taskstate.Succeeded, CreatedAt: now, SiteID: "gcp-1"}
		}
		// As update-with-start delivers it: before the workflow knows its
		// task's site.
		r := taskwf.Report{SiteID: "gcp-2", State: store.TaskSucceeded}
		sent := h.report(0, r)
		h.run()

		require.True(t, sent.done)
		appErr, ok := errors.AsType[*temporal.ApplicationError](sent.err)
		require.True(t, ok, "want an application error, got %v", sent.err)
		require.Equal(t, taskwf.ErrTypeUnknownTask, appErr.Type())
		require.Len(t, h.reports, 1)
		require.Equal(t, r, h.reports[0].report)
		require.True(t, h.env.IsWorkflowCompleted())
		require.NoError(t, h.env.GetWorkflowError())
	})

	t.Run("a delivered task times out after 24 hours of silence", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t, taskwf.WorkflowID("acmeco", testTaskID))
		var start time.Time
		h.load = func(n int, now time.Time, _ int) task.Snapshot {
			if n == 1 {
				start = now
			}

			timedOut := len(h.timeouts) > 0

			state := taskstate.Running
			if timedOut {
				state = taskstate.Failed
			}

			return task.Snapshot{
				Found: true, State: state, CreatedAt: start, LastReportedAt: start,
			}
		}
		h.run()

		require.True(t, h.env.IsWorkflowCompleted())
		require.NoError(t, h.env.GetWorkflowError())
		require.Len(t, h.timeouts, 1)
		require.Equal(t, start.Add(store.TaskReportTimeout+time.Minute), h.timeouts[0].at)
		require.Equal(t, "acmeco", h.timeouts[0].accountID)
		require.Equal(t, testTaskID, h.timeouts[0].taskID)
		require.Len(t, h.loads, 2)
		require.Empty(t, h.evaluates)
		require.Empty(t, h.expires)
	})

	t.Run("a report resets the silence timer", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t, taskwf.WorkflowID("acmeco", testTaskID))
		var start time.Time
		h.load = func(n int, now time.Time, _ int) task.Snapshot {
			if n == 1 {
				start = now
			}

			// The store moves LastReportedAt with every accepted report.
			reported := start
			if len(h.reports) > 0 {
				reported = h.reports[len(h.reports)-1].at
			}

			timedOut := len(h.timeouts) > 0

			state := taskstate.Running
			if timedOut {
				state = taskstate.Failed
			}

			return task.Snapshot{
				Found: true, State: state, CreatedAt: start, LastReportedAt: reported,
				SiteID: "gcp-1",
			}
		}
		sent := h.report(12*time.Hour, taskwf.Report{SiteID: "gcp-1", State: store.TaskRunning})
		h.run()

		require.True(t, h.env.IsWorkflowCompleted())
		require.NoError(t, h.env.GetWorkflowError())
		require.True(t, sent.done)
		require.NoError(t, sent.err)
		require.Len(t, h.timeouts, 1)
		require.Equal(t, start.Add(12*time.Hour+store.TaskReportTimeout+time.Minute), h.timeouts[0].at)
		require.Len(t, h.loads, 3)
	})

	t.Run("canceling a delivered task's workflow ends it", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t, taskwf.WorkflowID("acmeco", testTaskID))
		h.load = func(_ int, now time.Time, _ int) task.Snapshot {
			return task.Snapshot{Found: true, State: taskstate.Running, CreatedAt: now, LastReportedAt: now}
		}
		// Cancel while the silence timer is still running.
		h.env.RegisterDelayedCallback(h.env.CancelWorkflow, time.Hour)
		h.run()

		require.True(t, h.env.IsWorkflowCompleted())
		require.True(t, temporal.IsCanceledError(h.env.GetWorkflowError()),
			"want canceled, got %v", h.env.GetWorkflowError())
		require.Len(t, h.loads, 1)
	})

	t.Run("continue-as-new when suggested", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t, taskwf.WorkflowID("acmeco", testTaskID))
		h.load = func(_ int, now time.Time, _ int) task.Snapshot {
			return task.Snapshot{Found: true, State: taskstate.Pending, CreatedAt: now}
		}
		h.env.RegisterDelayedCallback(func() {
			h.env.SetContinueAsNewSuggested(true)
		}, time.Minute)
		h.nudge(2 * time.Minute)
		h.run()

		require.True(t, h.env.IsWorkflowCompleted())
		canErr, ok := errors.AsType[*workflow.ContinueAsNewError](h.env.GetWorkflowError())
		require.True(t, ok, "want continue-as-new, got %v", h.env.GetWorkflowError())
		require.Equal(t, taskwf.WorkflowType, canErr.WorkflowType.Name)
		require.Nil(t, canErr.Input)
		require.Len(t, h.loads, 1)
		require.Len(t, h.evaluates, 1)
	})

	t.Run("continue-as-new while waiting once suggested", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t, taskwf.WorkflowID("acmeco", testTaskID))
		h.load = func(_ int, now time.Time, _ int) task.Snapshot {
			return task.Snapshot{Found: true, State: taskstate.Pending, CreatedAt: now, SiteID: "gcp-1"}
		}
		// Rejected reports, which nothing else wakes the loop for, are
		// what could otherwise grow the history while it waits.
		h.report(30*time.Second, taskwf.Report{SiteID: "gcp-2", State: store.TaskRunning})
		h.env.RegisterDelayedCallback(func() {
			h.env.SetContinueAsNewSuggested(true)
		}, time.Minute)
		h.run()

		require.True(t, h.env.IsWorkflowCompleted())
		canErr, ok := errors.AsType[*workflow.ContinueAsNewError](h.env.GetWorkflowError())
		require.True(t, ok, "want continue-as-new, got %v", h.env.GetWorkflowError())
		require.Equal(t, taskwf.WorkflowType, canErr.WorkflowType.Name)
		// It didn't wait for the delivery deadline to come round.
		require.Len(t, h.loads, 1)
		require.Empty(t, h.expires)
		require.Empty(t, h.reports)
	})

	t.Run("a malformed workflow ID fails", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t, "task/acmeco/not-a-uuid")
		h.run()

		require.True(t, h.env.IsWorkflowCompleted())
		require.ErrorContains(t, h.env.GetWorkflowError(), "invalid task ID")
		require.Empty(t, h.loads)
		require.Empty(t, h.evaluates)
		require.Empty(t, h.expires)
	})
}

// newHarness returns a harness for a workflow with the given ID. The test
// sets load before running it.
func newHarness(t *testing.T, workflowID string) *harness {
	t.Helper()

	var suite testsuite.WorkflowTestSuite
	env := suite.NewTestWorkflowEnvironment()
	env.SetStartWorkflowOptions(client.StartWorkflowOptions{ID: workflowID})

	h := &harness{t: t, env: env}
	a := &task.Activities{}
	task.Register(env, a)

	env.OnActivity(a.LoadTask, mock.Anything, mock.Anything, mock.Anything).Return(
		func(_ context.Context, accountID, taskID string) (task.Snapshot, error) {
			h.mu.Lock()
			defer h.mu.Unlock()

			c := h.record(&h.loads, accountID, taskID)

			return h.load(len(h.loads), c.at, len(h.expires)), nil
		},
	)
	env.OnActivity(a.EvaluateTask, mock.Anything, mock.Anything, mock.Anything).Return(
		func(_ context.Context, accountID, taskID string) error {
			h.mu.Lock()
			defer h.mu.Unlock()

			h.record(&h.evaluates, accountID, taskID)

			return nil
		},
	)
	env.OnActivity(a.ExpireTask, mock.Anything, mock.Anything, mock.Anything).Return(
		func(_ context.Context, accountID, taskID string) error {
			h.mu.Lock()
			defer h.mu.Unlock()

			h.record(&h.expires, accountID, taskID)

			return nil
		},
	)
	env.OnActivity(a.TimeOutTask, mock.Anything, mock.Anything, mock.Anything).Return(
		func(_ context.Context, accountID, taskID string) error {
			h.mu.Lock()
			defer h.mu.Unlock()

			h.record(&h.timeouts, accountID, taskID)

			return nil
		},
	)
	env.OnActivity(a.RecordReport, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return(
		func(_ context.Context, accountID, taskID string, r taskwf.Report) error {
			h.mu.Lock()
			defer h.mu.Unlock()

			c := call{accountID: accountID, taskID: taskID, at: h.env.Now().UTC()}
			h.reports = append(h.reports, reportCall{call: c, report: r})

			return h.reportErr
		},
	).AfterFn(func() time.Duration {
		h.mu.Lock()
		defer h.mu.Unlock()

		return h.reportDelay
	})

	return h
}

// nudge sends the workflow a nudge, with no payload, after delay.
func (h *harness) nudge(delay time.Duration) {
	h.env.RegisterDelayedCallback(func() {
		h.env.SignalWorkflow(taskwf.NudgeSignal, nil)
	}, delay)
}

// report sends r as a report update after delay and returns its outcome,
// which is filled in by the time run returns.
func (h *harness) report(delay time.Duration, r taskwf.Report) *sent {
	s := &sent{}
	h.env.RegisterDelayedCallback(func() {
		h.env.UpdateWorkflow(taskwf.ReportUpdate, "", &testsuite.TestUpdateCallback{
			OnReject:   func(err error) { s.done, s.err, s.at = true, err, h.env.Now() },
			OnComplete: func(_ any, err error) { s.done, s.err, s.at = true, err, h.env.Now() },
		}, r)
	}, delay)

	return s
}

// record appends a call made now to calls and returns it. The caller holds
// h.mu.
func (h *harness) record(calls *[]call, accountID, taskID string) call {
	// The test clock is local time; activity arguments arrive in UTC.
	c := call{accountID: accountID, taskID: taskID, at: h.env.Now().UTC()}
	*calls = append(*calls, c)

	return c
}

// run executes the workflow. A workflow still running after thirty days is
// canceled, so a test whose workflow never ends still finishes.
func (h *harness) run() {
	h.env.RegisterDelayedCallback(h.env.CancelWorkflow, 30*24*time.Hour)
	h.env.ExecuteWorkflow(taskwf.WorkflowType)
}
