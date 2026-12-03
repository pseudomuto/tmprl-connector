package site

import (
	"context"
	"errors"
	"fmt"

	"go.temporal.io/sdk/temporal"

	"github.com/pseudomuto/tmprl-connector/controlplane/internal/store"
	"github.com/pseudomuto/tmprl-connector/internal/temporal/sitewf"
)

// Activities are the site workflow's activities, which read and write sites
// in the control plane's store.
type Activities struct {
	Store *store.Store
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
