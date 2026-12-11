package monitor_test

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/pseudomuto/tmprl-connector/internal/sitehealth"
	"github.com/pseudomuto/tmprl-connector/operator/api/v1alpha1"
	"github.com/pseudomuto/tmprl-connector/operator/internal/monitor"
	"github.com/pseudomuto/tmprl-connector/operator/internal/monitor/checks"
	"github.com/pseudomuto/tmprl-connector/operator/internal/reconciler/monitorcreds"
)

const (
	waitFor = 10 * time.Second
	tick    = 50 * time.Millisecond
)

func TestReconciler(t *testing.T) {
	t.Parallel()

	t.Run("a monitored site gets a SiteHealth it controls, with every check", func(t *testing.T) {
		t.Parallel()

		site := createSite(t, "ok", "", true)
		health := waitForHealth(t, site.Name, func(h *v1alpha1.SiteHealth) bool { return len(h.Status.Checks) == 2 })

		require.NotNil(t, health.Status.ObservedTime)
		require.Equal(t, "alpha", health.Status.Checks[0].Name)
		require.Equal(t, "beta", health.Status.Checks[1].Name)
		require.Equal(t, string(sitehealth.Healthy), health.Status.Checks[0].State)
		require.Equal(t, "alpha is fine", health.Status.Checks[0].Reason)
		require.True(t, metav1.IsControlledBy(&health, site), "the SiteHealth must be controlled by its Site")
	})

	t.Run("checks run again every interval", func(t *testing.T) {
		t.Parallel()

		site := createSite(t, "interval", "", true)
		first := waitForHealth(t, site.Name, func(h *v1alpha1.SiteHealth) bool { return h.Status.ObservedTime != nil })
		waitForHealth(t, site.Name, func(h *v1alpha1.SiteHealth) bool {
			return h.Status.ObservedTime != nil && h.Status.ObservedTime.After(first.Status.ObservedTime.Time)
		})
	})

	t.Run("a recovery shows only after three runs", func(t *testing.T) {
		t.Parallel()

		scripts.Store("recovers", script{"alpha": func(_ context.Context, run int) checks.Result {
			if run == 1 {
				return checks.Result{State: sitehealth.Unhealthy, Reason: "down"}
			}
			return checks.Result{State: sitehealth.Healthy, Reason: "up"}
		}})
		site := createSite(t, "recovers", "", true)

		waitForHealth(t, site.Name, func(h *v1alpha1.SiteHealth) bool {
			alpha, ok := checkNamed(h, "alpha")
			if ok && alpha.State == string(sitehealth.Healthy) {
				// Run 1 was unhealthy, so healthy needs runs 2, 3, and 4.
				require.GreaterOrEqual(t, atomic.LoadInt64(runCounter(site.Name, "alpha")), int64(4))
				return true
			}
			return false
		})
	})

	t.Run("a check that hangs is reported as timed out and doesn't hold up the others", func(t *testing.T) {
		t.Parallel()

		scripts.Store("hangs", script{"alpha": func(ctx context.Context, _ int) checks.Result {
			<-ctx.Done()
			time.Sleep(2 * time.Second) // ignores its deadline for a while
			return checks.Result{State: sitehealth.Healthy, Reason: "late"}
		}})
		site := createSite(t, "hangs", "", true)

		health := waitForHealth(t, site.Name, func(h *v1alpha1.SiteHealth) bool {
			alpha, ok := checkNamed(h, "alpha")
			return ok && alpha.Reason == "check timed out"
		})
		alpha, _ := checkNamed(&health, "alpha")
		require.Equal(t, string(sitehealth.Unknown), alpha.State)
		beta, _ := checkNamed(&health, "beta")
		require.Equal(t, string(sitehealth.Healthy), beta.State)
	})

	t.Run("a missing credentials copy makes every check unknown until it appears", func(t *testing.T) {
		t.Parallel()

		site := createSite(t, "nocopy", "nocopy-creds", true)
		waitForHealth(t, site.Name, func(h *v1alpha1.SiteHealth) bool {
			return allChecks(h, sitehealth.Unknown, "credentials aren't available")
		})

		// TLS is off, so share a key that's valid without it.
		createCopy(t, site.Name, map[string][]byte{"prometheus-ca.crt": []byte("ca")})
		waitForHealth(t, site.Name, func(h *v1alpha1.SiteHealth) bool { return allChecks(h, sitehealth.Healthy, "") })

		cfg, ok := dials.config(site.Name)
		require.True(t, ok)
		got, set, err := cfg.Credentials("prometheus-ca.crt")
		require.NoError(t, err)
		require.True(t, set)
		require.Equal(t, []byte("ca"), got)
	})

	t.Run("settings that don't validate make every check unknown", func(t *testing.T) {
		t.Parallel()

		site := createSite(t, "invalid", "invalid-creds", true) // TLS is off
		createCopy(t, site.Name, map[string][]byte{"token": []byte("tok")})
		waitForHealth(t, site.Name, func(h *v1alpha1.SiteHealth) bool {
			return allChecks(h, sitehealth.Unknown, "connection settings are invalid")
		})
	})

	t.Run("turning monitoring off deletes the SiteHealth", func(t *testing.T) {
		t.Parallel()

		site := createSite(t, "turned-off", "", true)
		waitForHealth(t, site.Name, func(h *v1alpha1.SiteHealth) bool { return len(h.Status.Checks) == 2 })

		updateSite(t, site, func(s *v1alpha1.Site) { s.Spec.Monitoring.Enabled = false })
		waitForNoHealth(t, site.Name)
	})

	t.Run("deleting the site deletes the SiteHealth", func(t *testing.T) {
		t.Parallel()

		site := createSite(t, "deleted", "", true)
		waitForHealth(t, site.Name, func(h *v1alpha1.SiteHealth) bool { return len(h.Status.Checks) == 2 })

		require.NoError(t, k8sClient.Delete(t.Context(), site))
		waitForNoHealth(t, site.Name)
	})

	t.Run("a SiteHealth the site doesn't control is left alone", func(t *testing.T) {
		t.Parallel()

		foreign := &v1alpha1.SiteHealth{Name: "foreign"}
		require.NoError(t, k8sClient.Create(t.Context(), foreign))
		t.Cleanup(func() { _ = k8sClient.Delete(context.Background(), foreign) })

		site := createSite(t, "foreign", "", true)
		require.Never(t, func() bool {
			var got v1alpha1.SiteHealth
			err := k8sClient.Get(t.Context(), client.ObjectKeyFromObject(foreign), &got)
			return err != nil || len(got.Status.Checks) > 0 || len(got.OwnerReferences) > 0
		}, 2*time.Second, tick)

		updateSite(t, site, func(s *v1alpha1.Site) { s.Spec.Monitoring.Enabled = false })
		require.Never(t, func() bool {
			var got v1alpha1.SiteHealth
			return k8sClient.Get(t.Context(), client.ObjectKeyFromObject(foreign), &got) != nil
		}, 2*time.Second, tick)
	})
}

func TestReconcilerFromReview(t *testing.T) {
	t.Parallel()

	t.Run("a check that honors its deadline reports its own result", func(t *testing.T) {
		t.Parallel()

		scripts.Store("deadline", script{"alpha": func(ctx context.Context, _ int) checks.Result {
			<-ctx.Done()
			return checks.Result{State: sitehealth.Unhealthy, Reason: "frontend isn't answering", Cause: ctx.Err()}
		}})
		site := createSite(t, "deadline", "", true)

		health := waitForHealth(t, site.Name, func(h *v1alpha1.SiteHealth) bool { return len(h.Status.Checks) == 2 })
		alpha, _ := checkNamed(&health, "alpha")
		require.Equal(t, string(sitehealth.Unhealthy), alpha.State)
		require.Equal(t, "frontend isn't answering", alpha.Reason)
	})

	t.Run("a burst of events doesn't add runs", func(t *testing.T) {
		t.Parallel()

		site := createSite(t, "burst", "burst-creds", true)
		createCopy(t, site.Name, map[string][]byte{"prometheus-ca.crt": []byte("ca")})
		waitForHealth(t, site.Name, func(h *v1alpha1.SiteHealth) bool { return allChecks(h, sitehealth.Healthy, "") })

		before := atomic.LoadInt64(runCounter(site.Name, "alpha"))
		start := time.Now()
		var copySecret corev1.Secret
		for i := range 30 {
			require.NoError(t, k8sClient.Get(t.Context(),
				client.ObjectKey{Namespace: monitorNamespace, Name: monitorcreds.SecretName(site.Name)}, &copySecret))
			copySecret.Data["prometheus-ca.crt"] = []byte(fmt.Sprintf("ca-%d", i))
			require.NoError(t, k8sClient.Update(t.Context(), &copySecret))
			time.Sleep(30 * time.Millisecond) // spaced so the queue can't merge them
		}
		elapsed := time.Since(start)

		// At most one run per half interval (100ms), plus slack.
		got := atomic.LoadInt64(runCounter(site.Name, "alpha")) - before
		require.LessOrEqual(t, got, int64(elapsed/(100*time.Millisecond))+2, "%d runs in %s", got, elapsed)
	})

	t.Run("a restart picks up the reported state and keeps damping", func(t *testing.T) {
		t.Parallel()

		scripts.Store("restarted", script{"alpha": func(_ context.Context, run int) checks.Result {
			if run <= 3 {
				return checks.Result{State: sitehealth.Unhealthy, Reason: "down"}
			}
			return checks.Result{State: sitehealth.Healthy, Reason: "up"}
		}})
		site := createSite(t, "restarted", "", true)
		waitForHealth(t, site.Name, func(h *v1alpha1.SiteHealth) bool {
			alpha, ok := checkNamed(h, "alpha")
			return ok && alpha.State == string(sitehealth.Unhealthy) &&
				atomic.LoadInt64(runCounter(site.Name, "alpha")) >= 3
		})

		tracker.Forget(site.Name)
		forgotAt := atomic.LoadInt64(runCounter(site.Name, "alpha"))
		waitForHealth(t, site.Name, func(h *v1alpha1.SiteHealth) bool {
			alpha, ok := checkNamed(h, "alpha")
			if ok && alpha.State == string(sitehealth.Healthy) {
				require.GreaterOrEqual(t, atomic.LoadInt64(runCounter(site.Name, "alpha")), forgotAt+3)
				return true
			}
			return false
		})
	})

	t.Run("a deleted SiteHealth is recreated", func(t *testing.T) {
		t.Parallel()

		site := createSite(t, "recreated", "", true)
		first := waitForHealth(t, site.Name, func(h *v1alpha1.SiteHealth) bool { return len(h.Status.Checks) == 2 })
		require.NoError(t, k8sClient.Delete(t.Context(), &first))
		waitForHealth(t, site.Name, func(h *v1alpha1.SiteHealth) bool {
			return h.UID != first.UID && len(h.Status.Checks) == 2
		})
	})

	t.Run("a site deleted while its checks run never gets a SiteHealth", func(t *testing.T) {
		t.Parallel()

		started := make(chan struct{}, 1)
		scripts.Store("inflight", script{"alpha": func(_ context.Context, _ int) checks.Result {
			select {
			case started <- struct{}{}:
			default:
			}
			time.Sleep(200 * time.Millisecond)
			return checks.Result{State: sitehealth.Healthy, Reason: "fine"}
		}})
		site := createSite(t, "inflight", "", true)

		<-started
		require.NoError(t, k8sClient.Delete(t.Context(), site))
		require.Never(t, func() bool {
			var got v1alpha1.SiteHealth
			return k8sClient.Get(t.Context(), client.ObjectKey{Name: site.Name}, &got) == nil
		}, 2*time.Second, tick)
	})
}

func TestSetupWithManager(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		r    *monitor.Reconciler
	}{
		{name: "no namespace", r: &monitor.Reconciler{Interval: time.Second, Timeout: time.Second}},
		{name: "no interval", r: &monitor.Reconciler{Namespace: monitorNamespace, Timeout: time.Second}},
		{name: "no timeout", r: &monitor.Reconciler{Namespace: monitorNamespace, Interval: time.Second}},
	}
	for _, tt := range tests {
		t.Run(tt.name+" is refused", func(t *testing.T) {
			t.Parallel()

			require.Error(t, tt.r.SetupWithManager((ctrl.Manager)(nil)))
		})
	}
}

func createSite(t *testing.T, name, credentials string, monitoring bool) *v1alpha1.Site {
	t.Helper()

	// Run counts are per Site name, so start this Site's afresh (a repeated
	// test reuses the name).
	runs.Range(func(k, _ any) bool {
		if strings.HasPrefix(k.(string), name+"/") {
			runs.Delete(k)
		}
		return true
	})

	site := &v1alpha1.Site{
		Name: name,
		Spec: v1alpha1.SiteSpec{
			CredentialsSecretName: name + "-tls",
			Temporal:              &v1alpha1.SiteTemporal{HostPort: name + ":7233", CredentialsSecretName: credentials},
			Monitoring:            &v1alpha1.SiteMonitoring{Enabled: monitoring},
		},
	}
	require.NoError(t, k8sClient.Create(t.Context(), site))
	t.Cleanup(func() { _ = k8sClient.Delete(context.Background(), site) })
	return site
}

func updateSite(t *testing.T, site *v1alpha1.Site, mutate func(*v1alpha1.Site)) {
	t.Helper()

	require.Eventually(t, func() bool {
		if err := k8sClient.Get(t.Context(), client.ObjectKeyFromObject(site), site); err != nil {
			return false
		}
		mutate(site)
		return k8sClient.Update(t.Context(), site) == nil
	}, waitFor, tick)
}

// createCopy creates site's credentials copy the way monitorcreds labels it.
func createCopy(t *testing.T, site string, data map[string][]byte) {
	t.Helper()

	secret := &corev1.Secret{
		Namespace: monitorNamespace,
		Name:      monitorcreds.SecretName(site),
		Labels:    map[string]string{"app.kubernetes.io/managed-by": "tmprl-connector", "tmprl.pseudomuto.com/site": site},
		Data:      data,
	}
	require.NoError(t, k8sClient.Create(t.Context(), secret))
	t.Cleanup(func() { _ = k8sClient.Delete(context.Background(), secret) })
}

func waitForHealth(t *testing.T, site string, ok func(*v1alpha1.SiteHealth) bool) v1alpha1.SiteHealth {
	t.Helper()

	var got v1alpha1.SiteHealth
	require.Eventually(t, func() bool {
		if err := k8sClient.Get(t.Context(), client.ObjectKey{Name: site}, &got); err != nil {
			return false
		}
		return ok(&got)
	}, waitFor, tick, "the SiteHealth for %s never got there", site)
	return got
}

func waitForNoHealth(t *testing.T, site string) {
	t.Helper()

	require.Eventually(t, func() bool {
		var got v1alpha1.SiteHealth
		return apierrors.IsNotFound(k8sClient.Get(t.Context(), client.ObjectKey{Name: site}, &got))
	}, waitFor, tick, "the SiteHealth for %s was never deleted", site)
}

func checkNamed(h *v1alpha1.SiteHealth, name string) (v1alpha1.SiteHealthCheck, bool) {
	for _, c := range h.Status.Checks {
		if c.Name == name {
			return c, true
		}
	}
	return v1alpha1.SiteHealthCheck{}, false
}

// allChecks reports whether every check has state, and reason unless it's
// empty.
func allChecks(h *v1alpha1.SiteHealth, state sitehealth.State, reason string) bool {
	if len(h.Status.Checks) != 2 {
		return false
	}
	for _, c := range h.Status.Checks {
		if c.State != string(state) || (reason != "" && c.Reason != reason) {
			return false
		}
	}
	return true
}

func runCounter(site, check string) *int64 {
	n, _ := runs.LoadOrStore(site+"/"+check, new(int64))
	return n.(*int64)
}

func addInt(n *int64) int64 { return atomic.AddInt64(n, 1) }
