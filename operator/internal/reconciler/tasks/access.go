package tasks

import (
	"context"
	"fmt"

	authorizationv1 "k8s.io/api/authorization/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/pseudomuto/tmprl-connector/operator/api/v1alpha1"
)

type (
	// accessReviewer checks whether a ServiceAccount holds a permission. It's
	// an interface so tests can deny: envtest's API server allows
	// everything.
	accessReviewer interface {
		// Allowed reports whether serviceAccount, in namespace, may do p in
		// namespace.
		Allowed(ctx context.Context, namespace, serviceAccount string, p v1alpha1.TaskPermission) (bool, error)
	}

	// SubjectAccessReviewer checks permissions with SubjectAccessReviews,
	// which ask the API server's authorizer, so the answer accounts for every
	// Role and ClusterRole bound to the ServiceAccount or its groups.
	SubjectAccessReviewer struct {
		// Client creates the SubjectAccessReviews. Its identity needs create
		// on subjectaccessreviews, cluster-wide.
		Client client.Client
	}
)

// +kubebuilder:rbac:groups=authorization.k8s.io,resources=subjectaccessreviews,verbs=create

// Allowed asks the API server whether serviceAccount may do p in namespace.
// The review names the ServiceAccount's user and the groups the API server
// gives every ServiceAccount token, so bindings to those groups count, just
// as they would for the task's pods.
func (s *SubjectAccessReviewer) Allowed(ctx context.Context, namespace, serviceAccount string,
	p v1alpha1.TaskPermission) (bool, error) {
	review := &authorizationv1.SubjectAccessReview{
		Spec: authorizationv1.SubjectAccessReviewSpec{
			User: "system:serviceaccount:" + namespace + ":" + serviceAccount,
			Groups: []string{
				"system:serviceaccounts",
				"system:serviceaccounts:" + namespace,
				"system:authenticated",
			},
			ResourceAttributes: &authorizationv1.ResourceAttributes{
				Namespace: namespace,
				Verb:      p.Verb,
				Group:     p.Group,
				Resource:  p.Resource,
				Name:      p.Name,
			},
		},
	}
	if err := s.Client.Create(ctx, review); err != nil {
		return false, fmt.Errorf("reviewing whether %s/%s may %s %s: %w",
			namespace, serviceAccount, p.Verb, describePermission(p), err)
	}

	return review.Status.Allowed, nil
}
