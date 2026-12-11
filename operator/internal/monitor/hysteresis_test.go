package monitor_test

import (
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/pseudomuto/tmprl-connector/internal/sitehealth"
	"github.com/pseudomuto/tmprl-connector/operator/internal/monitor"
)

const (
	healthy   = sitehealth.Healthy
	degraded  = sitehealth.Degraded
	unhealthy = sitehealth.Unhealthy
	unknown   = sitehealth.Unknown
)

func TestTracker(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		observed []sitehealth.State
		want     []sitehealth.State
	}{
		{
			name:     "the first observation is reported as is",
			observed: []sitehealth.State{unhealthy},
			want:     []sitehealth.State{unhealthy},
		},
		{
			name:     "getting worse is reported immediately",
			observed: []sitehealth.State{healthy, degraded, unhealthy},
			want:     []sitehealth.State{healthy, degraded, unhealthy},
		},
		{
			name:     "a recovery is reported after three runs",
			observed: []sitehealth.State{unhealthy, healthy, healthy, healthy},
			want:     []sitehealth.State{unhealthy, unhealthy, unhealthy, healthy},
		},
		{
			name: "a check that alternates never recovers",
			observed: []sitehealth.State{
				unhealthy, healthy, unhealthy, healthy, unhealthy, healthy, unhealthy,
			},
			want: []sitehealth.State{
				unhealthy, unhealthy, unhealthy, unhealthy, unhealthy, unhealthy, unhealthy,
			},
		},
		{
			name:     "a recovery needs three runs that agree",
			observed: []sitehealth.State{unhealthy, degraded, healthy, degraded},
			want:     []sitehealth.State{unhealthy, unhealthy, unhealthy, unhealthy},
		},
		{
			name:     "unknown runs don't count toward a recovery",
			observed: []sitehealth.State{unhealthy, unknown, unknown, healthy},
			want:     []sitehealth.State{unhealthy, unhealthy, unhealthy, unhealthy},
		},
		{
			name:     "an unknown run restarts a recovery",
			observed: []sitehealth.State{unhealthy, healthy, unknown, healthy, healthy, healthy},
			want:     []sitehealth.State{unhealthy, unhealthy, unhealthy, unhealthy, unhealthy, healthy},
		},
		{
			name:     "a partial recovery shows once three runs agree on it",
			observed: []sitehealth.State{unhealthy, degraded, degraded, degraded},
			want:     []sitehealth.State{unhealthy, unhealthy, unhealthy, degraded},
		},
		{
			name:     "becoming unknown takes three runs",
			observed: []sitehealth.State{healthy, unknown, unknown, unknown},
			want:     []sitehealth.State{healthy, healthy, healthy, unknown},
		},
		{
			name:     "leaving unknown is immediate",
			observed: []sitehealth.State{unknown, healthy},
			want:     []sitehealth.State{unknown, healthy},
		},
		{
			name:     "getting worse during a recovery resets it",
			observed: []sitehealth.State{degraded, healthy, healthy, unhealthy, healthy, healthy},
			want:     []sitehealth.State{degraded, degraded, degraded, unhealthy, unhealthy, unhealthy},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			tracker := monitor.NewTracker(3)
			start := time.Unix(1000, 0)
			for i, state := range tt.observed {
				got := tracker.Observe("site", []monitor.Observation{{Name: "check", State: state}},
					start.Add(time.Duration(i)*time.Second))
				require.Len(t, got, 1)
				require.Equal(t, tt.want[i], got[0].State, "run %d", i)
			}
		})
	}
}

func TestTrackerSinceAndReason(t *testing.T) {
	t.Parallel()

	tracker := monitor.NewTracker(3)
	t0, t1, t2 := time.Unix(1000, 0), time.Unix(1015, 0), time.Unix(1030, 0)

	got := tracker.Observe("site", []monitor.Observation{{Name: "check", State: healthy, Reason: "fine"}}, t0)
	require.Equal(t, t0, got[0].Since)

	t.Run("the reason follows the observation while the state holds", func(t *testing.T) {
		got := tracker.Observe("site", []monitor.Observation{{Name: "check", State: healthy, Reason: "still fine"}}, t1)
		require.Equal(t, "still fine", got[0].Reason)
		require.Equal(t, t0, got[0].Since)
	})

	t.Run("since moves only when the reported state changes", func(t *testing.T) {
		got := tracker.Observe("site", []monitor.Observation{{Name: "check", State: unhealthy, Reason: "down"}}, t2)
		require.Equal(t, unhealthy, got[0].State)
		require.Equal(t, "down", got[0].Reason)
		require.Equal(t, t2, got[0].Since)
	})

	t.Run("a pending recovery keeps the reported reason", func(t *testing.T) {
		got := tracker.Observe("site", []monitor.Observation{{Name: "check", State: healthy, Reason: "fine"}},
			t2.Add(15*time.Second))
		require.Equal(t, unhealthy, got[0].State)
		require.Equal(t, "down", got[0].Reason)
		require.Equal(t, t2, got[0].Since)
	})
}

func TestTrackerChecksAndSites(t *testing.T) {
	t.Parallel()

	t.Run("results are sorted by check name", func(t *testing.T) {
		t.Parallel()

		tracker := monitor.NewTracker(3)
		got := tracker.Observe("site", []monitor.Observation{
			{Name: "shards", State: healthy}, {Name: "backlog", State: healthy}, {Name: "frontend", State: healthy},
		}, time.Unix(1000, 0))
		require.Equal(t, []string{"backlog", "frontend", "shards"}, names(got))
	})

	t.Run("a check that's no longer observed is dropped", func(t *testing.T) {
		t.Parallel()

		tracker := monitor.NewTracker(3)
		tracker.Observe("site", []monitor.Observation{{Name: "a", State: healthy}, {Name: "b", State: healthy}},
			time.Unix(1000, 0))
		got := tracker.Observe("site", []monitor.Observation{{Name: "a", State: healthy}}, time.Unix(1015, 0))
		require.Equal(t, []string{"a"}, names(got))
	})

	t.Run("forgetting a site makes its next observation a first one", func(t *testing.T) {
		t.Parallel()

		tracker := monitor.NewTracker(3)
		tracker.Observe("site", []monitor.Observation{{Name: "a", State: unhealthy}}, time.Unix(1000, 0))
		tracker.Forget("site")
		got := tracker.Observe("site", []monitor.Observation{{Name: "a", State: healthy}}, time.Unix(1015, 0))
		require.Equal(t, healthy, got[0].State)
	})

	t.Run("sites are tracked separately", func(t *testing.T) {
		t.Parallel()

		tracker := monitor.NewTracker(3)
		tracker.Observe("one", []monitor.Observation{{Name: "a", State: unhealthy}}, time.Unix(1000, 0))
		got := tracker.Observe("two", []monitor.Observation{{Name: "a", State: healthy}}, time.Unix(1000, 0))
		require.Equal(t, healthy, got[0].State)
	})
}

func TestTrackerSeed(t *testing.T) {
	t.Parallel()

	t.Run("a seeded site keeps damping a recovery across a restart", func(t *testing.T) {
		t.Parallel()

		since := time.Unix(900, 0)
		tracker := monitor.NewTracker(3)
		tracker.Seed("site", []monitor.Reported{{Name: "a", State: unhealthy, Reason: "down", Since: since}})

		got := tracker.Observe("site", []monitor.Observation{{Name: "a", State: healthy, Reason: "up"}}, time.Unix(1000, 0))
		require.Equal(t, unhealthy, got[0].State)
		require.Equal(t, since, got[0].Since)
	})

	t.Run("a seeded site still reports getting worse immediately", func(t *testing.T) {
		t.Parallel()

		tracker := monitor.NewTracker(3)
		tracker.Seed("site", []monitor.Reported{{Name: "a", State: healthy, Since: time.Unix(900, 0)}})

		got := tracker.Observe("site", []monitor.Observation{{Name: "a", State: unhealthy}}, time.Unix(1000, 0))
		require.Equal(t, unhealthy, got[0].State)
	})

	t.Run("seeding a site already tracked changes nothing", func(t *testing.T) {
		t.Parallel()

		tracker := monitor.NewTracker(3)
		tracker.Observe("site", []monitor.Observation{{Name: "a", State: unhealthy}}, time.Unix(1000, 0))
		tracker.Seed("site", []monitor.Reported{{Name: "a", State: healthy, Since: time.Unix(900, 0)}})

		got := tracker.Observe("site", []monitor.Observation{{Name: "a", State: unhealthy}}, time.Unix(1015, 0))
		require.Equal(t, unhealthy, got[0].State)
		require.Equal(t, time.Unix(1000, 0), got[0].Since)
	})
}

func TestTrackerConcurrent(t *testing.T) {
	t.Parallel()

	tracker := monitor.NewTracker(3)
	var wg sync.WaitGroup
	for i := range 10 {
		wg.Go(func() {
			site := fmt.Sprintf("site-%d", i)
			for j := range 20 {
				tracker.Observe(site, []monitor.Observation{{Name: "a", State: healthy}}, time.Unix(int64(j), 0))
			}
			tracker.Forget(site)
		})
	}
	wg.Wait()
}

func names(reported []monitor.Reported) []string {
	out := make([]string, 0, len(reported))
	for _, r := range reported {
		out = append(out, r.Name)
	}
	return out
}
