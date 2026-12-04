package tasks_test

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
	authorizationv1 "k8s.io/api/authorization/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/pseudomuto/tmprl-connector/operator/api/v1alpha1"
	"github.com/pseudomuto/tmprl-connector/operator/internal/reconciler/tasks"
)

func TestSubjectAccessReviewer(t *testing.T) {
	t.Parallel()

	perm := v1alpha1.TaskPermission{Verb: "patch", Group: "apps", Resource: "deployments", Name: "web"}

	tests := []struct {
		name    string
		allowed bool
		err     error
	}{
		{name: "an allowed permission", allowed: true},
		{name: "a denied permission", allowed: false},
		{name: "a review that fails", err: errors.New("boom")},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var got *authorizationv1.SubjectAccessReview
			c := fake.NewClientBuilder().WithInterceptorFuncs(interceptor.Funcs{
				Create: func(_ context.Context, _ client.WithWatch, obj client.Object, _ ...client.CreateOption) error {
					got = obj.(*authorizationv1.SubjectAccessReview).DeepCopy()
					obj.(*authorizationv1.SubjectAccessReview).Status.Allowed = tt.allowed
					return tt.err
				},
			}).Build()

			allowed, err := (&tasks.SubjectAccessReviewer{Client: c}).Allowed(t.Context(), "tasks-ns", "runner", perm)
			if tt.err != nil {
				require.ErrorIs(t, err, tt.err)
				require.False(t, allowed)
			} else {
				require.NoError(t, err)
				require.Equal(t, tt.allowed, allowed)
			}

			require.NotNil(t, got)
			require.Equal(t, authorizationv1.SubjectAccessReviewSpec{
				User: "system:serviceaccount:tasks-ns:runner",
				Groups: []string{
					"system:serviceaccounts",
					"system:serviceaccounts:tasks-ns",
					"system:authenticated",
				},
				ResourceAttributes: &authorizationv1.ResourceAttributes{
					Namespace: "tasks-ns",
					Verb:      "patch",
					Group:     "apps",
					Resource:  "deployments",
					Name:      "web",
				},
			}, got.Spec)
		})
	}
}
