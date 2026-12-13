package site_test

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/converter"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/testsuite"
	"go.temporal.io/sdk/workflow"

	"github.com/pseudomuto/tmprl-connector/controlplane/internal/store"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/workflows/site"
	"github.com/pseudomuto/tmprl-connector/internal/sitehealth"
	"github.com/pseudomuto/tmprl-connector/internal/temporal/sitewf"
)

type (
	// harness runs the site workflow in a test environment with its
	// activities mocked, recording every call they get.
	harness struct {
		t   *testing.T
		env *testsuite.TestWorkflowEnvironment

		mu          sync.Mutex
		exists      bool
		recordErr   error
		recordDelay time.Duration
		existsCalls []call
		records     []call
		nudges      []call
		// prunes are the cutoffs PruneSiteHealthEvents got.
		prunes []time.Time
		// pruneErr is what PruneSiteHealthEvents returns.
		pruneErr error
		// refuseHealth makes RecordSiteStatus fail as the store does for
		// invalid health, when it's given exactly these checks.
		refuseHealth []sitehealth.Check
		// refuse, when set, makes RecordSiteStatus refuse the health it's
		// given whenever it returns true.
		refuse func([]sitehealth.Check) bool
		// deliveries is what Deliveries returns, and deliveryCalls the calls
		// it got.
		deliveries    sitewf.HeartbeatResult
		deliveriesErr error
		// deliveriesDelay is how long each Deliveries attempt takes.
		deliveriesDelay time.Duration
		deliveryCalls   []deliveryCall
		// events is every RecordSiteStatus ("record") and NudgeTasks
		// ("nudge") call, in order.
		events []string
	}

	// call is one activity invocation.
	call struct {
		accountID string
		siteID    string
		status    store.SiteStatus
	}

	// deliveryCall is one Deliveries invocation.
	deliveryCall struct {
		accountID    string
		siteID       string
		tasksEnabled bool
		allowed      []string
	}

	// sent is a heartbeat sent by the harness and its outcome.
	sent struct {
		at     time.Time
		done   bool
		doneAt time.Time
		result any
		err    error
	}
)

func TestWorkflow(t *testing.T) {
	t.Parallel()

	hb := sitewf.Heartbeat{
		OperatorVersion: "v1.2.3",
		TasksEnabled:    true,
		AllowedImages:   []string{"ghcr.io/acme/*"},
	}

	t.Run("the first heartbeat records status", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t, sitewf.WorkflowID("acmeco", "gcp-1"))
		first := h.heartbeat(time.Second, hb)
		h.run()

		require.True(t, first.done)
		require.NoError(t, first.err)
		require.Len(t, h.records, 1)
		require.Equal(t, call{
			accountID: "acmeco",
			siteID:    "gcp-1",
			status: store.SiteStatus{
				LastContactAt:   first.at,
				OperatorVersion: hb.OperatorVersion,
				TasksEnabled:    hb.TasksEnabled,
				AllowedImages:   hb.AllowedImages,
				HealthAt:        first.at,
			},
		}, h.records[0])
		require.Equal(t, []call{{accountID: "acmeco", siteID: "gcp-1"}}, h.existsCalls)
	})

	t.Run("a repeat heartbeat within a minute writes nothing", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t, sitewf.WorkflowID("acmeco", "gcp-1"))
		h.heartbeat(time.Second, hb)
		repeat := h.heartbeat(31*time.Second, hb)
		h.run()

		require.True(t, repeat.done)
		require.NoError(t, repeat.err)
		require.Len(t, h.records, 1)
	})

	t.Run("a heartbeat a minute later records contact", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t, sitewf.WorkflowID("acmeco", "gcp-1"))
		first := h.heartbeat(time.Second, hb)
		later := h.heartbeat(61*time.Second, hb)
		h.run()

		require.Len(t, h.records, 2)
		require.Equal(t, time.Minute, later.at.Sub(first.at))
		require.Equal(t, later.at, h.records[1].status.LastContactAt)
	})

	t.Run("a changed allowlist is recorded immediately", func(t *testing.T) {
		t.Parallel()

		changed := hb
		changed.AllowedImages = []string{"ghcr.io/acme/*", "docker.io/acme/*"}

		h := newHarness(t, sitewf.WorkflowID("acmeco", "gcp-1"))
		h.heartbeat(time.Second, hb)
		second := h.heartbeat(6*time.Second, changed)
		h.run()

		require.Len(t, h.records, 2)
		require.Equal(t, second.at, h.records[1].status.LastContactAt)
		require.Equal(t, changed.AllowedImages, h.records[1].status.AllowedImages)
	})

	t.Run("an unknown site rejects heartbeats and completes", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t, sitewf.WorkflowID("acmeco", "gcp-1"))
		h.exists = false
		first := h.heartbeat(0, hb)
		h.run()

		require.True(t, first.done)
		requireUnknownSite(t, first.err)
		require.True(t, h.env.IsWorkflowCompleted())
		require.NoError(t, h.env.GetWorkflowError())
		require.Empty(t, h.records)
	})

	t.Run("a site deleted while running completes the workflow", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t, sitewf.WorkflowID("acmeco", "gcp-1"))
		h.recordErr = temporal.NewNonRetryableApplicationError(
			"site is gone", sitewf.ErrTypeUnknownSite, nil,
		)
		h.heartbeat(time.Second, hb)
		h.run()

		require.True(t, h.env.IsWorkflowCompleted())
		require.NoError(t, h.env.GetWorkflowError())
		require.Len(t, h.records, 1)
	})

	t.Run("continue-as-new carries state", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t, sitewf.WorkflowID("acmeco", "gcp-1"))
		first := h.heartbeat(time.Second, hb)
		h.env.RegisterDelayedCallback(func() {
			h.env.SetContinueAsNewSuggested(true)
		}, 10*time.Second)
		h.run()

		require.True(t, h.env.IsWorkflowCompleted())
		canErr, ok := errors.AsType[*workflow.ContinueAsNewError](h.env.GetWorkflowError())
		require.True(t, ok, "want continue-as-new, got %v", h.env.GetWorkflowError())

		var state *site.State
		require.NoError(t, converter.GetDefaultDataConverter().FromPayloads(canErr.Input, &state))
		require.Equal(t, &site.State{
			LastContactAt:        first.at,
			LastWrittenContactAt: first.at,
			OperatorVersion:      hb.OperatorVersion,
			TasksEnabled:         hb.TasksEnabled,
			AllowedImages:        hb.AllowedImages,
			LastPrunedAt:         first.at,
		}, state)
	})

	t.Run("a changed allowlist nudges tasks after recording", func(t *testing.T) {
		t.Parallel()

		changed := hb
		changed.AllowedImages = []string{"ghcr.io/acme/*", "docker.io/acme/*"}

		h := newHarness(t, sitewf.WorkflowID("acmeco", "gcp-1"))
		h.heartbeat(time.Second, changed)
		h.runFrom(h.priorState(hb))

		require.Equal(t, []string{"record", "nudge"}, h.events)
		require.Equal(t, []call{{accountID: "acmeco", siteID: "gcp-1"}}, h.nudges)
	})

	t.Run("a changed tasks flag nudges tasks after recording", func(t *testing.T) {
		t.Parallel()

		changed := hb
		changed.TasksEnabled = false

		h := newHarness(t, sitewf.WorkflowID("acmeco", "gcp-1"))
		h.heartbeat(time.Second, changed)
		h.runFrom(h.priorState(hb))

		require.Equal(t, []string{"record", "nudge"}, h.events)
	})

	t.Run("the first heartbeat nudges tasks", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t, sitewf.WorkflowID("acmeco", "gcp-1"))
		h.heartbeat(time.Second, hb)
		h.heartbeat(61*time.Second, hb)
		h.run()

		require.Equal(t, []string{"record", "nudge", "record"}, h.events)
		require.Equal(t, []call{{accountID: "acmeco", siteID: "gcp-1"}}, h.nudges)
	})

	t.Run("a change during recording nudges after its own record", func(t *testing.T) {
		t.Parallel()

		changed := hb
		changed.AllowedImages = []string{"docker.io/acme/*"}

		h := newHarness(t, sitewf.WorkflowID("acmeco", "gcp-1"))
		h.recordDelay = 10 * time.Second
		h.heartbeat(time.Second, hb)
		h.heartbeat(5*time.Second, changed)
		h.run()

		require.Equal(t, []string{"record", "nudge", "record", "nudge"}, h.events)
		require.Equal(t, changed.AllowedImages, h.records[1].status.AllowedImages)
	})

	t.Run("a version-only change doesn't nudge", func(t *testing.T) {
		t.Parallel()

		changed := hb
		changed.OperatorVersion = "v1.2.4"

		h := newHarness(t, sitewf.WorkflowID("acmeco", "gcp-1"))
		h.heartbeat(time.Second, changed)
		h.runFrom(h.priorState(hb))

		require.Equal(t, []string{"record"}, h.events)
		require.Equal(t, changed.OperatorVersion, h.records[0].status.OperatorVersion)
	})

	t.Run("a contact-only write doesn't nudge", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t, sitewf.WorkflowID("acmeco", "gcp-1"))
		h.heartbeat(time.Second, hb)
		h.runFrom(h.priorState(hb))

		require.Equal(t, []string{"record"}, h.events)
	})

	t.Run("a site deleted during recording doesn't nudge", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t, sitewf.WorkflowID("acmeco", "gcp-1"))
		h.recordErr = temporal.NewNonRetryableApplicationError(
			"site is gone", sitewf.ErrTypeUnknownSite, nil,
		)
		h.heartbeat(time.Second, hb)
		h.run()

		require.True(t, h.env.IsWorkflowCompleted())
		require.NoError(t, h.env.GetWorkflowError())
		require.Equal(t, []string{"record"}, h.events)
	})

	t.Run("a heartbeat returns the site's deliveries", func(t *testing.T) {
		t.Parallel()

		retention := time.Hour
		disabled := hb
		disabled.TasksEnabled = false

		h := newHarness(t, sitewf.WorkflowID("acmeco", "gcp-1"))
		h.deliveries = sitewf.HeartbeatResult{
			Tasks: []sitewf.Delivery{{
				ID:       "task-1",
				Kind:     "restart",
				Manifest: json.RawMessage(`{"kind":"Job"}`),
				Permissions: []sitewf.Permission{
					{Verb: "get", Group: "apps", Resource: "deployments", Name: "web"},
				},
				Retention: &retention,
			}},
			Cancel: []string{"task-0"},
		}
		first := h.heartbeat(time.Second, hb)
		second := h.heartbeat(6*time.Second, disabled)
		h.run()

		require.True(t, first.done)
		require.NoError(t, first.err)
		require.Equal(t, h.deliveries, first.result)
		require.True(t, second.done)
		require.NoError(t, second.err)
		require.Equal(t, []deliveryCall{
			{
				accountID: "acmeco", siteID: "gcp-1", tasksEnabled: true,
				allowed: hb.AllowedImages,
			},
			{
				accountID: "acmeco", siteID: "gcp-1", tasksEnabled: false,
				allowed: hb.AllowedImages,
			},
		}, h.deliveryCalls)
	})

	t.Run("an unknown site returns no deliveries", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t, sitewf.WorkflowID("acmeco", "gcp-1"))
		h.exists = false
		first := h.heartbeat(0, hb)
		h.run()

		require.True(t, first.done)
		requireUnknownSite(t, first.err)
		require.Empty(t, h.deliveryCalls)
	})

	t.Run("failing deliveries fail the heartbeat but keep its state change", func(t *testing.T) {
		t.Parallel()

		changed := hb
		changed.AllowedImages = []string{"docker.io/acme/*"}

		h := newHarness(t, sitewf.WorkflowID("acmeco", "gcp-1"))
		// Each attempt hangs most of its StartToClose before failing, like a
		// database that's down.
		h.deliveriesErr = errors.New("database is down")
		h.deliveriesDelay = 8 * time.Second
		first := h.heartbeat(time.Second, changed)
		h.runFrom(h.priorState(hb))

		require.True(t, first.done)
		require.Error(t, first.err)
		// It fails within its bound rather than waiting for the database.
		// The test environment lets a running attempt finish past the
		// 10 second ScheduleToClose (the server would cut it short), so the
		// bound here is that plus one 10 second StartToClose. Unbounded, the
		// environment's 10 attempts take about 90 seconds.
		require.LessOrEqual(t, first.doneAt.Sub(first.at), 20*time.Second)
		require.Len(t, h.records, 1)
		require.Equal(t, changed.AllowedImages, h.records[0].status.AllowedImages)
	})

	t.Run("a malformed workflow ID fails the workflow", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t, "site/acmeco/gcp-1/extra")
		h.run()

		require.True(t, h.env.IsWorkflowCompleted())
		require.ErrorContains(t, h.env.GetWorkflowError(), "not a site workflow ID")
		require.Empty(t, h.existsCalls)
		require.Empty(t, h.records)
	})
}

// newHarness returns a harness for a workflow with the given ID, whose site
// exists and whose status writes succeed until the test says otherwise.
func newHarness(t *testing.T, workflowID string) *harness {
	t.Helper()

	var suite testsuite.WorkflowTestSuite
	env := suite.NewTestWorkflowEnvironment()
	env.SetStartWorkflowOptions(client.StartWorkflowOptions{ID: workflowID})

	h := &harness{t: t, env: env, exists: true}
	a := &site.Activities{}
	site.Register(env, a)

	env.OnActivity(a.SiteExists, mock.Anything, mock.Anything, mock.Anything).Return(
		func(_ context.Context, accountID, siteID string) (bool, error) {
			h.mu.Lock()
			defer h.mu.Unlock()

			h.existsCalls = append(h.existsCalls, call{accountID: accountID, siteID: siteID})

			return h.exists, nil
		},
	)
	env.OnActivity(a.RecordSiteStatus, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return(
		func(_ context.Context, accountID, siteID string, st store.SiteStatus) error {
			h.mu.Lock()
			defer h.mu.Unlock()

			h.records = append(h.records, call{accountID: accountID, siteID: siteID, status: st})
			h.events = append(h.events, "record")

			if (h.refuseHealth != nil && sitehealth.SameStates(st.Health, h.refuseHealth)) ||
				(h.refuse != nil && h.refuse(st.Health)) {
				return temporal.NewNonRetryableApplicationError("invalid site health", "InvalidHealth", nil)
			}
			return h.recordErr
		},
	).AfterFn(func() time.Duration {
		h.mu.Lock()
		defer h.mu.Unlock()

		return h.recordDelay
	})
	env.OnActivity(a.PruneSiteHealthEvents, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return(
		func(_ context.Context, _, _ string, before time.Time) error {
			h.mu.Lock()
			defer h.mu.Unlock()

			h.prunes = append(h.prunes, before)

			return h.pruneErr
		},
	)
	env.OnActivity(a.NudgeTasks, mock.Anything, mock.Anything, mock.Anything).Return(
		func(_ context.Context, accountID, siteID string) error {
			h.mu.Lock()
			defer h.mu.Unlock()

			h.nudges = append(h.nudges, call{accountID: accountID, siteID: siteID})
			h.events = append(h.events, "nudge")

			return nil
		},
	)
	env.OnActivity(a.Deliveries, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return(
		func(_ context.Context, accountID, siteID string, hb sitewf.Heartbeat) (sitewf.HeartbeatResult, error) {
			h.mu.Lock()
			defer h.mu.Unlock()

			h.deliveryCalls = append(h.deliveryCalls, deliveryCall{
				accountID: accountID, siteID: siteID, tasksEnabled: hb.TasksEnabled,
				allowed: hb.AllowedImages,
			})

			return h.deliveries, h.deliveriesErr
		},
	).AfterFn(func() time.Duration {
		h.mu.Lock()
		defer h.mu.Unlock()

		return h.deliveriesDelay
	})

	return h
}

// heartbeat sends hb as a heartbeat update after delay and returns its
// outcome, which is filled in by the time run returns.
func (h *harness) heartbeat(delay time.Duration, hb sitewf.Heartbeat) *sent {
	s := &sent{}
	h.env.RegisterDelayedCallback(func() {
		// The test clock is local time; activity arguments arrive in UTC.
		s.at = h.env.Now().UTC()
		h.env.UpdateWorkflow(sitewf.HeartbeatUpdate, "", &testsuite.TestUpdateCallback{
			OnReject: func(err error) { s.done, s.err = true, err },
			OnComplete: func(result any, err error) {
				s.done, s.doneAt, s.result, s.err = true, h.env.Now().UTC(), result, err
			},
		}, hb)
	}, delay)

	return s
}

// run executes the workflow. A workflow still running after ten minutes is
// canceled, so tests of the long-running path end.
func (h *harness) run() {
	h.env.RegisterDelayedCallback(h.env.CancelWorkflow, 10*time.Minute)
	h.env.ExecuteWorkflow(sitewf.WorkflowType)
}

// runFor executes the workflow, canceling it after d.
func (h *harness) runFor(d time.Duration) {
	h.env.RegisterDelayedCallback(h.env.CancelWorkflow, d)
	h.env.ExecuteWorkflow(sitewf.WorkflowType)
}

// runFrom executes the workflow as if continued from a run that left state,
// written to the store an hour before the test's start.
func (h *harness) runFrom(state site.State) {
	h.env.RegisterDelayedCallback(h.env.CancelWorkflow, 10*time.Minute)
	h.env.ExecuteWorkflow(sitewf.WorkflowType, &state)
}

// priorState returns a state whose contact was written an hour ago with hb's
// status.
func (h *harness) priorState(hb sitewf.Heartbeat) site.State {
	contact := h.env.Now().UTC().Add(-time.Hour)

	return site.State{
		LastContactAt:        contact,
		LastWrittenContactAt: contact,
		OperatorVersion:      hb.OperatorVersion,
		TasksEnabled:         hb.TasksEnabled,
		AllowedImages:        hb.AllowedImages,
	}
}

// requireUnknownSite checks that err is the workflow's unknown site failure.
func requireUnknownSite(t *testing.T, err error) {
	t.Helper()

	appErr, ok := errors.AsType[*temporal.ApplicationError](err)
	require.True(t, ok, "want an application error, got %v", err)
	require.Equal(t, sitewf.ErrTypeUnknownSite, appErr.Type())
}

func TestWorkflowHealth(t *testing.T) {
	t.Parallel()

	healthy := &sitewf.Health{Checks: []sitehealth.Check{{Name: "frontend", State: sitehealth.Healthy, Reason: "up"}}}
	withReason := func(reason string) *sitewf.Health {
		return &sitewf.Health{Checks: []sitehealth.Check{{Name: "frontend", State: sitehealth.Healthy, Reason: reason}}}
	}
	degraded := &sitewf.Health{Checks: []sitehealth.Check{{Name: "frontend", State: sitehealth.Degraded, Reason: "slow"}}}
	noContact := []sitehealth.Check{{Name: sitehealth.MonitorCheck, State: sitehealth.Unknown, Reason: "no contact"}}

	t.Run("a heartbeat's health is recorded when it was observed", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t, sitewf.WorkflowID("acmeco", "gcp-1"))
		first := h.heartbeat(time.Second, sitewf.Heartbeat{Health: healthy})
		h.runFor(time.Minute)

		require.Len(t, h.records, 1)
		require.Equal(t, healthy.Checks, h.records[0].status.Health)
		require.Equal(t, first.at, h.records[0].status.HealthAt.UTC())
	})

	t.Run("health with only new reasons isn't recorded before the next contact write", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t, sitewf.WorkflowID("acmeco", "gcp-1"))
		h.heartbeat(time.Second, sitewf.Heartbeat{Health: withReason("one")})
		h.heartbeat(10*time.Second, sitewf.Heartbeat{Health: withReason("two")})
		h.runFor(time.Minute)

		require.Len(t, h.records, 1)
	})

	t.Run("health appearing, changing a state, or going is recorded at once", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t, sitewf.WorkflowID("acmeco", "gcp-1"))
		h.heartbeat(time.Second, sitewf.Heartbeat{})
		h.heartbeat(10*time.Second, sitewf.Heartbeat{Health: healthy})
		h.heartbeat(20*time.Second, sitewf.Heartbeat{Health: degraded})
		h.heartbeat(30*time.Second, sitewf.Heartbeat{})
		h.runFor(time.Minute)

		require.Len(t, h.records, 4)
		require.Nil(t, h.records[0].status.Health)
		require.Equal(t, healthy.Checks, h.records[1].status.Health)
		require.Equal(t, degraded.Checks, h.records[2].status.Health)
		require.Nil(t, h.records[3].status.Health)
	})

	t.Run("a monitored site that goes quiet records no contact after three minutes, once", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t, sitewf.WorkflowID("acmeco", "gcp-1"))
		first := h.heartbeat(time.Second, sitewf.Heartbeat{Health: healthy})
		h.heartbeat(8*time.Minute, sitewf.Heartbeat{Health: healthy})
		h.runFor(9 * time.Minute)

		var quiet []call
		for _, r := range h.records {
			if sitehealth.SameStates(r.status.Health, noContact) && r.status.Health[0].Reason == "no contact" {
				quiet = append(quiet, r)
			}
		}
		require.Len(t, quiet, 1)
		require.Equal(t, first.at.Add(3*time.Minute), quiet[0].status.HealthAt.UTC())
		require.Equal(t, healthy.Checks, h.records[len(h.records)-1].status.Health,
			"the next heartbeat records the real health")
	})

	t.Run("a site whose health is already unknown records nothing when it goes quiet", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t, sitewf.WorkflowID("acmeco", "gcp-1"))
		h.heartbeat(time.Second, sitewf.Heartbeat{Health: &sitewf.Health{Checks: []sitehealth.Check{
			{Name: sitehealth.MonitorCheck, State: sitehealth.Unknown, Reason: "monitor not reporting"},
		}}})
		h.runFor(9 * time.Minute)

		require.Len(t, h.records, 1, "the state is already unknown, so silence changes nothing to record")
	})

	t.Run("a site without health never records no contact", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t, sitewf.WorkflowID("acmeco", "gcp-1"))
		h.heartbeat(time.Second, sitewf.Heartbeat{})
		h.runFor(9 * time.Minute)

		require.Len(t, h.records, 1)
	})

	t.Run("events are pruned at most once a day", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t, sitewf.WorkflowID("acmeco", "gcp-1"))
		var beats []*sent
		for i := range 26 {
			beats = append(beats, h.heartbeat(time.Duration(i)*time.Hour+time.Second, sitewf.Heartbeat{}))
		}
		h.runFor(26 * time.Hour)

		require.Len(t, h.prunes, 2)
		require.Equal(t, beats[0].at.Add(-90*24*time.Hour), h.prunes[0].UTC())
		require.Equal(t, beats[24].at.Add(-90*24*time.Hour), h.prunes[1].UTC())
	})

	t.Run("a failing prune gives up after a few attempts and runs again on the next write", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t, sitewf.WorkflowID("acmeco", "gcp-1"))
		h.pruneErr = errors.New("database unavailable")
		h.heartbeat(time.Second, sitewf.Heartbeat{Health: healthy})
		h.heartbeat(time.Minute, sitewf.Heartbeat{Health: degraded})
		h.runFor(2 * time.Minute)

		require.Len(t, h.prunes, 6, "three attempts for each of the two writes")
		require.Equal(t, degraded.Checks, h.records[len(h.records)-1].status.Health)
	})

	t.Run("continue-as-new carries the health and the last prune", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t, sitewf.WorkflowID("acmeco", "gcp-1"))
		first := h.heartbeat(time.Second, sitewf.Heartbeat{Health: healthy})
		h.env.RegisterDelayedCallback(func() { h.env.SetContinueAsNewSuggested(true) }, 10*time.Second)
		h.runFor(time.Minute)

		canErr, ok := errors.AsType[*workflow.ContinueAsNewError](h.env.GetWorkflowError())
		require.True(t, ok, "want continue-as-new, got %v", h.env.GetWorkflowError())
		var state site.State
		require.NoError(t, converter.GetDefaultDataConverter().FromPayloads(canErr.Input, &state))
		require.Equal(t, healthy.Checks, state.Health)
		require.Equal(t, healthy.Checks, state.WrittenHealth)
		require.Equal(t, first.at, state.LastPrunedAt.UTC())
	})
}

func TestWorkflowInvalidHealth(t *testing.T) {
	t.Parallel()

	t.Run("health the store refuses falls back on the health last written", func(t *testing.T) {
		t.Parallel()

		good := &sitewf.Health{Checks: []sitehealth.Check{{Name: "frontend", State: sitehealth.Healthy}}}
		bad := &sitewf.Health{Checks: []sitehealth.Check{{Name: "frontend", State: sitehealth.Degraded}}}
		h := newHarness(t, sitewf.WorkflowID("acmeco", "gcp-1"))
		h.refuseHealth = bad.Checks
		h.heartbeat(time.Second, sitewf.Heartbeat{Health: good})
		h.heartbeat(10*time.Second, sitewf.Heartbeat{Health: bad})
		h.runFor(time.Minute)

		require.Len(t, h.records, 3, "the good write, the refused one, and the retry with the last good health")
		require.Equal(t, good.Checks, h.records[2].status.Health)
	})
}

func TestWorkflowInvalidHealthFromReview(t *testing.T) {
	t.Parallel()

	good := &sitewf.Health{Checks: []sitehealth.Check{{Name: "frontend", State: sitehealth.Healthy}}}
	bad := &sitewf.Health{Checks: []sitehealth.Check{{Name: "frontend", State: sitehealth.Degraded}}}

	t.Run("a refused write keeps its task nudge for the write that succeeds", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t, sitewf.WorkflowID("acmeco", "gcp-1"))
		h.refuseHealth = bad.Checks
		h.heartbeat(time.Second, sitewf.Heartbeat{TasksEnabled: true, AllowedImages: []string{"a"}, Health: good})
		h.heartbeat(10*time.Second, sitewf.Heartbeat{TasksEnabled: true, AllowedImages: []string{"a", "b"}, Health: bad})
		h.runFor(time.Minute)

		require.Equal(t, []string{"record", "nudge", "record", "record", "nudge"}, h.events,
			"tasks are nudged only after the retry wrote the new allowlist")
	})

	t.Run("a refused fallback records the monitor check instead of spinning", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t, sitewf.WorkflowID("acmeco", "gcp-1"))
		var calls int
		h.refuse = func(health []sitehealth.Check) bool {
			calls++
			// Before the second heartbeat everything is fine; after it, the
			// store refuses any health but the monitor check, for a while.
			if calls == 1 || calls > 20 {
				return false
			}
			return len(health) != 1 || health[0].Name != sitehealth.MonitorCheck
		}
		h.heartbeat(time.Second, sitewf.Heartbeat{Health: good})
		h.heartbeat(10*time.Second, sitewf.Heartbeat{Health: bad})
		h.runFor(time.Minute)

		require.LessOrEqual(t, len(h.records), 5, "the fallback must not spin")
		last := h.records[len(h.records)-1].status.Health
		require.Len(t, last, 1)
		require.Equal(t, sitehealth.MonitorCheck, last[0].Name)
		require.Equal(t, sitehealth.Unknown, last[0].State)
	})
}
