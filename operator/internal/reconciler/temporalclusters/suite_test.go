package temporalclusters_test

import (
	"context"
	"os"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/pseudomuto/tmprl-connector/operator/internal/reconciler/reconcilertest"
	"github.com/pseudomuto/tmprl-connector/operator/internal/reconciler/temporalclusters"
)

// namespace is where the tests' TemporalClusters live.
const namespace = "temporal-a"

// managedNamespaces are the namespaces the reconciler manages. Each test in
// reconciler_test.go uses its own, so tests don't see each other's objects
// or compete for a Site's ownership.
var managedNamespaces = []string{
	"tc-missing-site", "tc-over-limit", "tc-ca-once", "tc-ca-existing", "tc-db-secret",
	"tc-schema-wait", "tc-schema-failed", "tc-no-owners", "tc-delete",
	"tc-no-clusters", "tc-unlisted", "tc-older-owner", "tc-frozen", "tc-leaf-kept", "tc-db-missing",
	"tc-rollout", "tc-version", "tc-conflict-config", "tc-conflict-secret", "tc-two-clusters",
	"tc-renew", "tc-keep", "tc-roll", "tc-requeue",
}

// unmanagedNamespace is a namespace the reconciler doesn't manage.
const unmanagedNamespace = "tc-unmanaged"

// k8sClient talks to the envtest API server. Set up once in TestMain.
var k8sClient client.WithWatch

func TestMain(m *testing.M) {
	os.Exit(reconcilertest.Run(m, func(env *reconcilertest.Env) error {
		k8sClient = env.Client

		for _, ns := range append([]string{namespace, unmanagedNamespace}, managedNamespaces...) {
			if err := env.Client.Create(context.Background(), &corev1.Namespace{Name: ns}); err != nil {
				return err
			}
		}

		return (&temporalclusters.Reconciler{
			Client:     env.Manager.GetClient(),
			APIReader:  env.Manager.GetAPIReader(),
			Namespaces: managedNamespaces,
			Now:        time.Now,
		}).SetupWithManager(env.Manager)
	}))
}
