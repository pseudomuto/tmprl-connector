package tasks

import (
	"errors"
	"time"

	"google.golang.org/protobuf/proto"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"

	taskkinds "github.com/pseudomuto/tmprl-connector/controlplane/api/taskkinds/v1"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/store"
)

type noop struct{}

// Builtin returns every kind the control plane knows about.
func Builtin() []Kind { return []Kind{noop{}} }

func (noop) Name() string { return "noop" }

func (noop) Description() string {
	return "Runs a container that does nothing, to prove a site can run tasks."
}

func (noop) NewParams() proto.Message { return new(taskkinds.NoopParams) }

func (noop) Permissions() []store.TaskPermission {
	return []store.TaskPermission{{Verb: "update", Resource: "secrets"}}
}

func (noop) RunDeadline() time.Duration { return 5 * time.Minute }

func (k noop) Job(_ proto.Message, image string) (*batchv1.Job, error) {
	if image == "" {
		return nil, errors.New("building the noop job: no image")
	}

	backoff := int32(0)
	deadline := int64(k.RunDeadline().Seconds())
	return &batchv1.Job{
		Spec: batchv1.JobSpec{
			BackoffLimit:          &backoff,
			ActiveDeadlineSeconds: &deadline,
			Template: corev1.PodTemplateSpec{
				Spec: corev1.PodSpec{
					RestartPolicy: corev1.RestartPolicyNever,
					Containers:    []corev1.Container{{Name: "task", Image: image}},
				},
			},
		},
	}, nil
}
