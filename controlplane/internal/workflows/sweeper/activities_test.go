package sweeper_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.temporal.io/sdk/testsuite"

	"github.com/pseudomuto/tmprl-connector/controlplane/internal/store"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/store/storetest"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/workflows/sweeper"
)

// fakeStarter records the tasks it's asked to start, as "<account>/<task>",
// failing for any task ID in fail.
//
// A task ID in hang blocks its Start until its context is done, and then
// returns the context's error. If the context never ends, Start gives up after
// hangLimit and says so, so a sweep that doesn't bound its starts fails
// instead of hanging. After, if set, runs after each Start.
type fakeStarter struct {
	mu      sync.Mutex
	fail    map[string]error
	hang    map[string]bool
	after   func(accountID, taskID string)
	started []string
}

// hangLimit is how long a hung fake Start waits for its context.
const hangLimit = 5 * time.Second

func TestMain(m *testing.M) {
	// A short timeout so the hung-start tests are quick. No test starts
	// anything slow otherwise, and it's set before any test runs.
	*sweeper.TaskStartTimeout = 200 * time.Millisecond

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

	t.Run("a start that hangs is timed out and the rest are still started", func(t *testing.T) {
		t.Parallel()

		s := storetest.NewStore(t)
		acme, err := s.CreateAccount(t.Context(), "Acme")
		require.NoError(t, err)
		tasks := createTasks(t, s, acme.ID, "gcp-1", 5)

		f := &fakeStarter{hang: map[string]bool{tasks[1].ID: true, tasks[3].ID: true}}
		env, a := newActivityEnv(s, f)

		begin := time.Now()
		_, err = env.ExecuteActivity(a.SweepTasks)
		elapsed := time.Since(begin)

		require.ErrorContains(t, err, tasks[1].ID)
		require.ErrorContains(t, err, tasks[3].ID)
		require.ErrorContains(t, err, "deadline exceeded")
		require.Len(t, f.started, 5, "every task is still tried")
		require.Less(t, elapsed, hangLimit, "each hung start is bounded by the start timeout")
	})

	t.Run("timed-out starts count toward the cap on listed failures", func(t *testing.T) {
		t.Parallel()

		s := storetest.NewStore(t)
		acme, err := s.CreateAccount(t.Context(), "Acme")
		require.NoError(t, err)
		tasks := createTasks(t, s, acme.ID, "gcp-1", 12)

		f := &fakeStarter{hang: make(map[string]bool)}
		for _, tk := range tasks {
			f.hang[tk.ID] = true
		}

		env, a := newActivityEnv(s, f)

		_, err = env.ExecuteActivity(a.SweepTasks)
		require.ErrorContains(t, err, "and 2 more task starts failed")
		require.Equal(t, 10, strings.Count(err.Error(), "deadline exceeded"))
		require.Len(t, f.started, 12)
	})

	t.Run("a page list error is returned with the start errors before it", func(t *testing.T) {
		t.Parallel()

		s := storetest.NewStore(t)
		acme, err := s.CreateAccount(t.Context(), "Acme")
		require.NoError(t, err)

		// A full first page, so the sweep lists a second one.
		tasks := createTasks(t, s, acme.ID, "gcp-1", 100)

		f := &fakeStarter{fail: map[string]error{tasks[0].ID: errors.New("boom one")}}

		// Close the store after the page's last start, so the next list
		// fails. Tasks are started in (account, uuid) order.
		var lastID string
		for _, tk := range tasks {
			lastID = max(lastID, tk.ID)
		}

		f.after = func(_, taskID string) {
			if taskID == lastID {
				s.Close()
			}
		}

		env, a := newActivityEnv(s, f)

		_, err = env.ExecuteActivity(a.SweepTasks)
		require.ErrorContains(t, err, "boom one")
		require.ErrorContains(t, err, "listing unfinished tasks")
		require.Len(t, f.started, 100)
	})

	t.Run("an exact multiple of the page size starts each task once", func(t *testing.T) {
		t.Parallel()

		s := storetest.NewStore(t)
		acme, err := s.CreateAccount(t.Context(), "Acme")
		require.NoError(t, err)
		globex, err := s.CreateAccount(t.Context(), "Globex")
		require.NoError(t, err)

		var want []string
		for _, accountID := range []string{acme.ID, globex.ID} {
			for _, tk := range createTasks(t, s, accountID, "gcp-1", 100) {
				want = append(want, accountID+"/"+tk.ID)
			}
		}

		f := &fakeStarter{}
		env, a := newActivityEnv(s, f)

		_, err = env.ExecuteActivity(a.SweepTasks)
		require.NoError(t, err)
		require.ElementsMatch(t, want, f.started)
		require.Len(t, f.started, 200)
	})
}

func (f *fakeStarter) Start(ctx context.Context, accountID, taskID string) error {
	f.mu.Lock()
	f.started = append(f.started, accountID+"/"+taskID)
	after := f.after
	hang := f.hang[taskID]
	err := f.fail[taskID]
	f.mu.Unlock()

	if after != nil {
		defer after(accountID, taskID)
	}

	if hang {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(hangLimit):
			return errors.New("start was never timed out")
		}
	}

	return err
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
