package site

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"go.temporal.io/sdk/temporal"
	"golang.org/x/sync/errgroup"

	"github.com/pseudomuto/tmprl-connector/controlplane/internal/store"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/tasks"
	"github.com/pseudomuto/tmprl-connector/internal/temporal/sitewf"
)

const (
	// maxDeliveries caps the pending tasks one heartbeat delivers.
	maxDeliveries = 10

	// maxCancellations caps the cancellations one heartbeat delivers.
	maxCancellations = 100

	// nudgeConcurrency caps the nudges NudgeTasks has in flight at once.
	nudgeConcurrency = 8
)

type (
	// TaskNudger nudges a task's workflow so it re-reads its task.
	// *taskwf.Client is one.
	TaskNudger interface {
		Nudge(ctx context.Context, accountID, taskID string) error
	}

	// Activities are the site workflow's activities, which read and write
	// sites in the control plane's store and nudge their tasks' workflows.
	Activities struct {
		Store *store.Store
		Tasks TaskNudger
	}
)

// Deliveries returns what a heartbeat from accountID's site siteID hands
// back: up to maxDeliveries of its PENDING tasks, oldest first, and the IDs
// of up to maxCancellations of its delivered tasks with a cancel request.
// hb only narrows the read. A task is delivered only if tasks.Evaluate passes
// it against the site as hb describes it (tasks enabled, every image in
// hb.AllowedImages), so a heartbeat that just removed an image doesn't get
// that image's tasks back while the store still holds the old allowlist. The
// limit applies before that filter, so a response can hold fewer than
// maxDeliveries tasks while more wait; they follow on later heartbeats.
// Cancellations are returned whatever hb says.
func (a *Activities) Deliveries(ctx context.Context, accountID, siteID string, hb sitewf.Heartbeat) (sitewf.HeartbeatResult, error) {
	var res sitewf.HeartbeatResult
	if hb.TasksEnabled {
		pending, err := a.Store.ListDeliveries(ctx, accountID, siteID, maxDeliveries)
		if err != nil {
			return sitewf.HeartbeatResult{}, fmt.Errorf("reading site %q's deliveries: %w", siteID, err)
		}

		now := time.Now()
		reported := &store.Site{
			LastContactAt: &now,
			TasksEnabled:  hb.TasksEnabled,
			AllowedImages: hb.AllowedImages,
		}

		res.Tasks = make([]sitewf.Delivery, 0, len(pending))
		for _, t := range pending {
			if state, _ := tasks.Evaluate(t, reported); state != store.TaskPending {
				continue
			}

			res.Tasks = append(res.Tasks, delivery(t))
		}
	}

	cancel, err := a.Store.ListCancellations(ctx, accountID, siteID, maxCancellations)
	if err != nil {
		return sitewf.HeartbeatResult{}, fmt.Errorf("reading site %q's cancellations: %w", siteID, err)
	}
	res.Cancel = cancel

	return res, nil
}

// NudgeTasks nudges the workflow of every unfinished task of accountID's
// site siteID, as listed in the store, so each re-evaluates the task against
// the site's status. It nudges up to nudgeConcurrency at a time and tries
// every task, joining the errors, so one unreachable workflow doesn't keep
// the rest from their nudge; a retry nudges them all again, which only costs
// another re-read.
func (a *Activities) NudgeTasks(ctx context.Context, accountID, siteID string) error {
	ids, err := a.Store.ListUnfinishedTaskIDs(ctx, accountID, siteID)
	if err != nil {
		return fmt.Errorf("listing site %q's unfinished tasks: %w", siteID, err)
	}

	var (
		g    errgroup.Group
		mu   sync.Mutex
		errs []error
	)
	g.SetLimit(nudgeConcurrency)

	for _, id := range ids {
		g.Go(func() error {
			if err := a.Tasks.Nudge(ctx, accountID, id); err != nil {
				mu.Lock()
				errs = append(errs, fmt.Errorf("nudging task %q: %w", id, err))
				mu.Unlock()
			}

			// A failure is collected, not returned, so it doesn't stand in for
			// the others.
			return nil
		})
	}
	_ = g.Wait()

	return errors.Join(errs...)
}

// SiteExists reports whether accountID has a site with the ID siteID.
func (a *Activities) SiteExists(ctx context.Context, accountID, siteID string) (bool, error) {
	_, err := a.Store.GetSite(ctx, accountID, siteID)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}

	if err != nil {
		return false, fmt.Errorf("checking site %q exists: %w", siteID, err)
	}

	return true, nil
}

// RecordSiteStatus writes st as the status of accountID's site siteID. When
// the site doesn't exist it fails with a non-retryable application error of
// type sitewf.ErrTypeUnknownSite, since retrying can't bring the site back.
func (a *Activities) RecordSiteStatus(ctx context.Context, accountID, siteID string, st store.SiteStatus) error {
	err := a.Store.RecordSiteStatus(ctx, accountID, siteID, st)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return temporal.NewNonRetryableApplicationError(err.Error(), sitewf.ErrTypeUnknownSite, err)
	case errors.Is(err, store.ErrInvalidHealth):
		// Retrying can't make it valid, and the workflow falls back on the
		// health it last wrote.
		return temporal.NewNonRetryableApplicationError(err.Error(), errTypeInvalidHealth, err)
	}

	return err
}

// PruneSiteHealthEvents deletes accountID's site siteID's health events from
// before before.
func (a *Activities) PruneSiteHealthEvents(ctx context.Context, accountID, siteID string, before time.Time) error {
	_, err := a.Store.PruneSiteHealthEvents(ctx, accountID, siteID, before)
	return err
}

// delivery returns t as it's delivered to its site.
func delivery(t *store.Task) sitewf.Delivery {
	d := sitewf.Delivery{
		ID:        t.ID,
		Kind:      t.Kind,
		Manifest:  []byte(t.Manifest),
		Retention: t.Retention,

		TemporalAccess: t.TemporalAccess,
	}

	if len(t.Permissions) > 0 {
		d.Permissions = make([]sitewf.Permission, 0, len(t.Permissions))
	}

	for _, p := range t.Permissions {
		d.Permissions = append(d.Permissions, sitewf.Permission{
			Verb: p.Verb, Group: p.Group, Resource: p.Resource, Name: p.Name,
		})
	}

	return d
}
