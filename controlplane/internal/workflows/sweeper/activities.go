package sweeper

import (
	"context"
	"errors"
	"fmt"

	"go.temporal.io/sdk/activity"

	"github.com/pseudomuto/tmprl-connector/controlplane/internal/store"
)

// pageSize is how many unfinished tasks SweepTasks reads at a time.
const pageSize = 100

type (
	// Starter starts a task's workflow, doing nothing if it's running.
	// *taskwf.Client is one.
	Starter interface {
		Start(ctx context.Context, accountID, taskID string) error
	}

	// Activities are the sweeper's activities, which list unfinished tasks
	// from the control plane's store and start their workflows.
	Activities struct {
		Store *store.Store
		Tasks Starter
	}
)

// SweepTasks starts the workflow of every unfinished task in the store,
// whatever its account, reading pageSize tasks at a time and heartbeating
// after each start. It tries every task, joining the errors, so one task
// whose start fails doesn't keep the rest from theirs. It stops early only
// when it can't read a page or its context is done.
func (a *Activities) SweepTasks(ctx context.Context) error {
	var (
		errs  []error
		after *store.TaskKey
	)

	for {
		page, err := a.Store.ListUnfinishedTasks(ctx, after, pageSize)
		if err != nil {
			return errors.Join(append(errs, fmt.Errorf("listing unfinished tasks: %w", err))...)
		}

		for _, k := range page {
			if err := ctx.Err(); err != nil {
				return errors.Join(append(errs, fmt.Errorf("sweeping tasks: %w", err))...)
			}

			if err := a.Tasks.Start(ctx, k.AccountID, k.ID); err != nil {
				errs = append(errs, fmt.Errorf("starting account %q's task %q: %w", k.AccountID, k.ID, err))
			}

			activity.RecordHeartbeat(ctx)
		}

		if len(page) < pageSize {
			return errors.Join(errs...)
		}

		after = &page[len(page)-1]
	}
}
