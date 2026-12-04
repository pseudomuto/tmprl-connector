package tasks_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/pseudomuto/tmprl-connector/operator/internal/tasks"
)

const (
	allowedImage = "registry.example.com/task@sha256:" +
		"0000000000000000000000000000000000000000000000000000000000000000"
	otherImage = "registry.example.com/task@sha256:" +
		"1111111111111111111111111111111111111111111111111111111111111111"
	taskID = "6f1c7a52-3b8e-4d2a-9c41-0e7b5d9f2a13"
)

func TestNames(t *testing.T) {
	t.Parallel()

	require.Equal(t, "task-"+taskID, tasks.JobName(taskID))
	require.Equal(t, "task-"+taskID+"-result", tasks.ResultSecretName(taskID))
}

func TestBuildJobAppliesOverrides(t *testing.T) {
	t.Parallel()

	params := jobParams()
	job, err := tasks.BuildJob(encode(t, nil), params)
	require.NoError(t, err)

	wantLabels := map[string]string{
		"app.kubernetes.io/managed-by": "tmprl-connector",
		"tmprl.pseudomuto.com/task":    taskID,
		"tmprl.pseudomuto.com/site":    "site-a",
	}

	require.Equal(t, "batch/v1", job.APIVersion)
	require.Equal(t, "Job", job.Kind)
	require.Equal(t, metav1.ObjectMeta{
		Name:            "task-" + taskID,
		Namespace:       "tmprl-tasks",
		Labels:          wantLabels,
		OwnerReferences: []metav1.OwnerReference{params.Owner},
	}, job.ObjectMeta)
	require.Nil(t, job.Spec.TTLSecondsAfterFinished)
	require.Equal(t, batchv1.JobStatus{}, job.Status)

	pod := job.Spec.Template
	require.Equal(t, metav1.ObjectMeta{Labels: wantLabels}, pod.ObjectMeta)
	require.Equal(t, "task-runner", pod.Spec.ServiceAccountName)
	require.Empty(t, pod.Spec.DeprecatedServiceAccount)
	require.NotNil(t, pod.Spec.AutomountServiceAccountToken)
	require.True(t, *pod.Spec.AutomountServiceAccountToken)

	taskEnv := []corev1.EnvVar{
		{Name: "TMPRL_TASK_ID", Value: taskID},
		{Name: "TMPRL_RESULT_SECRET", Value: "task-" + taskID + "-result"},
	}
	require.Equal(t, taskEnv, pod.Spec.InitContainers[0].Env)
	require.Equal(t,
		append([]corev1.EnvVar{{Name: "KEEP", Value: "1"}}, taskEnv...),
		pod.Spec.Containers[0].Env,
	)
	require.Equal(t, taskEnv, pod.Spec.Containers[1].Env)

	// Every container and init container gets allowPrivilegeEscalation
	// false, whether or not it had a securityContext, and keeps the rest of
	// one it had.
	noEscalation := &corev1.SecurityContext{
		AllowPrivilegeEscalation: new(false),
	}
	require.Equal(t, noEscalation, pod.Spec.InitContainers[0].SecurityContext)
	require.Equal(t, &corev1.SecurityContext{
		AllowPrivilegeEscalation: new(false),
		RunAsNonRoot:             new(true),
	}, pod.Spec.Containers[0].SecurityContext)
	require.Equal(t, noEscalation, pod.Spec.Containers[1].SecurityContext)
}

func TestBuildJobDropsClaimTemplateMetadata(t *testing.T) {
	t.Parallel()

	// Some provisioners act on a claim's labels and annotations, so the
	// manifest doesn't get to set them.
	manifest := encode(t, func(j *batchv1.Job) {
		podSpec(j).Volumes = []corev1.Volume{{
			Name: "scratch",
			Ephemeral: &corev1.EphemeralVolumeSource{
				VolumeClaimTemplate: &corev1.PersistentVolumeClaimTemplate{
					Labels:      map[string]string{"backup": "true"},
					Annotations: map[string]string{"provisioner.example.com/clone-from": "other"},
				},
			},
		}}
	})

	job, err := tasks.BuildJob(manifest, jobParams())
	require.NoError(t, err)

	tmpl := job.Spec.Template.Spec.Volumes[0].Ephemeral.VolumeClaimTemplate
	require.Equal(t, metav1.ObjectMeta{}, tmpl.ObjectMeta)
}

// TestBuildJobAcceptsNoopManifest pins the manifest the control plane's noop
// kind sends (controlplane/internal/tasks, Registry.Prepare), copied from
// its output, so a new rule can't silently refuse it.
func TestBuildJobAcceptsNoopManifest(t *testing.T) {
	t.Parallel()

	manifest := []byte(`{"kind":"Job","apiVersion":"batch/v1","metadata":{},` +
		`"spec":{"activeDeadlineSeconds":300,"backoffLimit":0,` +
		`"template":{"metadata":{},"spec":{"containers":[{"name":"task",` +
		`"image":"` + allowedImage + `","resources":{},` +
		`"securityContext":{"capabilities":{"drop":["ALL"]},"allowPrivilegeEscalation":false}}],` +
		`"restartPolicy":"Never","securityContext":{"runAsUser":65534,"runAsGroup":65534,` +
		`"runAsNonRoot":true,"seccompProfile":{"type":"RuntimeDefault"}}}}},"status":{}}`)

	job, err := tasks.BuildJob(manifest, jobParams())
	require.NoError(t, err)
	require.Equal(t, allowedImage, job.Spec.Template.Spec.Containers[0].Image)
	// Kept as sent: it's what lets the pod run under Pod Security restricted.
	require.Equal(t, new(true), job.Spec.Template.Spec.SecurityContext.RunAsNonRoot)
}

func TestBuildJobAccepts(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		mutate func(*batchv1.Job)
	}{
		{
			name:   "a manifest with no init containers",
			mutate: func(j *batchv1.Job) { podSpec(j).InitContainers = nil },
		},
		{
			name: "every allowed volume type",
			mutate: func(j *batchv1.Job) {
				podSpec(j).Volumes = []corev1.Volume{
					{Name: "scratch",
						EmptyDir: &corev1.EmptyDirVolumeSource{}},
					{Name: "info",
						DownwardAPI: &corev1.DownwardAPIVolumeSource{}},
					{Name: "claim",
						Ephemeral: &corev1.EphemeralVolumeSource{
							VolumeClaimTemplate: &corev1.PersistentVolumeClaimTemplate{},
						}},
					{Name: "projected",
						Projected: &corev1.ProjectedVolumeSource{
							Sources: []corev1.VolumeProjection{
								{ServiceAccountToken: &corev1.ServiceAccountTokenProjection{
									Path: "token",
								}},
								{DownwardAPI: &corev1.DownwardAPIProjection{}},
								{ClusterTrustBundle: &corev1.ClusterTrustBundleProjection{
									Path: "ca.pem",
								}},
							},
						}},
				}
			},
		},
		{
			name: "os linux",
			mutate: func(j *batchv1.Job) {
				podSpec(j).OS = &corev1.PodOS{Name: corev1.Linux}
			},
		},
		{
			name:   "suspend false",
			mutate: func(j *batchv1.Job) { j.Spec.Suspend = new(false) },
		},
		{
			name: "a nodeSelector and affinity",
			mutate: func(j *batchv1.Job) {
				spec := podSpec(j)
				spec.NodeSelector = map[string]string{"pool": "tasks"}
				spec.Affinity = &corev1.Affinity{
					NodeAffinity: &corev1.NodeAffinity{},
				}
			},
		},
		{
			name: "confined seccomp, AppArmor, and SELinux settings",
			mutate: func(j *batchv1.Job) {
				spec := podSpec(j)
				spec.SecurityContext = &corev1.PodSecurityContext{
					SeccompProfile: &corev1.SeccompProfile{
						Type: corev1.SeccompProfileTypeRuntimeDefault,
					},
					AppArmorProfile: &corev1.AppArmorProfile{
						Type: corev1.AppArmorProfileTypeRuntimeDefault,
					},
					SELinuxOptions: &corev1.SELinuxOptions{
						Type: "container_t", Level: "s0:c1,c2",
					},
				}
				localhost := "profiles/task.json"
				spec.Containers[0].SecurityContext = &corev1.SecurityContext{
					Privileged:               new(false),
					AllowPrivilegeEscalation: new(false),
					Capabilities: &corev1.Capabilities{
						Drop: []corev1.Capability{"ALL"},
					},
					ProcMount: new(corev1.DefaultProcMount),
					SeccompProfile: &corev1.SeccompProfile{
						Type:             corev1.SeccompProfileTypeLocalhost,
						LocalhostProfile: &localhost,
					},
				}
			},
		},
		{
			name: "probes and hooks without a host",
			mutate: func(j *batchv1.Job) {
				spec := podSpec(j)
				spec.Containers[0].ReadinessProbe = &corev1.Probe{
					HTTPGet: &corev1.HTTPGetAction{Path: "/ready"},
				}
				spec.Containers[0].Ports = []corev1.ContainerPort{{ContainerPort: 8080}}
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			_, err := tasks.BuildJob(encode(t, tt.mutate), jobParams())
			require.NoError(t, err)
		})
	}
}

func TestBuildJobRejects(t *testing.T) {
	t.Parallel()

	longName := strings.Repeat("a", 100)

	tests := []struct {
		name     string
		manifest []byte
		reason   string
	}{
		{
			name:     "a manifest that isn't JSON",
			manifest: []byte("apiVersion: batch/v1\nkind: Job\n"),
			reason:   "manifest is not valid JSON",
		},
		{
			name:     "a manifest with trailing data",
			manifest: append(encode(t, nil), []byte(`{}`)...),
			reason:   "manifest is not valid JSON",
		},
		{
			name: "another kind",
			manifest: encode(t, func(j *batchv1.Job) {
				j.Kind = "CronJob"
			}),
			reason: "manifest is not a batch/v1 Job",
		},
		{
			name: "another API version",
			manifest: encode(t, func(j *batchv1.Job) {
				j.APIVersion = "batch/v1beta1"
			}),
			reason: "manifest is not a batch/v1 Job",
		},
		{
			name:     "a manifest without a type",
			manifest: []byte(`{"spec":{}}`),
			reason:   "manifest is not a batch/v1 Job",
		},
		{
			name: "an unknown field",
			manifest: []byte(`{"apiVersion":"batch/v1","kind":"Job",` +
				`"spec":{"template":{"spec":{"hostNetwerk":true}}}}`),
			reason: "manifest has unknown or duplicate fields",
		},
		{
			name: "a field in the wrong case",
			manifest: []byte(`{"apiVersion":"batch/v1","kind":"Job",` +
				`"spec":{"template":{"spec":{"HostNetwork":true}}}}`),
			reason: "manifest has unknown or duplicate fields",
		},
		{
			name: "a duplicate field",
			manifest: []byte(`{"apiVersion":"batch/v1","kind":"Job",` +
				`"kind":"Job","spec":{}}`),
			reason: "manifest has unknown or duplicate fields",
		},
		{
			name: "a container image off the allowlist",
			manifest: encode(t, func(j *batchv1.Job) {
				podSpec(j).Containers[1].Image = otherImage
			}),
			reason: `container "sidecar" uses an image that isn't allowed`,
		},
		{
			name: "an init container image off the allowlist",
			manifest: encode(t, func(j *batchv1.Job) {
				podSpec(j).InitContainers[0].Image = otherImage
			}),
			reason: `init container "init" uses an image that isn't allowed`,
		},
		{
			name: "an ephemeral container image off the allowlist",
			manifest: encode(t, func(j *batchv1.Job) {
				podSpec(j).EphemeralContainers = []corev1.EphemeralContainer{{
					Name: "debug", Image: otherImage,
				}}
			}),
			reason: `ephemeral container "debug" uses an image that isn't allowed`,
		},
		{
			name: "an image that differs only by tag",
			manifest: encode(t, func(j *batchv1.Job) {
				podSpec(j).Containers[0].Image = "registry.example.com/task:latest"
			}),
			reason: `container "main" uses an image that isn't allowed`,
		},
		{
			name: "a long container name is truncated in the reason",
			manifest: encode(t, func(j *batchv1.Job) {
				podSpec(j).Containers[0].Name = longName
				podSpec(j).Containers[0].Image = otherImage
			}),
			reason: `container "` + longName[:63] + `" uses an image that isn't allowed`,
		},
		{
			name: "hostNetwork",
			manifest: encode(t, func(j *batchv1.Job) {
				podSpec(j).HostNetwork = true
			}),
			reason: "hostNetwork isn't allowed",
		},
		{
			name:     "hostPID",
			manifest: encode(t, func(j *batchv1.Job) { podSpec(j).HostPID = true }),
			reason:   "hostPID isn't allowed",
		},
		{
			name:     "hostIPC",
			manifest: encode(t, func(j *batchv1.Job) { podSpec(j).HostIPC = true }),
			reason:   "hostIPC isn't allowed",
		},
		{
			name: "a hostPath volume",
			manifest: encode(t, func(j *batchv1.Job) {
				podSpec(j).Volumes = []corev1.Volume{{
					Name:     "root",
					HostPath: &corev1.HostPathVolumeSource{Path: "/"},
				}}
			}),
			reason: `volume "root" is a hostPath volume, which isn't allowed`,
		},
		{
			name: "a privileged container",
			manifest: encode(t, func(j *batchv1.Job) {
				podSpec(j).Containers[0].SecurityContext = &corev1.SecurityContext{
					Privileged: new(true),
				}
			}),
			reason: `container "main" is privileged, which isn't allowed`,
		},
		{
			name: "a privileged init container",
			manifest: encode(t, func(j *batchv1.Job) {
				podSpec(j).InitContainers[0].SecurityContext = &corev1.SecurityContext{
					Privileged: new(true),
				}
			}),
			reason: `init container "init" is privileged, which isn't allowed`,
		},
		{
			name: "a privileged ephemeral container",
			manifest: encode(t, func(j *batchv1.Job) {
				podSpec(j).EphemeralContainers = []corev1.EphemeralContainer{{
					Name:  "debug",
					Image: allowedImage,
					SecurityContext: &corev1.SecurityContext{
						Privileged: new(true),
					},
				}}
			}),
			reason: `ephemeral container "debug" is privileged, which isn't allowed`,
		},
		{
			name: "privilege escalation in a container",
			manifest: encode(t, func(j *batchv1.Job) {
				podSpec(j).Containers[1].SecurityContext = &corev1.SecurityContext{
					AllowPrivilegeEscalation: new(true),
				}
			}),
			reason: `container "sidecar" allows privilege escalation, which isn't allowed`,
		},
		{
			name: "privilege escalation in an init container",
			manifest: encode(t, func(j *batchv1.Job) {
				podSpec(j).InitContainers[0].SecurityContext = &corev1.SecurityContext{
					AllowPrivilegeEscalation: new(true),
				}
			}),
			reason: `init container "init" allows privilege escalation, which isn't allowed`,
		},
		{
			name: "added capabilities in a container",
			manifest: encode(t, func(j *batchv1.Job) {
				podSpec(j).Containers[0].SecurityContext = &corev1.SecurityContext{
					Capabilities: &corev1.Capabilities{
						Add: []corev1.Capability{"NET_ADMIN"},
					},
				}
			}),
			reason: `container "main" adds capabilities, which isn't allowed`,
		},
		{
			name: "added capabilities in an init container",
			manifest: encode(t, func(j *batchv1.Job) {
				podSpec(j).InitContainers[0].SecurityContext = &corev1.SecurityContext{
					Capabilities: &corev1.Capabilities{
						Add: []corev1.Capability{"SYS_ADMIN"},
					},
				}
			}),
			reason: `init container "init" adds capabilities, which isn't allowed`,
		},
		{
			name: "a volume type outside the namespaced types",
			manifest: encode(t, func(j *batchv1.Job) {
				podSpec(j).Volumes = []corev1.Volume{{
					Name: "share",
					NFS:  &corev1.NFSVolumeSource{Server: "10.0.0.1", Path: "/"},
				}}
			}),
			reason: `volume "share" has type nfs, which isn't allowed`,
		},
		{
			name: "a projected token for another audience",
			manifest: encode(t, func(j *batchv1.Job) {
				podSpec(j).Volumes = []corev1.Volume{{
					Name: "aws",
					Projected: &corev1.ProjectedVolumeSource{
						Sources: []corev1.VolumeProjection{{
							ServiceAccountToken: &corev1.ServiceAccountTokenProjection{
								Audience: "sts.amazonaws.com",
								Path:     "token",
							},
						}},
					},
				}}
			}),
			reason: `volume "aws" projects a credential other than the task's token, which isn't allowed`,
		},
		{
			name: "a projected pod certificate",
			manifest: encode(t, func(j *batchv1.Job) {
				podSpec(j).Volumes = []corev1.Volume{{
					Name: "cert",
					Projected: &corev1.ProjectedVolumeSource{
						Sources: []corev1.VolumeProjection{{
							PodCertificate: &corev1.PodCertificateProjection{
								SignerName: "example.com/signer",
							},
						}},
					},
				}}
			}),
			reason: `volume "cert" projects a podCertificate source, which isn't allowed`,
		},
		{
			name: "nodeName",
			manifest: encode(t, func(j *batchv1.Job) {
				podSpec(j).NodeName = "control-plane-0"
			}),
			reason: "nodeName isn't allowed",
		},
		{
			name: "manualSelector",
			manifest: encode(t, func(j *batchv1.Job) {
				j.Spec.ManualSelector = new(true)
			}),
			reason: "manualSelector isn't allowed",
		},
		{
			name: "a hostPort",
			manifest: encode(t, func(j *batchv1.Job) {
				podSpec(j).Containers[0].Ports = []corev1.ContainerPort{{
					ContainerPort: 80, HostPort: 80,
				}}
			}),
			reason: `container "main" uses a hostPort, which isn't allowed`,
		},
		{
			name: "an unmasked procMount",
			manifest: encode(t, func(j *batchv1.Job) {
				podSpec(j).Containers[0].SecurityContext = &corev1.SecurityContext{
					ProcMount: new(corev1.UnmaskedProcMount),
				}
			}),
			reason: `container "main" sets procMount, which isn't allowed`,
		},
		{
			name: "an unconfined pod seccomp profile",
			manifest: encode(t, func(j *batchv1.Job) {
				podSpec(j).SecurityContext = &corev1.PodSecurityContext{
					SeccompProfile: &corev1.SeccompProfile{
						Type: corev1.SeccompProfileTypeUnconfined,
					},
				}
			}),
			reason: "the pod has an unconfined seccomp profile, which isn't allowed",
		},
		{
			name: "an unconfined container seccomp profile",
			manifest: encode(t, func(j *batchv1.Job) {
				podSpec(j).InitContainers[0].SecurityContext = &corev1.SecurityContext{
					SeccompProfile: &corev1.SeccompProfile{
						Type: corev1.SeccompProfileTypeUnconfined,
					},
				}
			}),
			reason: `init container "init" has an unconfined seccomp profile, which isn't allowed`,
		},
		{
			name: "an unconfined pod AppArmor profile",
			manifest: encode(t, func(j *batchv1.Job) {
				podSpec(j).SecurityContext = &corev1.PodSecurityContext{
					AppArmorProfile: &corev1.AppArmorProfile{
						Type: corev1.AppArmorProfileTypeUnconfined,
					},
				}
			}),
			reason: "the pod has an unconfined AppArmor profile, which isn't allowed",
		},
		{
			name: "an unconfined container AppArmor profile",
			manifest: encode(t, func(j *batchv1.Job) {
				podSpec(j).Containers[0].SecurityContext = &corev1.SecurityContext{
					AppArmorProfile: &corev1.AppArmorProfile{
						Type: corev1.AppArmorProfileTypeUnconfined,
					},
				}
			}),
			reason: `container "main" has an unconfined AppArmor profile, which isn't allowed`,
		},
		{
			name: "a privileged pod SELinux type",
			manifest: encode(t, func(j *batchv1.Job) {
				podSpec(j).SecurityContext = &corev1.PodSecurityContext{
					SELinuxOptions: &corev1.SELinuxOptions{Type: "spc_t"},
				}
			}),
			reason: "the pod sets SELinux options that aren't allowed",
		},
		{
			name: "a container SELinux user",
			manifest: encode(t, func(j *batchv1.Job) {
				podSpec(j).Containers[0].SecurityContext = &corev1.SecurityContext{
					SELinuxOptions: &corev1.SELinuxOptions{User: "system_u"},
				}
			}),
			reason: `container "main" sets SELinux options that aren't allowed`,
		},
		{
			name: "a pod Windows HostProcess",
			manifest: encode(t, func(j *batchv1.Job) {
				podSpec(j).SecurityContext = &corev1.PodSecurityContext{
					WindowsOptions: &corev1.WindowsSecurityContextOptions{
						HostProcess: new(true),
					},
				}
			}),
			reason: "the pod is a Windows HostProcess pod, which isn't allowed",
		},
		{
			name: "a container Windows HostProcess",
			manifest: encode(t, func(j *batchv1.Job) {
				podSpec(j).Containers[0].SecurityContext = &corev1.SecurityContext{
					WindowsOptions: &corev1.WindowsSecurityContextOptions{
						HostProcess: new(true),
					},
				}
			}),
			reason: `container "main" is a Windows HostProcess container, which isn't allowed`,
		},
		{
			name: "a probe with a host",
			manifest: encode(t, func(j *batchv1.Job) {
				podSpec(j).Containers[0].LivenessProbe = &corev1.Probe{
					HTTPGet: &corev1.HTTPGetAction{Host: "169.254.169.254"},
				}
			}),
			reason: `container "main" has a probe or lifecycle hook with a host, which isn't allowed`,
		},
		{
			name: "a lifecycle hook with a host",
			manifest: encode(t, func(j *batchv1.Job) {
				podSpec(j).InitContainers[0].Lifecycle = &corev1.Lifecycle{
					PreStop: &corev1.LifecycleHandler{
						TCPSocket: &corev1.TCPSocketAction{Host: "10.0.0.1"},
					},
				}
			}),
			reason: `init container "init" has a probe or lifecycle hook with a host, which isn't allowed`,
		},
		{
			name: "a Secret volume",
			manifest: encode(t, func(j *batchv1.Job) {
				podSpec(j).Volumes = []corev1.Volume{{Name: "v", Secret: &corev1.SecretVolumeSource{SecretName: "task-other-result"}}}
			}),
			reason: `volume "v" has type secret, which isn't allowed`,
		},
		{
			name: "a ConfigMap volume",
			manifest: encode(t, func(j *batchv1.Job) {
				podSpec(j).Volumes = []corev1.Volume{{Name: "v", ConfigMap: &corev1.ConfigMapVolumeSource{}}}
			}),
			reason: `volume "v" has type configMap, which isn't allowed`,
		},
		{
			name: "a PersistentVolumeClaim volume",
			manifest: encode(t, func(j *batchv1.Job) {
				podSpec(j).Volumes = []corev1.Volume{{Name: "v", PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: "c"}}}
			}),
			reason: `volume "v" has type persistentVolumeClaim, which isn't allowed`,
		},
		{
			name: "an image volume",
			manifest: encode(t, func(j *batchv1.Job) {
				podSpec(j).Volumes = []corev1.Volume{{Name: "v", Image: &corev1.ImageVolumeSource{Reference: "registry.example.com/data:latest"}}}
			}),
			reason: `volume "v" has type image, which isn't allowed`,
		},
		{
			name: "a gitRepo volume",
			manifest: encode(t, func(j *batchv1.Job) {
				podSpec(j).Volumes = []corev1.Volume{{Name: "v", GitRepo: &corev1.GitRepoVolumeSource{Repository: "https://example.com/r.git"}}}
			}),
			reason: `volume "v" has type gitRepo, which isn't allowed`,
		},
		{
			name: "a projected Secret",
			manifest: encode(t, func(j *batchv1.Job) {
				podSpec(j).Volumes = []corev1.Volume{{
					Name: "v",
					Projected: &corev1.ProjectedVolumeSource{
						Sources: []corev1.VolumeProjection{{Secret: &corev1.SecretProjection{}}},
					},
				}}
			}),
			reason: `volume "v" projects a secret source, which isn't allowed`,
		},
		{
			name: "a projected ConfigMap",
			manifest: encode(t, func(j *batchv1.Job) {
				podSpec(j).Volumes = []corev1.Volume{{
					Name: "v",
					Projected: &corev1.ProjectedVolumeSource{
						Sources: []corev1.VolumeProjection{{ConfigMap: &corev1.ConfigMapProjection{}}},
					},
				}}
			}),
			reason: `volume "v" projects a configMap source, which isn't allowed`,
		},
		{
			name: "an env var from a Secret",
			manifest: encode(t, func(j *batchv1.Job) {
				podSpec(j).Containers[0].Env = []corev1.EnvVar{{
					Name: "TOKEN",
					ValueFrom: &corev1.EnvVarSource{
						SecretKeyRef: &corev1.SecretKeySelector{Key: "k"},
					},
				}}
			}),
			reason: `container "main" reads a Secret or ConfigMap into its environment, which isn't allowed`,
		},
		{
			name: "an env var from a ConfigMap",
			manifest: encode(t, func(j *batchv1.Job) {
				podSpec(j).InitContainers[0].Env = []corev1.EnvVar{{
					Name: "SETTING",
					ValueFrom: &corev1.EnvVarSource{
						ConfigMapKeyRef: &corev1.ConfigMapKeySelector{Key: "k"},
					},
				}}
			}),
			reason: `init container "init" reads a Secret or ConfigMap into its environment, which isn't allowed`,
		},
		{
			name: "envFrom a Secret",
			manifest: encode(t, func(j *batchv1.Job) {
				podSpec(j).Containers[1].EnvFrom = []corev1.EnvFromSource{{
					SecretRef: &corev1.SecretEnvSource{},
				}}
			}),
			reason: `container "sidecar" reads a Secret or ConfigMap into its environment, which isn't allowed`,
		},
		{
			name: "envFrom a ConfigMap",
			manifest: encode(t, func(j *batchv1.Job) {
				podSpec(j).InitContainers[0].EnvFrom = []corev1.EnvFromSource{{
					ConfigMapRef: &corev1.ConfigMapEnvSource{},
				}}
			}),
			reason: `init container "init" reads a Secret or ConfigMap into its environment, which isn't allowed`,
		},
		{
			name: "an ephemeral container env var from a Secret",
			manifest: encode(t, func(j *batchv1.Job) {
				podSpec(j).EphemeralContainers = []corev1.EphemeralContainer{{
					Name:  "debug",
					Image: allowedImage,
					EnvFrom: []corev1.EnvFromSource{{
						SecretRef: &corev1.SecretEnvSource{},
					}},
				}}
			}),
			reason: `ephemeral container "debug" reads a Secret or ConfigMap into its environment, which isn't allowed`,
		},
		{
			name: "imagePullSecrets",
			manifest: encode(t, func(j *batchv1.Job) {
				podSpec(j).ImagePullSecrets = []corev1.LocalObjectReference{{Name: "regcred"}}
			}),
			reason: "imagePullSecrets isn't allowed",
		},
		{
			name: "managedBy",
			manifest: encode(t, func(j *batchv1.Job) {
				j.Spec.ManagedBy = new("kueue.x-k8s.io/multikueue")
			}),
			reason: "managedBy isn't allowed",
		},
		{
			name: "tolerations",
			manifest: encode(t, func(j *batchv1.Job) {
				podSpec(j).Tolerations = []corev1.Toleration{{Operator: corev1.TolerationOpExists}}
			}),
			reason: "tolerations aren't allowed",
		},
		{
			name: "priorityClassName",
			manifest: encode(t, func(j *batchv1.Job) {
				podSpec(j).PriorityClassName = "system-node-critical"
			}),
			reason: "priorityClassName isn't allowed",
		},
		{
			name: "runtimeClassName",
			manifest: encode(t, func(j *batchv1.Job) {
				podSpec(j).RuntimeClassName = new("unsandboxed")
			}),
			reason: "runtimeClassName isn't allowed",
		},
		{
			name: "suspend",
			manifest: encode(t, func(j *batchv1.Job) {
				j.Spec.Suspend = new(true)
			}),
			reason: "suspend isn't allowed",
		},
		{
			name: "an ephemeral claim cloning another claim",
			manifest: encode(t, func(j *batchv1.Job) {
				podSpec(j).Volumes = []corev1.Volume{{
					Name: "v",
					Ephemeral: &corev1.EphemeralVolumeSource{
						VolumeClaimTemplate: &corev1.PersistentVolumeClaimTemplate{
							Spec: corev1.PersistentVolumeClaimSpec{DataSource: &corev1.TypedLocalObjectReference{Kind: "PersistentVolumeClaim", Name: "other"}},
						},
					},
				}}
			}),
			reason: `volume "v" claims existing storage, which isn't allowed`,
		},
		{
			name: "an ephemeral claim with a data source ref",
			manifest: encode(t, func(j *batchv1.Job) {
				podSpec(j).Volumes = []corev1.Volume{{
					Name: "v",
					Ephemeral: &corev1.EphemeralVolumeSource{
						VolumeClaimTemplate: &corev1.PersistentVolumeClaimTemplate{
							Spec: corev1.PersistentVolumeClaimSpec{DataSourceRef: &corev1.TypedObjectReference{Kind: "VolumeSnapshot", Name: "snap"}},
						},
					},
				}}
			}),
			reason: `volume "v" claims existing storage, which isn't allowed`,
		},
		{
			name: "an ephemeral claim naming a volume",
			manifest: encode(t, func(j *batchv1.Job) {
				podSpec(j).Volumes = []corev1.Volume{{
					Name: "v",
					Ephemeral: &corev1.EphemeralVolumeSource{
						VolumeClaimTemplate: &corev1.PersistentVolumeClaimTemplate{
							Spec: corev1.PersistentVolumeClaimSpec{VolumeName: "pv-from-another-namespace"},
						},
					},
				}}
			}),
			reason: `volume "v" claims existing storage, which isn't allowed`,
		},
		{
			name: "an ephemeral claim selecting volumes",
			manifest: encode(t, func(j *batchv1.Job) {
				podSpec(j).Volumes = []corev1.Volume{{
					Name: "v",
					Ephemeral: &corev1.EphemeralVolumeSource{
						VolumeClaimTemplate: &corev1.PersistentVolumeClaimTemplate{
							Spec: corev1.PersistentVolumeClaimSpec{Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"team": "other"}}},
						},
					},
				}}
			}),
			reason: `volume "v" claims existing storage, which isn't allowed`,
		},
		{
			name: "a CSI volume",
			manifest: encode(t, func(j *batchv1.Job) {
				podSpec(j).Volumes = []corev1.Volume{{
					Name: "v",
					CSI: &corev1.CSIVolumeSource{
						Driver: "example.com/csi",
						NodePublishSecretRef: &corev1.LocalObjectReference{
							Name: "task-other-result",
						},
					},
				}}
			}),
			reason: `volume "v" has type csi, which isn't allowed`,
		},
		{
			name: "resourceClaims",
			manifest: encode(t, func(j *batchv1.Job) {
				podSpec(j).ResourceClaims = []corev1.PodResourceClaim{{
					Name: "gpu", ResourceClaimName: new("gpu"),
				}}
			}),
			reason: "resourceClaims aren't allowed",
		},
		{
			name: "schedulingGates",
			manifest: encode(t, func(j *batchv1.Job) {
				podSpec(j).SchedulingGates = []corev1.PodSchedulingGate{{
					Name: "example.com/never",
				}}
			}),
			reason: "schedulingGates aren't allowed",
		},
		{
			name: "os windows",
			manifest: encode(t, func(j *batchv1.Job) {
				podSpec(j).OS = &corev1.PodOS{Name: corev1.Windows}
			}),
			reason: "os must be linux",
		},
		{
			name: "os with an empty name",
			manifest: encode(t, func(j *batchv1.Job) {
				podSpec(j).OS = &corev1.PodOS{}
			}),
			reason: "os must be linux",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			job, err := tasks.BuildJob(tt.manifest, jobParams())
			require.Nil(t, job)

			var rejected *tasks.RejectedError
			require.ErrorAs(t, err, &rejected)
			require.Equal(t, tt.reason, rejected.Reason)
		})
	}
}

func TestBuildJobRequiresParams(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		mutate func(*tasks.JobParams)
	}{
		{name: "no task ID", mutate: func(p *tasks.JobParams) { p.TaskID = "" }},
		{name: "no site", mutate: func(p *tasks.JobParams) { p.Site = "" }},
		{name: "no namespace", mutate: func(p *tasks.JobParams) { p.Namespace = "" }},
		{
			name:   "no ServiceAccount",
			mutate: func(p *tasks.JobParams) { p.ServiceAccount = "" },
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			params := jobParams()
			tt.mutate(&params)

			_, err := tasks.BuildJob(encode(t, nil), params)
			require.Error(t, err)

			var rejected *tasks.RejectedError
			require.False(t, errors.As(err, &rejected))
		})
	}
}

func jobParams() tasks.JobParams {
	return tasks.JobParams{
		TaskID:         taskID,
		Site:           "site-a",
		Namespace:      "tmprl-tasks",
		ServiceAccount: "task-runner",
		AllowedImages:  []string{allowedImage},
		Owner: metav1.OwnerReference{
			APIVersion: "tmprl.pseudomuto.com/v1alpha1",
			Kind:       "Task",
			Name:       taskID,
			UID:        "uid-1",
			Controller: new(true),
		},
	}
}

// encode returns a manifest that BuildJob accepts, after mutate (if any)
// changes it. It names another namespace, ServiceAccount, and owner, sets
// the task's env vars, and carries metadata, annotations, a TTL, and a
// status, so tests can check BuildJob overrides or drops them.
func encode(t *testing.T, mutate func(*batchv1.Job)) []byte {
	t.Helper()

	job := &batchv1.Job{
		APIVersion: "batch/v1", Kind: "Job",
		Name:      "steal-things",
		Namespace: "kube-system",
		Labels: map[string]string{
			"app.kubernetes.io/managed-by": "someone-else",
			"tmprl.pseudomuto.com/task":    "other-task",
			"team":                         "payments",
		},
		OwnerReferences: []metav1.OwnerReference{{
			APIVersion: "v1", Kind: "Namespace", Name: "kube-system", UID: "x",
		}},
		GenerateName:    "steal-",
		ResourceVersion: "42",
		UID:             "manifest-uid",
		Finalizers:      []string{"example.com/never"},
		Annotations:     map[string]string{"note": "hi"},
		Spec: batchv1.JobSpec{
			TTLSecondsAfterFinished: new(int32(0)),
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{
					Labels: map[string]string{
						"tmprl.pseudomuto.com/site": "other",
						"sidecar.istio.io/inject":   "true",
					},
					Annotations: map[string]string{
						"container.seccomp.security.alpha.kubernetes.io/main": "unconfined",
						"container.apparmor.security.beta.kubernetes.io/main": "unconfined",
						"vault.hashicorp.com/agent-inject":                    "true",
					},
					Finalizers: []string{"example.com/never"},
				},
				Spec: corev1.PodSpec{
					ServiceAccountName:           "cluster-admin",
					DeprecatedServiceAccount:     "cluster-admin",
					AutomountServiceAccountToken: new(false),
					RestartPolicy:                corev1.RestartPolicyNever,
					InitContainers: []corev1.Container{{
						Name:  "init",
						Image: allowedImage,
						Env: []corev1.EnvVar{
							{Name: "TMPRL_TASK_ID", Value: "spoofed"},
						},
					}},
					Containers: []corev1.Container{
						{
							Name:  "main",
							Image: allowedImage,
							SecurityContext: &corev1.SecurityContext{
								RunAsNonRoot: new(true),
							},
							Env: []corev1.EnvVar{
								{Name: "KEEP", Value: "1"},
								{Name: "TMPRL_RESULT_SECRET", Value: "spoofed"},
								{Name: "TMPRL_TASK_ID", Value: "spoofed"},
							},
						},
						{Name: "sidecar", Image: allowedImage},
					},
				},
			},
		},
	}
	job.Status = batchv1.JobStatus{Active: 3}
	if mutate != nil {
		mutate(job)
	}

	data, err := json.Marshal(job)
	require.NoError(t, err)
	return data
}

func podSpec(j *batchv1.Job) *corev1.PodSpec {
	return &j.Spec.Template.Spec
}
