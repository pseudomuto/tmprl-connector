package tasks_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/structpb"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"

	"github.com/pseudomuto/tmprl-connector/controlplane/internal/store"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/tasks"
)

func TestGetSiteDetailsKind(t *testing.T) {
	t.Parallel()

	image := "details@sha256:" + strings.Repeat("a", 64)
	reg, err := tasks.NewRegistry(map[string]string{"get-site-details": image}, tasks.Builtin())
	require.NoError(t, err)

	prepare := func(t *testing.T, params map[string]any) (*tasks.Prepared, batchv1.Job) {
		t.Helper()

		var s *structpb.Struct
		if params != nil {
			s, err = structpb.NewStruct(params)
			require.NoError(t, err)
		}
		p, err := reg.Prepare("get-site-details", s)
		require.NoError(t, err)

		var job batchv1.Job
		require.NoError(t, json.Unmarshal(p.Manifest, &job))
		return p, job
	}

	t.Run("the default window is seven days", func(t *testing.T) {
		t.Parallel()

		_, job := prepare(t, nil)
		require.Equal(t, []string{"--window=604800s"}, job.Spec.Template.Spec.Containers[0].Args)
	})

	t.Run("a set window is passed in seconds", func(t *testing.T) {
		t.Parallel()

		_, job := prepare(t, map[string]any{"window": "7200s"})
		require.Equal(t, []string{"--window=7200s"}, job.Spec.Template.Spec.Containers[0].Args)
	})

	t.Run("the job runs non-root with a read-only root filesystem", func(t *testing.T) {
		t.Parallel()

		_, job := prepare(t, nil)
		require.Equal(t, new(int32(0)), job.Spec.BackoffLimit)
		require.Equal(t, new(int64(900)), job.Spec.ActiveDeadlineSeconds)

		pod := job.Spec.Template.Spec
		require.Equal(t, &corev1.PodSecurityContext{
			RunAsNonRoot:   new(true),
			RunAsUser:      new(int64(65532)),
			RunAsGroup:     new(int64(65532)),
			SeccompProfile: &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault},
		}, pod.SecurityContext)
		require.Len(t, pod.Containers, 1)

		c := pod.Containers[0]
		require.Equal(t, "task", c.Name)
		require.Equal(t, image, c.Image)
		require.Equal(t, &corev1.SecurityContext{
			AllowPrivilegeEscalation: new(false),
			ReadOnlyRootFilesystem:   new(true),
			Capabilities:             &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
		}, c.SecurityContext)
	})

	t.Run("the job carries nothing the Temporal access gate refuses", func(t *testing.T) {
		t.Parallel()

		_, job := prepare(t, nil)
		pod := job.Spec.Template.Spec
		c := pod.Containers[0]
		require.Empty(t, c.Env)
		require.Empty(t, c.EnvFrom)
		require.Empty(t, c.Command)
		require.Empty(t, c.VolumeMounts)
		require.Empty(t, c.VolumeDevices)
		require.Empty(t, pod.Volumes)
		require.Empty(t, pod.Hostname)
		require.Empty(t, pod.Subdomain)
		require.Empty(t, pod.HostAliases)
		require.Nil(t, pod.DNSConfig)
		require.Nil(t, pod.ShareProcessNamespace)
	})

	t.Run("the kind asks for Temporal access and update on secrets", func(t *testing.T) {
		t.Parallel()

		p, _ := prepare(t, nil)
		require.True(t, p.TemporalAccess)
		require.Equal(t, []store.TaskPermission{{Verb: "update", Resource: "secrets"}}, p.Permissions)
	})

	t.Run("the kind is listed with a description and a 15 minute deadline", func(t *testing.T) {
		t.Parallel()

		names := []string{}
		for _, k := range tasks.Builtin() {
			names = append(names, k.Name())
			if k.Name() == "get-site-details" {
				require.Equal(t, 15*time.Minute, k.RunDeadline())
				require.Equal(t,
					"Reports a self-hosted Temporal cluster's version, topology, namespaces, and "+
						"throughput, for sizing a move to Temporal Cloud.",
					k.Description())
			}
		}
		require.ElementsMatch(t, []string{"noop", "get-site-details"}, names)
	})

	t.Run("a window under an hour is rejected", func(t *testing.T) {
		t.Parallel()

		s, err := structpb.NewStruct(map[string]any{"window": "60s"})
		require.NoError(t, err)
		_, err = reg.Prepare("get-site-details", s)
		require.Error(t, err)
	})
}
