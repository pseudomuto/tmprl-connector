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

// nobody is the uid and gid noop's container runs as.
const nobody int64 = 65534

type noop struct{}

// Builtin returns every kind the control plane knows about.
func Builtin() []Kind { return []Kind{noop{}, getSiteDetails{}} }

func (noop) Name() string { return "noop" }

func (noop) Description() string {
	return "Runs a container that does nothing, to prove a site can run tasks."
}

func (noop) NewParams() proto.Message { return new(taskkinds.NoopParams) }

func (noop) Permissions() []store.TaskPermission {
	return []store.TaskPermission{{Verb: "update", Resource: "secrets"}}
}

func (noop) TemporalAccess() bool { return false }

func (noop) RunDeadline() time.Duration { return 5 * time.Minute }

func (k noop) Job(_ proto.Message, image string) (*batchv1.Job, error) {
	if image == "" {
		return nil, errors.New("building the noop job: no image")
	}

	backoff := int32(0)
	deadline := int64(k.RunDeadline().Seconds())
	// Sites run tasks under Pod Security `restricted`, which refuses a pod
	// that might run as root, and images like busybox default to root, so
	// the pod runs as nobody.
	return &batchv1.Job{
		Spec: batchv1.JobSpec{
			BackoffLimit:          &backoff,
			ActiveDeadlineSeconds: &deadline,
			Template: corev1.PodTemplateSpec{
				Spec: corev1.PodSpec{
					RestartPolicy: corev1.RestartPolicyNever,
					SecurityContext: &corev1.PodSecurityContext{
						RunAsNonRoot:   new(true),
						RunAsUser:      new(nobody),
						RunAsGroup:     new(nobody),
						SeccompProfile: &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault},
					},
					Containers: []corev1.Container{{
						Name:  "task",
						Image: image,
						SecurityContext: &corev1.SecurityContext{
							AllowPrivilegeEscalation: new(false),
							Capabilities:             &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
						},
					}},
				},
			},
		},
	}, nil
}
