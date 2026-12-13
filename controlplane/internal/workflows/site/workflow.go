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
	"github.com/pseudomuto/tmprl-connector/internal/sitehealth"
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

	// noContactAfter is how long a site that reports health may go without a
	// heartbeat before the workflow records it as out of contact.
	noContactAfter = 3 * time.Minute

	// retainHealthEvents is how long a site's health events are kept, and
	// pruneEvery how often the workflow prunes older ones.
	retainHealthEvents = 90 * 24 * time.Hour
	pruneEvery         = 24 * time.Hour

	// reasonNoContact is the reason of the health recorded for a quiet site.
	reasonNoContact = "no contact"

	// errTypeInvalidHealth is the application error type RecordSiteStatus
	// fails with when the store refuses the health.
	errTypeInvalidHealth = "InvalidHealth"
)

var (
	// activityOptions are the options every activity of the workflow starts
	// from.
	activityOptions = workflow.ActivityOptions{StartToCloseTimeout: activityTimeout}

	// pruneRetries bounds the prune's attempts. Pruning can wait a day, so a
	// failing prune gives up after a few tries rather than holding up the
	// site's next write; the next write tries it again.
	pruneRetries = &temporal.RetryPolicy{MaximumAttempts: 3}
)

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
		// Health is the site's latest health, nil while monitoring is off;
		// WrittenHealth is the health last written to the store.
		Health        []sitehealth.Check
		WrittenHealth []sitehealth.Check
		// LastPrunedAt is when the site's old health events were last pruned.
		LastPrunedAt time.Time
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
		if err := r.wait(ctx); err != nil {
			return err
		}

		if r.dirty {
			// The nudge goes with the write it covers. A heartbeat during the
			// write sets it again, for the write that heartbeat needs.
			nudge := r.nudge
			r.nudge = false

			wrote, err := r.record(ctx, a, accountID, siteID)
			if err != nil {
				return err
			}
			if !wrote {
				// Nothing was written (the site is gone, or the store
				// refused the health and a retry is queued): the nudge
				// waits for the write that lands.
				r.nudge = r.nudge || nudge
				continue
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

	var health []sitehealth.Check
	if hb.Health != nil {
		health = hb.Health.Checks
	}
	// A health change is written at once; new reasons alone wait for the
	// next contact write.
	healthChanged := !sitehealth.SameStates(health, r.state.WrittenHealth)

	r.state.LastContactAt = now
	r.state.OperatorVersion = hb.OperatorVersion
	r.state.TasksEnabled = hb.TasksEnabled
	r.state.AllowedImages = hb.AllowedImages
	r.state.Health = health

	if changed || healthChanged || now.Sub(r.state.LastWrittenContactAt) >= contactInterval {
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
	if err := workflow.ExecuteActivity(ctx, a.Deliveries, r.accountID, r.siteID, hb).Get(ctx, &res); err != nil {
		return sitewf.HeartbeatResult{}, fmt.Errorf("reading the site's deliveries: %w", err)
	}

	return res, nil
}

// record writes the current state to the store and reports whether it did.
// A site that no longer exists clears r.exists rather than failing the
// workflow.
func (r *run) record(ctx workflow.Context, a *Activities, accountID, siteID string) (bool, error) {
	r.dirty = false
	now := workflow.Now(ctx)
	st := store.SiteStatus{
		LastContactAt:   r.state.LastContactAt,
		OperatorVersion: r.state.OperatorVersion,
		TasksEnabled:    r.state.TasksEnabled,
		AllowedImages:   slices.Clone(r.state.AllowedImages),
		Health:          slices.Clone(r.state.Health),
		HealthAt:        now,
	}

	err := workflow.ExecuteActivity(ctx, a.RecordSiteStatus, accountID, siteID, st).Get(ctx, nil)
	if appErr, ok := errors.AsType[*temporal.ApplicationError](err); ok {
		switch appErr.Type() {
		case sitewf.ErrTypeUnknownSite:
			r.exists = false
			return false, nil
		case errTypeInvalidHealth:
			// The data plane validates health, so this only comes from a
			// forged call or rules changed in the wrong order. Write the
			// health last written instead; if that's what was refused,
			// write the monitor check, which always passes; and if even
			// that is refused, fail rather than spin: the next heartbeat
			// restarts the workflow.
			var fallback []sitehealth.Check
			switch {
			case !slices.Equal(st.Health, r.state.WrittenHealth):
				fallback = slices.Clone(r.state.WrittenHealth)
			case !slices.Equal(st.Health, unrecordableHealth()):
				fallback = unrecordableHealth()
			default:
				return false, fmt.Errorf("recording site status: the store refused even the monitor check: %w", err)
			}
			workflow.GetLogger(ctx).Warn("the store refused the site's health; writing a fallback",
				"error", appErr.Error())
			r.state.Health = fallback
			r.dirty = true
			return false, nil
		}
	}

	if err != nil {
		return false, fmt.Errorf("recording site status: %w", err)
	}

	r.state.LastWrittenContactAt = st.LastContactAt
	r.state.WrittenHealth = st.Health

	if now.Sub(r.state.LastPrunedAt) >= pruneEvery {
		pruneOpts := activityOptions
		pruneOpts.RetryPolicy = pruneRetries
		pruneCtx := workflow.WithActivityOptions(ctx, pruneOpts)
		err := workflow.ExecuteActivity(pruneCtx, a.PruneSiteHealthEvents, accountID, siteID,
			now.Add(-retainHealthEvents)).Get(ctx, nil)
		if err != nil {
			workflow.GetLogger(ctx).Warn("pruning the site's health events; trying again on the next write",
				"error", err.Error())
		} else {
			r.state.LastPrunedAt = now
		}
	}

	return true, nil
}

// wait blocks until there's something to write or the run should continue
// as new. While the site reports health, it also wakes once the site has
// been quiet for noContactAfter, and records that.
func (r *run) wait(ctx workflow.Context) error {
	ready := func() bool { return r.dirty || workflow.GetInfo(ctx).GetContinueAsNewSuggested() }
	for {
		// Health that's already unknown, the no contact health included,
		// has nothing to add by going quiet.
		if r.state.Health == nil || sitehealth.Overall(r.state.Health) == sitehealth.Unknown {
			return workflow.Await(ctx, ready)
		}

		left := r.state.LastContactAt.Add(noContactAfter).Sub(workflow.Now(ctx))
		if left <= 0 {
			r.state.Health = noContactHealth()
			r.dirty = true
			return nil
		}
		ok, err := workflow.AwaitWithTimeout(ctx, left, ready)
		if err != nil || ok {
			return err
		}
		// Timed out, but a heartbeat may have arrived without anything to
		// write: the next pass measures from its contact.
	}
}

// noContactHealth is the health recorded for a site that went quiet.
func noContactHealth() []sitehealth.Check {
	return []sitehealth.Check{{Name: sitehealth.MonitorCheck, State: sitehealth.Unknown, Reason: reasonNoContact}}
}

// unrecordableHealth is the health written when the store refuses both the
// site's health and the health last written.
func unrecordableHealth() []sitehealth.Check {
	return []sitehealth.Check{
		{Name: sitehealth.MonitorCheck, State: sitehealth.Unknown, Reason: "health couldn't be recorded"},
	}
}

// awaitHandlers waits for every update handler to finish, which the workflow
// must do before it completes or continues as new.
func awaitHandlers(ctx workflow.Context) error {
	return workflow.Await(ctx, func() bool { return workflow.AllHandlersFinished(ctx) })
}
