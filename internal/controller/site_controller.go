// Package controller contains the reconcilers for the operator's custom
// resources.
package controller

import (
	"context"
	"fmt"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/pseudomuto/tmprl-connector/api/v1alpha1"
)

// SiteReconciler reconciles Site objects.
type SiteReconciler struct {
	client.Client

	// Scheme is the manager's runtime scheme, which knows the core Kubernetes
	// and tmprl API types.
	Scheme *runtime.Scheme
}

// +kubebuilder:rbac:groups=tmprl.pseudomuto.com,resources=sites,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=tmprl.pseudomuto.com,resources=sites/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=tmprl.pseudomuto.com,resources=sites/finalizers,verbs=update

// Reconcile moves a Site toward its desired state. For now it only marks the
// Site as Ready; the real reconciliation logic hasn't been written yet.
func (r *SiteReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	logger := log.FromContext(ctx)

	var site v1alpha1.Site
	if err := r.Get(ctx, req.NamespacedName, &site); err != nil {
		// Deleted between enqueue and fetch; nothing to do.
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	logger.Info("reconciling site", "generation", site.Generation)

	meta.SetStatusCondition(&site.Status.Conditions, metav1.Condition{
		Type:               v1alpha1.ConditionReady,
		Status:             metav1.ConditionTrue,
		Reason:             "Reconciled",
		Message:            "Site reconciled successfully",
		ObservedGeneration: site.Generation,
	})
	site.Status.ObservedGeneration = site.Generation

	if err := r.Status().Update(ctx, &site); err != nil {
		return ctrl.Result{}, fmt.Errorf("updating status for site %s: %w", req.Name, err)
	}

	return ctrl.Result{}, nil
}

// SetupWithManager registers the reconciler with the manager.
func (r *SiteReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&v1alpha1.Site{}).
		Named("site").
		Complete(r)
}
