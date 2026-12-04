package tasks_test

import (
	"encoding/json"
	"errors"
	"strings"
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

const (
	initImage  = "registry.example.com/init@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	otherImage = "registry.example.com/other@sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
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

// temporalKind is noop with Temporal access.
type temporalKind struct{ tasks.Kind }

func (temporalKind) Name() string         { return "temporal" }
func (temporalKind) TemporalAccess() bool { return true }

func TestPrepareCopiesTemporalAccess(t *testing.T) {
	t.Parallel()

	kinds := append(tasks.Builtin(), temporalKind{tasks.Builtin()[0]})
	reg, err := tasks.NewRegistry(map[string]string{"noop": goodImage, "temporal": goodImage}, kinds)
	require.NoError(t, err)

	t.Run("Prepare copies the kind's Temporal access", func(t *testing.T) {
		t.Parallel()

		p, err := reg.Prepare("temporal", nil)
		require.NoError(t, err)
		require.True(t, p.TemporalAccess)
	})

	t.Run("noop has no Temporal access", func(t *testing.T) {
		t.Parallel()

		p, err := reg.Prepare("noop", nil)
		require.NoError(t, err)
		require.False(t, p.TemporalAccess)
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
func (multiImage) TemporalAccess() bool                { return false }
func (multiImage) RunDeadline() time.Duration          { return time.Minute }
func (multiImage) Job(_ proto.Message, image string) (*batchv1.Job, error) {
	return &batchv1.Job{Spec: batchv1.JobSpec{Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{
		InitContainers: []corev1.Container{{Name: "init", Image: initImage}},
		Containers: []corev1.Container{
			{Name: "main", Image: image},
			{Name: "sidecar", Image: initImage},
			{Name: "other", Image: otherImage},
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
			initImage,
			goodImage,
			otherImage,
		}, p.Images)
	})
}

// jobKind is a test-only kind whose Job is whatever build returns.
type jobKind struct {
	build func(image string) *batchv1.Job
}

func (jobKind) Name() string                        { return "job" }
func (jobKind) Description() string                 { return "test kind" }
func (jobKind) NewParams() proto.Message            { return new(taskkinds.NoopParams) }
func (jobKind) Permissions() []store.TaskPermission { return nil }
func (jobKind) TemporalAccess() bool                { return false }
func (jobKind) RunDeadline() time.Duration          { return time.Minute }
func (k jobKind) Job(_ proto.Message, image string) (*batchv1.Job, error) {
	return k.build(image), nil
}

func podJob(spec corev1.PodSpec) *batchv1.Job {
	return &batchv1.Job{Spec: batchv1.JobSpec{Template: corev1.PodTemplateSpec{Spec: spec}}}
}

func TestPrepareChecksTheJob(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		build   func(image string) *batchv1.Job
		wantErr string
	}{
		{
			name: "a job image not pinned by digest is an error",
			build: func(string) *batchv1.Job {
				return podJob(corev1.PodSpec{Containers: []corev1.Container{{Name: "main", Image: "busybox:latest"}}})
			},
			wantErr: "busybox:latest",
		},
		{
			name: "an init container's image counts",
			build: func(image string) *batchv1.Job {
				return podJob(corev1.PodSpec{
					InitContainers: []corev1.Container{{Name: "init", Image: "busybox:latest"}},
					Containers:     []corev1.Container{{Name: "main", Image: image}},
				})
			},
			wantErr: "busybox:latest",
		},
		{
			name: "an ephemeral container's image counts",
			build: func(image string) *batchv1.Job {
				return podJob(corev1.PodSpec{
					Containers: []corev1.Container{{Name: "main", Image: image}},
					EphemeralContainers: []corev1.EphemeralContainer{
						{Name: "debug", Image: "busybox:latest"},
					},
				})
			},
			wantErr: "busybox:latest",
		},
		{
			name: "a manifest over 262144 bytes is an error",
			build: func(image string) *batchv1.Job {
				job := podJob(corev1.PodSpec{Containers: []corev1.Container{{Name: "main", Image: image}}})
				job.Annotations = map[string]string{"big": strings.Repeat("x", 300000)}
				return job
			},
			wantErr: "262144",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			reg, err := tasks.NewRegistry(map[string]string{"job": goodImage}, []tasks.Kind{jobKind{build: tt.build}})
			require.NoError(t, err)

			_, err = reg.Prepare("job", nil)
			require.ErrorContains(t, err, tt.wantErr)

			var invalid *tasks.InvalidParamsError
			require.NotErrorAs(t, err, &invalid)
		})
	}
}
