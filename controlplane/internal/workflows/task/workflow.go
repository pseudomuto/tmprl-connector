package task

import (
	"context"
	"errors"
	"fmt"
	"time"

	"go.temporal.io/sdk/temporal"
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

	// timeoutGrace is the same margin for timing out a task whose site has
	// stopped reporting on it.
	timeoutGrace = time.Minute

	// reportTimeout bounds a report's RecordReport activity, retries
	// included, so while the store is down the update fails rather than
	// running until it comes back, which would keep the workflow from ever
	// completing or continuing as new. The site retries the report.
	reportTimeout = 10 * time.Second
)

// activityOptions are the options every activity of the workflow starts
// from.
var activityOptions = workflow.ActivityOptions{StartToCloseTimeout: activityTimeout}

// Workflow is a task's entity workflow, registered as taskwf.WorkflowType.
// It has no input: it takes the task's account and ID only from its workflow
// ID and reads the task from the store. It handles taskwf.ReportUpdate by
// recording the site's report (see recordReport), and once it has read the
// task, rejects reports from other sites up front (see validateReport). It
// loops: re-read the task, end if there's no row or the task has finished,
// otherwise, while the task waits for delivery (BLOCKED or PENDING),
// evaluate it against its site, then wait for a nudge, a recorded report, a
// suggestion to continue as new, or the delivery deadline, which expires it.
// A task its site has taken (ACCEPTED or RUNNING) is neither evaluated nor
// expired; instead it times out once its site has sent no report on it for
// store.TaskReportTimeout. Every way the workflow ends, or continues as new,
// first waits for the report handlers in flight to finish. It fails if its
// workflow ID isn't a valid task workflow ID.
func Workflow(ctx workflow.Context) error {
	// The workflow ID is the only source of the task's identity.
	accountID, taskID, err := taskwf.ParseWorkflowID(workflow.GetInfo(ctx).WorkflowExecution.ID)
	if err != nil {
		return fmt.Errorf("starting task workflow: %w", err)
	}

	// reported wakes the loop when a report has been recorded, as a nudge
	// does. One pending wake covers any number of reports, since the loop
	// re-reads the task.
	reported := workflow.NewBufferedChannel(ctx, 1)

	// loaded is the last snapshot read, nil before the first. Only the
	// validator reads it.
	var loaded *Snapshot

	// The handler is registered before the first activity, so a report sent
	// with update-with-start is handled even when the task has finished and
	// the workflow is about to end.
	if err := workflow.SetUpdateHandlerWithOptions(ctx, taskwf.ReportUpdate,
		func(ctx workflow.Context, r taskwf.Report) error {
			return recordReport(ctx, accountID, taskID, r, reported)
		},
		workflow.UpdateHandlerOptions{
			Validator: func(_ workflow.Context, r taskwf.Report) error {
				return validateReport(loaded, r)
			},
		}); err != nil {
		return fmt.Errorf("registering report handler: %w", err)
	}

	ctx = workflow.WithActivityOptions(ctx, activityOptions)
	nudges := workflow.GetSignalChannel(ctx, taskwf.NudgeSignal)

	var a *Activities
	for {
		// Every nudge and report received so far has been drained, and the
		// next run re-reads the task anyway, so none is lost.
		if workflow.GetInfo(ctx).GetContinueAsNewSuggested() {
			if err := awaitHandlers(ctx); err != nil {
				return err
			}

			return workflow.NewContinueAsNewError(ctx, taskwf.WorkflowType)
		}

		var snap Snapshot
		if err := workflow.ExecuteActivity(ctx, a.LoadTask, accountID, taskID).Get(ctx, &snap); err != nil {
			return finish(ctx, fmt.Errorf("loading task: %w", err))
		}

		loaded = &snap

		if !snap.Found || snap.Finished {
			return awaitHandlers(ctx)
		}

		// Only a waiting task is the control plane's to evaluate and expire,
		// and only a delivered one can time out; the store would refuse
		// either for any other.
		var (
			after time.Duration
			act   func(context.Context, string, string) error
			what  string
		)

		switch {
		case snap.Waiting:
			if err := workflow.ExecuteActivity(ctx, a.EvaluateTask, accountID, taskID).Get(ctx, nil); err != nil {
				return finish(ctx, fmt.Errorf("evaluating task: %w", err))
			}

			due := snap.CreatedAt.Add(store.TaskDeliveryDeadline + expiryGrace)
			after = max(due.Sub(workflow.Now(ctx)), expiryGrace)
			act, what = a.ExpireTask, "expiring task"
		case snap.Delivered:
			due := snap.LastReportedAt.Add(store.TaskReportTimeout + timeoutGrace)
			after = max(due.Sub(workflow.Now(ctx)), timeoutGrace)
			act, what = a.TimeOutTask, "timing out task"
		}

		fired, err := wait(ctx, nudges, reported, after)
		if err != nil {
			return finish(ctx, err)
		}

		if fired {
			if err := workflow.ExecuteActivity(ctx, act, accountID, taskID).Get(ctx, nil); err != nil {
				return finish(ctx, fmt.Errorf("%s: %w", what, err))
			}
		}

		// Nudges and reports that arrived while waiting, expiring, or timing
		// out are covered by the re-read at the top of the loop.
		for nudges.ReceiveAsync(nil) {
		}

		for reported.ReceiveAsync(nil) {
		}
	}
}

// Register registers Workflow under taskwf.WorkflowType, and a's activities,
// with w.
func Register(w worker.Registry, a *Activities) {
	w.RegisterWorkflowWithOptions(Workflow, workflow.RegisterOptions{Name: taskwf.WorkflowType})
	w.RegisterActivity(a)
}

// recordReport handles a taskwf.ReportUpdate: it records r with the
// RecordReport activity, retrying for at most reportTimeout, and, once
// recorded, wakes the workflow's loop through reported so it re-reads the
// task. A report the store refuses fails the update with a non-retryable
// temporal.ApplicationError of the same taskwf error type, raised here so
// it's the update's outermost error and carries taskwf's message rather than
// the store's.
func recordReport(ctx workflow.Context, accountID, taskID string, r taskwf.Report,
	reported workflow.Channel) error {
	var a *Activities

	// Update handlers run on the workflow's root context, which has no
	// activity options.
	opts := activityOptions
	opts.ScheduleToCloseTimeout = reportTimeout
	ctx = workflow.WithActivityOptions(ctx, opts)
	err := workflow.ExecuteActivity(ctx, a.RecordReport, accountID, taskID, r).Get(ctx, nil)
	if appErr, ok := errors.AsType[*temporal.ApplicationError](err); ok {
		if rejected := reportRejection(appErr.Type()); rejected != nil {
			return temporal.NewNonRetryableApplicationError(rejected.Error(), appErr.Type(), nil)
		}
	}

	if err != nil {
		return fmt.Errorf("recording report: %w", err)
	}

	// A wake already pending covers this report too.
	reported.SendAsync(nil)

	return nil
}

// validateReport is the report update's validator. Once the workflow has
// loaded its task, it rejects a report from any site but the task's own, or
// on a task that doesn't exist, with the error a store refusal would give,
// so the report never reaches the store and, since a rejected update isn't
// written to history, never grows it. Before the first load it accepts
// every report: the store checks the site owns the task anyway.
func validateReport(loaded *Snapshot, r taskwf.Report) error {
	if loaded != nil && r.SiteID != loaded.SiteID {
		return temporal.NewNonRetryableApplicationError(
			taskwf.ErrUnknownTask.Error(), taskwf.ErrTypeUnknownTask, nil,
		)
	}

	return nil
}

// wait waits for a nudge, receiving it without decoding its payload, for a
// recorded report, for Temporal to suggest continuing as new, or for after
// to pass when it's positive. Waking for the suggestion means updates that
// never wake the loop, such as rejected reports, can't keep the workflow
// from continuing as new while it waits. It reports whether after passed
// first, stops the timer and the suggestion watch once anything comes, and
// fails if the workflow is canceled while it waits.
func wait(ctx workflow.Context, nudges, reported workflow.ReceiveChannel, after time.Duration) (bool, error) {
	timerCtx, cancel := workflow.WithCancel(ctx)
	defer cancel()

	// The condition is re-checked after every workflow task, rejected
	// updates' included. Canceling timerCtx ends the watch.
	suggested, setSuggested := workflow.NewFuture(ctx)
	workflow.Go(timerCtx, func(ctx workflow.Context) {
		if workflow.Await(ctx, func() bool {
			return workflow.GetInfo(ctx).GetContinueAsNewSuggested()
		}) == nil {
			setSuggested.Set(nil, nil)
		}
	})

	var (
		fired    bool
		canceled bool
		timerErr error
	)

	sel := workflow.NewSelector(ctx).
		AddReceive(nudges, func(c workflow.ReceiveChannel, _ bool) {
			c.Receive(ctx, nil)
		}).
		AddReceive(reported, func(c workflow.ReceiveChannel, _ bool) {
			c.Receive(ctx, nil)
		}).
		AddReceive(ctx.Done(), func(workflow.ReceiveChannel, bool) {
			canceled = true
		}).
		AddFuture(suggested, func(workflow.Future) {})

	if after > 0 {
		sel.AddFuture(workflow.NewTimer(timerCtx, after), func(f workflow.Future) {
			fired = true
			timerErr = f.Get(ctx, nil)
		})
	}

	sel.Select(ctx)

	if canceled {
		return false, fmt.Errorf("waiting on the task: %w", ctx.Err())
	}

	if timerErr != nil {
		return false, fmt.Errorf("waiting on the task: %w", timerErr)
	}

	return fired, nil
}

// awaitHandlers waits for every update handler to finish, which the workflow
// must do before it completes or continues as new.
func awaitHandlers(ctx workflow.Context) error {
	return workflow.Await(ctx, func() bool { return workflow.AllHandlersFinished(ctx) })
}

// finish waits for every update handler to finish before the workflow fails
// with err, so reports in flight still get their outcome. A canceled
// workflow doesn't wait: its handlers are canceled with it.
func finish(ctx workflow.Context, err error) error {
	_ = awaitHandlers(ctx)

	return err
}

// reportRejection returns the taskwf sentinel for errType when it's one of
// the application error types a refused report fails with, and nil
// otherwise.
func reportRejection(errType string) error {
	switch errType {
	case taskwf.ErrTypeUnknownTask:
		return taskwf.ErrUnknownTask
	case taskwf.ErrTypeInvalidTransition:
		return taskwf.ErrInvalidTransition
	case taskwf.ErrTypeInvalidReport:
		return taskwf.ErrInvalidReport
	default:
		return nil
	}
}
