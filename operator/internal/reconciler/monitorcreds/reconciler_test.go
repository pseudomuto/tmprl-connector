package monitorcreds_test

import (
	"context"
	"maps"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	eventsv1 "k8s.io/api/events/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/pseudomuto/tmprl-connector/operator/api/v1alpha1"
	"github.com/pseudomuto/tmprl-connector/operator/internal/reconciler/monitorcreds"
)

const (
	waitFor = 10 * time.Second
	tick    = 50 * time.Millisecond
)

func TestCacheSelector(t *testing.T) {
	t.Parallel()

	require.Equal(t, "app.kubernetes.io/managed-by=tmprl-connector", monitorcreds.CacheSelector().String())
}

func TestSecretName(t *testing.T) {
	t.Parallel()

	require.Equal(t, "site-gcp-1-temporal", monitorcreds.SecretName("gcp-1"))
}

func TestCopy(t *testing.T) {
	t.Parallel()

	t.Run("an opted-in site gets a copy of only the recognized keys", func(t *testing.T) {
		t.Parallel()

		createSource(t, "src-keys", map[string][]byte{"token": []byte("t1"), "extra": []byte("x")})
		site := createSite(t, "keys", "src-keys", true)

		copied := waitForCopy(t, site.Name, map[string][]byte{"token": []byte("t1")})
		require.Equal(t, corev1.SecretTypeOpaque, copied.Type)
		require.Equal(t, map[string]string{
			"app.kubernetes.io/managed-by": "tmprl-connector",
			"tmprl.pseudomuto.com/site":    site.Name,
		}, copied.Labels)
		require.True(t, metav1.IsControlledBy(&copied, site), "the copy must be controlled by its Site")
	})

	t.Run("a rotated source reaches the copy", func(t *testing.T) {
		t.Parallel()

		source := createSource(t, "src-rotate", map[string][]byte{"token": []byte("t1")})
		site := createSite(t, "rotate", "src-rotate", true)
		waitForCopy(t, site.Name, map[string][]byte{"token": []byte("t1")})

		updateSource(t, source, map[string][]byte{"token": []byte("t2")})
		waitForCopy(t, site.Name, map[string][]byte{"token": []byte("t2")})

		updateSource(t, source, map[string][]byte{"token": []byte("t2"), "ca.crt": []byte("ca")})
		waitForCopy(t, site.Name, map[string][]byte{"token": []byte("t2"), "ca.crt": []byte("ca")})

		updateSource(t, source, map[string][]byte{"ca.crt": []byte("ca")})
		waitForCopy(t, site.Name, map[string][]byte{"ca.crt": []byte("ca")})
	})

	t.Run("turning monitoring off deletes the copy", func(t *testing.T) {
		t.Parallel()

		createSource(t, "src-off", map[string][]byte{"token": []byte("t")})
		site := createSite(t, "off", "src-off", true)
		waitForCopy(t, site.Name, map[string][]byte{"token": []byte("t")})

		updateSite(t, site, func(s *v1alpha1.Site) { s.Spec.Monitoring.Enabled = false })
		waitForNoCopy(t, site.Name)
	})

	t.Run("removing the credentials Secret name deletes the copy", func(t *testing.T) {
		t.Parallel()

		createSource(t, "src-unnamed", map[string][]byte{"token": []byte("t")})
		site := createSite(t, "unnamed", "src-unnamed", true)
		waitForCopy(t, site.Name, map[string][]byte{"token": []byte("t")})

		updateSite(t, site, func(s *v1alpha1.Site) { s.Spec.Temporal.CredentialsSecretName = "" })
		waitForNoCopy(t, site.Name)
	})

	t.Run("a missing source deletes the copy", func(t *testing.T) {
		t.Parallel()

		source := createSource(t, "src-missing", map[string][]byte{"token": []byte("t")})
		site := createSite(t, "missing", "src-missing", true)
		waitForCopy(t, site.Name, map[string][]byte{"token": []byte("t")})

		require.NoError(t, k8sClient.Delete(t.Context(), source))
		waitForNoCopy(t, site.Name)
		waitForEvent(t, site.Name, "TemporalCredentialsMissing")
	})

	t.Run("a source with none of the recognized keys gets no copy", func(t *testing.T) {
		t.Parallel()

		createSource(t, "src-empty", map[string][]byte{"junk": []byte("j")})
		site := createSite(t, "empty", "src-empty", true)
		requireNoCopyStays(t, site.Name)
		waitForEvent(t, site.Name, "TemporalCredentialsEmpty")
	})

	t.Run("deleting the site deletes the copy", func(t *testing.T) {
		t.Parallel()

		createSource(t, "src-deleted", map[string][]byte{"token": []byte("t")})
		site := createSite(t, "deleted", "src-deleted", true)
		waitForCopy(t, site.Name, map[string][]byte{"token": []byte("t")})

		require.NoError(t, k8sClient.Delete(t.Context(), site))
		waitForNoCopy(t, site.Name)
	})

	t.Run("a foreign secret with the copy's name is left alone", func(t *testing.T) {
		t.Parallel()

		foreign := &corev1.Secret{
			Namespace: monitorNamespace,
			Name:      monitorcreds.SecretName("foreign"),
			Data:      map[string][]byte{"mine": []byte("keep")},
		}
		require.NoError(t, k8sClient.Create(t.Context(), foreign))
		t.Cleanup(func() { _ = k8sClient.Delete(context.Background(), foreign) })

		createSource(t, "src-foreign", map[string][]byte{"token": []byte("t")})
		site := createSite(t, "foreign", "src-foreign", true)
		waitForEvent(t, site.Name, "TemporalCredentialsCopyNameTaken")

		require.Never(t, func() bool {
			var got corev1.Secret
			err := k8sClient.Get(t.Context(), client.ObjectKeyFromObject(foreign), &got)
			return err != nil || !maps.EqualFunc(got.Data, foreign.Data, bytesEqual) || len(got.OwnerReferences) > 0
		}, 2*time.Second, tick)

		// Turning monitoring off must not delete it either.
		updateSite(t, site, func(s *v1alpha1.Site) { s.Spec.Monitoring.Enabled = false })
		require.Never(t, func() bool {
			var got corev1.Secret
			return k8sClient.Get(t.Context(), client.ObjectKeyFromObject(foreign), &got) != nil
		}, 2*time.Second, tick)
	})

	t.Run("a foreign secret with the copy's name survives the site's deletion", func(t *testing.T) {
		t.Parallel()

		foreign := &corev1.Secret{
			Namespace: monitorNamespace,
			Name:      monitorcreds.SecretName("foreign-deleted"),
			Data:      map[string][]byte{"mine": []byte("keep")},
		}
		require.NoError(t, k8sClient.Create(t.Context(), foreign))
		t.Cleanup(func() { _ = k8sClient.Delete(context.Background(), foreign) })

		createSource(t, "src-foreign-deleted", map[string][]byte{"token": []byte("t")})
		site := createSite(t, "foreign-deleted", "src-foreign-deleted", true)
		require.NoError(t, k8sClient.Delete(t.Context(), site))

		require.Never(t, func() bool {
			var got corev1.Secret
			return k8sClient.Get(t.Context(), client.ObjectKeyFromObject(foreign), &got) != nil
		}, 2*time.Second, tick)
	})

	t.Run("two sites sharing a source each get their own copy", func(t *testing.T) {
		t.Parallel()

		createSource(t, "src-shared", map[string][]byte{"token": []byte("t")})
		first := createSite(t, "shared-a", "src-shared", true)
		second := createSite(t, "shared-b", "src-shared", true)
		waitForCopy(t, first.Name, map[string][]byte{"token": []byte("t")})
		waitForCopy(t, second.Name, map[string][]byte{"token": []byte("t")})

		require.NoError(t, k8sClient.Delete(t.Context(), first))
		waitForNoCopy(t, first.Name)
		requireCopyStays(t, second.Name)
	})

	t.Run("a site's identity Secret is never copied", func(t *testing.T) {
		t.Parallel()

		identity := &corev1.Secret{
			Namespace: namespace,
			Name:      "victim-tls",
			Type:      corev1.SecretTypeTLS,
			Data:      map[string][]byte{"tls.crt": []byte("cert"), "tls.key": []byte("key")},
		}
		require.NoError(t, k8sClient.Create(t.Context(), identity))
		t.Cleanup(func() { _ = k8sClient.Delete(context.Background(), identity) })

		site := createSite(t, "thief", "victim-tls", true)
		requireNoCopyStays(t, site.Name)
		waitForEvent(t, site.Name, "TemporalCredentialsAreIdentity")
	})

	t.Run("a source that becomes another site's identity Secret loses its copy", func(t *testing.T) {
		t.Parallel()

		createSource(t, "src-becomes-identity", map[string][]byte{"tls.crt": []byte("c"), "tls.key": []byte("k")})
		site := createSite(t, "copier", "src-becomes-identity", true)
		waitForCopy(t, site.Name, map[string][]byte{"tls.crt": []byte("c"), "tls.key": []byte("k")})

		other := &v1alpha1.Site{Name: "owner-of-src", Spec: v1alpha1.SiteSpec{CredentialsSecretName: "src-becomes-identity"}}
		require.NoError(t, k8sClient.Create(t.Context(), other))
		t.Cleanup(func() { _ = k8sClient.Delete(context.Background(), other) })
		waitForNoCopy(t, site.Name)
	})

	t.Run("a site without monitoring gets no copy", func(t *testing.T) {
		t.Parallel()

		createSource(t, "src-unmonitored", map[string][]byte{"token": []byte("t")})
		site := createSite(t, "unmonitored", "src-unmonitored", false)
		requireNoCopyStays(t, site.Name)
	})
}

func TestSetupWithManager(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name               string
		namespace, monitor string
	}{
		{name: "no operator namespace", monitor: monitorNamespace},
		{name: "no monitor namespace", namespace: namespace},
		{name: "the same namespace for both", namespace: namespace, monitor: namespace},
	}
	for _, tt := range tests {
		t.Run(tt.name+" is refused", func(t *testing.T) {
			t.Parallel()

			r := &monitorcreds.Reconciler{Namespace: tt.namespace, MonitorNamespace: tt.monitor}
			require.Error(t, r.SetupWithManager((ctrl.Manager)(nil)))
		})
	}
}

func createSource(t *testing.T, name string, data map[string][]byte) *corev1.Secret {
	t.Helper()

	secret := &corev1.Secret{Namespace: namespace, Name: name, Data: data}
	require.NoError(t, k8sClient.Create(t.Context(), secret))
	t.Cleanup(func() { _ = k8sClient.Delete(context.Background(), secret) })
	return secret
}

func updateSource(t *testing.T, source *corev1.Secret, data map[string][]byte) {
	t.Helper()

	require.NoError(t, k8sClient.Get(t.Context(), client.ObjectKeyFromObject(source), source))
	source.Data = data
	require.NoError(t, k8sClient.Update(t.Context(), source))
}

func createSite(t *testing.T, name, source string, monitoring bool) *v1alpha1.Site {
	t.Helper()

	site := &v1alpha1.Site{
		Name: name,
		Spec: v1alpha1.SiteSpec{
			CredentialsSecretName: name + "-tls",
			Temporal:              &v1alpha1.SiteTemporal{HostPort: "temporal:7233", CredentialsSecretName: source},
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

func copyKey(site string) client.ObjectKey {
	return client.ObjectKey{Namespace: monitorNamespace, Name: monitorcreds.SecretName(site)}
}

func waitForCopy(t *testing.T, site string, want map[string][]byte) corev1.Secret {
	t.Helper()

	var got corev1.Secret
	require.Eventually(t, func() bool {
		if err := k8sClient.Get(t.Context(), copyKey(site), &got); err != nil {
			return false
		}
		return maps.EqualFunc(got.Data, want, bytesEqual)
	}, waitFor, tick, "the copy for %s never held %v", site, keys(want))
	return got
}

func waitForNoCopy(t *testing.T, site string) {
	t.Helper()

	require.Eventually(t, func() bool {
		var got corev1.Secret
		return apierrors.IsNotFound(k8sClient.Get(t.Context(), copyKey(site), &got))
	}, waitFor, tick, "the copy for %s was never deleted", site)
}

func requireNoCopyStays(t *testing.T, site string) {
	t.Helper()

	require.Never(t, func() bool {
		var got corev1.Secret
		return !apierrors.IsNotFound(k8sClient.Get(t.Context(), copyKey(site), &got))
	}, 2*time.Second, tick, "a copy for %s appeared", site)
}

func requireCopyStays(t *testing.T, site string) {
	t.Helper()

	require.Never(t, func() bool {
		var got corev1.Secret
		return k8sClient.Get(t.Context(), copyKey(site), &got) != nil
	}, 2*time.Second, tick, "the copy for %s went away", site)
}

// waitForEvent waits for a Warning Event with reason about the Site named
// site. Events about cluster-scoped objects go in the default namespace.
func waitForEvent(t *testing.T, site, reason string) {
	t.Helper()

	require.Eventually(t, func() bool {
		var events eventsv1.EventList
		if err := k8sClient.List(t.Context(), &events, client.InNamespace("default")); err != nil {
			return false
		}
		for _, e := range events.Items {
			if e.Regarding.Kind == "Site" && e.Regarding.Name == site && e.Reason == reason &&
				e.Type == corev1.EventTypeWarning {
				return true
			}
		}
		return false
	}, waitFor, tick, "no %s event about site %s", reason, site)
}

func bytesEqual(a, b []byte) bool { return string(a) == string(b) }

// keys lists a map's keys, never its values, for failure messages.
func keys(m map[string][]byte) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}
