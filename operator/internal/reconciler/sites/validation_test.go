package sites_test

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/pseudomuto/tmprl-connector/operator/api/v1alpha1"
)

func TestSiteValidation(t *testing.T) {
	t.Parallel()

	interval := func(d time.Duration) *metav1.Duration { return &metav1.Duration{Duration: d} }

	tasks := func(images ...string) *v1alpha1.SiteTasks {
		return &v1alpha1.SiteTasks{ServiceAccountName: "tasks", AllowedImages: images}
	}

	digest := func(c string) string { return "busybox@sha256:" + strings.Repeat(c, 64) }

	temporal := func(mutate func(*v1alpha1.SiteTemporal)) *v1alpha1.SiteTemporal {
		tmp := &v1alpha1.SiteTemporal{
			HostPort:      "temporal-frontend.temporal.svc:7233",
			AllowedImages: []string{digest("a")},
		}
		if mutate != nil {
			mutate(tmp)
		}
		return tmp
	}

	clusters := func(mutate func(*v1alpha1.SiteClusters)) *v1alpha1.SiteClusters {
		c := &v1alpha1.SiteClusters{
			Namespaces:    []string{"temporal-a"},
			AllowedImages: []string{digest("b")},
			MaxReplicas:   v1alpha1.ClusterReplicas{Frontend: 1, History: 1, Matching: 1, Worker: 1},
		}
		if mutate != nil {
			mutate(c)
		}
		return c
	}

	tests := []struct {
		name      string
		site      *v1alpha1.Site
		wantField string // empty when the Site is valid
	}{
		{
			name: "the minimum interval",
			site: &v1alpha1.Site{
				Name: "min-interval",
				Spec: v1alpha1.SiteSpec{CredentialsSecretName: "s", HeartbeatInterval: interval(5 * time.Second)},
			},
		},
		{
			name: "an interval under 5s",
			site: &v1alpha1.Site{
				Name: "short-interval",
				Spec: v1alpha1.SiteSpec{CredentialsSecretName: "s", HeartbeatInterval: interval(4 * time.Second)},
			},
			wantField: "spec.heartbeatInterval",
		},
		{
			name:      "no credentials Secret",
			site:      &v1alpha1.Site{Name: "no-secret"},
			wantField: "spec.credentialsSecretName",
		},
		{
			name: "a name with a dot",
			site: &v1alpha1.Site{
				Name: "edge.1",
				Spec: v1alpha1.SiteSpec{CredentialsSecretName: "s"},
			},
			wantField: "metadata.name",
		},
		{
			name: "a 64 char name",
			site: &v1alpha1.Site{
				Name: strings.Repeat("a", 64),
				Spec: v1alpha1.SiteSpec{CredentialsSecretName: "s"},
			},
			wantField: "metadata.name",
		},
		{
			name: "an allowlist entry without a digest",
			site: &v1alpha1.Site{
				Name: "no-digest",
				Spec: v1alpha1.SiteSpec{CredentialsSecretName: "s", Tasks: tasks("busybox:latest")},
			},
			wantField: "spec.tasks.allowedImages[0]",
		},
		{
			name: "an allowlist entry with a digest",
			site: &v1alpha1.Site{
				Name: "with-digest",
				Spec: v1alpha1.SiteSpec{CredentialsSecretName: "s", Tasks: tasks("busybox@sha256:" + strings.Repeat("a", 64))},
			},
		},
		{
			name: "retention under 1m",
			site: &v1alpha1.Site{
				Name: "short-retention",
				Spec: v1alpha1.SiteSpec{
					CredentialsSecretName: "s",
					Tasks: &v1alpha1.SiteTasks{
						ServiceAccountName: "tasks",
						Retention:          interval(30 * time.Second),
					},
				},
			},
			wantField: "spec.tasks.retention",
		},
		{
			name: "no task service account",
			site: &v1alpha1.Site{
				Name: "no-task-sa",
				Spec: v1alpha1.SiteSpec{CredentialsSecretName: "s", Tasks: &v1alpha1.SiteTasks{}},
			},
			wantField: "spec.tasks.serviceAccountName",
		},
		{
			name: "an uppercase task service account name",
			site: &v1alpha1.Site{
				Name: "upper-task-sa",
				Spec: v1alpha1.SiteSpec{
					CredentialsSecretName: "s",
					Tasks:                 &v1alpha1.SiteTasks{ServiceAccountName: "Tasks"},
				},
			},
			wantField: "spec.tasks.serviceAccountName",
		},
		{
			name: "an allowlist digest that is too short",
			site: &v1alpha1.Site{
				Name: "short-digest",
				Spec: v1alpha1.SiteSpec{CredentialsSecretName: "s", Tasks: tasks("busybox@sha256:" + strings.Repeat("a", 63))},
			},
			wantField: "spec.tasks.allowedImages[0]",
		},
		{
			name: "an allowlist digest in uppercase",
			site: &v1alpha1.Site{
				Name: "upper-digest",
				Spec: v1alpha1.SiteSpec{CredentialsSecretName: "s", Tasks: tasks("busybox@sha256:" + strings.Repeat("A", 64))},
			},
			wantField: "spec.tasks.allowedImages[0]",
		},
		{
			name: "more than 100 allowlist entries",
			site: &v1alpha1.Site{
				Name: "too-many-images",
				Spec: v1alpha1.SiteSpec{
					CredentialsSecretName: "s",
					Tasks:                 tasks(manyImages(101)...),
				},
			},
			wantField: "Too many",
		},
		{
			name: "a valid spec.temporal is accepted",
			site: &v1alpha1.Site{
				Name: "temporal-valid",
				Spec: v1alpha1.SiteSpec{
					CredentialsSecretName: "s",
					Tasks:                 tasks(digest("a")),
					Temporal: temporal(func(tmp *v1alpha1.SiteTemporal) {
						tmp.ServerName = "temporal-frontend"
						tmp.TLS = true
						tmp.CredentialsSecretName = "temporal-creds"
						tmp.Prometheus = &v1alpha1.SitePrometheus{
							URL:      "https://prometheus.monitoring.svc:9090",
							Selector: `cluster="prod",job=~"temporal.*"`,
						}
					}),
				},
			},
		},
		{
			name: "a temporal image outside the tasks allowlist is rejected",
			site: &v1alpha1.Site{
				Name: "temporal-outside",
				Spec: v1alpha1.SiteSpec{
					CredentialsSecretName: "s",
					Tasks:                 tasks(digest("a")),
					Temporal: temporal(func(tmp *v1alpha1.SiteTemporal) {
						tmp.AllowedImages = []string{digest("b")}
					}),
				},
			},
			wantField: "spec.temporal.allowedImages must all be in spec.tasks.allowedImages",
		},
		{
			name: "temporal with allowed images but no tasks is rejected",
			site: &v1alpha1.Site{
				Name: "temporal-no-tasks",
				Spec: v1alpha1.SiteSpec{CredentialsSecretName: "s", Temporal: temporal(nil)},
			},
			wantField: "spec.temporal.allowedImages must all be in spec.tasks.allowedImages",
		},
		{
			name: "temporal without allowed images and without tasks is valid",
			site: &v1alpha1.Site{
				Name: "temporal-no-images",
				Spec: v1alpha1.SiteSpec{
					CredentialsSecretName: "s",
					Temporal:              temporal(func(tmp *v1alpha1.SiteTemporal) { tmp.AllowedImages = nil }),
				},
			},
		},
		{
			name: "monitoring without temporal is rejected",
			site: &v1alpha1.Site{
				Name: "monitoring-no-temporal",
				Spec: v1alpha1.SiteSpec{CredentialsSecretName: "s", Monitoring: &v1alpha1.SiteMonitoring{Enabled: true}},
			},
			wantField: "spec.monitoring needs spec.temporal",
		},
		{
			name: "monitoring turned off without temporal is valid",
			site: &v1alpha1.Site{
				Name: "monitoring-off",
				Spec: v1alpha1.SiteSpec{CredentialsSecretName: "s", Monitoring: &v1alpha1.SiteMonitoring{}},
			},
		},
		{
			name: "monitoring with temporal is valid",
			site: &v1alpha1.Site{
				Name: "monitoring-on",
				Spec: v1alpha1.SiteSpec{
					CredentialsSecretName: "s",
					Monitoring:            &v1alpha1.SiteMonitoring{Enabled: true},
					Tasks:                 tasks(digest("a")),
					Temporal:              temporal(nil),
				},
			},
		},
		{
			name: "a selector that isn't label matchers is rejected",
			site: &v1alpha1.Site{
				Name: "temporal-bad-selector",
				Spec: v1alpha1.SiteSpec{
					CredentialsSecretName: "s",
					Tasks:                 tasks(digest("a")),
					Temporal: temporal(func(tmp *v1alpha1.SiteTemporal) {
						tmp.Prometheus = &v1alpha1.SitePrometheus{
							URL: "https://prometheus.monitoring.svc:9090", Selector: `up} or vector(1)`,
						}
					}),
				},
			},
			wantField: "spec.temporal.prometheus.selector",
		},
		{
			name: "the site's own credentials Secret as the Temporal one is rejected",
			site: &v1alpha1.Site{
				Name: "temporal-own-creds",
				Spec: v1alpha1.SiteSpec{
					CredentialsSecretName: "s",
					Tasks:                 tasks(digest("a")),
					Temporal: temporal(func(tmp *v1alpha1.SiteTemporal) {
						tmp.CredentialsSecretName = "s"
					}),
				},
			},
			wantField: "spec.temporal.credentialsSecretName can't be the site's own credentials Secret",
		},
		{
			name: "a Prometheus URL with credentials is rejected",
			site: &v1alpha1.Site{
				Name: "temporal-prom-userinfo",
				Spec: v1alpha1.SiteSpec{
					CredentialsSecretName: "s",
					Tasks:                 tasks(digest("a")),
					Temporal: temporal(func(tmp *v1alpha1.SiteTemporal) {
						tmp.Prometheus = &v1alpha1.SitePrometheus{
							URL: "https://user:pass@prometheus.monitoring.svc:9090",
						}
					}),
				},
			},
			wantField: "prometheus.url can't carry credentials",
		},
		{
			name: "a Prometheus URL with an @ in its path is accepted",
			site: &v1alpha1.Site{
				Name: "temporal-prom-at-path",
				Spec: v1alpha1.SiteSpec{
					CredentialsSecretName: "s",
					Tasks:                 tasks(digest("a")),
					Temporal: temporal(func(tmp *v1alpha1.SiteTemporal) {
						tmp.Prometheus = &v1alpha1.SitePrometheus{
							URL: "https://mimir.monitoring.svc/prometheus/@team",
						}
					}),
				},
			},
		},
		{
			name: "a Prometheus URL over 2048 characters is rejected",
			site: &v1alpha1.Site{
				Name: "temporal-prom-long",
				Spec: v1alpha1.SiteSpec{
					CredentialsSecretName: "s",
					Tasks:                 tasks(digest("a")),
					Temporal: temporal(func(tmp *v1alpha1.SiteTemporal) {
						tmp.Prometheus = &v1alpha1.SitePrometheus{
							URL: "https://prometheus.monitoring.svc/" + strings.Repeat("a", 2048),
						}
					}),
				},
			},
			wantField: "spec.temporal.prometheus.url",
		},
		{
			name: "minimal cluster limits",
			site: clusterSite("clusters-ok", clusters(nil)),
		},
		{
			name: "a cluster namespace that isn't a DNS label",
			site: clusterSite("clusters-bad-ns", clusters(func(c *v1alpha1.SiteClusters) {
				c.Namespaces = []string{"Bad_NS"}
			})),
			wantField: "spec.clusters.namespaces[0]",
		},
		{
			name: "a cluster namespace listed twice",
			site: clusterSite("clusters-dup-ns", clusters(func(c *v1alpha1.SiteClusters) {
				c.Namespaces = []string{"temporal-a", "temporal-a"}
			})),
			wantField: "spec.clusters.namespaces[1]",
		},
		{
			name: "a cluster image without a digest",
			site: clusterSite("clusters-no-digest", clusters(func(c *v1alpha1.SiteClusters) {
				c.AllowedImages = []string{"temporalio/server:1.32.3"}
			})),
			wantField: "spec.clusters.allowedImages[0]",
		},
		{
			name: "a replica cap of zero",
			site: clusterSite("clusters-zero-history", clusters(func(c *v1alpha1.SiteClusters) {
				c.MaxReplicas.History = 0
			})),
			wantField: "spec.clusters.maxReplicas.history",
		},
		{
			name: "a replica cap over 100",
			site: clusterSite("clusters-big-frontend", clusters(func(c *v1alpha1.SiteClusters) {
				c.MaxReplicas.Frontend = 101
			})),
			wantField: "spec.clusters.maxReplicas.frontend",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			err := k8sClient.Create(t.Context(), tt.site)
			if tt.wantField == "" {
				require.NoError(t, err)
				t.Cleanup(func() { _ = k8sClient.Delete(context.Background(), tt.site) })
				return
			}

			require.True(t, apierrors.IsInvalid(err), "expected an Invalid error, got: %v", err)
			require.ErrorContains(t, err, tt.wantField)
		})
	}
}

func TestSiteDefaultsTheHeartbeatInterval(t *testing.T) {
	t.Parallel()

	site := &v1alpha1.Site{
		Name: "default-interval",
		Spec: v1alpha1.SiteSpec{CredentialsSecretName: "s"},
	}
	require.NoError(t, k8sClient.Create(t.Context(), site))
	t.Cleanup(func() { _ = k8sClient.Delete(context.Background(), site) })

	var got v1alpha1.Site
	require.NoError(t, k8sClient.Get(t.Context(), client.ObjectKeyFromObject(site), &got))
	require.NotNil(t, got.Spec.HeartbeatInterval)
	require.Equal(t, v1alpha1.DefaultHeartbeatInterval, got.Spec.HeartbeatInterval.Duration)
}

// clusterSite returns a Site named name with the given cluster limits.
func clusterSite(name string, c *v1alpha1.SiteClusters) *v1alpha1.Site {
	return &v1alpha1.Site{
		Name: name,
		Spec: v1alpha1.SiteSpec{CredentialsSecretName: "s", Clusters: c},
	}
}

// manyImages returns n distinct digest-pinned images.
func manyImages(n int) []string {
	images := make([]string, n)
	for i := range images {
		images[i] = fmt.Sprintf("busybox@sha256:%064x", i)
	}
	return images
}

func TestTaskTemporalAccessIsImmutable(t *testing.T) {
	t.Parallel()

	task := &v1alpha1.Task{
		Namespace: taskNamespace, Name: "0b7e5d4c-8f6a-4a43-9c1d-2e5f7a9b3c10",
		Spec: v1alpha1.TaskSpec{
			SiteName: "edge-1", Kind: "noop", Manifest: "{}", TemporalAccess: true,
		},
	}
	require.NoError(t, k8sClient.Create(t.Context(), task))
	t.Cleanup(func() { _ = k8sClient.Delete(context.Background(), task) })

	t.Run("temporalAccess can't change on a Task", func(t *testing.T) {
		t.Parallel()

		var got v1alpha1.Task
		require.NoError(t, k8sClient.Get(t.Context(), client.ObjectKeyFromObject(task), &got))
		got.Spec.TemporalAccess = false

		err := k8sClient.Update(t.Context(), &got)
		require.True(t, apierrors.IsInvalid(err), "expected an Invalid error, got: %v", err)
		require.ErrorContains(t, err, "temporalAccess is immutable")
	})

	t.Run("temporalAccess can't be turned on after creation", func(t *testing.T) {
		t.Parallel()

		off := &v1alpha1.Task{
			Namespace: taskNamespace, Name: "6a3d2c1b-7e9f-4b58-8a0c-1d2e3f4a5b6c",
			Spec: v1alpha1.TaskSpec{SiteName: "edge-1", Kind: "noop", Manifest: "{}"},
		}
		require.NoError(t, k8sClient.Create(t.Context(), off))
		t.Cleanup(func() { _ = k8sClient.Delete(context.Background(), off) })

		var got v1alpha1.Task
		require.NoError(t, k8sClient.Get(t.Context(), client.ObjectKeyFromObject(off), &got))
		got.Spec.TemporalAccess = true

		err := k8sClient.Update(t.Context(), &got)
		require.True(t, apierrors.IsInvalid(err), "expected an Invalid error, got: %v", err)
		require.ErrorContains(t, err, "temporalAccess is immutable")
	})
}

// TestSiteValidationAsWritten sends Sites as a user's YAML would, since the
// typed client drops empty lists and objects before they reach the API
// server.
func TestSiteValidationAsWritten(t *testing.T) {
	t.Parallel()

	digest := "busybox@sha256:" + strings.Repeat("a", 64)

	tests := []struct {
		name      string
		spec      map[string]any
		wantField string // empty when the Site is valid
	}{
		{
			name: "an empty monitoring object is valid",
			spec: map[string]any{"credentialsSecretName": "s", "monitoring": map[string]any{}},
		},
		{
			name: "temporal with an empty allowed images list is rejected",
			spec: map[string]any{
				"credentialsSecretName": "s",
				"tasks":                 map[string]any{"serviceAccountName": "tasks", "allowedImages": []any{digest}},
				"temporal":              map[string]any{"hostPort": "t:7233", "allowedImages": []any{}},
			},
			wantField: "spec.temporal.allowedImages",
		},
		{
			name: "cluster limits with no namespaces are rejected",
			spec: map[string]any{
				"credentialsSecretName": "s",
				"clusters": map[string]any{
					"namespaces":    []any{},
					"allowedImages": []any{digest},
					"maxReplicas":   map[string]any{"frontend": 1, "history": 1, "matching": 1, "worker": 1},
				},
			},
			wantField: "spec.clusters.namespaces",
		},
		{
			name: "cluster limits without replica caps are rejected",
			spec: map[string]any{
				"credentialsSecretName": "s",
				"clusters":              map[string]any{"namespaces": []any{"temporal-a"}, "allowedImages": []any{digest}},
			},
			wantField: "spec.clusters.maxReplicas",
		},
	}

	for i, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			site := &unstructured.Unstructured{Object: map[string]any{
				"apiVersion": v1alpha1.GroupVersion.String(),
				"kind":       "Site",
				"metadata":   map[string]any{"name": fmt.Sprintf("as-written-%d", i)},
				"spec":       tt.spec,
			}}
			err := k8sClient.Create(t.Context(), site)
			if tt.wantField == "" {
				require.NoError(t, err)
				t.Cleanup(func() { _ = k8sClient.Delete(context.Background(), site) })
				return
			}
			require.True(t, apierrors.IsInvalid(err), "expected an Invalid error, got: %v", err)
			require.ErrorContains(t, err, tt.wantField)
		})
	}
}
