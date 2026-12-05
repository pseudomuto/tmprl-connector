package tasks_test

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"

	"github.com/pseudomuto/tmprl-connector/controlplane/internal/tasks"
)

func TestNoopKind(t *testing.T) {
	t.Parallel()

	kinds := tasks.Builtin()
	require.GreaterOrEqual(t, len(kinds), 1)
	k := kinds[0]

	require.Equal(t, "noop", k.Name())
	require.NotEmpty(t, k.Description())
	require.Equal(t, 5*time.Minute, k.RunDeadline())
	require.NotNil(t, k.NewParams())

	// Sites run tasks in a namespace under Pod Security `restricted`, which
	// rejects a pod without these.
	t.Run("a job passes Pod Security restricted", func(t *testing.T) {
		t.Parallel()

		job, err := k.Job(k.NewParams(), "busybox@sha256:"+strings.Repeat("a", 64))
		require.NoError(t, err)

		pod := job.Spec.Template.Spec
		require.Equal(t, &corev1.PodSecurityContext{
			RunAsNonRoot:   new(true),
			RunAsUser:      new(int64(65534)),
			RunAsGroup:     new(int64(65534)),
			SeccompProfile: &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault},
		}, pod.SecurityContext)
		require.Len(t, pod.Containers, 1)
		require.Equal(t, &corev1.SecurityContext{
			AllowPrivilegeEscalation: new(false),
			Capabilities:             &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
		}, pod.Containers[0].SecurityContext)
	})

	t.Run("a job needs an image", func(t *testing.T) {
		t.Parallel()

		_, err := k.Job(k.NewParams(), "")
		require.Error(t, err)
	})
}
