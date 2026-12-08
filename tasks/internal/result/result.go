// Package result is the writer every task binary uses to report its result.
//
// The operator creates each task's result Secret empty, with the Task as its
// controller, and accepts a result only while the Task still controls the
// Secret. A task's ServiceAccount can only update that Secret (it has no get,
// since get would let one task read another's Temporal credentials), and an
// Update replaces the object, so a writer that left the owner reference out
// would drop it and the operator would reject the result. Write rebuilds the
// reference from the environment BuildJob sets.
//
// It lives here, not in internal/taskresult, because the control plane's
// store imports that package and must not pull in client-go.
package result

import (
	"context"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	corev1client "k8s.io/client-go/kubernetes/typed/core/v1"

	"github.com/pseudomuto/tmprl-connector/internal/taskresult"
	"github.com/pseudomuto/tmprl-connector/internal/taskruntime"
)

// Write stores result in the task's result Secret, keeping the Task as its
// controller, using only the update verb. The names come from env (usually
// os.Getenv): TMPRL_RESULT_SECRET, TMPRL_TASK_ID, and TMPRL_TASK_UID. The
// result is stored in the form taskresult.Normalize returns, and one that
// breaks its rules gets an error wrapping taskresult.ErrInvalid, with nothing
// written.
func Write(
	ctx context.Context,
	secrets corev1client.SecretInterface,
	env func(string) string,
	result []byte,
) error {
	normalized, err := taskresult.Normalize(result)
	if err != nil {
		return fmt.Errorf("checking the task result: %w", err)
	}

	vars := map[string]string{}
	for _, name := range []string{taskruntime.EnvResultSecret, taskruntime.EnvTaskID, taskruntime.EnvTaskUID} {
		v := env(name)
		if v == "" {
			return fmt.Errorf("writing the task result: %s is not set", name)
		}
		vars[name] = v
	}

	// This must match the reference the operator sets, or the operator
	// won't see the Task as the Secret's controller. The operator's
	// TestTaskRuntimeOwnerMatchesTheAPI pins these values.
	secret := &corev1.Secret{
		Name: vars[taskruntime.EnvResultSecret],
		OwnerReferences: []metav1.OwnerReference{{
			APIVersion:         taskruntime.TaskAPIVersion,
			Kind:               taskruntime.TaskKind,
			Name:               vars[taskruntime.EnvTaskID],
			UID:                types.UID(vars[taskruntime.EnvTaskUID]),
			Controller:         new(true),
			BlockOwnerDeletion: new(true),
		}},
		Type: corev1.SecretTypeOpaque,
		Data: map[string][]byte{taskruntime.ResultKey: normalized},
	}

	// No resourceVersion: the task can't get the Secret to read one, and
	// the operator never writes it after creating it.
	if _, err := secrets.Update(ctx, secret, metav1.UpdateOptions{}); err != nil {
		return fmt.Errorf("updating result Secret %s: %w", secret.Name, err)
	}
	return nil
}
