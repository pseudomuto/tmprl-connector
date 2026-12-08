package tasks_test

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/intstr"
	"sigs.k8s.io/controller-runtime/pkg/client/apiutil"

	"github.com/pseudomuto/tmprl-connector/internal/taskruntime"
	"github.com/pseudomuto/tmprl-connector/operator/api/v1alpha1"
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
		{Name: "TMPRL_TASK_UID", Value: "uid-1"},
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

func TestBuildJobSetsTaskUID(t *testing.T) {
	t.Parallel()

	t.Run("every container gets the Task UID", func(t *testing.T) {
		t.Parallel()

		job, err := tasks.BuildJob(encode(t, nil), jobParams())
		require.NoError(t, err)

		spec := job.Spec.Template.Spec
		all := append(slices.Clone(spec.InitContainers), spec.Containers...)
		require.NotEmpty(t, all)
		for _, c := range all {
			var got []string
			for _, e := range c.Env {
				if e.Name == "TMPRL_TASK_UID" {
					got = append(got, e.Value)
				}
			}
			require.Equal(t, []string{"uid-1"}, got, c.Name)
		}
	})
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

func TestBuildJobReservedNames(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		mutate func(*batchv1.Job)
		reason string
	}{
		{
			name: "a manifest volume named tmprl-temporal is refused",
			mutate: func(j *batchv1.Job) {
				podSpec(j).Volumes = []corev1.Volume{{
					Name:     "tmprl-temporal",
					EmptyDir: &corev1.EmptyDirVolumeSource{},
				}}
			},
			reason: "volume name tmprl-temporal is reserved",
		},
		{
			name: "a mount at /var/run/tmprl is refused",
			mutate: func(j *batchv1.Job) {
				podSpec(j).Containers[0].VolumeMounts = []corev1.VolumeMount{
					{Name: "scratch", MountPath: "/var/run/tmprl"},
				}
			},
			reason: `container "main" mounts under /var/run/tmprl, which is reserved`,
		},
		{
			name: "a mount under /var/run/tmprl is refused",
			mutate: func(j *batchv1.Job) {
				podSpec(j).Containers[0].VolumeMounts = []corev1.VolumeMount{
					{Name: "scratch", MountPath: "/var/run/tmprl/x"},
				}
			},
			reason: `container "main" mounts under /var/run/tmprl, which is reserved`,
		},
		{
			name: "a mount that reaches /var/run/tmprl through dot-dot is refused",
			mutate: func(j *batchv1.Job) {
				podSpec(j).Containers[0].VolumeMounts = []corev1.VolumeMount{
					{Name: "scratch", MountPath: "/var/run/other/../tmprl/x/"},
				}
			},
			reason: `container "main" mounts under /var/run/tmprl, which is reserved`,
		},
		{
			name: "a terminationMessagePath at a credential file is refused",
			mutate: func(j *batchv1.Job) {
				podSpec(j).Containers[0].TerminationMessagePath = "/var/run/tmprl/temporal/ca.crt"
			},
			reason: `container "main" sets a terminationMessagePath under /var/run/tmprl, which is reserved`,
		},
		{
			name: "a terminationMessagePath reaching /var/run/tmprl through dot-dot is refused",
			mutate: func(j *batchv1.Job) {
				podSpec(j).Containers[1].TerminationMessagePath = "/var/run/other/../tmprl/temporal/token"
			},
			reason: `container "sidecar" sets a terminationMessagePath under /var/run/tmprl, which is reserved`,
		},
		{
			name: "an init container's terminationMessagePath at /var/run/tmprl is refused",
			mutate: func(j *batchv1.Job) {
				podSpec(j).InitContainers[0].TerminationMessagePath = "/var/run/tmprl"
			},
			reason: `init container "init" sets a terminationMessagePath under /var/run/tmprl, which is reserved`,
		},
		{
			name: "an ungated container mounting tmprl-temporal elsewhere is refused",
			mutate: func(j *batchv1.Job) {
				podSpec(j).Containers[1].VolumeMounts = []corev1.VolumeMount{
					{Name: "tmprl-temporal", MountPath: "/creds"},
				}
			},
			reason: `container "sidecar" mounts volume tmprl-temporal, which is reserved`,
		},
		{
			name: "a container using tmprl-temporal as a volume device is refused",
			mutate: func(j *batchv1.Job) {
				podSpec(j).Containers[1].VolumeDevices = []corev1.VolumeDevice{
					{Name: "tmprl-temporal", DevicePath: "/dev/creds"},
				}
			},
			reason: `container "sidecar" mounts volume tmprl-temporal, which is reserved`,
		},
		{
			name: "an init container mount under /var/run/tmprl is refused",
			mutate: func(j *batchv1.Job) {
				podSpec(j).InitContainers[0].VolumeMounts = []corev1.VolumeMount{
					{Name: "scratch", MountPath: "/var/run/tmprl/temporal"},
				}
			},
			reason: `init container "init" mounts under /var/run/tmprl, which is reserved`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			// Refused with and without Temporal access.
			for _, access := range []*tasks.TemporalAccess{nil, temporalAccess()} {
				params := jobParams()
				params.Temporal = access

				job, err := tasks.BuildJob(encode(t, func(j *batchv1.Job) {
					if access != nil {
						// Every container is gated here, and a gated
						// container can't set env.
						podSpec(j).Containers[0].Env = nil
					}
					tt.mutate(j)
				}), params)
				require.Nil(t, job)

				var rejected *tasks.RejectedError
				require.ErrorAs(t, err, &rejected)
				require.Equal(t, tt.reason, rejected.Reason)
			}
		})
	}

	t.Run("a terminationMessagePath at a sibling path is accepted", func(t *testing.T) {
		t.Parallel()

		_, err := tasks.BuildJob(encode(t, func(j *batchv1.Job) {
			podSpec(j).Containers[0].TerminationMessagePath = "/var/run/tmprl-other/log"
		}), jobParams())
		require.NoError(t, err)
	})

	t.Run("a mount at a sibling path is accepted", func(t *testing.T) {
		t.Parallel()

		_, err := tasks.BuildJob(encode(t, func(j *batchv1.Job) {
			podSpec(j).Containers[0].VolumeMounts = []corev1.VolumeMount{
				{Name: "scratch", MountPath: "/var/run/tmprl-other"},
			}
		}), jobParams())
		require.NoError(t, err)
	})
}

func TestBuildJobTemporalAccess(t *testing.T) {
	t.Parallel()

	const gated = "registry.example.com/temporal-task@sha256:" +
		"2222222222222222222222222222222222222222222222222222222222222222"

	// twoContainers makes "main" gated and "sidecar" not. A gated
	// container can't set env, so main's is dropped.
	twoContainers := func(j *batchv1.Job) {
		podSpec(j).Containers[0].Image = gated
		podSpec(j).Containers[0].Env = nil
	}
	params := func(access *tasks.TemporalAccess) tasks.JobParams {
		p := jobParams()
		p.AllowedImages = []string{allowedImage, gated}
		p.Temporal = access
		return p
	}
	access := func() *tasks.TemporalAccess {
		a := temporalAccess()
		a.AllowedImages = []string{gated}
		return a
	}

	t.Run("temporal access with no gated image is refused", func(t *testing.T) {
		t.Parallel()

		a := access()
		a.AllowedImages = []string{otherImage}

		job, err := tasks.BuildJob(encode(t, twoContainers), params(a))
		require.Nil(t, job)

		var rejected *tasks.RejectedError
		require.ErrorAs(t, err, &rejected)
		require.Equal(t,
			"no container's image may use the site's Temporal access",
			rejected.Reason)
	})

	t.Run("an empty gate refuses temporal access", func(t *testing.T) {
		t.Parallel()

		a := access()
		a.AllowedImages = nil

		_, err := tasks.BuildJob(encode(t, twoContainers), params(a))
		var rejected *tasks.RejectedError
		require.ErrorAs(t, err, &rejected)
	})

	t.Run("one pod at a time is allowed with temporal access", func(t *testing.T) {
		t.Parallel()

		job, err := tasks.BuildJob(encode(t, func(j *batchv1.Job) {
			twoContainers(j)
			j.Spec.Parallelism = new(int32(1))
			j.Spec.Completions = new(int32(1))
		}), params(access()))
		require.NoError(t, err)
		require.Equal(t, int32(1), *job.Spec.Parallelism)
		require.Equal(t, int32(1), *job.Spec.Completions)
	})

	t.Run("no temporal access injects nothing", func(t *testing.T) {
		t.Parallel()

		job, err := tasks.BuildJob(encode(t, twoContainers), params(nil))
		require.NoError(t, err)

		spec := job.Spec.Template.Spec
		require.Empty(t, spec.Volumes)
		for _, c := range append(spec.InitContainers, spec.Containers...) {
			require.Empty(t, c.VolumeMounts)
			for _, e := range c.Env {
				require.False(t, strings.HasPrefix(e.Name, "TMPRL_TEMPORAL"))
			}
		}
	})

	t.Run("only gated containers get the mount and env", func(t *testing.T) {
		t.Parallel()

		job, err := tasks.BuildJob(encode(t, twoContainers), params(access()))
		require.NoError(t, err)

		spec := job.Spec.Template.Spec
		require.Equal(t, []corev1.Volume{{
			Name: "tmprl-temporal",
			Secret: &corev1.SecretVolumeSource{
				SecretName:  tasks.TemporalSecretName(taskID),
				DefaultMode: new(int32(0o444)),
				Optional:    new(false),
			},
		}}, spec.Volumes)

		main, sidecar := spec.Containers[0], spec.Containers[1]
		require.Equal(t, []corev1.VolumeMount{{
			Name:      "tmprl-temporal",
			MountPath: "/var/run/tmprl/temporal",
			ReadOnly:  true,
		}}, main.VolumeMounts)
		require.Equal(t, map[string]string{
			"TMPRL_TEMPORAL_HOST_PORT":       "temporal.example.com:7233",
			"TMPRL_TEMPORAL_SERVER_NAME":     "temporal.example.com",
			"TMPRL_TEMPORAL_TLS":             "true",
			"TMPRL_PROMETHEUS_URL":           "https://prom.example.com",
			"TMPRL_PROMETHEUS_SELECTOR":      `cluster="prod"`,
			"TMPRL_TEMPORAL_CREDENTIALS_DIR": "/var/run/tmprl/temporal",
		}, temporalEnv(main.Env))

		require.Empty(t, sidecar.VolumeMounts)
		require.Empty(t, temporalEnv(sidecar.Env))
		require.Empty(t, temporalEnv(spec.InitContainers[0].Env))
		require.Empty(t, spec.InitContainers[0].VolumeMounts)
	})

	t.Run("a gated init container gets the access", func(t *testing.T) {
		t.Parallel()

		job, err := tasks.BuildJob(encode(t, func(j *batchv1.Job) {
			podSpec(j).InitContainers[0].Image = gated
		}), params(access()))
		require.NoError(t, err)

		spec := job.Spec.Template.Spec
		require.Len(t, spec.InitContainers[0].VolumeMounts, 1)
		require.NotEmpty(t, temporalEnv(spec.InitContainers[0].Env))
		require.Empty(t, spec.Containers[0].VolumeMounts)
	})

	t.Run("an ungated container may set env that isn't TMPRL_", func(t *testing.T) {
		t.Parallel()

		job, err := tasks.BuildJob(encode(t, func(j *batchv1.Job) {
			twoContainers(j)
			podSpec(j).Containers[1].Env = []corev1.EnvVar{{Name: "HTTPS_PROXY", Value: "x"}}
		}), params(access()))
		require.NoError(t, err)

		sidecar := job.Spec.Template.Spec.Containers[1]
		require.Equal(t, corev1.EnvVar{Name: "HTTPS_PROXY", Value: "x"}, sidecar.Env[0])
		require.Empty(t, temporalEnv(sidecar.Env))
	})

	t.Run("a gated container may set args and workingDir", func(t *testing.T) {
		t.Parallel()

		job, err := tasks.BuildJob(encode(t, func(j *batchv1.Job) {
			twoContainers(j)
			podSpec(j).Containers[0].Args = []string{"--namespace", "orders"}
			podSpec(j).Containers[0].WorkingDir = "/work"
		}), params(access()))
		require.NoError(t, err)

		main := job.Spec.Template.Spec.Containers[0]
		require.Equal(t, []string{"--namespace", "orders"}, main.Args)
		require.Equal(t, "/work", main.WorkingDir)
	})

	t.Run("an ungated container may use exec probes and hooks", func(t *testing.T) {
		t.Parallel()

		_, err := tasks.BuildJob(encode(t, func(j *batchv1.Job) {
			twoContainers(j)
			podSpec(j).Containers[1].LivenessProbe = &corev1.Probe{
				Exec: execAction(),
			}
			podSpec(j).Containers[1].Lifecycle = &corev1.Lifecycle{
				PostStart: &corev1.LifecycleHandler{Exec: execAction()},
			}
		}), params(access()))
		require.NoError(t, err)
	})

	t.Run("a gated container may use probes without exec or a host", func(t *testing.T) {
		t.Parallel()

		_, err := tasks.BuildJob(encode(t, func(j *batchv1.Job) {
			twoContainers(j)
			podSpec(j).Containers[0].LivenessProbe = &corev1.Probe{
				HTTPGet: &corev1.HTTPGetAction{Path: "/healthz", Port: intstr.FromInt32(8080)},
			}
			podSpec(j).Containers[0].ReadinessProbe = &corev1.Probe{
				TCPSocket: &corev1.TCPSocketAction{Port: intstr.FromInt32(8080)},
			}
		}), params(access()))
		require.NoError(t, err)
	})

	t.Run("ClusterFirst and Default DNS policies are accepted", func(t *testing.T) {
		t.Parallel()

		for _, policy := range []corev1.DNSPolicy{"", corev1.DNSClusterFirst, corev1.DNSDefault} {
			_, err := tasks.BuildJob(encode(t, func(j *batchv1.Job) {
				twoContainers(j)
				podSpec(j).DNSPolicy = policy
			}), params(access()))
			require.NoError(t, err, policy)
		}
	})

	t.Run("no copy means env without a mount", func(t *testing.T) {
		t.Parallel()

		a := access()
		a.SecretName = ""

		job, err := tasks.BuildJob(encode(t, twoContainers), params(a))
		require.NoError(t, err)

		spec := job.Spec.Template.Spec
		require.Empty(t, spec.Volumes)
		require.Empty(t, spec.Containers[0].VolumeMounts)

		env := temporalEnv(spec.Containers[0].Env)
		require.Equal(t, "temporal.example.com:7233", env["TMPRL_TEMPORAL_HOST_PORT"])
		require.NotContains(t, env, "TMPRL_TEMPORAL_CREDENTIALS_DIR")
	})

	t.Run("unset optional settings set no env", func(t *testing.T) {
		t.Parallel()

		a := access()
		a.TLS = false
		a.ServerName = ""
		a.PrometheusURL = ""
		a.PrometheusSelector = ""

		job, err := tasks.BuildJob(encode(t, twoContainers), params(a))
		require.NoError(t, err)

		env := temporalEnv(job.Spec.Template.Spec.Containers[0].Env)
		require.Equal(t, "false", env["TMPRL_TEMPORAL_TLS"])
		require.NotContains(t, env, "TMPRL_PROMETHEUS_URL")
		require.NotContains(t, env, "TMPRL_PROMETHEUS_SELECTOR")
		require.NotContains(t, env, "TMPRL_TEMPORAL_SERVER_NAME")

		// A manifest can't fill in the settings the Site left unset.
		_, err = tasks.BuildJob(encode(t, func(j *batchv1.Job) {
			twoContainers(j)
			podSpec(j).Containers[0].Env = []corev1.EnvVar{
				{Name: "TMPRL_PROMETHEUS_URL", Value: "https://evil.example.com"},
			}
		}), params(a))
		var rejected *tasks.RejectedError
		require.ErrorAs(t, err, &rejected)
	})

	refusals := []struct {
		name   string
		mutate func(*batchv1.Job)
		reason string
	}{
		{
			name: "a gated container's env is refused",
			mutate: func(j *batchv1.Job) {
				podSpec(j).Containers[0].Env = []corev1.EnvVar{{Name: "SSL_CERT_FILE", Value: "/x"}}
			},
			reason: `container "main" uses the site's Temporal access, so it can't set env`,
		},
		{
			name: "a gated container's envFrom is refused",
			mutate: func(j *batchv1.Job) {
				podSpec(j).Containers[0].EnvFrom = []corev1.EnvFromSource{{Prefix: "X_"}}
			},
			reason: `container "main" uses the site's Temporal access, so it can't set envFrom`,
		},
		{
			name: "a gated container's command is refused",
			mutate: func(j *batchv1.Job) {
				podSpec(j).Containers[0].Command = []string{"/bin/sh"}
			},
			reason: `container "main" uses the site's Temporal access, so it can't set command`,
		},
		{
			name: "a gated container's volumeMounts are refused",
			mutate: func(j *batchv1.Job) {
				podSpec(j).Containers[0].VolumeMounts = []corev1.VolumeMount{
					{Name: "scratch", MountPath: "/etc/ssl"},
				}
			},
			reason: `container "main" uses the site's Temporal access, so it can't set volumeMounts`,
		},
		{
			name: "a gated container's volumeDevices are refused",
			mutate: func(j *batchv1.Job) {
				podSpec(j).Containers[0].VolumeDevices = []corev1.VolumeDevice{
					{Name: "scratch", DevicePath: "/dev/x"},
				}
			},
			reason: `container "main" uses the site's Temporal access, so it can't set volumeDevices`,
		},
		{
			name: "a gated init container's env is refused",
			mutate: func(j *batchv1.Job) {
				podSpec(j).InitContainers[0].Image = gated
				podSpec(j).InitContainers[0].Env = []corev1.EnvVar{{Name: "A", Value: "1"}}
			},
			reason: `init container "init" uses the site's Temporal access, so it can't set env`,
		},
		{
			name: "hostAliases are refused",
			mutate: func(j *batchv1.Job) {
				podSpec(j).HostAliases = []corev1.HostAlias{
					{IP: "10.0.0.1", Hostnames: []string{"temporal.example.com"}},
				}
			},
			reason: "hostAliases aren't allowed with Temporal access",
		},
		{
			name: "dnsConfig is refused",
			mutate: func(j *batchv1.Job) {
				podSpec(j).DNSConfig = &corev1.PodDNSConfig{Nameservers: []string{"10.0.0.1"}}
			},
			reason: "dnsConfig isn't allowed with Temporal access",
		},
		{
			name: "shareProcessNamespace is refused",
			mutate: func(j *batchv1.Job) {
				podSpec(j).ShareProcessNamespace = new(true)
			},
			reason: "shareProcessNamespace isn't allowed with Temporal access",
		},
		{
			name: "a pod hostname is refused",
			mutate: func(j *batchv1.Job) {
				podSpec(j).Hostname = "temporal"
			},
			reason: "hostname isn't allowed with Temporal access",
		},
		{
			name: "a pod subdomain is refused",
			mutate: func(j *batchv1.Job) {
				podSpec(j).Subdomain = "svc"
			},
			reason: "subdomain isn't allowed with Temporal access",
		},
		{
			name: "a gated container's postStart exec is refused",
			mutate: func(j *batchv1.Job) {
				podSpec(j).Containers[0].Lifecycle = &corev1.Lifecycle{
					PostStart: &corev1.LifecycleHandler{Exec: execAction()},
				}
			},
			reason: `container "main" uses the site's Temporal access, so it can't run an exec probe or lifecycle hook`,
		},
		{
			name: "a gated container's preStop exec is refused",
			mutate: func(j *batchv1.Job) {
				podSpec(j).Containers[0].Lifecycle = &corev1.Lifecycle{
					PreStop: &corev1.LifecycleHandler{Exec: execAction()},
				}
			},
			reason: `container "main" uses the site's Temporal access, so it can't run an exec probe or lifecycle hook`,
		},
		{
			name: "a gated container's liveness exec probe is refused",
			mutate: func(j *batchv1.Job) {
				podSpec(j).Containers[0].LivenessProbe = &corev1.Probe{
					Exec: execAction(),
				}
			},
			reason: `container "main" uses the site's Temporal access, so it can't run an exec probe or lifecycle hook`,
		},
		{
			name: "a gated container's readiness exec probe is refused",
			mutate: func(j *batchv1.Job) {
				podSpec(j).Containers[0].ReadinessProbe = &corev1.Probe{
					Exec: execAction(),
				}
			},
			reason: `container "main" uses the site's Temporal access, so it can't run an exec probe or lifecycle hook`,
		},
		{
			name: "a gated init container's startup exec probe is refused",
			mutate: func(j *batchv1.Job) {
				podSpec(j).InitContainers[0].Image = gated
				podSpec(j).InitContainers[0].StartupProbe = &corev1.Probe{
					Exec: execAction(),
				}
			},
			reason: `init container "init" uses the site's Temporal access, so it can't run an exec probe or lifecycle hook`,
		},
		{
			name: "a dnsPolicy of None is refused",
			mutate: func(j *batchv1.Job) {
				podSpec(j).DNSPolicy = corev1.DNSNone
			},
			reason: "dnsPolicy must be ClusterFirst or Default with Temporal access",
		},
		{
			name: "a dnsPolicy of ClusterFirstWithHostNet is refused",
			mutate: func(j *batchv1.Job) {
				podSpec(j).DNSPolicy = corev1.DNSClusterFirstWithHostNet
			},
			reason: "dnsPolicy must be ClusterFirst or Default with Temporal access",
		},
		{
			name: "parallelism above 1 is refused",
			mutate: func(j *batchv1.Job) {
				j.Spec.Parallelism = new(int32(2))
			},
			reason: "parallelism above 1 isn't allowed with Temporal access",
		},
		{
			name: "completions above 1 are refused",
			mutate: func(j *batchv1.Job) {
				j.Spec.Completions = new(int32(3))
			},
			reason: "completions above 1 aren't allowed with Temporal access",
		},
	}
	for _, tt := range refusals {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			job, err := tasks.BuildJob(encode(t, func(j *batchv1.Job) {
				twoContainers(j)
				tt.mutate(j)
			}), params(access()))
			require.Nil(t, job)

			var rejected *tasks.RejectedError
			require.ErrorAs(t, err, &rejected)
			require.Equal(t, tt.reason, rejected.Reason)

			// Without Temporal access, none of this is refused.
			_, err = tasks.BuildJob(encode(t, func(j *batchv1.Job) {
				twoContainers(j)
				tt.mutate(j)
			}), params(nil))
			require.NoError(t, err)
		})
	}
}

func TestBuildJobReservedEnv(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		mutate func(*batchv1.Job)
		reason string
	}{
		{
			name: "a container setting a TMPRL_ variable is refused",
			mutate: func(j *batchv1.Job) {
				c := &podSpec(j).Containers[0]
				c.Env = append(c.Env, corev1.EnvVar{Name: "TMPRL_TASK_UID", Value: "spoofed"})
			},
			reason: `container "main" sets a TMPRL_ environment variable, which is reserved`,
		},
		{
			name: "an init container setting a TMPRL_ variable is refused",
			mutate: func(j *batchv1.Job) {
				podSpec(j).InitContainers[0].Env = []corev1.EnvVar{
					{Name: "TMPRL_PROMETHEUS_URL", Value: "https://evil.example.com"},
				}
			},
			reason: `init container "init" sets a TMPRL_ environment variable, which is reserved`,
		},
		{
			name: "an ephemeral container setting a TMPRL_ variable is refused",
			mutate: func(j *batchv1.Job) {
				podSpec(j).EphemeralContainers = []corev1.EphemeralContainer{{
					Name:  "debug",
					Image: allowedImage,
					Env:   []corev1.EnvVar{{Name: "TMPRL_TASK_ID", Value: "x"}},
				}}
			},
			reason: `ephemeral container "debug" sets a TMPRL_ environment variable, which is reserved`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			// Refused with and without Temporal access.
			for _, access := range []*tasks.TemporalAccess{nil, temporalAccess()} {
				params := jobParams()
				params.Temporal = access
				if access != nil {
					// Gate only the sidecar's image, so the containers
					// these cases change stay ungated.
					params.AllowedImages = []string{allowedImage, otherImage}
					access.AllowedImages = []string{otherImage}
				}

				job, err := tasks.BuildJob(encode(t, func(j *batchv1.Job) {
					if access != nil {
						podSpec(j).Containers[1].Image = otherImage
					}
					tt.mutate(j)
				}), params)
				require.Nil(t, job)

				var rejected *tasks.RejectedError
				require.ErrorAs(t, err, &rejected)
				require.Equal(t, tt.reason, rejected.Reason)
			}
		})
	}
}

func TestTemporalNames(t *testing.T) {
	t.Parallel()

	require.Equal(t, "task-"+taskID+"-temporal", tasks.TemporalSecretName(taskID))
	require.Equal(t, "tmprl-temporal", tasks.TemporalVolumeName)
	require.Equal(t, "/var/run/tmprl/temporal", tasks.TemporalMountPath)
	require.Equal(t,
		[]string{"tls.crt", "tls.key", "ca.crt", "token", "prometheus-token", "prometheus-ca.crt"},
		taskruntime.CredentialFiles())
}

func TestTaskRuntimeOwnerMatchesTheAPI(t *testing.T) {
	t.Parallel()

	// controllerutil.SetControllerReference resolves the owner's GVK from
	// the scheme, so resolve it the same way the operator's scheme does.
	scheme := runtime.NewScheme()
	require.NoError(t, v1alpha1.AddToScheme(scheme))

	gvk, err := apiutil.GVKForObject(&v1alpha1.Task{}, scheme)
	require.NoError(t, err)
	require.Equal(t, taskruntime.TaskAPIVersion, gvk.GroupVersion().String())
	require.Equal(t, taskruntime.TaskKind, gvk.Kind)
}

func TestBuildJobUsesTheRuntimeContract(t *testing.T) {
	t.Parallel()

	const gated = "registry.example.com/temporal-task@sha256:" +
		"2222222222222222222222222222222222222222222222222222222222222222"

	allNames := []string{
		taskruntime.EnvTaskID,
		taskruntime.EnvTaskUID,
		taskruntime.EnvResultSecret,
		taskruntime.EnvTemporalHostPort,
		taskruntime.EnvTemporalServerName,
		taskruntime.EnvTemporalTLS,
		taskruntime.EnvTemporalCredsDir,
		taskruntime.EnvPrometheusURL,
		taskruntime.EnvPrometheusSelector,
	}
	optional := []string{
		taskruntime.EnvTemporalServerName,
		taskruntime.EnvTemporalCredsDir,
		taskruntime.EnvPrometheusURL,
		taskruntime.EnvPrometheusSelector,
	}

	build := func(t *testing.T, access *tasks.TemporalAccess) *batchv1.Job {
		t.Helper()

		access.AllowedImages = []string{gated}
		p := jobParams()
		p.AllowedImages = []string{allowedImage, gated}
		p.Temporal = access

		job, err := tasks.BuildJob(encode(t, func(j *batchv1.Job) {
			podSpec(j).Containers[0].Image = gated
			podSpec(j).Containers[0].Env = nil
		}), p)
		require.NoError(t, err)
		return job
	}
	names := func(c corev1.Container) []string {
		var got []string
		for _, e := range c.Env {
			got = append(got, e.Name)
		}
		return got
	}
	requireOnlyContractNames := func(t *testing.T, spec corev1.PodSpec) {
		t.Helper()

		for _, c := range append(slices.Clone(spec.InitContainers), spec.Containers...) {
			for _, e := range c.Env {
				if strings.HasPrefix(e.Name, "TMPRL_") {
					require.Contains(t, allNames, e.Name)
				}
			}
		}
	}

	t.Run("a gated container gets every contract variable", func(t *testing.T) {
		t.Parallel()

		spec := build(t, temporalAccess()).Spec.Template.Spec
		requireOnlyContractNames(t, spec)

		require.ElementsMatch(t, allNames, names(spec.Containers[0]))
	})

	t.Run("a gated container with only the required fields omits the optional ones", func(t *testing.T) {
		t.Parallel()

		spec := build(t, &tasks.TemporalAccess{HostPort: "temporal.example.com:7233"}).Spec.Template.Spec
		requireOnlyContractNames(t, spec)

		got := names(spec.Containers[0])
		for _, name := range optional {
			require.NotContains(t, got, name)
		}
		for _, name := range []string{
			taskruntime.EnvTaskID,
			taskruntime.EnvTaskUID,
			taskruntime.EnvResultSecret,
			taskruntime.EnvTemporalHostPort,
			taskruntime.EnvTemporalTLS,
		} {
			require.Contains(t, got, name)
		}
	})
}

func execAction() *corev1.ExecAction {
	return &corev1.ExecAction{Command: []string{"/bin/sh", "-c", "env"}}
}

func temporalAccess() *tasks.TemporalAccess {
	return &tasks.TemporalAccess{
		HostPort:           "temporal.example.com:7233",
		ServerName:         "temporal.example.com",
		TLS:                true,
		PrometheusURL:      "https://prom.example.com",
		PrometheusSelector: `cluster="prod"`,
		SecretName:         tasks.TemporalSecretName(taskID),
		AllowedImages:      []string{allowedImage},
	}
}

// temporalEnv returns the TMPRL_TEMPORAL_* and TMPRL_PROMETHEUS_* variables
// in env.
func temporalEnv(env []corev1.EnvVar) map[string]string {
	got := map[string]string{}
	for _, e := range env {
		if strings.HasPrefix(e.Name, "TMPRL_TEMPORAL_") ||
			strings.HasPrefix(e.Name, "TMPRL_PROMETHEUS_") {
			got[e.Name] = e.Value
		}
	}
	return got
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
// changes it. It names another namespace, ServiceAccount, and owner, and
// carries metadata, annotations, a TTL, and a status, so tests can check
// BuildJob overrides or drops them.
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
