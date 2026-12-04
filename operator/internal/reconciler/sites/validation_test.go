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
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/pseudomuto/tmprl-connector/operator/api/v1alpha1"
)

func TestSiteValidation(t *testing.T) {
	t.Parallel()

	interval := func(d time.Duration) *metav1.Duration { return &metav1.Duration{Duration: d} }

	tasks := func(images ...string) *v1alpha1.SiteTasks {
		return &v1alpha1.SiteTasks{ServiceAccountName: "tasks", AllowedImages: images}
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

// manyImages returns n distinct digest-pinned images.
func manyImages(n int) []string {
	images := make([]string, n)
	for i := range images {
		images[i] = fmt.Sprintf("busybox@sha256:%064x", i)
	}
	return images
}
