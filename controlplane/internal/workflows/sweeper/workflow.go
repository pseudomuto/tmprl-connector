package sweeper

import (
	"time"

	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/worker"
	"go.temporal.io/sdk/workflow"
)

const (
	// WorkflowType is the sweeper's registered workflow type.
	WorkflowType = "TaskSweeper"

	// WorkflowID is the sweeper's workflow ID. It's fixed, so one sweeper
	// runs per namespace.
	WorkflowID = "task-sweeper"

	// Interval is how long the sweeper waits after a sweep before the next.
	// A task workflow lost to a deploy is restarted within about this long.
	Interval = 5 * time.Minute

	// sweepTimeout bounds a sweep. It's generous, since a sweep starts every
	// unfinished task's workflow one at a time; heartbeatTimeout is what
	// notices a worker that died mid-sweep.
	sweepTimeout = 30 * time.Minute

	// heartbeatTimeout is the longest a sweep goes without a heartbeat. It
	// heartbeats after each start, so it must stay above taskStartTimeout,
	// which bounds how long one start can hold it up. A page read between
	// starts has no bound of its own, so a read slower than this fails the
	// sweep.
	heartbeatTimeout = time.Minute
)

// sweepOptions run SweepTasks once per sweep: the next sweep is its retry.
var sweepOptions = workflow.ActivityOptions{
	StartToCloseTimeout: sweepTimeout,
	HeartbeatTimeout:    heartbeatTimeout,
	RetryPolicy:         &temporal.RetryPolicy{MaximumAttempts: 1},
}

// Workflow is the sweeper, registered as WorkflowType. It sweeps, waits
// Interval, and repeats, continuing as new when Temporal suggests it. A
// failed sweep is logged and the next goes ahead anyway, so one task whose
// start keeps failing can't stop the sweeper. It ends only when canceled or
// terminated.
func Workflow(ctx workflow.Context) error {
	ctx = workflow.WithActivityOptions(ctx, sweepOptions)

	var a *Activities
	for {
		if err := workflow.ExecuteActivity(ctx, a.SweepTasks).Get(ctx, nil); err != nil {
			if temporal.IsCanceledError(err) {
				return err
			}

			workflow.GetLogger(ctx).Error("Sweeping tasks failed", "Error", err)
		}

		if err := workflow.Sleep(ctx, Interval); err != nil {
			return err
		}

		// Nothing carries over between sweeps, so the next run needs no input.
		if workflow.GetInfo(ctx).GetContinueAsNewSuggested() {
			return workflow.NewContinueAsNewError(ctx, WorkflowType)
		}
	}
}

// Register registers Workflow under WorkflowType, and a's activities, with
// w.
func Register(w worker.Registry, a *Activities) {
	w.RegisterWorkflowWithOptions(Workflow, workflow.RegisterOptions{Name: WorkflowType})
	w.RegisterActivity(a)
}
