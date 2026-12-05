package result_test

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/pseudomuto/tmprl-connector/internal/taskresult"
	"github.com/pseudomuto/tmprl-connector/tasks/internal/result"
)

const (
	taskID     = "6f1c7a52-3b8e-4d2a-9c41-0e7b5d9f2a13"
	taskUID    = types.UID("uid-1")
	secretName = "task-" + taskID + "-result"
)

func env(name string) string {
	return map[string]string{
		"TMPRL_TASK_ID":       taskID,
		"TMPRL_TASK_UID":      string(taskUID),
		"TMPRL_RESULT_SECRET": secretName,
	}[name]
}

// operatorSecret is the empty result Secret the operator creates.
func operatorSecret() *corev1.Secret {
	return &corev1.Secret{
		Name:      secretName,
		Namespace: "tmprl-tasks",
		OwnerReferences: []metav1.OwnerReference{{
			APIVersion:         "tmprl.pseudomuto.com/v1alpha1",
			Kind:               "Task",
			Name:               taskID,
			UID:                taskUID,
			Controller:         new(true),
			BlockOwnerDeletion: new(true),
		}},
		Type: corev1.SecretTypeOpaque,
	}
}

func TestUpdateWithoutOwnerDropsIt(t *testing.T) {
	t.Parallel()

	// This is why Write rebuilds the owner reference: an Update replaces
	// the object, so one that doesn't carry it removes it.
	client := fake.NewClientset(operatorSecret())
	secrets := client.CoreV1().Secrets("tmprl-tasks")

	_, err := secrets.Update(t.Context(), &corev1.Secret{
		Name: secretName, Namespace: "tmprl-tasks",
		Type: corev1.SecretTypeOpaque,
		Data: map[string][]byte{"result.json": []byte(`{}`)},
	}, metav1.UpdateOptions{})
	require.NoError(t, err)

	got, err := secrets.Get(t.Context(), secretName, metav1.GetOptions{})
	require.NoError(t, err)
	require.Empty(t, got.OwnerReferences)
}

func TestWrite(t *testing.T) {
	t.Parallel()

	task := &metav1.PartialObjectMetadata{
		Name: taskID, UID: taskUID}

	t.Run("Write keeps the Task as controller", func(t *testing.T) {
		t.Parallel()

		client := fake.NewClientset(operatorSecret())
		secrets := client.CoreV1().Secrets("tmprl-tasks")

		raw := []byte(`{ "b": 1,  "a": "x" }`)
		require.NoError(t, result.Write(t.Context(), secrets, env, raw))

		got, err := secrets.Get(t.Context(), secretName, metav1.GetOptions{})
		require.NoError(t, err)
		require.True(t, metav1.IsControlledBy(got, task))
		require.Equal(t, operatorSecret().OwnerReferences, got.OwnerReferences)

		want, err := taskresult.Normalize(raw)
		require.NoError(t, err)
		require.Equal(t, []byte(want), got.Data["result.json"])
		require.True(t, json.Valid(got.Data["result.json"]))
	})

	t.Run("Write refuses an invalid result", func(t *testing.T) {
		t.Parallel()

		client := fake.NewClientset(operatorSecret())
		secrets := client.CoreV1().Secrets("tmprl-tasks")

		err := result.Write(t.Context(), secrets, env, []byte(`[1]`))
		require.ErrorIs(t, err, taskresult.ErrInvalid)

		got, err := secrets.Get(t.Context(), secretName, metav1.GetOptions{})
		require.NoError(t, err)
		require.Empty(t, got.Data)
	})

	t.Run("Write refuses a missing environment variable", func(t *testing.T) {
		t.Parallel()

		client := fake.NewClientset(operatorSecret())
		secrets := client.CoreV1().Secrets("tmprl-tasks")

		noUID := func(name string) string {
			if name == "TMPRL_TASK_UID" {
				return ""
			}
			return env(name)
		}
		err := result.Write(t.Context(), secrets, noUID, []byte(`{}`))
		require.ErrorContains(t, err, "TMPRL_TASK_UID")
	})

	t.Run("Write sends no resourceVersion", func(t *testing.T) {
		t.Parallel()

		client := fake.NewClientset(operatorSecret())
		secrets := client.CoreV1().Secrets("tmprl-tasks")
		require.NoError(t, result.Write(t.Context(), secrets, env, []byte(`{}`)))

		var sent *corev1.Secret
		for _, a := range client.Actions() {
			if a.GetVerb() == "update" {
				sent = a.(interface{ GetObject() runtime.Object }).GetObject().(*corev1.Secret)
			}
		}
		require.NotNil(t, sent)
		require.Empty(t, sent.ResourceVersion)
	})
}
