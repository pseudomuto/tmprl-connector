package temporalclusters_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	apierrors "k8s.io/apimachinery/pkg/api/errors"

	"github.com/pseudomuto/tmprl-connector/operator/api/v1alpha1"
)

func TestTemporalClusterValidation(t *testing.T) {
	t.Parallel()

	digest := func(c string) string { return "temporalio/server@sha256:" + strings.Repeat(c, 64) }

	valid := func(name string, mutate func(*v1alpha1.TemporalCluster)) *v1alpha1.TemporalCluster {
		tc := &v1alpha1.TemporalCluster{
			Name:      name,
			Namespace: namespace,
			Spec: v1alpha1.TemporalClusterSpec{
				SiteName: "site-a",
				Version:  "1.29.1",
				Images: v1alpha1.ClusterImages{
					Server:     digest("a"),
					AdminTools: digest("b"),
					UI:         digest("c"),
				},
				Replicas:      v1alpha1.ClusterReplicas{Frontend: 1, History: 1, Matching: 1, Worker: 1},
				HistoryShards: 4,
				Database:      v1alpha1.ClusterDatabase{SecretName: "temporal-db"},
			},
		}
		if mutate != nil {
			mutate(tc)
		}
		return tc
	}

	tests := []struct {
		name      string
		cluster   *v1alpha1.TemporalCluster
		wantField string // empty when the cluster is valid
	}{
		{
			name:    "a valid cluster",
			cluster: valid("valid", nil),
		},
		{
			name:    "a 45 character name",
			cluster: valid(strings.Repeat("a", 45), nil),
		},
		{
			name:      "a 46 character name",
			cluster:   valid(strings.Repeat("a", 46), nil),
			wantField: "DNS-1035",
		},
		{
			name:      "a name starting with a digit",
			cluster:   valid("1abc", nil),
			wantField: "DNS-1035",
		},
		{
			name:      "a name with a dot",
			cluster:   valid("a.b", nil),
			wantField: "DNS-1035",
		},
		{
			name:    "a 10 character version",
			cluster: valid("long-version", func(tc *v1alpha1.TemporalCluster) { tc.Spec.Version = "1.32.12345" }),
		},
		{
			name:      "an 11 character version",
			cluster:   valid("too-long-version", func(tc *v1alpha1.TemporalCluster) { tc.Spec.Version = "1.32.123456" }),
			wantField: "spec.version",
		},
		{
			name:      "a version without a patch number",
			cluster:   valid("short-version", func(tc *v1alpha1.TemporalCluster) { tc.Spec.Version = "1.32" }),
			wantField: "spec.version",
		},
		{
			name: "an image without a digest",
			cluster: valid("no-digest", func(tc *v1alpha1.TemporalCluster) {
				tc.Spec.Images.Server = "temporalio/server:1.29.1"
			}),
			wantField: "spec.images.server",
		},
		{
			name:      "zero history shards",
			cluster:   valid("zero-shards", func(tc *v1alpha1.TemporalCluster) { tc.Spec.HistoryShards = 0 }),
			wantField: "spec.historyShards",
		},
		{
			name:      "more than 100 history replicas",
			cluster:   valid("many-history", func(tc *v1alpha1.TemporalCluster) { tc.Spec.Replicas.History = 101 }),
			wantField: "spec.replicas.history",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			err := k8sClient.Create(t.Context(), tt.cluster)
			if tt.wantField == "" {
				require.NoError(t, err)
				return
			}

			require.True(t, apierrors.IsInvalid(err), "expected an Invalid error, got: %v", err)
			require.ErrorContains(t, err, tt.wantField)
		})
	}
}

func TestTemporalClusterImmutableFields(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		mutate  func(*v1alpha1.TemporalCluster)
		wantMsg string
	}{
		{
			name:    "history shards can't change",
			mutate:  func(tc *v1alpha1.TemporalCluster) { tc.Spec.HistoryShards = 8 },
			wantMsg: "historyShards is immutable",
		},
		{
			name:    "the site can't change",
			mutate:  func(tc *v1alpha1.TemporalCluster) { tc.Spec.SiteName = "site-b" },
			wantMsg: "siteName is immutable",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			digest := func(c string) string { return "temporalio/server@sha256:" + strings.Repeat(c, 64) }
			tc := &v1alpha1.TemporalCluster{
				Name:      "immutable-" + strings.ReplaceAll(strings.Fields(tt.name)[0], "'", ""),
				Namespace: namespace,
				Spec: v1alpha1.TemporalClusterSpec{
					SiteName:      "site-a",
					Version:       "1.29.1",
					Images:        v1alpha1.ClusterImages{Server: digest("a"), AdminTools: digest("b"), UI: digest("c")},
					Replicas:      v1alpha1.ClusterReplicas{Frontend: 1, History: 1, Matching: 1, Worker: 1},
					HistoryShards: 4,
					Database:      v1alpha1.ClusterDatabase{SecretName: "temporal-db"},
				},
			}
			require.NoError(t, k8sClient.Create(t.Context(), tc))

			tt.mutate(tc)
			err := k8sClient.Update(t.Context(), tc)

			require.True(t, apierrors.IsInvalid(err), "expected an Invalid error, got: %v", err)
			require.ErrorContains(t, err, tt.wantMsg)
		})
	}
}
