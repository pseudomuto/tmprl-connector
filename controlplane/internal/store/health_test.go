package store_test

import (
	"context"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/require"

	"github.com/pseudomuto/tmprl-connector/controlplane/internal/store"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/store/storetest"
	"github.com/pseudomuto/tmprl-connector/internal/sitehealth"
)

func TestSiteHealthStatesMatchTheSchema(t *testing.T) {
	t.Parallel()

	databaseURL := storetest.NewDatabase(t)
	s := storetest.OpenStore(t, databaseURL)
	_, err := s.Migrate(t.Context())
	require.NoError(t, err)
	acme, _ := twoAccounts(t, s)
	ensureSite(t, s, acme.ID, "edge-1")

	for _, state := range sitehealth.States() {
		t.Run(string(state)+" is accepted by the schema", func(t *testing.T) {
			require.NoError(t, s.RecordSiteStatus(t.Context(), acme.ID, "edge-1", status(time.Now(),
				sitehealth.Check{Name: "frontend", State: state})))
			got, err := s.GetSite(t.Context(), acme.ID, "edge-1")
			require.NoError(t, err)
			require.Equal(t, state, got.Health.State)
		})
	}

	t.Run("a state sitehealth doesn't know is refused by the schema", func(t *testing.T) {
		conn, err := pgx.Connect(t.Context(), databaseURL)
		require.NoError(t, err)
		t.Cleanup(func() { _ = conn.Close(context.Background()) })

		_, err = conn.Exec(t.Context(), `UPDATE sites SET health_state = 'BOGUS' WHERE account_id = $1`, acme.ID)
		var pgErr *pgconn.PgError
		require.ErrorAs(t, err, &pgErr)
		require.Equal(t, "23514", pgErr.Code)
		require.Equal(t, "sites_health_state_check", pgErr.ConstraintName)
	})
}

func TestSiteHealthColumnsAgree(t *testing.T) {
	t.Parallel()

	databaseURL := storetest.NewDatabase(t)
	s := storetest.OpenStore(t, databaseURL)
	_, err := s.Migrate(t.Context())
	require.NoError(t, err)
	acme, _ := twoAccounts(t, s)
	ensureSite(t, s, acme.ID, "edge-1")

	conn, err := pgx.Connect(t.Context(), databaseURL)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close(context.Background()) })

	_, err = conn.Exec(t.Context(), `UPDATE sites SET health_state = 'HEALTHY' WHERE account_id = $1`, acme.ID)
	var pgErr *pgconn.PgError
	require.ErrorAs(t, err, &pgErr)
	require.Equal(t, "23514", pgErr.Code)
	require.Equal(t, "sites_health_state_and_checks", pgErr.ConstraintName)
}

func TestRecordSiteHealth(t *testing.T) {
	t.Parallel()

	s := storetest.NewStore(t)
	acme, globex := twoAccounts(t, s)
	t0 := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

	t.Run("the first health is stored with an event", func(t *testing.T) {
		t.Parallel()

		ensureSite(t, s, acme.ID, "first")
		require.NoError(t, s.RecordSiteStatus(t.Context(), acme.ID, "first", status(t0,
			check("frontend", sitehealth.Healthy, "up"), check("persistence", sitehealth.Degraded, "slow"))))

		got, err := s.GetSite(t.Context(), acme.ID, "first")
		require.NoError(t, err)
		require.Equal(t, &store.SiteHealth{
			State: sitehealth.Degraded,
			Checks: []sitehealth.Check{
				check("frontend", sitehealth.Healthy, "up"), check("persistence", sitehealth.Degraded, "slow"),
			},
			ChangedAt: t0,
		}, normalized(got.Health))
		require.Len(t, events(t, s, acme.ID, "first"), 1)
	})

	t.Run("the same states with new reasons write no event", func(t *testing.T) {
		t.Parallel()

		ensureSite(t, s, acme.ID, "reasons")
		for i, reason := range []string{"one", "two", "three"} {
			require.NoError(t, s.RecordSiteStatus(t.Context(), acme.ID, "reasons", status(t0.Add(time.Duration(i)*time.Minute),
				check("frontend", sitehealth.Healthy, reason))))
		}

		require.Len(t, events(t, s, acme.ID, "reasons"), 1)
		got, err := s.GetSite(t.Context(), acme.ID, "reasons")
		require.NoError(t, err)
		require.Equal(t, "three", got.Health.Checks[0].Reason)
		require.Equal(t, t0, got.Health.ChangedAt.UTC(), "changed_at moves only with a change")
	})

	t.Run("a changed check state writes an event, even with the same overall state", func(t *testing.T) {
		t.Parallel()

		ensureSite(t, s, acme.ID, "swap")
		require.NoError(t, s.RecordSiteStatus(t.Context(), acme.ID, "swap", status(t0,
			check("a", sitehealth.Healthy, ""), check("b", sitehealth.Degraded, ""))))
		require.NoError(t, s.RecordSiteStatus(t.Context(), acme.ID, "swap", status(t0.Add(time.Minute),
			check("a", sitehealth.Degraded, ""), check("b", sitehealth.Healthy, ""))))

		require.Len(t, events(t, s, acme.ID, "swap"), 2)
	})

	t.Run("monitoring turning off clears the health with an event; staying off writes nothing", func(t *testing.T) {
		t.Parallel()

		ensureSite(t, s, acme.ID, "off")
		require.NoError(t, s.RecordSiteStatus(t.Context(), acme.ID, "off", status(t0,
			check("frontend", sitehealth.Healthy, ""))))
		require.NoError(t, s.RecordSiteStatus(t.Context(), acme.ID, "off", store.SiteStatus{LastContactAt: t0.Add(time.Minute),
			HealthAt: t0.Add(time.Minute)}))
		require.NoError(t, s.RecordSiteStatus(t.Context(), acme.ID, "off", store.SiteStatus{LastContactAt: t0.Add(2 * time.Minute),
			HealthAt: t0.Add(2 * time.Minute)}))

		got, err := s.GetSite(t.Context(), acme.ID, "off")
		require.NoError(t, err)
		require.Nil(t, got.Health)
		evs := events(t, s, acme.ID, "off")
		require.Len(t, evs, 2)
		require.Nil(t, evs[0].State, "the newest event is monitoring turning off")
		require.Empty(t, evs[0].Checks)
	})

	t.Run("health sitehealth refuses writes nothing", func(t *testing.T) {
		t.Parallel()

		ensureSite(t, s, acme.ID, "refused")
		err := s.RecordSiteStatus(t.Context(), acme.ID, "refused", store.SiteStatus{
			LastContactAt: t0, OperatorVersion: "v9", HealthAt: t0,
			Health: []sitehealth.Check{
				{Name: sitehealth.MonitorCheck, State: sitehealth.Unknown},
				{Name: "frontend", State: sitehealth.Healthy},
			},
		})
		require.ErrorIs(t, err, store.ErrInvalidHealth)

		got, err := s.GetSite(t.Context(), acme.ID, "refused")
		require.NoError(t, err)
		require.Empty(t, got.OperatorVersion, "nothing is written, not even the status")
		require.Nil(t, got.Health)
		require.Empty(t, events(t, s, acme.ID, "refused"))
	})

	t.Run("an unknown site is ErrNotFound", func(t *testing.T) {
		t.Parallel()

		err := s.RecordSiteStatus(t.Context(), acme.ID, "nope", status(t0, check("frontend", sitehealth.Healthy, "")))
		require.ErrorIs(t, err, store.ErrNotFound)
	})

	t.Run("events are listed newest first and page by cursor", func(t *testing.T) {
		t.Parallel()

		ensureSite(t, s, acme.ID, "paged")
		states := []sitehealth.State{sitehealth.Healthy, sitehealth.Degraded, sitehealth.Unhealthy, sitehealth.Degraded,
			sitehealth.Healthy}
		for i, st := range states {
			require.NoError(t, s.RecordSiteStatus(t.Context(), acme.ID, "paged", status(t0.Add(time.Duration(i)*time.Minute),
				check("frontend", st, ""))))
		}

		var seen []sitehealth.State
		var after *store.SiteHealthEventCursor
		for range 3 {
			page, err := s.ListSiteHealthEvents(t.Context(), acme.ID, "paged", 2, after)
			require.NoError(t, err)
			for _, e := range page {
				seen = append(seen, *e.State)
			}
			if len(page) > 0 {
				last := page[len(page)-1]
				after = &store.SiteHealthEventCursor{At: last.At, ID: last.ID}
			}
		}
		require.Equal(t, []sitehealth.State{sitehealth.Healthy, sitehealth.Degraded, sitehealth.Unhealthy,
			sitehealth.Degraded, sitehealth.Healthy}, seen)
	})

	t.Run("another account's site is ErrNotFound", func(t *testing.T) {
		t.Parallel()

		ensureSite(t, s, globex.ID, "theirs")
		_, err := s.ListSiteHealthEvents(t.Context(), acme.ID, "theirs", 10, nil)
		require.ErrorIs(t, err, store.ErrNotFound)
	})

	t.Run("pruning deletes only that site's events before the cutoff", func(t *testing.T) {
		t.Parallel()

		ensureSite(t, s, acme.ID, "pruned")
		ensureSite(t, s, acme.ID, "kept")
		for i, st := range []sitehealth.State{sitehealth.Healthy, sitehealth.Degraded, sitehealth.Healthy} {
			at := t0.Add(time.Duration(i) * time.Hour)
			require.NoError(t, s.RecordSiteStatus(t.Context(), acme.ID, "pruned", status(at, check("frontend", st, ""))))
			require.NoError(t, s.RecordSiteStatus(t.Context(), acme.ID, "kept", status(at, check("frontend", st, ""))))
		}

		n, err := s.PruneSiteHealthEvents(t.Context(), acme.ID, "pruned", t0.Add(90*time.Minute))
		require.NoError(t, err)
		require.Equal(t, int64(2), n)
		require.Len(t, events(t, s, acme.ID, "pruned"), 1)
		require.Len(t, events(t, s, acme.ID, "kept"), 3)
	})

	t.Run("deleting the site deletes its events", func(t *testing.T) {
		t.Parallel()

		ensureSite(t, s, acme.ID, "deleted")
		require.NoError(t, s.RecordSiteStatus(t.Context(), acme.ID, "deleted", status(t0,
			check("frontend", sitehealth.Healthy, ""))))
		_, _, err := s.DeleteSite(t.Context(), acme.ID, "deleted")
		require.NoError(t, err)

		_, err = s.ListSiteHealthEvents(t.Context(), acme.ID, "deleted", 10, nil)
		require.ErrorIs(t, err, store.ErrNotFound)
		ensureSite(t, s, acme.ID, "deleted")
		require.Empty(t, events(t, s, acme.ID, "deleted"), "a new site with the old ID starts with no events")
	})
}

// status is a site status observed at with health checks.
func status(at time.Time, checks ...sitehealth.Check) store.SiteStatus {
	return store.SiteStatus{LastContactAt: at, HealthAt: at, Health: checks}
}

func check(name string, state sitehealth.State, reason string) sitehealth.Check {
	return sitehealth.Check{Name: name, State: state, Reason: reason}
}

func events(t *testing.T, s *store.Store, accountID, siteID string) []store.SiteHealthEvent {
	t.Helper()

	evs, err := s.ListSiteHealthEvents(t.Context(), accountID, siteID, 100, nil)
	require.NoError(t, err)
	return evs
}

// normalized returns h with its time in UTC, as Postgres returns local time.
func normalized(h *store.SiteHealth) *store.SiteHealth {
	if h == nil {
		return nil
	}
	out := *h
	out.ChangedAt = out.ChangedAt.UTC()
	return &out
}

func TestListSiteHealth(t *testing.T) {
	t.Parallel()

	s := storetest.NewStore(t)
	acme, globex := twoAccounts(t, s)
	now := time.Now().UTC().Truncate(time.Second)
	cutoff := now.Add(-3 * time.Minute)

	seed := func(accountID, siteID string, at time.Time, checks ...sitehealth.Check) {
		ensureSite(t, s, accountID, siteID)
		require.NoError(t, s.RecordSiteStatus(t.Context(), accountID, siteID, status(at, checks...)))
	}
	seed(acme.ID, "a-healthy", now, check("frontend", sitehealth.Healthy, ""))
	seed(acme.ID, "b-quiet", now.Add(-10*time.Minute), check("frontend", sitehealth.Healthy, ""))
	seed(acme.ID, "c-off", now)
	seed(globex.ID, "a-unhealthy", now, check("frontend", sitehealth.Unhealthy, ""))

	all := []string{acme.ID + "/a-healthy", acme.ID + "/b-quiet", globex.ID + "/a-unhealthy"}
	slices.Sort(all)

	list := func(t *testing.T, p store.ListSiteHealthParams) []string {
		t.Helper()
		p.NoContactBefore = cutoff
		sites, err := s.ListSiteHealth(t.Context(), p)
		require.NoError(t, err)
		ids := make([]string, 0, len(sites))
		for _, site := range sites {
			ids = append(ids, site.AccountID+"/"+site.ID)
		}
		return ids
	}

	t.Run("lists monitored sites by account then site", func(t *testing.T) {
		require.Equal(t, all, list(t, store.ListSiteHealthParams{Limit: 100}))
	})

	t.Run("a quiet site filters as unknown, whatever was stored", func(t *testing.T) {
		require.Equal(t, []string{acme.ID + "/a-healthy"},
			list(t, store.ListSiteHealthParams{Limit: 100, State: new(sitehealth.Healthy)}))
		require.Equal(t, []string{acme.ID + "/b-quiet"},
			list(t, store.ListSiteHealthParams{Limit: 100, State: new(sitehealth.Unknown)}))
	})

	t.Run("pages one site at a time across accounts", func(t *testing.T) {
		var got []string
		p := store.ListSiteHealthParams{Limit: 1}
		for range 4 {
			page := list(t, p)
			if len(page) == 0 {
				break
			}
			got = append(got, page...)
			p.AfterAccountID, p.AfterSiteID, _ = strings.Cut(page[0], "/")
		}
		require.Equal(t, all, got)
		require.Empty(t, list(t, p), "the page after the last site is empty")
	})

	t.Run("a deleted account's sites are left out", func(t *testing.T) {
		gone, err := s.CreateAccount(t.Context(), "Gone")
		require.NoError(t, err)
		seed(gone.ID, "edge-1", now, check("frontend", sitehealth.Healthy, ""))
		_, err = s.DeleteAccount(t.Context(), gone.ID)
		require.NoError(t, err)

		require.Equal(t, all, list(t, store.ListSiteHealthParams{Limit: 100}))
	})

	t.Run("a limit outside 1 to MaxInt32 is an error", func(t *testing.T) {
		for _, limit := range []int{0, -1, math.MaxInt32 + 1} {
			_, err := s.ListSiteHealth(t.Context(), store.ListSiteHealthParams{Limit: limit, NoContactBefore: cutoff})
			require.Error(t, err, "limit %d", limit)
		}
	})
}
