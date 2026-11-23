package controller_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/watch"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/pseudomuto/tmprl-connector/api/v1alpha1"
	"github.com/pseudomuto/tmprl-connector/internal/controller"
)

func TestSiteReconcilerMarksSiteReady(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	site := &v1alpha1.Site{
		Name: "ready-site",
		Spec: v1alpha1.SiteSpec{
			AccountID:   "test-account",
			Description: "site used by the reconciler test",
		},
	}

	// Watch before creating so the reconciler's status update can't land before
	// we're listening.
	w, err := k8sClient.Watch(ctx, &v1alpha1.SiteList{},
		client.MatchingFields{"metadata.name": site.Name},
	)
	require.NoError(t, err, "watching sites")
	defer w.Stop()

	require.NoError(t, k8sClient.Create(ctx, site), "creating site")
	t.Cleanup(func() {
		// t.Context is canceled before cleanup runs, so use a fresh one.
		require.NoError(t, k8sClient.Delete(context.Background(), site), "deleting site")
	})

	var lastConditions []metav1.Condition
	for {
		select {
		case <-ctx.Done():
			require.FailNow(t, "site never became Ready", "%v; last conditions: %+v", ctx.Err(), lastConditions)

		case ev, ok := <-w.ResultChan():
			require.True(t, ok, "watch closed before site became Ready; last conditions: %+v", lastConditions)
			if ev.Type == watch.Error {
				require.FailNow(t, "watch error", "%v", apierrors.FromObject(ev.Object))
			}

			got, ok := ev.Object.(*v1alpha1.Site)
			require.True(t, ok, "unexpected watch object type %T", ev.Object)
			lastConditions = got.Status.Conditions

			cond := meta.FindStatusCondition(got.Status.Conditions, v1alpha1.ConditionReady)
			if cond == nil || cond.Status != metav1.ConditionTrue {
				continue
			}

			require.Equal(t, got.Generation, got.Status.ObservedGeneration, "observedGeneration")
			return
		}
	}
}

func TestSiteReconcilerIgnoresDeletedSite(t *testing.T) {
	t.Parallel()

	// A Site deleted between being queued and reconciled is a normal race, not
	// an error, so the controller shouldn't requeue it.
	r := &controller.SiteReconciler{Client: k8sClient, Scheme: k8sClient.Scheme()}

	res, err := r.Reconcile(t.Context(), ctrl.Request{
		NamespacedName: types.NamespacedName{Name: "deleted-site"},
	})

	require.NoError(t, err)
	require.Equal(t, ctrl.Result{}, res)
}

func TestSiteReconcilerReturnsStatusUpdateErrors(t *testing.T) {
	t.Parallel()

	// Returning the error makes controller-runtime requeue the Site, so a
	// failed status write (e.g. a conflict) is retried rather than dropped.
	errUpdate := errors.New("conflict")
	c := interceptor.NewClient(k8sClient, interceptor.Funcs{
		Get: func(_ context.Context, _ client.WithWatch, key client.ObjectKey, obj client.Object, _ ...client.GetOption) error {
			obj.(*v1alpha1.Site).Name = key.Name
			return nil
		},
		SubResourceUpdate: func(context.Context, client.Client, string, client.Object, ...client.SubResourceUpdateOption) error {
			return errUpdate
		},
	})
	r := &controller.SiteReconciler{Client: c, Scheme: k8sClient.Scheme()}

	_, err := r.Reconcile(t.Context(), ctrl.Request{
		NamespacedName: types.NamespacedName{Name: "conflicted-site"},
	})

	require.ErrorIs(t, err, errUpdate)
	require.ErrorContains(t, err, "updating status for site conflicted-site")
}

func TestSiteRejectsEmptyAccountID(t *testing.T) {
	t.Parallel()

	site := &v1alpha1.Site{
		Name: "empty-account",
		Spec: v1alpha1.SiteSpec{AccountID: ""},
	}

	err := k8sClient.Create(t.Context(), site)
	require.Error(t, err, "creating a site with an empty accountId should fail")
	require.True(t, apierrors.IsInvalid(err), "expected an Invalid error, got: %v", err)
	require.ErrorContains(t, err, "spec.accountId")
}
