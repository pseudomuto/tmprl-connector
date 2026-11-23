package controller_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/watch"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/pseudomuto/tmprl-connector/api/v1alpha1"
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
