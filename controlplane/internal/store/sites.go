package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/pseudomuto/tmprl-connector/controlplane/internal/store/internal/dbq"
)

// sitesPkey is the sites primary key constraint, whose violation means the
// account already has a site with that ID.
const sitesPkey = "sites_pkey"

// Site is where an account runs the operator. Its ID is unique within its
// account and appears in the site's certificate, so it never changes.
type Site struct {
	AccountID   string
	ID          string
	Description string
	CreatedAt   time.Time
	UpdatedAt   time.Time

	// LastContactAt is when the site last reported in, or nil until the first
	// recorded heartbeat.
	LastContactAt *time.Time
	// OperatorVersion is the operator version the site last reported.
	OperatorVersion string
	// TasksEnabled is whether the site last reported that it runs tasks.
	TasksEnabled bool
	// AllowedImages is the task image allowlist the site last reported. It is
	// never nil.
	AllowedImages []string
}

// SiteStatus is what a site's heartbeat reports, as recorded by
// RecordSiteStatus. Each recording replaces the previous status.
type SiteStatus struct {
	LastContactAt   time.Time
	OperatorVersion string
	TasksEnabled    bool
	AllowedImages   []string
}

// CreateSite creates a site with the given ID in the active account
// accountID. It returns ErrAlreadyExists if the account already has a site
// with that ID, ErrNotFound if there's no such account, and
// ErrAccountDeleted if the account is deleted.
func (s *Store) CreateSite(ctx context.Context, accountID, id, description string) (*Site, error) {
	var site dbq.Site
	if err := s.inTx(ctx, func(q *dbq.Queries) error {
		acct, err := q.GetAccountForUpdate(ctx, accountID)
		if err != nil {
			return err
		}

		if acct.DeletedAt != nil {
			return ErrAccountDeleted
		}

		site, err = q.CreateSite(ctx, dbq.CreateSiteParams{AccountID: accountID, ID: id, Description: description})
		return err
	}); err != nil {
		var pgErr *pgconn.PgError
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			return nil, fmt.Errorf("creating site %q: account %q: %w", id, accountID, ErrNotFound)
		case errors.As(err, &pgErr) && pgErr.Code == uniqueViolation && pgErr.ConstraintName == sitesPkey:
			return nil, fmt.Errorf("creating site %q: %w", id, ErrAlreadyExists)
		default:
			return nil, fmt.Errorf("creating site %q: %w", id, err)
		}
	}

	return siteFromRow(site), nil
}

// DeleteSite deletes accountID's site with the given ID and returns it, so
// the ID can be reused, along with the IDs of its tasks that weren't
// finished, whose workflows the caller should end. Every task of the site
// goes with it. It returns ErrNotFound if the account has no such site.
func (s *Store) DeleteSite(ctx context.Context, accountID, id string) (*Site, []string, error) {
	var (
		row     dbq.Site
		taskIDs []string
	)

	if err := s.inTx(ctx, func(q *dbq.Queries) error {
		// CreateTask holds the account's lock too, so no task can appear
		// between listing the unfinished ones and deleting the site.
		if _, err := q.GetAccountForUpdate(ctx, accountID); err != nil {
			return err
		}

		var err error
		taskIDs, err = q.ListUnfinishedTaskIDs(ctx, dbq.ListUnfinishedTaskIDsParams{AccountID: accountID, SiteID: id})
		if err != nil {
			return fmt.Errorf("listing its unfinished tasks: %w", err)
		}

		row, err = q.DeleteSite(ctx, dbq.DeleteSiteParams{AccountID: accountID, ID: id})
		return err
	}); err != nil {
		return nil, nil, siteError(err, "deleting", id)
	}

	if taskIDs == nil {
		taskIDs = []string{}
	}

	return siteFromRow(row), taskIDs, nil
}

// GetSite returns accountID's site with the given ID. It returns ErrNotFound
// if the account has no such site.
func (s *Store) GetSite(ctx context.Context, accountID, id string) (*Site, error) {
	row, err := s.q.GetSite(ctx, dbq.GetSiteParams{AccountID: accountID, ID: id})
	if err != nil {
		return nil, siteError(err, "getting", id)
	}

	return siteFromRow(row), nil
}

// ListSites returns accountID's sites, sorted by ID.
func (s *Store) ListSites(ctx context.Context, accountID string) ([]*Site, error) {
	rows, err := s.q.ListSites(ctx, accountID)
	if err != nil {
		return nil, fmt.Errorf("listing sites: %w", err)
	}

	sites := make([]*Site, 0, len(rows))
	for _, row := range rows {
		sites = append(sites, siteFromRow(row))
	}

	return sites, nil
}

// RecordSiteStatus replaces the status of accountID's site with the given ID
// and leaves its updated_at alone, since that tracks user edits. It returns
// ErrNotFound if the account has no such site.
func (s *Store) RecordSiteStatus(ctx context.Context, accountID, id string, st SiteStatus) error {
	images := st.AllowedImages
	if images == nil {
		images = []string{}
	}

	n, err := s.q.SetSiteStatus(ctx, dbq.SetSiteStatusParams{
		AccountID:       accountID,
		ID:              id,
		LastContactAt:   &st.LastContactAt,
		OperatorVersion: st.OperatorVersion,
		TasksEnabled:    st.TasksEnabled,
		AllowedImages:   images,
	})
	if err != nil {
		return fmt.Errorf("recording status of site %q: %w", id, err)
	}

	if n == 0 {
		return fmt.Errorf("recording status of site %q: %w", id, ErrNotFound)
	}

	return nil
}

// UpdateSiteDescription sets the description of accountID's site with the
// given ID and returns the site. It returns ErrNotFound if the account has no
// such site.
func (s *Store) UpdateSiteDescription(ctx context.Context, accountID, id, description string) (*Site, error) {
	row, err := s.q.SetSiteDescription(ctx, dbq.SetSiteDescriptionParams{
		AccountID:   accountID,
		ID:          id,
		Description: description,
	})
	if err != nil {
		return nil, siteError(err, "updating", id)
	}

	return siteFromRow(row), nil
}

// siteError wraps an error from doing what to site id, mapping a missing row
// to ErrNotFound.
func siteError(err error, what, id string) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("%s site %q: %w", what, id, ErrNotFound)
	}

	return fmt.Errorf("%s site %q: %w", what, id, err)
}

// siteFromRow converts a generated site row to a Site.
func siteFromRow(row dbq.Site) *Site {
	return &Site{
		AccountID:   row.AccountID,
		ID:          row.ID,
		Description: row.Description,
		CreatedAt:   row.CreatedAt,
		UpdatedAt:   row.UpdatedAt,

		LastContactAt:   row.LastContactAt,
		OperatorVersion: row.OperatorVersion,
		TasksEnabled:    row.TasksEnabled,
		AllowedImages:   row.AllowedImages,
	}
}
