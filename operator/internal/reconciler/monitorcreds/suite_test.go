package monitorcreds_test

import (
	"context"
	"os"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/pseudomuto/tmprl-connector/operator/internal/reconciler/monitorcreds"
	"github.com/pseudomuto/tmprl-connector/operator/internal/reconciler/reconcilertest"
)

const (
	// namespace is the operator's, where the Temporal credentials live.
	namespace = "tmprl-system"

	// monitorNamespace is where the copies go.
	monitorNamespace = "tmprl-monitor"
)

var k8sClient client.WithWatch

func TestMain(m *testing.M) {
	os.Exit(reconcilertest.Run(m, func(env *reconcilertest.Env) error {
		k8sClient = env.Client

		for _, name := range []string{namespace, monitorNamespace} {
			if err := env.Client.Create(context.Background(), &corev1.Namespace{Name: name}); err != nil {
				return err
			}
		}

		return (&monitorcreds.Reconciler{
			Client:           env.Manager.GetClient(),
			Scheme:           env.Manager.GetScheme(),
			Namespace:        namespace,
			MonitorNamespace: monitorNamespace,
		}).SetupWithManager(env.Manager)
	}))
}
