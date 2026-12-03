package site

import (
	"context"
	"errors"
	"fmt"

	"go.temporal.io/sdk/temporal"

	"github.com/pseudomuto/tmprl-connector/controlplane/internal/store"
	"github.com/pseudomuto/tmprl-connector/internal/temporal/sitewf"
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

// NudgeTasks nudges the workflow of every unfinished task of accountID's
// site siteID, as listed in the store, so each re-evaluates the task against
// the site's status. It tries every task and returns the first error, so
// one unreachable workflow doesn't keep the rest from their nudge; a retry
// nudges them all again, which only costs another re-read.
func (a *Activities) NudgeTasks(ctx context.Context, accountID, siteID string) error {
	ids, err := a.Store.ListUnfinishedTaskIDs(ctx, accountID, siteID)
	if err != nil {
		return fmt.Errorf("listing site %q's unfinished tasks: %w", siteID, err)
	}

	var first error
	for _, id := range ids {
		if err := a.Tasks.Nudge(ctx, accountID, id); err != nil && first == nil {
			first = fmt.Errorf("nudging task %q: %w", id, err)
		}
	}

	return first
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
	if errors.Is(err, store.ErrNotFound) {
		return temporal.NewNonRetryableApplicationError(err.Error(), sitewf.ErrTypeUnknownSite, err)
	}

	return err
}
