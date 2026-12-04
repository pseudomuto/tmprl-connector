package tasks_test

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"

	taskkinds "github.com/pseudomuto/tmprl-connector/controlplane/api/taskkinds/v1"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/store"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/tasks"
)

const goodImage = "registry.example.com/noop@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func TestNewRegistry(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		images  map[string]string
		wantErr string
	}{
		{"an image for an unknown kind is refused", map[string]string{"ghost": goodImage}, "ghost"},
		{"an image without a digest is refused", map[string]string{"noop": "registry.example.com/noop:latest"}, "noop"},
		{"an uppercase digest is refused", map[string]string{"noop": "r/noop@sha256:ABCDEF0123456789ABCDEF0123456789ABCDEF0123456789ABCDEF0123456789"}, "noop"},
		{"a valid image is accepted", map[string]string{"noop": goodImage}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			_, err := tasks.NewRegistry(tt.images, tasks.Builtin())
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
		})
	}

	t.Run("only kinds with an image are available", func(t *testing.T) {
		t.Parallel()

		without, err := tasks.NewRegistry(nil, tasks.Builtin())
		require.NoError(t, err)
		require.Empty(t, without.Available())

		with, err := tasks.NewRegistry(map[string]string{"noop": goodImage}, tasks.Builtin())
		require.NoError(t, err)
		require.Len(t, with.Available(), 1)
		require.Equal(t, "noop", with.Available()[0].Name())
		require.Equal(t, goodImage, with.Image("noop"))
		require.Empty(t, with.Image("nope"))
	})
}

func TestPrepare(t *testing.T) {
	t.Parallel()

	reg, err := tasks.NewRegistry(map[string]string{"noop": goodImage}, tasks.Builtin())
	require.NoError(t, err)

	for name, params := range map[string]*structpb.Struct{
		"nil params":   nil,
		"empty params": {},
	} {
		t.Run("noop with "+name+" prepares a constrained job", func(t *testing.T) {
			t.Parallel()

			p, err := reg.Prepare("noop", params)
			require.NoError(t, err)
			require.Equal(t, "noop", p.Kind)
			require.Equal(t, []string{goodImage}, p.Images)
			require.Equal(t, []store.TaskPermission{{Verb: "update", Resource: "secrets"}}, p.Permissions)
			require.JSONEq(t, `{}`, string(p.Params))

			var job batchv1.Job
			require.NoError(t, json.Unmarshal(p.Manifest, &job))
			require.Equal(t, "Job", job.Kind)
			require.Equal(t, "batch/v1", job.APIVersion)
			require.Empty(t, job.Namespace)
			require.Empty(t, job.Name)
			require.Empty(t, job.Spec.Template.Spec.ServiceAccountName)
			require.Equal(t, corev1.RestartPolicyNever, job.Spec.Template.Spec.RestartPolicy)
			require.NotNil(t, job.Spec.BackoffLimit)
			require.Zero(t, *job.Spec.BackoffLimit)
			require.NotNil(t, job.Spec.ActiveDeadlineSeconds)
			require.EqualValues(t, 300, *job.Spec.ActiveDeadlineSeconds)
			require.Len(t, job.Spec.Template.Spec.Containers, 1)
			require.Equal(t, "task", job.Spec.Template.Spec.Containers[0].Name)
			require.Equal(t, goodImage, job.Spec.Template.Spec.Containers[0].Image)
		})
	}

	t.Run("unknown params are invalid and named", func(t *testing.T) {
		t.Parallel()

		params, err := structpb.NewStruct(map[string]any{"x": 1})
		require.NoError(t, err)
		_, err = reg.Prepare("noop", params)

		var invalid *tasks.InvalidParamsError
		require.True(t, errors.As(err, &invalid))
		require.Contains(t, invalid.Reason, "x")
	})

	t.Run("an unknown kind is refused", func(t *testing.T) {
		t.Parallel()

		_, err := reg.Prepare("nope", nil)
		require.ErrorIs(t, err, tasks.ErrUnknownKind)
	})

	t.Run("a kind without an image is unavailable", func(t *testing.T) {
		t.Parallel()

		bare, err := tasks.NewRegistry(nil, tasks.Builtin())
		require.NoError(t, err)
		_, err = bare.Prepare("noop", nil)
		require.ErrorIs(t, err, tasks.ErrKindUnavailable)
	})
}

// multiImage is a test-only kind whose Job runs an init container and two
// containers, one sharing the init container's image.
type multiImage struct{}

func (multiImage) Name() string                        { return "multi" }
func (multiImage) Description() string                 { return "test kind" }
func (multiImage) NewParams() proto.Message            { return new(taskkinds.NoopParams) }
func (multiImage) Permissions() []store.TaskPermission { return nil }
func (multiImage) RunDeadline() time.Duration          { return time.Minute }
func (multiImage) Job(_ proto.Message, image string) (*batchv1.Job, error) {
	return &batchv1.Job{Spec: batchv1.JobSpec{Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{
		InitContainers: []corev1.Container{{Name: "init", Image: "registry.example.com/init@sha256:aa"}},
		Containers: []corev1.Container{
			{Name: "main", Image: image},
			{Name: "sidecar", Image: "registry.example.com/init@sha256:aa"},
			{Name: "other", Image: "registry.example.com/other@sha256:bb"},
		},
	}}}}, nil
}

func TestPrepareImages(t *testing.T) {
	t.Parallel()

	t.Run("images come from the job, deduplicated with init containers first", func(t *testing.T) {
		t.Parallel()

		reg, err := tasks.NewRegistry(map[string]string{"multi": goodImage}, []tasks.Kind{multiImage{}})
		require.NoError(t, err)

		p, err := reg.Prepare("multi", nil)
		require.NoError(t, err)
		require.Equal(t, []string{
			"registry.example.com/init@sha256:aa",
			goodImage,
			"registry.example.com/other@sha256:bb",
		}, p.Images)
	})
}
