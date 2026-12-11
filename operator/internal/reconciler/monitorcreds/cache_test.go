package monitorcreds_test

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/tools/events"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/pseudomuto/tmprl-connector/operator/api/v1alpha1"
	"github.com/pseudomuto/tmprl-connector/operator/internal/reconciler/monitorcreds"
)

// TestCopyBehindALabelSelectedCache covers what the operator's cache, which
// only holds labeled Secrets in the monitor namespace, can't see: a Secret
// with the copy's name but no labels only shows up when creating the copy
// fails with AlreadyExists.
func TestCopyBehindALabelSelectedCache(t *testing.T) {
	t.Parallel()

	site := &v1alpha1.Site{
		Name: "cached",
		UID:  types.UID("site-uid"),
		Spec: v1alpha1.SiteSpec{
			CredentialsSecretName: "cached-tls",
			Temporal:              &v1alpha1.SiteTemporal{HostPort: "t:7233", CredentialsSecretName: "cached-creds"},
			Monitoring:            &v1alpha1.SiteMonitoring{Enabled: true},
		},
	}
	source := &corev1.Secret{Namespace: namespace, Name: "cached-creds", Data: map[string][]byte{"token": []byte("t")}}
	copyKey := types.NamespacedName{Namespace: monitorNamespace, Name: monitorcreds.SecretName(site.Name)}

	tests := []struct {
		name     string
		existing *corev1.Secret
		wantErr  string
		wantData map[string][]byte
	}{
		{
			name: "an unlabeled foreign secret with the copy's name is left alone and reported",
			existing: &corev1.Secret{
				Namespace: copyKey.Namespace, Name: copyKey.Name,
				Data: map[string][]byte{"mine": []byte("keep")},
			},
			wantErr:  "isn't controlled by site cached",
			wantData: map[string][]byte{"mine": []byte("keep")},
		},
		{
			name: "the site's own copy that lost its labels is updated",
			existing: &corev1.Secret{
				Namespace: copyKey.Namespace, Name: copyKey.Name,
				OwnerReferences: []metav1.OwnerReference{{
					APIVersion: v1alpha1.GroupVersion.String(), Kind: "Site", Name: site.Name, UID: site.UID,
					Controller: new(true),
				}},
				Data: map[string][]byte{"token": []byte("old")},
			},
			wantData: map[string][]byte{"token": []byte("t")},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			scheme := runtime.NewScheme()
			require.NoError(t, clientgoscheme.AddToScheme(scheme))
			require.NoError(t, v1alpha1.AddToScheme(scheme))
			live := fake.NewClientBuilder().WithScheme(scheme).
				WithObjects(site.DeepCopy(), source.DeepCopy(), tt.existing.DeepCopy()).Build()

			// The cache only holds labeled Secrets in the monitor namespace.
			cached := interceptor.NewClient(live, interceptor.Funcs{
				Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object,
					opts ...client.GetOption) error {
					if err := c.Get(ctx, key, obj, opts...); err != nil {
						return err
					}
					if key.Namespace == monitorNamespace && obj.GetLabels()["app.kubernetes.io/managed-by"] == "" {
						return apierrors.NewNotFound(corev1.Resource("secrets"), key.Name)
					}
					return nil
				},
			})

			recorder := events.NewFakeRecorder(10)
			r := &monitorcreds.Reconciler{
				Client:           cached,
				APIReader:        live,
				Scheme:           scheme,
				Namespace:        namespace,
				MonitorNamespace: monitorNamespace,
				Recorder:         recorder,
			}

			_, err := r.Reconcile(t.Context(), ctrl.Request{Name: site.Name})
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				require.True(t, strings.Contains(<-recorder.Events, "TemporalCredentialsCopyNameTaken"))
			} else {
				require.NoError(t, err)
			}

			var got corev1.Secret
			require.NoError(t, live.Get(t.Context(), copyKey, &got))
			require.Equal(t, tt.wantData, got.Data)
			if tt.wantErr == "" {
				require.Equal(t, "tmprl-connector", got.Labels["app.kubernetes.io/managed-by"])
			}
		})
	}
}

func TestDeleteBehindALabelSelectedCache(t *testing.T) {
	t.Parallel()

	t.Run("the site's copy that lost its labels is deleted when monitoring is off", func(t *testing.T) {
		t.Parallel()

		site := &v1alpha1.Site{
			Name: "uncached",
			UID:  types.UID("site-uid"),
			Spec: v1alpha1.SiteSpec{
				CredentialsSecretName: "uncached-tls",
				Temporal:              &v1alpha1.SiteTemporal{HostPort: "t:7233", CredentialsSecretName: "uncached-creds"},
				Monitoring:            &v1alpha1.SiteMonitoring{Enabled: false},
			},
		}
		copyKey := types.NamespacedName{Namespace: monitorNamespace, Name: monitorcreds.SecretName(site.Name)}
		unlabeled := &corev1.Secret{
			Namespace: copyKey.Namespace, Name: copyKey.Name,
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: v1alpha1.GroupVersion.String(), Kind: "Site", Name: site.Name, UID: site.UID,
				Controller: new(true),
			}},
			Data: map[string][]byte{"token": []byte("t")},
		}

		scheme := runtime.NewScheme()
		require.NoError(t, clientgoscheme.AddToScheme(scheme))
		require.NoError(t, v1alpha1.AddToScheme(scheme))
		live := fake.NewClientBuilder().WithScheme(scheme).WithObjects(site, unlabeled).Build()
		cached := interceptor.NewClient(live, interceptor.Funcs{
			Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object,
				opts ...client.GetOption) error {
				if key.Namespace == monitorNamespace {
					return apierrors.NewNotFound(corev1.Resource("secrets"), key.Name)
				}
				return c.Get(ctx, key, obj, opts...)
			},
		})

		r := &monitorcreds.Reconciler{
			Client: cached, APIReader: live, Scheme: scheme,
			Namespace: namespace, MonitorNamespace: monitorNamespace, Recorder: events.NewFakeRecorder(10),
		}
		_, err := r.Reconcile(t.Context(), ctrl.Request{Name: site.Name})
		require.NoError(t, err)

		var got corev1.Secret
		require.True(t, apierrors.IsNotFound(live.Get(t.Context(), copyKey, &got)))
	})
}
