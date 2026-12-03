package task

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/pseudomuto/tmprl-connector/controlplane/internal/store"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/tasks"
)

type (
	// Snapshot is what the workflow needs to know about its task to decide
	// whether to keep going, whether the task is still the control plane's
	// to evaluate and expire, and when its delivery deadline is.
	Snapshot struct {
		// Found is false when the account has no such task.
		Found bool
		// Finished is whether the task is in a final state.
		Finished bool
		// Waiting is whether the task is BLOCKED or PENDING: not yet
		// delivered to its site, so it's evaluated against the site and
		// expires at its delivery deadline.
		Waiting bool
		// CreatedAt is when the task was created.
		CreatedAt time.Time
	}

	// Activities are the task workflow's activities. Each takes only the
	// task's account and ID, reads what it acts on from the store, and
	// changes a task only through the store's guarded transitions, so
	// whoever schedules them can't make them write anything the store's
	// state machine and the task's site wouldn't.
	Activities struct {
		Store *store.Store

		// Now returns the current time; time.Now when nil.
		Now func() time.Time
	}
)

// LoadTask returns a Snapshot of accountID's task taskID. A task that
// doesn't exist is a Snapshot with Found false, not an error.
func (a *Activities) LoadTask(ctx context.Context, accountID, taskID string) (Snapshot, error) {
	t, err := a.Store.GetTask(ctx, accountID, taskID)
	if errors.Is(err, store.ErrNotFound) {
		return Snapshot{}, nil
	}

	if err != nil {
		return Snapshot{}, fmt.Errorf("loading task %q: %w", taskID, err)
	}

	return Snapshot{
		Found:     true,
		Finished:  t.State.Finished(),
		Waiting:   t.State == store.TaskBlocked || t.State == store.TaskPending,
		CreatedAt: t.CreatedAt,
	}, nil
}

// EvaluateTask reads accountID's task taskID and its site, applies
// tasks.Evaluate, and writes the result with SetTaskWaitState. A task (or
// site) that vanished, or a task that has moved past waiting meanwhile,
// isn't an error: there's nothing left to evaluate.
func (a *Activities) EvaluateTask(ctx context.Context, accountID, taskID string) error {
	t, err := a.Store.GetTask(ctx, accountID, taskID)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}

	if err != nil {
		return fmt.Errorf("evaluating task %q: %w", taskID, err)
	}

	s, err := a.Store.GetSite(ctx, accountID, t.SiteID)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}

	if err != nil {
		return fmt.Errorf("evaluating task %q: %w", taskID, err)
	}

	state, reason := tasks.Evaluate(t, s)
	if _, err := a.Store.SetTaskWaitState(ctx, accountID, taskID, state, reason); err != nil && !ignorable(err) {
		return fmt.Errorf("evaluating task %q: %w", taskID, err)
	}

	return nil
}

// ExpireTask expires accountID's task taskID with store.ExpireTask, judged
// by a.Now. A task that isn't due yet, has moved past waiting, or vanished
// isn't an error: the workflow re-reads the task and decides again.
func (a *Activities) ExpireTask(ctx context.Context, accountID, taskID string) error {
	if _, err := a.Store.ExpireTask(ctx, accountID, taskID, a.now()); err != nil && !ignorable(err) {
		return fmt.Errorf("expiring task %q: %w", taskID, err)
	}

	return nil
}

// now returns a.Now(), or time.Now() when a.Now is nil.
func (a *Activities) now() time.Time {
	if a.Now == nil {
		return time.Now()
	}

	return a.Now()
}

// ignorable reports whether err from a task transition means the task
// changed or vanished under the activity, which the workflow notices when it
// re-reads the task.
func ignorable(err error) bool {
	return errors.Is(err, store.ErrInvalidTransition) || errors.Is(err, store.ErrNotFound)
}
