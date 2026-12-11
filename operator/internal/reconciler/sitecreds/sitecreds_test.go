package sitecreds_test

import (
	"testing"

	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/pseudomuto/tmprl-connector/operator/api/v1alpha1"
	"github.com/pseudomuto/tmprl-connector/operator/internal/reconciler/sitecreds"
)

func TestIsIdentity(t *testing.T) {
	t.Parallel()

	scheme := runtime.NewScheme()
	require.NoError(t, v1alpha1.AddToScheme(scheme))
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(
		&v1alpha1.Site{Name: "a", Spec: v1alpha1.SiteSpec{CredentialsSecretName: "a-tls"}},
		&v1alpha1.Site{Name: "b", Spec: v1alpha1.SiteSpec{CredentialsSecretName: "b-opaque-identity"}},
	).Build()

	tests := []struct {
		name   string
		secret *corev1.Secret
		want   bool
	}{
		{
			name:   "a kubernetes.io/tls Secret no Site names is an identity Secret",
			secret: &corev1.Secret{Namespace: "ns", Name: "loose-tls", Type: corev1.SecretTypeTLS},
			want:   true,
		},
		{
			name:   "a Site's own credentials Secret is an identity Secret",
			secret: &corev1.Secret{Namespace: "ns", Name: "a-tls", Type: corev1.SecretTypeTLS},
			want:   true,
		},
		{
			name:   "an Opaque Secret a Site names as its credentials is an identity Secret",
			secret: &corev1.Secret{Namespace: "ns", Name: "b-opaque-identity", Type: corev1.SecretTypeOpaque},
			want:   true,
		},
		{
			name:   "a Site's credentials name in another namespace doesn't count",
			secret: &corev1.Secret{Namespace: "elsewhere", Name: "b-opaque-identity", Type: corev1.SecretTypeOpaque},
		},
		{
			name:   "an Opaque Secret no Site names isn't an identity Secret",
			secret: &corev1.Secret{Namespace: "ns", Name: "temporal-creds", Type: corev1.SecretTypeOpaque},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got, err := sitecreds.IsIdentity(t.Context(), c, "ns", tt.secret)
			require.NoError(t, err)
			require.Equal(t, tt.want, got)
		})
	}
}
