package tasks_test

import (
	"context"
	"os"
	"slices"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/pseudomuto/tmprl-connector/operator/api/v1alpha1"
	"github.com/pseudomuto/tmprl-connector/operator/internal/dataplane"
	"github.com/pseudomuto/tmprl-connector/operator/internal/reconciler/reconcilertest"
	"github.com/pseudomuto/tmprl-connector/operator/internal/reconciler/tasks"
)

const (
	// namespace is the operator's: where the Sites' credentials live.
	namespace = "tmprl-system"

	// taskNamespace is where the manager's reconciler runs tasks.
	taskNamespace = "tmprl-tasks"

	// directNamespace is where tests that call Reconcile themselves, with
	// their own clock, put their Tasks. The manager's reconciler ignores
	// it, since it isn't its task namespace.
	directNamespace = "tmprl-tasks-direct"
)

type (
	// reportCall is one report the fake data plane saw.
	reportCall struct {
		site     string // the site argument
		credSite string // the site the presented credentials are for
		report   dataplane.Report
		err      error
	}

	// fakeDataPlane records reports by task ID and answers with what the
	// test scripted for that task. Each test uses its own task IDs, so tests
	// don't see each other's calls.
	fakeDataPlane struct {
		mu      sync.Mutex
		reports map[string][]reportCall
		answers map[string]func(dataplane.Report) error
	}

	// accessCall is one permission check the fake reviewer saw.
	accessCall struct {
		namespace, serviceAccount string
		permission                v1alpha1.TaskPermission
	}

	// fakeAccess allows every permission but the ones a test denied. Tests
	// use their own resource names, so denials don't leak across tests.
	fakeAccess struct {
		mu     sync.Mutex
		denied map[v1alpha1.TaskPermission]bool
		calls  []accessCall
	}

	// fakeClock is a settable clock for the reconcilers tests drive
	// themselves.
	fakeClock struct {
		mu  sync.Mutex
		now time.Time
	}
)

var (
	// k8sClient talks to the envtest API server. Set up once in TestMain.
	k8sClient client.WithWatch

	// fakeDP is the data plane every reconciler in the tests uses.
	fakeDP = &fakeDataPlane{
		reports: map[string][]reportCall{},
		answers: map[string]func(dataplane.Report) error{},
	}

	// access is the permission checker every reconciler in the tests uses.
	access = &fakeAccess{denied: map[v1alpha1.TaskPermission]bool{}}
)

func TestMain(m *testing.M) {
	os.Exit(reconcilertest.Run(m, func(env *reconcilertest.Env) error {
		k8sClient = env.Client

		for _, name := range []string{namespace, taskNamespace, directNamespace} {
			if err := env.Client.Create(context.Background(), &corev1.Namespace{Name: name}); err != nil {
				return err
			}
		}

		return (&tasks.Reconciler{
			Client:        env.Manager.GetClient(),
			APIReader:     env.Manager.GetAPIReader(),
			Scheme:        env.Manager.GetScheme(),
			DataPlane:     fakeDP,
			Access:        access,
			Namespace:     namespace,
			TaskNamespace: taskNamespace,
		}).SetupWithManager(env.Manager)
	}))
}

func (f *fakeDataPlane) Report(_ context.Context, site string, creds *dataplane.Credentials, r dataplane.Report) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	var err error
	if answer := f.answers[r.TaskID]; answer != nil {
		err = answer(r)
	}
	f.reports[r.TaskID] = append(f.reports[r.TaskID],
		reportCall{site: site, credSite: creds.SiteID, report: r, err: err})
	return err
}

// answer sets how the data plane answers taskID's reports. Nil acknowledges
// every one.
func (f *fakeDataPlane) answer(taskID string, fn func(dataplane.Report) error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.answers[taskID] = fn
}

// calls returns every report sent for taskID, acknowledged or not.
func (f *fakeDataPlane) calls(taskID string) []reportCall {
	f.mu.Lock()
	defer f.mu.Unlock()

	return slices.Clone(f.reports[taskID])
}

// acked returns the states the data plane acknowledged for taskID, with
// repeats in a row collapsed (a report retried after a status write
// conflict is sent again).
func (f *fakeDataPlane) acked(taskID string) []string {
	var states []string
	for _, c := range f.calls(taskID) {
		if c.err == nil {
			states = append(states, string(c.report.State))
		}
	}
	return slices.Compact(states)
}

// last returns the last report acknowledged for taskID.
func (f *fakeDataPlane) last(taskID string) (reportCall, bool) {
	calls := f.calls(taskID)
	for _, call := range slices.Backward(calls) {
		if call.err == nil {
			return call, true
		}
	}
	return reportCall{}, false
}

func (a *fakeAccess) Allowed(_ context.Context, ns, sa string, p v1alpha1.TaskPermission) (bool, error) {
	a.mu.Lock()
	defer a.mu.Unlock()

	a.calls = append(a.calls, accessCall{namespace: ns, serviceAccount: sa, permission: p})
	return !a.denied[p], nil
}

// deny makes p denied.
func (a *fakeAccess) deny(p v1alpha1.TaskPermission) {
	a.mu.Lock()
	defer a.mu.Unlock()

	a.denied[p] = true
}

// checked reports whether p was checked for serviceAccount in ns.
func (a *fakeAccess) checked(ns, sa string, p v1alpha1.TaskPermission) bool {
	a.mu.Lock()
	defer a.mu.Unlock()

	return slices.Contains(a.calls, accessCall{namespace: ns, serviceAccount: sa, permission: p})
}

// Now returns the clock's time.
func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.now
}

// advance moves the clock forward by d.
func (c *fakeClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.now = c.now.Add(d)
}
