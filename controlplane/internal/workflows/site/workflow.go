package site

import (
	"errors"
	"fmt"
	"slices"
	"time"

	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/worker"
	"go.temporal.io/sdk/workflow"

	"github.com/pseudomuto/tmprl-connector/controlplane/internal/store"
	"github.com/pseudomuto/tmprl-connector/internal/temporal/sitewf"
)

const (
	// activityTimeout bounds each attempt of the workflow's activities. They
	// retry with Temporal's default policy.
	activityTimeout = 10 * time.Second

	// nudgeTimeout bounds each attempt of NudgeTasks, which nudges every
	// unfinished task of the site.
	nudgeTimeout = time.Minute

	// deliveriesTimeout bounds a heartbeat's Deliveries activity, retries
	// included, so while the store is down the heartbeat fails rather than
	// waiting for it to come back. The site retries with its next heartbeat.
	deliveriesTimeout = 10 * time.Second

	// contactInterval is how long a heartbeat that changes nothing but the
	// contact time waits for its write, so steady heartbeats cost at most one
	// write a minute.
	contactInterval = time.Minute
)

// activityOptions are the options every activity of the workflow starts
// from.
var activityOptions = workflow.ActivityOptions{StartToCloseTimeout: activityTimeout}

type (
	// State is the site's last reported status, carried across
	// continue-as-new. It holds no identity: the workflow takes its account
	// and site only from its workflow ID.
	State struct {
		// LastContactAt is when the last heartbeat arrived.
		LastContactAt time.Time
		// LastWrittenContactAt is the LastContactAt last written to the store.
		LastWrittenContactAt time.Time
		OperatorVersion      string
		TasksEnabled         bool
		AllowedImages        []string
	}

	// run is one run of a site's workflow. The workflow's coroutines never run
	// concurrently, so its fields need no locking.
	run struct {
		// accountID and siteID come from the workflow ID.
		accountID, siteID string

		state State

		// checked is set once the existence check has run, and exists holds its
		// result, cleared if the site is deleted while the workflow runs.
		checked bool
		exists  bool

		// dirty is set when state has something the store doesn't.
		dirty bool

		// nudge is set when state has a change the site's tasks must be
		// re-evaluated against once it's written: a new allowlist or tasks
		// flag, or the site's first contact. It's only ever set with dirty.
		nudge bool
	}
)

// Workflow is a site's entity workflow, registered as sitewf.WorkflowType.
// state is nil on the first run and the previous run's State after
// continue-as-new. It returns nil once the site turns out not to exist, and
// fails if its workflow ID isn't a valid site workflow ID.
func Workflow(ctx workflow.Context, state *State) error {
	// The workflow ID is the only source of the site's identity.
	accountID, siteID, err := sitewf.ParseWorkflowID(workflow.GetInfo(ctx).WorkflowExecution.ID)
	if err != nil {
		return fmt.Errorf("starting site workflow: %w", err)
	}

	r := &run{accountID: accountID, siteID: siteID}
	if state != nil {
		r.state = *state
	}

	if err := workflow.SetUpdateHandler(ctx, sitewf.HeartbeatUpdate, r.heartbeat); err != nil {
		return fmt.Errorf("registering heartbeat handler: %w", err)
	}

	ctx = workflow.WithActivityOptions(ctx, activityOptions)
	nudgeCtx := workflow.WithStartToCloseTimeout(ctx, nudgeTimeout)

	var a *Activities
	if err := workflow.ExecuteActivity(ctx, a.SiteExists, accountID, siteID).Get(ctx, &r.exists); err != nil {
		return fmt.Errorf("checking site exists: %w", err)
	}
	r.checked = true

	for r.exists {
		if err := workflow.Await(ctx, func() bool {
			return r.dirty || workflow.GetInfo(ctx).GetContinueAsNewSuggested()
		}); err != nil {
			return err
		}

		if r.dirty {
			// The nudge goes with the write it covers. A heartbeat during the
			// write sets it again, for the write that heartbeat needs.
			nudge := r.nudge
			r.nudge = false

			if err := r.record(ctx, a, accountID, siteID); err != nil {
				return err
			}

			// Tasks re-read the site, so they're nudged only once it's
			// written, and not at all once it's gone.
			if nudge && r.exists {
				if err := workflow.ExecuteActivity(nudgeCtx, a.NudgeTasks, accountID, siteID).Get(ctx, nil); err != nil {
					return fmt.Errorf("nudging the site's tasks: %w", err)
				}
			}

			continue
		}

		if err := awaitHandlers(ctx); err != nil {
			return err
		}

		// A heartbeat that finished while waiting may have left something
		// unwritten, which the next run wouldn't know to write.
		if r.dirty {
			continue
		}

		return workflow.NewContinueAsNewError(ctx, sitewf.WorkflowType, &r.state)
	}

	return awaitHandlers(ctx)
}

// Register registers Workflow under sitewf.WorkflowType, and a's activities,
// with w.
func Register(w worker.Registry, a *Activities) {
	w.RegisterWorkflowWithOptions(Workflow, workflow.RegisterOptions{Name: sitewf.WorkflowType})
	w.RegisterActivity(a)
}

// heartbeat handles a sitewf.HeartbeatUpdate. It waits for the existence
// check, rejects the heartbeat if the site doesn't exist, and otherwise
// updates the state and marks it for writing if the status changed or the
// last written contact is at least contactInterval old. It also marks the
// site's tasks for a nudge if the allowlist or tasks flag changed or this is
// the site's first contact. Once the state is updated it returns the site's
// deliveries, read by the Deliveries activity, which the state's write
// doesn't wait for. If they can't be read within deliveriesTimeout the
// heartbeat fails, but its state change stands.
func (r *run) heartbeat(ctx workflow.Context, hb sitewf.Heartbeat) (sitewf.HeartbeatResult, error) {
	if err := workflow.Await(ctx, func() bool { return r.checked }); err != nil {
		return sitewf.HeartbeatResult{}, err
	}

	if !r.exists {
		return sitewf.HeartbeatResult{}, temporal.NewNonRetryableApplicationError(
			sitewf.ErrUnknownSite.Error(), sitewf.ErrTypeUnknownSite, nil,
		)
	}

	now := workflow.Now(ctx)
	firstContact := r.state.LastContactAt.IsZero()
	tasksChanged := hb.TasksEnabled != r.state.TasksEnabled ||
		!slices.Equal(hb.AllowedImages, r.state.AllowedImages)
	changed := tasksChanged || hb.OperatorVersion != r.state.OperatorVersion

	r.state.LastContactAt = now
	r.state.OperatorVersion = hb.OperatorVersion
	r.state.TasksEnabled = hb.TasksEnabled
	r.state.AllowedImages = hb.AllowedImages

	if changed || now.Sub(r.state.LastWrittenContactAt) >= contactInterval {
		r.dirty = true
	}

	// A first contact is always written: LastWrittenContactAt is zero too.
	if tasksChanged || firstContact {
		r.nudge = true
	}

	var (
		a   *Activities
		res sitewf.HeartbeatResult
	)
	opts := activityOptions
	opts.ScheduleToCloseTimeout = deliveriesTimeout
	ctx = workflow.WithActivityOptions(ctx, opts)
	if err := workflow.ExecuteActivity(ctx, a.Deliveries, r.accountID, r.siteID, hb.TasksEnabled).Get(ctx, &res); err != nil {
		return sitewf.HeartbeatResult{}, fmt.Errorf("reading the site's deliveries: %w", err)
	}

	return res, nil
}

// record writes the current state to the store. A site that no longer
// exists clears r.exists rather than failing the workflow.
func (r *run) record(ctx workflow.Context, a *Activities, accountID, siteID string) error {
	r.dirty = false
	st := store.SiteStatus{
		LastContactAt:   r.state.LastContactAt,
		OperatorVersion: r.state.OperatorVersion,
		TasksEnabled:    r.state.TasksEnabled,
		AllowedImages:   slices.Clone(r.state.AllowedImages),
	}

	err := workflow.ExecuteActivity(ctx, a.RecordSiteStatus, accountID, siteID, st).Get(ctx, nil)
	if appErr, ok := errors.AsType[*temporal.ApplicationError](err); ok && appErr.Type() == sitewf.ErrTypeUnknownSite {
		r.exists = false
		return nil
	}

	if err != nil {
		return fmt.Errorf("recording site status: %w", err)
	}

	r.state.LastWrittenContactAt = st.LastContactAt

	return nil
}

// awaitHandlers waits for every update handler to finish, which the workflow
// must do before it completes or continues as new.
func awaitHandlers(ctx workflow.Context) error {
	return workflow.Await(ctx, func() bool { return workflow.AllHandlersFinished(ctx) })
}
