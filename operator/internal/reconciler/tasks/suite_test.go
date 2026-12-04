package tasks_test

import (
	"os"
	"testing"

	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/pseudomuto/tmprl-connector/operator/internal/reconciler/reconcilertest"
)

// k8sClient talks to the envtest API server. Set up once in TestMain.
var k8sClient client.WithWatch

func TestMain(m *testing.M) {
	os.Exit(reconcilertest.Run(m, func(env *reconcilertest.Env) error {
		k8sClient = env.Client

		// The Task reconciler is registered here by a later change.
		return nil
	}))
}
