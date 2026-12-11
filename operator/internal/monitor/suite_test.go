package monitor_test

import (
	"context"
	"io"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/pseudomuto/tmprl-connector/internal/sitehealth"
	"github.com/pseudomuto/tmprl-connector/internal/temporalconn"
	"github.com/pseudomuto/tmprl-connector/operator/internal/monitor"
	"github.com/pseudomuto/tmprl-connector/operator/internal/monitor/checks"
	"github.com/pseudomuto/tmprl-connector/operator/internal/reconciler/reconcilertest"
)

// monitorNamespace is where the credentials copies are.
const monitorNamespace = "tmprl-monitor"

type (
	// scriptedCheck returns what its Site's script says, by run.
	scriptedCheck struct{ name string }

	// script is one Site's checks: each returns a check's result for a run,
	// counted from 1.
	script map[string]func(ctx context.Context, run int) checks.Result

	// dialed records what the fake dialer got, per Site (by host).
	dialed struct {
		mu      sync.Mutex
		configs map[string]temporalconn.Config
	}

	nopCloser struct{}
)

var (
	k8sClient client.WithWatch

	scripts sync.Map // site -> script
	runs    sync.Map // site/check -> *int64 runs so far
	dials   = &dialed{configs: map[string]temporalconn.Config{}}

	// tracker is the reconciler's, so a test can forget a site the way a
	// restart would.
	tracker = monitor.NewTracker(3)
)

func TestMain(m *testing.M) {
	os.Exit(reconcilertest.Run(m, func(env *reconcilertest.Env) error {
		k8sClient = env.Client

		if err := env.Client.Create(context.Background(), &corev1.Namespace{Name: monitorNamespace}); err != nil {
			return err
		}

		return (&monitor.Reconciler{
			Client:    env.Manager.GetClient(),
			Scheme:    env.Manager.GetScheme(),
			Namespace: monitorNamespace,
			Interval:  200 * time.Millisecond,
			Timeout:   300 * time.Millisecond,
			Checks:    []checks.Check{scriptedCheck{name: "alpha"}, scriptedCheck{name: "beta"}},
			Tracker:   tracker,
			Dial:      dials.dial,
			Now:       time.Now,
		}).SetupWithManager(env.Manager)
	}))
}

func (c scriptedCheck) Name() string { return c.name }

func (c scriptedCheck) Run(ctx context.Context, t checks.Target) checks.Result {
	n := runCounter(t.Site, c.name)
	run := int(addInt(n))
	if s, ok := scripts.Load(t.Site); ok {
		if fn, ok := s.(script)[c.name]; ok {
			return fn(ctx, run)
		}
	}
	return checks.Result{State: sitehealth.Healthy, Reason: c.name + " is fine"}
}

func (d *dialed) dial(c temporalconn.Config, _ string) (checks.Target, io.Closer, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.configs[strings.TrimSuffix(c.HostPort, ":7233")] = c
	return checks.Target{}, nopCloser{}, nil
}

func (d *dialed) config(site string) (temporalconn.Config, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	c, ok := d.configs[site]
	return c, ok
}

func (nopCloser) Close() error { return nil }
