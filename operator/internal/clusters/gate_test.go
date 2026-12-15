package clusters_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/pseudomuto/tmprl-connector/operator/api/v1alpha1"
	"github.com/pseudomuto/tmprl-connector/operator/internal/clusters"
)

func TestSupportedVersion(t *testing.T) {
	t.Parallel()

	tests := []struct {
		version string
		want    bool
	}{
		{"1.31.6", true},
		{"1.32.0", true},
		{"1.32.12", true},
		{"1.30.9", false},
		{"1.33.0", false},
		{"1.32", false},
		{"v1.32.3", false},
		{"1.32.3-rc1", false},
		{"1.32.x", false},
		{"1.32.", false},
		{"", false},
	}
	for _, tt := range tests {
		t.Run("version "+tt.version, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tt.want, clusters.SupportedVersion(tt.version))
		})
	}
}

func gateSite(name string) v1alpha1.Site {
	return v1alpha1.Site{
		Name: name,
		Spec: v1alpha1.SiteSpec{Clusters: &v1alpha1.SiteClusters{
			Namespaces:    []string{"temporal"},
			AllowedImages: []string{"srv:1", "admin:1", "ui:1"},
			MaxReplicas:   v1alpha1.ClusterReplicas{Frontend: 3, History: 3, Matching: 3, Worker: 3},
		}},
	}
}

func gateCluster() *v1alpha1.TemporalCluster {
	tc := &v1alpha1.TemporalCluster{Name: "c", Namespace: "temporal"}
	tc.Spec.SiteName = "a"
	tc.Spec.Version = "1.32.0"
	tc.Spec.Images.Server = "srv:1"
	tc.Spec.Images.AdminTools = "admin:1"
	tc.Spec.Images.UI = "ui:1"
	tc.Spec.Replicas = v1alpha1.ClusterReplicas{Frontend: 1, History: 1, Matching: 1, Worker: 1}
	return tc
}

func TestCheck(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		mutate  func(tc *v1alpha1.TemporalCluster, site *v1alpha1.Site, sites *[]v1alpha1.Site)
		reason  string
		message string
	}{
		{
			name:   "a cluster within every limit is accepted",
			mutate: func(*v1alpha1.TemporalCluster, *v1alpha1.Site, *[]v1alpha1.Site) {},
		},
		{
			name: "a Site without spec.clusters refuses with ClustersDisabled",
			mutate: func(_ *v1alpha1.TemporalCluster, s *v1alpha1.Site, _ *[]v1alpha1.Site) {
				s.Spec.Clusters = nil
			},
			reason: v1alpha1.ReasonClustersDisabled,
		},
		{
			name: "a namespace the Site doesn't list is refused",
			mutate: func(tc *v1alpha1.TemporalCluster, _ *v1alpha1.Site, _ *[]v1alpha1.Site) {
				tc.Namespace = "other-ns"
			},
			reason:  v1alpha1.ReasonNamespaceNotOwned,
			message: `Site "a" doesn't list namespace "other-ns"`,
		},
		{
			name: "a namespace another Site owns names that Site",
			mutate: func(_ *v1alpha1.TemporalCluster, _ *v1alpha1.Site, sites *[]v1alpha1.Site) {
				other := gateSite("0-older")
				*sites = append(*sites, other)
			},
			reason:  v1alpha1.ReasonNamespaceNotOwned,
			message: `namespace "temporal" belongs to Site "0-older"`,
		},
		{
			name: "an unsupported version is refused",
			mutate: func(tc *v1alpha1.TemporalCluster, _ *v1alpha1.Site, _ *[]v1alpha1.Site) {
				tc.Spec.Version = "1.30.1"
			},
			reason:  v1alpha1.ReasonUnsupportedVersion,
			message: `version "1.30.1" isn't supported (1.31.x or 1.32.x)`,
		},
		{
			name: "a server image outside the allowlist is refused by name",
			mutate: func(tc *v1alpha1.TemporalCluster, _ *v1alpha1.Site, _ *[]v1alpha1.Site) {
				tc.Spec.Images.Server = "evil:1"
			},
			reason:  v1alpha1.ReasonImageNotAllowed,
			message: `image "evil:1" isn't in the Site's spec.clusters.allowedImages`,
		},
		{
			name: "an admin tools image outside the allowlist is refused",
			mutate: func(tc *v1alpha1.TemporalCluster, _ *v1alpha1.Site, _ *[]v1alpha1.Site) {
				tc.Spec.Images.AdminTools = "evil:2"
			},
			reason:  v1alpha1.ReasonImageNotAllowed,
			message: `image "evil:2" isn't in the Site's spec.clusters.allowedImages`,
		},
		{
			name: "a UI image outside the allowlist is refused",
			mutate: func(tc *v1alpha1.TemporalCluster, _ *v1alpha1.Site, _ *[]v1alpha1.Site) {
				tc.Spec.Images.UI = "evil:3"
			},
			reason:  v1alpha1.ReasonImageNotAllowed,
			message: `image "evil:3" isn't in the Site's spec.clusters.allowedImages`,
		},
		{
			name: "history replicas over the limit name the service and both numbers",
			mutate: func(tc *v1alpha1.TemporalCluster, _ *v1alpha1.Site, _ *[]v1alpha1.Site) {
				tc.Spec.Replicas.History = 5
			},
			reason:  v1alpha1.ReasonReplicasOverLimit,
			message: "history wants 5 replicas, over the Site's limit of 3",
		},
		{
			name: "worker replicas over the limit are refused",
			mutate: func(tc *v1alpha1.TemporalCluster, _ *v1alpha1.Site, _ *[]v1alpha1.Site) {
				tc.Spec.Replicas.Worker = 4
			},
			reason:  v1alpha1.ReasonReplicasOverLimit,
			message: "worker wants 4 replicas, over the Site's limit of 3",
		},
		{
			name: "the oldest lister owns the namespace despite a younger lister",
			mutate: func(_ *v1alpha1.TemporalCluster, s *v1alpha1.Site, sites *[]v1alpha1.Site) {
				s.CreationTimestamp = metav1.NewTime(time.Unix(1000, 0))
				younger := gateSite("0-younger")
				younger.CreationTimestamp = metav1.NewTime(time.Unix(2000, 0))
				*sites = append(*sites, younger)
			},
		},
		{
			name: "an older lister owns the namespace even when its name sorts later",
			mutate: func(_ *v1alpha1.TemporalCluster, s *v1alpha1.Site, sites *[]v1alpha1.Site) {
				s.CreationTimestamp = metav1.NewTime(time.Unix(2000, 0))
				older := gateSite("z-older")
				older.CreationTimestamp = metav1.NewTime(time.Unix(1000, 0))
				*sites = append(*sites, older)
			},
			reason:  v1alpha1.ReasonNamespaceNotOwned,
			message: `namespace "temporal" belongs to Site "z-older"`,
		},
		{
			name: "an image extending an allowed digest is refused",
			mutate: func(tc *v1alpha1.TemporalCluster, s *v1alpha1.Site, _ *[]v1alpha1.Site) {
				s.Spec.Clusters.AllowedImages = []string{"srv@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "admin:1", "ui:1"}
				tc.Spec.Images.Server = "srv@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaf"
			},
			reason:  v1alpha1.ReasonImageNotAllowed,
			message: `image "srv@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaf" isn't in the Site's spec.clusters.allowedImages`,
		},
		{
			name: "an image that is a prefix of an allowed one is refused",
			mutate: func(tc *v1alpha1.TemporalCluster, _ *v1alpha1.Site, _ *[]v1alpha1.Site) {
				tc.Spec.Images.UI = "ui"
			},
			reason:  v1alpha1.ReasonImageNotAllowed,
			message: `image "ui" isn't in the Site's spec.clusters.allowedImages`,
		},
		{
			name: "a different repo with an allowed digest is refused",
			mutate: func(tc *v1alpha1.TemporalCluster, s *v1alpha1.Site, _ *[]v1alpha1.Site) {
				s.Spec.Clusters.AllowedImages = []string{"srv@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "admin:1", "ui:1"}
				tc.Spec.Images.Server = "evil@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
			},
			reason:  v1alpha1.ReasonImageNotAllowed,
			message: `image "evil@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa" isn't in the Site's spec.clusters.allowedImages`,
		},
		{
			name: "a nil allowlist refuses every image",
			mutate: func(_ *v1alpha1.TemporalCluster, s *v1alpha1.Site, _ *[]v1alpha1.Site) {
				s.Spec.Clusters.AllowedImages = nil
			},
			reason: v1alpha1.ReasonImageNotAllowed,
		},
		{
			name: "an empty allowlist refuses every image",
			mutate: func(_ *v1alpha1.TemporalCluster, s *v1alpha1.Site, _ *[]v1alpha1.Site) {
				s.Spec.Clusters.AllowedImages = []string{}
			},
			reason: v1alpha1.ReasonImageNotAllowed,
		},
		{
			name: "a zero limit refuses any replicas for that service",
			mutate: func(_ *v1alpha1.TemporalCluster, s *v1alpha1.Site, _ *[]v1alpha1.Site) {
				s.Spec.Clusters.MaxReplicas.Matching = 0
			},
			reason:  v1alpha1.ReasonReplicasOverLimit,
			message: "matching wants 1 replicas, over the Site's limit of 0",
		},
		{
			name: "frontend replicas over the limit are refused",
			mutate: func(tc *v1alpha1.TemporalCluster, _ *v1alpha1.Site, _ *[]v1alpha1.Site) {
				tc.Spec.Replicas.Frontend = 6
			},
			reason:  v1alpha1.ReasonReplicasOverLimit,
			message: "frontend wants 6 replicas, over the Site's limit of 3",
		},
		{
			name: "matching replicas over the limit are refused",
			mutate: func(tc *v1alpha1.TemporalCluster, _ *v1alpha1.Site, _ *[]v1alpha1.Site) {
				tc.Spec.Replicas.Matching = 7
			},
			reason:  v1alpha1.ReasonReplicasOverLimit,
			message: "matching wants 7 replicas, over the Site's limit of 3",
		},
		{
			name: "the first failing check wins",
			mutate: func(tc *v1alpha1.TemporalCluster, _ *v1alpha1.Site, _ *[]v1alpha1.Site) {
				tc.Spec.Version = "1.30.1"
				tc.Spec.Images.Server = "evil:1"
				tc.Spec.Replicas.Frontend = 9
			},
			reason: v1alpha1.ReasonUnsupportedVersion,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			tc, site := gateCluster(), gateSite("a")
			sites := []v1alpha1.Site{site}
			tt.mutate(tc, &site, &sites)
			// Keep the first element in step with the mutated site.
			sites[0] = site

			got := clusters.Check(tc, &site, sites)
			if tt.reason == "" {
				require.Nil(t, got)
				return
			}
			require.NotNil(t, got)
			require.Equal(t, tt.reason, got.Reason)
			if tt.message != "" {
				require.Equal(t, tt.message, got.Message)
			}
		})
	}
}
