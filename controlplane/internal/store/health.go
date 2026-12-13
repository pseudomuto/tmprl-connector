package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/pseudomuto/tmprl-connector/controlplane/internal/store/internal/dbq"
	"github.com/pseudomuto/tmprl-connector/internal/sitehealth"
)

// ErrInvalidHealth means a site's health breaks the site health rules
// (sitehealth.Validate); the wrapped error says which.
var ErrInvalidHealth = errors.New("invalid site health")

type (
	// SiteHealth is a site's health as last recorded.
	SiteHealth struct {
		// State is derived from Checks (sitehealth.Overall).
		State  sitehealth.State
		Checks []sitehealth.Check
		// ChangedAt is when a check's state or the overall state last changed.
		ChangedAt time.Time
	}

	// SiteHealthEvent is one change to a site's health.
	SiteHealthEvent struct {
		ID int64
		At time.Time
		// State is nil, with no Checks, when monitoring turned off.
		State  *sitehealth.State
		Checks []sitehealth.Check
	}

	// SiteHealthEventCursor is where a page of site health events ended;
	// the next page starts after it.
	SiteHealthEventCursor struct {
		At time.Time
		ID int64
	}

	// ListSiteHealthParams selects a page of ListSiteHealth.
	ListSiteHealthParams struct {
		// AfterAccountID and AfterSiteID are the last site of the previous
		// page; both empty for the first page.
		AfterAccountID string
		AfterSiteID    string
		// State, when set, keeps only sites in that state, as served: a site
		// last heard from before NoContactBefore, or never, is Unknown.
		State *sitehealth.State
		// NoContactBefore is the read-time staleness cutoff, which callers
		// take from the same instant they serve the health at.
		NoContactBefore time.Time
		// Limit is the most sites to return, from 1 to math.MaxInt32.
		Limit int
	}
)

// ListSiteHealth returns a page of the sites with monitoring on in every
// active account, ordered by account then site. It's the one store read that
// crosses accounts, for global admins. A page shorter than p.Limit is the
// last one.
func (s *Store) ListSiteHealth(ctx context.Context, p ListSiteHealthParams) ([]*Site, error) {
	if p.Limit <= 0 || p.Limit > math.MaxInt32 {
		return nil, fmt.Errorf("listing site health: limit must be from 1 to %d, got %d", math.MaxInt32, p.Limit)
	}

	params := dbq.ListSiteHealthParams{
		AfterAccountID:  p.AfterAccountID,
		AfterSiteID:     p.AfterSiteID,
		NoContactBefore: &p.NoContactBefore,
		Lim:             int32(p.Limit),
	}
	if p.State != nil {
		params.State = pgtype.Text{String: string(*p.State), Valid: true}
	}

	rows, err := s.q.ListSiteHealth(ctx, params)
	if err != nil {
		return nil, fmt.Errorf("listing site health: %w", err)
	}

	sites := make([]*Site, 0, len(rows))
	for _, row := range rows {
		site, err := siteFromRow(row)
		if err != nil {
			return nil, err
		}
		sites = append(sites, site)
	}

	return sites, nil
}

// ListSiteHealthEvents returns up to limit of accountID's site's health
// events, newest first, after the cursor when it's set. It returns
// ErrNotFound if the account has no such site.
func (s *Store) ListSiteHealthEvents(ctx context.Context, accountID, siteID string, limit int,
	after *SiteHealthEventCursor) ([]SiteHealthEvent, error) {
	if _, err := s.q.GetSite(ctx, dbq.GetSiteParams{AccountID: accountID, ID: siteID}); err != nil {
		return nil, siteError(err, "listing health events of", siteID)
	}

	var rows []dbq.ListSiteHealthEventsRow
	var err error
	if after == nil {
		rows, err = s.q.ListSiteHealthEvents(ctx, dbq.ListSiteHealthEventsParams{
			AccountID: accountID, SiteID: siteID, Lim: int32(limit),
		})
	} else {
		var afterRows []dbq.ListSiteHealthEventsAfterRow
		afterRows, err = s.q.ListSiteHealthEventsAfter(ctx, dbq.ListSiteHealthEventsAfterParams{
			AccountID: accountID, SiteID: siteID, At: after.At, ID: after.ID, Lim: int32(limit),
		})
		for _, r := range afterRows {
			rows = append(rows, dbq.ListSiteHealthEventsRow(r))
		}
	}
	if err != nil {
		return nil, fmt.Errorf("listing health events of site %q: %w", siteID, err)
	}

	events := make([]SiteHealthEvent, 0, len(rows))
	for _, r := range rows {
		e := SiteHealthEvent{ID: r.ID, At: r.At}
		if r.State.Valid {
			state := sitehealth.State(r.State.String)
			e.State = &state
		}
		if r.Checks != nil {
			if err := json.Unmarshal(r.Checks, &e.Checks); err != nil {
				return nil, fmt.Errorf("reading health event %d of site %q: %w", r.ID, siteID, err)
			}
		}
		events = append(events, e)
	}
	return events, nil
}

// PruneSiteHealthEvents deletes accountID's site's health events from before
// before and returns how many it deleted.
func (s *Store) PruneSiteHealthEvents(ctx context.Context, accountID, siteID string, before time.Time) (int64, error) {
	n, err := s.q.PruneSiteHealthEvents(ctx, dbq.PruneSiteHealthEventsParams{
		AccountID: accountID, SiteID: siteID, At: before,
	})
	if err != nil {
		return 0, fmt.Errorf("pruning health events of site %q: %w", siteID, err)
	}
	return n, nil
}

// recordHealth writes st's health over row's (locked by the caller) and adds
// an event when it changed. st.Health has been validated.
func recordHealth(ctx context.Context, q *dbq.Queries, row dbq.Site, st SiteStatus) error {
	prev, err := healthFromRow(row)
	if err != nil {
		return err
	}
	if st.Health == nil {
		if prev == nil {
			return nil
		}
		if err := q.SetSiteHealth(ctx, dbq.SetSiteHealthParams{AccountID: row.AccountID, ID: row.ID}); err != nil {
			return err
		}
		return q.InsertSiteHealthEvent(ctx, dbq.InsertSiteHealthEventParams{
			AccountID: row.AccountID, SiteID: row.ID, At: st.HealthAt,
		})
	}

	checks, err := json.Marshal(st.Health)
	if err != nil {
		return fmt.Errorf("encoding the health of site %q: %w", row.ID, err)
	}
	state := sitehealth.Overall(st.Health)
	changed := prev == nil || prev.State != state || !sitehealth.SameStates(prev.Checks, st.Health)
	changedAt := row.HealthChangedAt
	if changed {
		changedAt = &st.HealthAt
	}

	stateText := pgtype.Text{String: string(state), Valid: true}
	if err := q.SetSiteHealth(ctx, dbq.SetSiteHealthParams{
		AccountID: row.AccountID, ID: row.ID,
		HealthState: stateText, HealthChecks: checks, HealthChangedAt: changedAt,
	}); err != nil {
		return err
	}
	if !changed {
		return nil
	}
	return q.InsertSiteHealthEvent(ctx, dbq.InsertSiteHealthEventParams{
		AccountID: row.AccountID, SiteID: row.ID, At: st.HealthAt, State: stateText, Checks: checks,
	})
}

// healthFromRow is a site row's health, or nil while monitoring is off. The
// checks are only ever written from validated health, so failing to read
// them is an error, not empty checks.
func healthFromRow(row dbq.Site) (*SiteHealth, error) {
	if !row.HealthState.Valid {
		return nil, nil
	}
	h := &SiteHealth{State: sitehealth.State(row.HealthState.String)}
	if row.HealthChangedAt != nil {
		h.ChangedAt = *row.HealthChangedAt
	}
	if err := json.Unmarshal(row.HealthChecks, &h.Checks); err != nil {
		return nil, fmt.Errorf("reading the health of site %q: %w", row.ID, err)
	}
	return h, nil
}
