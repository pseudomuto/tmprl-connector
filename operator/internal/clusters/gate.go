package clusters

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/pseudomuto/tmprl-connector/operator/api/v1alpha1"
)

// Refusal says why a TemporalCluster is outside its Site's limits. Reason is
// one of the Accepted condition's False reasons, and Message is safe to show:
// it holds only names and numbers.
type Refusal struct{ Reason, Message string }

// SupportedVersion reports whether the operator can build version: exactly
// MAJOR.MINOR.PATCH (digits only), with a major of 1 and a minor of 31 or 32.
func SupportedVersion(version string) bool {
	parts := strings.Split(version, ".")
	if len(parts) != 3 {
		return false
	}
	nums := make([]int, 3)
	for i, p := range parts {
		if p == "" {
			return false
		}
		for _, r := range p {
			if r < '0' || r > '9' {
				return false
			}
		}
		n, err := strconv.Atoi(p)
		if err != nil {
			return false
		}
		nums[i] = n
	}
	return nums[0] == 1 && (nums[1] == 31 || nums[1] == 32)
}

// Check returns nil when tc may be built: site has spec.clusters, lists tc's
// namespace and owns it among sites, tc's version is supported, every image
// is in spec.clusters.allowedImages, and each replica count is within
// spec.clusters.maxReplicas. Otherwise it returns the first check that
// failed, in that order. A missing Site is the reconciler's to report, since
// it has no Site to pass.
func Check(tc *v1alpha1.TemporalCluster, site *v1alpha1.Site, sites []v1alpha1.Site) *Refusal {
	cl := site.Spec.Clusters
	if cl == nil {
		return &Refusal{
			Reason:  v1alpha1.ReasonClustersDisabled,
			Message: fmt.Sprintf("Site %q doesn't have spec.clusters set", site.Name),
		}
	}

	ns := tc.Namespace
	if !slices.Contains(cl.Namespaces, ns) {
		return &Refusal{
			Reason:  v1alpha1.ReasonNamespaceNotOwned,
			Message: fmt.Sprintf("Site %q doesn't list namespace %q", site.Name, ns),
		}
	}
	if owner, ok := Owner(sites, ns); !ok || owner != site.Name {
		return &Refusal{
			Reason:  v1alpha1.ReasonNamespaceNotOwned,
			Message: fmt.Sprintf("namespace %q belongs to Site %q", ns, owner),
		}
	}

	if !SupportedVersion(tc.Spec.Version) {
		return &Refusal{
			Reason:  v1alpha1.ReasonUnsupportedVersion,
			Message: fmt.Sprintf("version %q isn't supported (1.31.x or 1.32.x)", tc.Spec.Version),
		}
	}

	for _, img := range []string{tc.Spec.Images.Server, tc.Spec.Images.AdminTools, tc.Spec.Images.UI} {
		if !slices.Contains(cl.AllowedImages, img) {
			return &Refusal{
				Reason:  v1alpha1.ReasonImageNotAllowed,
				Message: fmt.Sprintf("image %q isn't in the Site's spec.clusters.allowedImages", img),
			}
		}
	}

	want, limit := tc.Spec.Replicas, cl.MaxReplicas
	for _, r := range []struct {
		service     string
		want, limit int32
	}{
		{"frontend", want.Frontend, limit.Frontend},
		{"history", want.History, limit.History},
		{"matching", want.Matching, limit.Matching},
		{"worker", want.Worker, limit.Worker},
	} {
		if r.want > r.limit {
			return &Refusal{
				Reason: v1alpha1.ReasonReplicasOverLimit,
				Message: fmt.Sprintf("%s wants %d replicas, over the Site's limit of %d",
					r.service, r.want, r.limit),
			}
		}
	}

	return nil
}
