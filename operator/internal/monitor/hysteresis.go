package monitor

import (
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/pseudomuto/tmprl-connector/internal/sitehealth"
)

type (
	// Observation is one check's result from one run.
	Observation struct {
		Name   string
		State  sitehealth.State
		Reason string
	}

	// Reported is one check's damped result: what the monitor reports.
	Reported struct {
		Name   string
		State  sitehealth.State
		Reason string
		// Since is when State last changed.
		Since time.Time
	}

	// Tracker damps each Site's check results across runs. It's safe for
	// concurrent use.
	Tracker struct {
		runs  int
		mu    sync.Mutex
		sites map[string]map[string]*tracked
	}

	tracked struct {
		reported Reported
		// candidate is the state a pending change would report, and pending
		// how many runs in a row have observed it.
		candidate sitehealth.State
		pending   int
	}
)

// NewTracker returns a Tracker that reports a better state, or UNKNOWN, only
// after runs consecutive runs observe it.
func NewTracker(runs int) *Tracker {
	return &Tracker{runs: runs, sites: map[string]map[string]*tracked{}}
}

// Seed starts tracking site from reported, such as the SiteHealth a
// previous monitor wrote, so a restart doesn't skip a pending recovery or
// reset when each check last changed. It does nothing when site is already
// tracked.
func (t *Tracker) Seed(site string, reported []Reported) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if _, ok := t.sites[site]; ok {
		return
	}
	checks := make(map[string]*tracked, len(reported))
	for _, r := range reported {
		checks[r.Name] = &tracked{reported: r}
	}
	t.sites[site] = checks
}

// Forget drops everything tracked for site, so its next observation is a
// first one.
func (t *Tracker) Forget(site string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.sites, site)
}

// Observe records one run's observations for site at now and returns the
// reported result of each observed check, sorted by name. A check that
// isn't in observed is dropped.
func (t *Tracker) Observe(site string, observed []Observation, now time.Time) []Reported {
	t.mu.Lock()
	defer t.mu.Unlock()

	prev := t.sites[site]
	next := make(map[string]*tracked, len(observed))
	out := make([]Reported, 0, len(observed))
	for _, o := range observed {
		cur, ok := prev[o.Name]
		if !ok {
			cur = &tracked{reported: Reported{Name: o.Name, State: o.State, Reason: o.Reason, Since: now}}
		} else {
			t.step(cur, o, now)
		}
		next[o.Name] = cur
		out = append(out, cur.reported)
	}
	t.sites[site] = next

	slices.SortFunc(out, func(a, b Reported) int { return strings.Compare(a.Name, b.Name) })
	return out
}

// step applies one observation to a check already tracked.
func (t *Tracker) step(cur *tracked, o Observation, now time.Time) {
	switch {
	case o.State == cur.reported.State:
		cur.reported.Reason = o.Reason
		cur.candidate, cur.pending = "", 0
	case cur.reported.State == sitehealth.Unknown || worse(o.State, cur.reported.State):
		cur.reported = Reported{Name: o.Name, State: o.State, Reason: o.Reason, Since: now}
		cur.candidate, cur.pending = "", 0
	default:
		// Better, or into UNKNOWN: only runs that agree on the same state
		// count, so any other observation restarts the count.
		if o.State != cur.candidate {
			cur.candidate, cur.pending = o.State, 0
		}
		cur.pending++
		if cur.pending >= t.runs {
			cur.reported = Reported{Name: o.Name, State: o.State, Reason: o.Reason, Since: now}
			cur.candidate, cur.pending = "", 0
		}
	}
}

// worse reports whether a is a worse evaluated state than b. UNKNOWN is never
// worse: becoming unknown is damped like a recovery.
func worse(a, b sitehealth.State) bool {
	ra, okA := rank(a)
	rb, okB := rank(b)
	return okA && okB && ra > rb
}

// rank orders the evaluated states from best to worst; UNKNOWN has none.
func rank(s sitehealth.State) (int, bool) {
	switch s {
	case sitehealth.Healthy:
		return 0, true
	case sitehealth.Degraded:
		return 1, true
	case sitehealth.Unhealthy:
		return 2, true
	default:
		return 0, false
	}
}
