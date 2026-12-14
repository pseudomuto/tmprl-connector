package clusters

import (
	"fmt"
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/util/validation"

	"github.com/pseudomuto/tmprl-connector/operator/api/v1alpha1"
)

// Owner returns the name of the Site that owns namespace: of the Sites whose
// spec.clusters lists it, the one created first, and of those created in the
// same second (creation times are second-precision), the lowest name. ok is
// false when no Site lists it. The answer doesn't depend on the order of
// sites.
func Owner(sites []v1alpha1.Site, namespace string) (name string, ok bool) {
	var owner *v1alpha1.Site
	for i := range sites {
		s := &sites[i]
		if s.Spec.Clusters == nil || !slices.Contains(s.Spec.Clusters.Namespaces, namespace) {
			continue
		}
		if owner == nil || older(s, owner) {
			owner = s
		}
	}

	if owner == nil {
		return "", false
	}
	return owner.Name, true
}

// ValidateNamespaces checks the operator's managed namespaces: each must be a
// DNS label, listed once, and none may be the operator's namespace (operatorNS,
// which holds the site credentials), the task namespace, the monitor
// namespace, or a system namespace (default, or any starting with kube-),
// since the operator gets write access in every managed namespace. An empty
// taskNS or monitorNS means that feature is off and reserves nothing.
// Positions in errors count from 1.
func ValidateNamespaces(managed []string, operatorNS, taskNS, monitorNS string) error {
	reserved := map[string]string{operatorNS: "the operator's namespace"}
	if taskNS != "" {
		reserved[taskNS] = "the task namespace"
	}
	if monitorNS != "" {
		reserved[monitorNS] = "the monitor namespace"
	}

	seen := make(map[string]bool, len(managed))
	for i, ns := range managed {
		switch {
		case ns == "":
			return fmt.Errorf("managed namespace %d is empty", i+1)
		case len(validation.IsDNS1123Label(ns)) > 0:
			return fmt.Errorf("managed namespace %q isn't a DNS label", ns)
		case seen[ns]:
			return fmt.Errorf("managed namespace %q is listed twice", ns)
		case reserved[ns] != "":
			return fmt.Errorf("managed namespace %q is %s", ns, reserved[ns])
		case isSystem(ns):
			return fmt.Errorf("managed namespace %q is a system namespace", ns)
		}
		seen[ns] = true
	}

	return nil
}

// older reports whether a was created before b, breaking ties by name.
func older(a, b *v1alpha1.Site) bool {
	at, bt := a.CreationTimestamp.Time, b.CreationTimestamp.Time
	if !at.Equal(bt) {
		return at.Before(bt)
	}
	return a.Name < b.Name
}

// isSystem reports whether ns is one of Kubernetes' own namespaces: default,
// or any starting with kube- (kube-system, kube-public, kube-node-lease).
func isSystem(ns string) bool {
	return ns == "default" || strings.HasPrefix(ns, "kube-")
}
