package task

import (
	"fmt"
	"time"

	"go.temporal.io/sdk/worker"
	"go.temporal.io/sdk/workflow"

	"github.com/pseudomuto/tmprl-connector/controlplane/internal/store"
	"github.com/pseudomuto/tmprl-connector/internal/temporal/taskwf"
)

const (
	// activityTimeout bounds each attempt of the workflow's activities. They
	// retry with Temporal's default policy.
	activityTimeout = 10 * time.Second

	// expiryGrace is how long after the delivery deadline the workflow tries
	// to expire the task, and how long it waits to try again when the store
	// says it's too early, so clock skew between the worker and Postgres
	// costs a retry rather than a missed expiry.
	expiryGrace = time.Minute
)

// Workflow is a task's entity workflow, registered as taskwf.WorkflowType.
// It has no input: it takes the task's account and ID only from its workflow
// ID and reads the task from the store. It loops: re-read the task, end if
// there's no row or the task has finished, otherwise, while the task waits
// for delivery (BLOCKED or PENDING), evaluate it against its site, then wait
// for a nudge or the delivery deadline, which expires it. A task its site has
// taken past waiting is neither evaluated nor expired: the workflow waits for
// nudges alone until it finishes. It fails if its workflow ID isn't a valid
// task workflow ID.
func Workflow(ctx workflow.Context) error {
	// The workflow ID is the only source of the task's identity.
	accountID, taskID, err := taskwf.ParseWorkflowID(workflow.GetInfo(ctx).WorkflowExecution.ID)
	if err != nil {
		return fmt.Errorf("starting task workflow: %w", err)
	}

	ctx = workflow.WithActivityOptions(ctx, workflow.ActivityOptions{StartToCloseTimeout: activityTimeout})
	nudges := workflow.GetSignalChannel(ctx, taskwf.NudgeSignal)

	var a *Activities
	for {
		// Every nudge received so far has been drained, and the next run
		// re-reads the task anyway, so none is lost.
		if workflow.GetInfo(ctx).GetContinueAsNewSuggested() {
			return workflow.NewContinueAsNewError(ctx, taskwf.WorkflowType)
		}

		var snap Snapshot
		if err := workflow.ExecuteActivity(ctx, a.LoadTask, accountID, taskID).Get(ctx, &snap); err != nil {
			return fmt.Errorf("loading task: %w", err)
		}

		if !snap.Found || snap.Finished {
			return nil
		}

		// Only a waiting task is the control plane's to evaluate and expire;
		// the store would refuse either for any other.
		var expireAfter time.Duration
		if snap.Waiting {
			if err := workflow.ExecuteActivity(ctx, a.EvaluateTask, accountID, taskID).Get(ctx, nil); err != nil {
				return fmt.Errorf("evaluating task: %w", err)
			}

			due := snap.CreatedAt.Add(store.TaskDeliveryDeadline + expiryGrace)
			expireAfter = max(due.Sub(workflow.Now(ctx)), expiryGrace)
		}

		expire, err := waitForNudge(ctx, nudges, expireAfter)
		if err != nil {
			return err
		}

		if expire {
			if err := workflow.ExecuteActivity(ctx, a.ExpireTask, accountID, taskID).Get(ctx, nil); err != nil {
				return fmt.Errorf("expiring task: %w", err)
			}
		}

		// Nudges that arrived while waiting or expiring are covered by the
		// re-read at the top of the loop.
		for nudges.ReceiveAsync(nil) {
		}
	}
}

// Register registers Workflow under taskwf.WorkflowType, and a's activities,
// with w.
func Register(w worker.Registry, a *Activities) {
	w.RegisterWorkflowWithOptions(Workflow, workflow.RegisterOptions{Name: taskwf.WorkflowType})
	w.RegisterActivity(a)
}

// waitForNudge waits for a nudge, receiving it without decoding its payload,
// or for expireAfter to pass when it's positive. It reports whether
// expireAfter passed first, cancels the timer if a nudge came first, and
// fails if the workflow is canceled while it waits.
func waitForNudge(ctx workflow.Context, nudges workflow.ReceiveChannel, expireAfter time.Duration) (bool, error) {
	timerCtx, cancel := workflow.WithCancel(ctx)
	defer cancel()

	var (
		expired  bool
		canceled bool
		timerErr error
	)

	sel := workflow.NewSelector(ctx).
		AddReceive(nudges, func(c workflow.ReceiveChannel, _ bool) {
			c.Receive(ctx, nil)
		}).
		AddReceive(ctx.Done(), func(workflow.ReceiveChannel, bool) {
			canceled = true
		})

	if expireAfter > 0 {
		sel.AddFuture(workflow.NewTimer(timerCtx, expireAfter), func(f workflow.Future) {
			expired = true
			timerErr = f.Get(ctx, nil)
		})
	}

	sel.Select(ctx)

	if canceled {
		return false, fmt.Errorf("waiting for a nudge: %w", ctx.Err())
	}

	if timerErr != nil {
		return false, fmt.Errorf("waiting for a nudge: %w", timerErr)
	}

	return expired, nil
}
