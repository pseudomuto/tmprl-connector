package sweeper

import (
	"context"
	"errors"
	"fmt"
	"time"

	"go.temporal.io/sdk/activity"

	"github.com/pseudomuto/tmprl-connector/controlplane/internal/store"
)

const (
	// pageSize is how many unfinished tasks SweepTasks reads at a time.
	pageSize = 100

	// maxStartErrors is how many failed starts SweepTasks's error lists
	// before it only counts the rest, so a sweep while Temporal is down
	// doesn't build an error (and an activity failure) holding a line per
	// unfinished task.
	maxStartErrors = 10
)

// taskStartTimeout is the longest one task's start may take, a var only so tests
// can shorten it. It must stay well under heartbeatTimeout: SweepTasks
// heartbeats between starts, so a start that outlasts the heartbeat timeout
// fails the whole sweep instead of just that task.
var taskStartTimeout = 10 * time.Second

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
// after each start. Each start gets taskStartTimeout, so one that hangs
// fails only its own task. It tries every task, so one task whose start fails
// or times out doesn't keep the rest from theirs, and joins the errors of the first
// maxStartErrors failed starts with a count of the rest. It stops early only
// when it can't read a page or its context is done.
func (a *Activities) SweepTasks(ctx context.Context) error {
	var (
		errs    []error
		dropped int
		after   *store.TaskKey
	)

	// done joins the listed start errors, a count of the dropped ones, and
	// err, the reason the sweep stopped early, if any.
	done := func(err error) error {
		if dropped > 0 {
			errs = append(errs, fmt.Errorf("and %d more task starts failed", dropped))
		}

		return errors.Join(append(errs, err)...)
	}

	for {
		page, err := a.Store.ListUnfinishedTasks(ctx, after, pageSize)
		if err != nil {
			return done(fmt.Errorf("listing unfinished tasks: %w", err))
		}

		for _, k := range page {
			if err := ctx.Err(); err != nil {
				return done(fmt.Errorf("sweeping tasks: %w", err))
			}

			startCtx, cancel := context.WithTimeout(ctx, taskStartTimeout)
			err := a.Tasks.Start(startCtx, k.AccountID, k.ID)
			cancel()

			if err != nil {
				if len(errs) < maxStartErrors {
					errs = append(errs, fmt.Errorf("starting account %q's task %q: %w", k.AccountID, k.ID, err))
				} else {
					dropped++
				}
			}

			activity.RecordHeartbeat(ctx)
		}

		if len(page) < pageSize {
			return done(nil)
		}

		after = &page[len(page)-1]
	}
}
