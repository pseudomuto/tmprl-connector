package sweeper_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
	"go.temporal.io/sdk/testsuite"

	"github.com/pseudomuto/tmprl-connector/controlplane/internal/store"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/store/storetest"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/workflows/sweeper"
)

// fakeStarter records the tasks it's asked to start, as "<account>/<task>",
// failing for any task ID in fail.
type fakeStarter struct {
	mu      sync.Mutex
	fail    map[string]error
	started []string
}

func TestMain(m *testing.M) {
	os.Exit(storetest.Run(m))
}

func TestSweepTasks(t *testing.T) {
	t.Parallel()

	t.Run("every unfinished task is started once and no finished one", func(t *testing.T) {
		t.Parallel()

		s := storetest.NewStore(t)
		acme, err := s.CreateAccount(t.Context(), "Acme")
		require.NoError(t, err)
		globex, err := s.CreateAccount(t.Context(), "Globex")
		require.NoError(t, err)

		// More than a page, across both accounts, so the sweep pages.
		var want []string
		for _, tc := range []struct {
			accountID string
			n         int
		}{{acme.ID, 120}, {globex.ID, 90}} {
			for _, tk := range createTasks(t, s, tc.accountID, "gcp-1", tc.n) {
				want = append(want, tc.accountID+"/"+tk.ID)
			}

			for _, tk := range createTasks(t, s, tc.accountID, "gcp-2", 3) {
				_, err := s.CancelTask(t.Context(), tc.accountID, tk.ID)
				require.NoError(t, err)
			}
		}

		f := &fakeStarter{}
		env, a := newActivityEnv(s, f)

		_, err = env.ExecuteActivity(a.SweepTasks)
		require.NoError(t, err)
		require.ElementsMatch(t, want, f.started)
	})

	t.Run("no unfinished tasks starts nothing", func(t *testing.T) {
		t.Parallel()

		s := storetest.NewStore(t)
		f := &fakeStarter{}

		env, a := newActivityEnv(s, f)

		_, err := env.ExecuteActivity(a.SweepTasks)
		require.NoError(t, err)
		require.Empty(t, f.started)
	})

	t.Run("start failures are joined after trying every task", func(t *testing.T) {
		t.Parallel()

		s := storetest.NewStore(t)
		acme, err := s.CreateAccount(t.Context(), "Acme")
		require.NoError(t, err)
		tasks := createTasks(t, s, acme.ID, "gcp-1", 4)

		f := &fakeStarter{fail: map[string]error{
			tasks[0].ID: errors.New("boom one"),
			tasks[2].ID: errors.New("boom two"),
		}}

		env, a := newActivityEnv(s, f)

		_, err = env.ExecuteActivity(a.SweepTasks)
		require.ErrorContains(t, err, "boom one")
		require.ErrorContains(t, err, "boom two")
		require.Len(t, f.started, 4)
	})

	t.Run("only the first start failures are listed, then a count of the rest", func(t *testing.T) {
		t.Parallel()

		s := storetest.NewStore(t)
		acme, err := s.CreateAccount(t.Context(), "Acme")
		require.NoError(t, err)
		tasks := createTasks(t, s, acme.ID, "gcp-1", 15)

		f := &fakeStarter{fail: make(map[string]error)}
		for _, tk := range tasks {
			f.fail[tk.ID] = errors.New("boom")
		}

		env, a := newActivityEnv(s, f)

		_, err = env.ExecuteActivity(a.SweepTasks)
		require.ErrorContains(t, err, "and 5 more task starts failed")
		require.Equal(t, 10, strings.Count(err.Error(), "boom"))
		require.Len(t, f.started, 15, "every task is still tried")
	})
}

func (f *fakeStarter) Start(_ context.Context, accountID, taskID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.started = append(f.started, accountID+"/"+taskID)

	return f.fail[taskID]
}

// newActivityEnv returns an activity test environment running the sweeper's
// activities, a, on s and f. The activity runs in one rather than being
// called directly because SweepTasks heartbeats.
func newActivityEnv(s *store.Store, f *fakeStarter) (*testsuite.TestActivityEnvironment, *sweeper.Activities) {
	var suite testsuite.WorkflowTestSuite
	env := suite.NewTestActivityEnvironment()
	a := &sweeper.Activities{Store: s, Tasks: f}
	env.RegisterActivity(a)

	return env, a
}

// createTasks creates the site and n BLOCKED tasks on it.
func createTasks(t *testing.T, s *store.Store, accountID, siteID string, n int) []*store.Task {
	t.Helper()

	_, err := s.CreateSite(t.Context(), accountID, siteID, "")
	require.NoError(t, err)

	tasks := make([]*store.Task, 0, n)
	for range n {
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
		tasks = append(tasks, tk)
	}

	return tasks
}
