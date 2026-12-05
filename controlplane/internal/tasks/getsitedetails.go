package tasks

import (
	"errors"
	"fmt"
	"time"

	"google.golang.org/protobuf/proto"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"

	taskkinds "github.com/pseudomuto/tmprl-connector/controlplane/api/taskkinds/v1"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/store"
)

const (
	// defaultSiteDetailsWindow is how far back get-site-details measures
	// throughput when the task sets no window.
	defaultSiteDetailsWindow = 7 * 24 * time.Hour

	// siteDetailsID is the uid and gid get-site-details' container runs as.
	siteDetailsID int64 = 65532
)

type getSiteDetails struct{}

func (getSiteDetails) Name() string { return "get-site-details" }

func (getSiteDetails) Description() string {
	return "Reports a self-hosted Temporal cluster's version, topology, namespaces, and " +
		"throughput, for sizing a move to Temporal Cloud."
}

func (getSiteDetails) NewParams() proto.Message { return new(taskkinds.GetSiteDetailsParams) }

func (getSiteDetails) Permissions() []store.TaskPermission {
	return []store.TaskPermission{{Verb: "update", Resource: "secrets"}}
}

func (getSiteDetails) TemporalAccess() bool { return true }

func (getSiteDetails) RunDeadline() time.Duration { return 15 * time.Minute }

// Job builds the Job for get-site-details. The container carries args only
// (no env, command, or volumes), since the operator refuses those on a
// container that gets Temporal access. The window is passed in whole
// seconds because PromQL rejects Duration.String() forms like 168h0m0s.
func (k getSiteDetails) Job(params proto.Message, image string) (*batchv1.Job, error) {
	if image == "" {
		return nil, errors.New("building the get-site-details job: no image")
	}
	p, ok := params.(*taskkinds.GetSiteDetailsParams)
	if !ok {
		return nil, fmt.Errorf("building the get-site-details job: unexpected params %T", params)
	}

	window := defaultSiteDetailsWindow
	if p.HasWindow() {
		window = p.GetWindow().AsDuration()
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
					SecurityContext: &corev1.PodSecurityContext{
						RunAsNonRoot:   new(true),
						RunAsUser:      new(siteDetailsID),
						RunAsGroup:     new(siteDetailsID),
						SeccompProfile: &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault},
					},
					Containers: []corev1.Container{{
						Name:  "task",
						Image: image,
						Args:  []string{fmt.Sprintf("--window=%ds", int64(window.Seconds()))},
						SecurityContext: &corev1.SecurityContext{
							AllowPrivilegeEscalation: new(false),
							ReadOnlyRootFilesystem:   new(true),
							Capabilities:             &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
						},
					}},
				},
			},
		},
	}, nil
}
