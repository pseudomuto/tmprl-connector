package site_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.temporal.io/sdk/temporal"

	"github.com/pseudomuto/tmprl-connector/controlplane/internal/store"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/store/storetest"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/workflows/site"
	"github.com/pseudomuto/tmprl-connector/internal/temporal/sitewf"
)

// fakeNudger records the tasks it's asked to nudge, as
// "<account>/<task>", failing for any task ID in fail.
type fakeNudger struct {
	mu     sync.Mutex
	fail   map[string]error
	nudged []string
}

func TestMain(m *testing.M) {
	os.Exit(storetest.Run(m))
}

func TestSiteExists(t *testing.T) {
	t.Parallel()

	s := storetest.NewStore(t)
	acct, err := s.CreateAccount(t.Context(), "Acme")
	require.NoError(t, err)
	_, err = s.CreateSite(t.Context(), acct.ID, "gcp-1", "")
	require.NoError(t, err)

	a := &site.Activities{Store: s}

	tests := []struct {
		name   string
		siteID string
		want   bool
	}{
		{name: "an existing site exists", siteID: "gcp-1", want: true},
		{name: "a missing site doesn't exist", siteID: "gcp-2", want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got, err := a.SiteExists(t.Context(), acct.ID, tt.siteID)
			require.NoError(t, err)
			require.Equal(t, tt.want, got)
		})
	}
}

func TestRecordSiteStatus(t *testing.T) {
	t.Parallel()

	s := storetest.NewStore(t)
	acct, err := s.CreateAccount(t.Context(), "Acme")
	require.NoError(t, err)
	_, err = s.CreateSite(t.Context(), acct.ID, "gcp-1", "")
	require.NoError(t, err)

	a := &site.Activities{Store: s}
	st := store.SiteStatus{
		LastContactAt:   time.Now().UTC().Truncate(time.Microsecond),
		OperatorVersion: "v1.2.3",
		TasksEnabled:    true,
		AllowedImages:   []string{"ghcr.io/acme/*"},
	}

	t.Run("an existing site's status is recorded", func(t *testing.T) {
		t.Parallel()

		require.NoError(t, a.RecordSiteStatus(t.Context(), acct.ID, "gcp-1", st))

		got, err := s.GetSite(t.Context(), acct.ID, "gcp-1")
		require.NoError(t, err)
		require.Equal(t, st.OperatorVersion, got.OperatorVersion)
		require.Equal(t, st.AllowedImages, got.AllowedImages)
	})

	t.Run("a missing site is a non-retryable unknown site error", func(t *testing.T) {
		t.Parallel()

		err := a.RecordSiteStatus(t.Context(), acct.ID, "gcp-2", st)
		appErr, ok := errors.AsType[*temporal.ApplicationError](err)
		require.True(t, ok, "want an application error, got %v", err)
		require.Equal(t, sitewf.ErrTypeUnknownSite, appErr.Type())
		require.True(t, appErr.NonRetryable())
	})
}

func TestNudgeTasks(t *testing.T) {
	t.Parallel()

	s := storetest.NewStore(t)
	acct, err := s.CreateAccount(t.Context(), "Acme")
	require.NoError(t, err)
	for _, id := range []string{"gcp-1", "gcp-2"} {
		_, err = s.CreateSite(t.Context(), acct.ID, id, "")
		require.NoError(t, err)
	}

	first := createTask(t, s, acct.ID, "gcp-1")
	second := createTask(t, s, acct.ID, "gcp-1")
	cancelled := createTask(t, s, acct.ID, "gcp-1")
	_, err = s.CancelTask(t.Context(), acct.ID, cancelled.ID)
	require.NoError(t, err)
	createTask(t, s, acct.ID, "gcp-2")

	t.Run("each unfinished task of the site is nudged", func(t *testing.T) {
		t.Parallel()

		n := &fakeNudger{}
		a := &site.Activities{Store: s, Tasks: n}

		require.NoError(t, a.NudgeTasks(t.Context(), acct.ID, "gcp-1"))
		require.ElementsMatch(t, []string{acct.ID + "/" + first.ID, acct.ID + "/" + second.ID}, n.nudged)
	})

	t.Run("a failed nudge doesn't stop the rest", func(t *testing.T) {
		t.Parallel()

		boom := errors.New("boom")
		n := &fakeNudger{fail: map[string]error{first.ID: boom}}
		a := &site.Activities{Store: s, Tasks: n}

		require.ErrorIs(t, a.NudgeTasks(t.Context(), acct.ID, "gcp-1"), boom)
		require.ElementsMatch(t, []string{acct.ID + "/" + first.ID, acct.ID + "/" + second.ID}, n.nudged)
	})

	t.Run("every one of many unfinished tasks is nudged exactly once", func(t *testing.T) {
		t.Parallel()

		_, err := s.CreateSite(t.Context(), acct.ID, "gcp-many", "")
		require.NoError(t, err)

		var want []string
		for range 20 {
			want = append(want, acct.ID+"/"+createTask(t, s, acct.ID, "gcp-many").ID)
		}

		n := &fakeNudger{}
		a := &site.Activities{Store: s, Tasks: n}

		require.NoError(t, a.NudgeTasks(t.Context(), acct.ID, "gcp-many"))
		require.ElementsMatch(t, want, n.nudged)
	})

	t.Run("two failed nudges return a joined error", func(t *testing.T) {
		t.Parallel()

		boom, bang := errors.New("boom"), errors.New("bang")
		n := &fakeNudger{fail: map[string]error{first.ID: boom, second.ID: bang}}
		a := &site.Activities{Store: s, Tasks: n}

		err := a.NudgeTasks(t.Context(), acct.ID, "gcp-1")
		require.ErrorIs(t, err, boom)
		require.ErrorIs(t, err, bang)
		require.ElementsMatch(t, []string{acct.ID + "/" + first.ID, acct.ID + "/" + second.ID}, n.nudged)
	})

	t.Run("a missing site nudges nothing", func(t *testing.T) {
		t.Parallel()

		n := &fakeNudger{}
		a := &site.Activities{Store: s, Tasks: n}

		require.NoError(t, a.NudgeTasks(t.Context(), acct.ID, "gcp-3"))
		require.Empty(t, n.nudged)
	})
}

func TestDeliveries(t *testing.T) {
	t.Parallel()

	s := storetest.NewStore(t)
	acct, err := s.CreateAccount(t.Context(), "Acme")
	require.NoError(t, err)
	_, err = s.CreateSite(t.Context(), acct.ID, "gcp-1", "")
	require.NoError(t, err)

	// A delivered task with a cancel request and a blocked one, both older
	// than every pending task, so a read that ignored state would return
	// them first.
	delivered := createTask(t, s, acct.ID, "gcp-1")
	_, err = s.SetTaskWaitState(t.Context(), acct.ID, delivered.ID, store.TaskPending, "")
	require.NoError(t, err)
	_, err = s.ReportTask(t.Context(), acct.ID, delivered.ID, "gcp-1", store.TaskReport{State: store.TaskAccepted})
	require.NoError(t, err)
	_, err = s.CancelTask(t.Context(), acct.ID, delivered.ID)
	require.NoError(t, err)
	createTask(t, s, acct.ID, "gcp-1")

	retention := 2 * time.Hour
	var want []sitewf.Delivery
	for i := range 12 {
		temporalAccess := i%2 == 0
		tk, err := s.CreateTask(t.Context(), store.NewTask{
			AccountID: acct.ID,
			SiteID:    "gcp-1",
			Kind:      "restart",
			Params:    json.RawMessage(`{}`),
			Manifest:  json.RawMessage(`{"kind":"Job"}`),
			Images:    []string{"example.com/restart:1"},
			Permissions: []store.TaskPermission{
				{Verb: "get", Group: "apps", Resource: "deployments", Name: "web"},
				{Verb: "list", Resource: "pods"},
			},
			Retention:      &retention,
			TemporalAccess: temporalAccess,
			CreatedBy:      "user-1",
		})
		require.NoError(t, err)
		stored, err := s.SetTaskWaitState(t.Context(), acct.ID, tk.ID, store.TaskPending, "")
		require.NoError(t, err)
		// The store hands back the manifest as Postgres renders it.
		require.JSONEq(t, `{"kind":"Job"}`, string(stored.Manifest))

		want = append(want, sitewf.Delivery{
			ID:       tk.ID,
			Kind:     "restart",
			Manifest: stored.Manifest,
			Permissions: []sitewf.Permission{
				{Verb: "get", Group: "apps", Resource: "deployments", Name: "web"},
				{Verb: "list", Resource: "pods"},
			},
			Retention:      &retention,
			TemporalAccess: temporalAccess,
		})
	}

	a := &site.Activities{Store: s}

	t.Run("pending tasks are delivered oldest first, at most 10", func(t *testing.T) {
		t.Parallel()

		got, err := a.Deliveries(t.Context(), acct.ID, "gcp-1", sitewf.Heartbeat{
			TasksEnabled:  true,
			AllowedImages: []string{"example.com/restart:1"},
		})
		require.NoError(t, err)
		require.Equal(t, want[:10], got.Tasks)
		require.Equal(t, []string{delivered.ID}, got.Cancel)
	})

	t.Run("disabled tasks get no deliveries but still their cancellations", func(t *testing.T) {
		t.Parallel()

		got, err := a.Deliveries(t.Context(), acct.ID, "gcp-1", sitewf.Heartbeat{
			AllowedImages: []string{"example.com/restart:1"},
		})
		require.NoError(t, err)
		require.Empty(t, got.Tasks)
		require.Equal(t, []string{delivered.ID}, got.Cancel)
	})
}

func TestDeliveriesFollowTheHeartbeat(t *testing.T) {
	t.Parallel()

	s := storetest.NewStore(t)
	acct, err := s.CreateAccount(t.Context(), "Acme")
	require.NoError(t, err)
	_, err = s.CreateSite(t.Context(), acct.ID, "gcp-1", "")
	require.NoError(t, err)

	pending := func(image string) *store.Task {
		t.Helper()

		tk, err := s.CreateTask(t.Context(), store.NewTask{
			AccountID: acct.ID,
			SiteID:    "gcp-1",
			Kind:      "noop",
			Params:    json.RawMessage(`{}`),
			Manifest:  json.RawMessage(`{"kind":"Job"}`),
			Images:    []string{image},
			CreatedBy: "user-1",
		})
		require.NoError(t, err)
		_, err = s.SetTaskWaitState(t.Context(), acct.ID, tk.ID, store.TaskPending, "")
		require.NoError(t, err)

		return tk
	}

	// A delivered task with a cancel request, which every heartbeat gets back.
	delivered := pending("a")
	_, err = s.ReportTask(t.Context(), acct.ID, delivered.ID, "gcp-1", store.TaskReport{State: store.TaskAccepted})
	require.NoError(t, err)
	_, err = s.CancelTask(t.Context(), acct.ID, delivered.ID)
	require.NoError(t, err)

	taskA := pending("a")
	taskB := pending("b")

	a := &site.Activities{Store: s}

	tests := []struct {
		name string
		hb   sitewf.Heartbeat
		want []string
	}{
		{
			name: "an allowlist with both images delivers both tasks",
			hb:   sitewf.Heartbeat{TasksEnabled: true, AllowedImages: []string{"a", "b"}},
			want: []string{taskA.ID, taskB.ID},
		},
		{
			name: "an allowlist without an image withholds that image's tasks",
			hb:   sitewf.Heartbeat{TasksEnabled: true, AllowedImages: []string{"a"}},
			want: []string{taskA.ID},
		},
		{
			name: "an empty allowlist delivers nothing",
			hb:   sitewf.Heartbeat{TasksEnabled: true},
			want: []string{},
		},
		{
			name: "disabled tasks deliver nothing whatever the allowlist",
			hb:   sitewf.Heartbeat{AllowedImages: []string{"a", "b"}},
			want: []string{},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got, err := a.Deliveries(t.Context(), acct.ID, "gcp-1", tt.hb)
			require.NoError(t, err)

			ids := []string{}
			for _, d := range got.Tasks {
				ids = append(ids, d.ID)
			}
			require.Equal(t, tt.want, ids)
			require.Equal(t, []string{delivered.ID}, got.Cancel)
		})
	}
}

// Nudge records the task and returns its error from f.fail.
func (f *fakeNudger) Nudge(_ context.Context, accountID, taskID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.nudged = append(f.nudged, accountID+"/"+taskID)

	return f.fail[taskID]
}

// createTask creates a BLOCKED task for the account's existing site.
func createTask(t *testing.T, s *store.Store, accountID, siteID string) *store.Task {
	t.Helper()

	tk, err := s.CreateTask(t.Context(), store.NewTask{
		AccountID: accountID,
		SiteID:    siteID,
		Kind:      "noop",
		Params:    json.RawMessage(`{}`),
		Manifest:  json.RawMessage(`{"kind":"Job"}`),
		Images:    []string{"example.com/noop:1"},
		CreatedBy: "user-1",
	})
	require.NoError(t, err)

	return tk
}
