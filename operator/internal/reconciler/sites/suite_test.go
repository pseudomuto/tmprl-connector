package sites_test

import (
	"context"
	"os"
	"sync"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/pseudomuto/tmprl-connector/operator/internal/dataplane"
	"github.com/pseudomuto/tmprl-connector/operator/internal/reconciler/reconcilertest"
	"github.com/pseudomuto/tmprl-connector/operator/internal/reconciler/sites"
)

// namespace is where the tests' credentials Secrets live.
const namespace = "tmprl-system"

// taskNamespace is where the manager's reconciler creates Tasks.
const taskNamespace = "tmprl-tasks"

type (
	// heartbeatCall is one heartbeat the fake data plane saw.
	heartbeatCall struct {
		siteID  string
		version string
		tasks   dataplane.HeartbeatTasks
		health  *dataplane.HeartbeatHealth
	}

	// fakeDataPlane scripts the data plane per site and records calls. Each
	// test uses its own site names, so tests don't see each other's calls.
	fakeDataPlane struct {
		mu           sync.Mutex
		heartbeatErr map[string]error
		results      map[string]*dataplane.HeartbeatResult
		renewErr     map[string]error
		renewResult  map[string]*dataplane.Credentials
		heartbeats   map[string][]heartbeatCall
		renewals     map[string]int
	}
)

var (
	// k8sClient talks to the envtest API server. Set up once in TestMain.
	k8sClient client.WithWatch

	// fakeDP is the data plane the manager's reconciler uses.
	fakeDP = newFakeDataPlane()
)

func TestMain(m *testing.M) {
	os.Exit(reconcilertest.Run(m, func(env *reconcilertest.Env) error {
		k8sClient = env.Client

		for _, name := range []string{namespace, taskNamespace} {
			if err := env.Client.Create(context.Background(), &corev1.Namespace{Name: name}); err != nil {
				return err
			}
		}

		return (&sites.Reconciler{
			Client:          env.Manager.GetClient(),
			Scheme:          env.Manager.GetScheme(),
			DataPlane:       fakeDP,
			Namespace:       namespace,
			TaskNamespace:   taskNamespace,
			OperatorVersion: "test",
		}).SetupWithManager(env.Manager)
	}))
}

func newFakeDataPlane() *fakeDataPlane {
	return &fakeDataPlane{
		heartbeatErr: map[string]error{},
		results:      map[string]*dataplane.HeartbeatResult{},
		renewErr:     map[string]error{},
		renewResult:  map[string]*dataplane.Credentials{},
		heartbeats:   map[string][]heartbeatCall{},
		renewals:     map[string]int{},
	}
}

func (f *fakeDataPlane) Heartbeat(_ context.Context, site string, creds *dataplane.Credentials, version string,
	tasks dataplane.HeartbeatTasks, health *dataplane.HeartbeatHealth) (*dataplane.HeartbeatResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.heartbeats[site] = append(f.heartbeats[site],
		heartbeatCall{siteID: creds.SiteID, version: version, tasks: tasks, health: health})
	if res := f.results[site]; res != nil {
		return res, f.heartbeatErr[site]
	}
	return &dataplane.HeartbeatResult{}, f.heartbeatErr[site]
}

func (f *fakeDataPlane) Renew(_ context.Context, site string, _ *dataplane.Credentials) (*dataplane.Credentials, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.renewals[site]++
	if err := f.renewErr[site]; err != nil {
		return nil, err
	}
	return f.renewResult[site], nil
}

// script sets site's heartbeat and renewal behavior.
func (f *fakeDataPlane) script(site string, heartbeatErr, renewErr error, renewed *dataplane.Credentials) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.heartbeatErr[site], f.renewErr[site], f.renewResult[site] = heartbeatErr, renewErr, renewed
}

// heartbeatsFor returns the heartbeats site has sent so far.
func (f *fakeDataPlane) heartbeatsFor(site string) []heartbeatCall {
	f.mu.Lock()
	defer f.mu.Unlock()

	return append([]heartbeatCall(nil), f.heartbeats[site]...)
}

// renewalsFor returns how many renewals site has attempted.
func (f *fakeDataPlane) renewalsFor(site string) int {
	f.mu.Lock()
	defer f.mu.Unlock()

	return f.renewals[site]
}

// scriptResult sets what site's heartbeats return: the deliveries and
// cancellations the data plane sends back.
func (f *fakeDataPlane) scriptResult(site string, res *dataplane.HeartbeatResult) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.results[site] = res
}
