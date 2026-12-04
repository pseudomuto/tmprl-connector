// Package sites contains the reconciler for the Site custom resource.
package sites

import (
	"context"
	"errors"
	"fmt"
	"time"

	"google.golang.org/grpc/status"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/pseudomuto/tmprl-connector/operator/api/v1alpha1"
	"github.com/pseudomuto/tmprl-connector/operator/internal/dataplane"
)

// credentialsSecretIndex indexes Sites by spec.credentialsSecretName, so a
// changed Secret finds the Sites that use it.
const credentialsSecretIndex = "spec.credentialsSecretName"

type (
	// DataPlane is what the reconciler needs from the data plane;
	// *dataplane.Client implements it.
	DataPlane interface {
		// Heartbeat reports that site's operator is alive, presenting creds.
		Heartbeat(ctx context.Context, site string, creds *dataplane.Credentials, operatorVersion string,
			tasks dataplane.HeartbeatTasks) (*dataplane.HeartbeatResult, error)

		// Renew returns new credentials for site, presenting creds.
		Renew(ctx context.Context, site string, creds *dataplane.Credentials) (*dataplane.Credentials, error)
	}

	// Reconciler reconciles Site objects: for each one it checks the site's
	// certificate, renews it when it's due, and sends a heartbeat to the
	// data plane every spec.heartbeatInterval.
	Reconciler struct {
		client.Client

		// Scheme is the manager's runtime scheme, which knows the core
		// Kubernetes and tmprl API types.
		Scheme *runtime.Scheme

		// DataPlane sends heartbeats and renews certificates.
		DataPlane DataPlane

		// Namespace is where the Sites' credentials Secrets live: the
		// operator's own namespace.
		Namespace string

		// TaskNamespace is where Tasks, and the Jobs they run, live. It's
		// never the operator's own namespace, which holds the site
		// credentials. Empty disables tasks for every Site.
		TaskNamespace string

		// OperatorVersion is reported with each heartbeat.
		OperatorVersion string

		// Now returns the current time. Nil means time.Now.
		Now func() time.Time
	}

	// invalidCredentialsError marks a missing or unusable credentials
	// Secret, which is the user's to fix rather than an error to retry.
	invalidCredentialsError struct{ error }
)

// +kubebuilder:rbac:groups=tmprl.pseudomuto.com,resources=sites,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=tmprl.pseudomuto.com,resources=sites/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=tmprl.pseudomuto.com,resources=sites/finalizers,verbs=update

// Reconcile moves a Site toward its desired state: it reads the site's
// credentials, checks they're for this site, renews the certificate if it's
// due, sends a heartbeat, and records the outcome in the Site's status.
//
// Data plane failures are reported in status and retried at the next
// interval, so they never return an error; Kubernetes API errors do, so
// controller-runtime retries them.
func (r *Reconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	logger := log.FromContext(ctx)

	var site v1alpha1.Site
	if err := r.Get(ctx, req.NamespacedName, &site); err != nil {
		// Deleted between enqueue and fetch; nothing to do.
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	interval := v1alpha1.DefaultHeartbeatInterval
	if site.Spec.HeartbeatInterval != nil {
		interval = site.Spec.HeartbeatInterval.Duration
	}

	orig := site.Status.DeepCopy()
	result := ctrl.Result{RequeueAfter: interval}

	// storeErr is a failure to store renewed credentials, and taskErr a
	// failure to deliver or cancel tasks. Both are returned after the status
	// is written, so the reconcile is retried.
	var storeErr, taskErr error

	tasksEnabled := r.setTasksEnabled(&site)

	secret, creds, err := r.credentials(ctx, &site)
	switch {
	case err != nil && !isInvalidCredentials(err):
		return ctrl.Result{}, err
	case err != nil:
		setReady(&site, metav1.ConditionFalse, v1alpha1.ReasonCredentialsInvalid, err.Error())
	case creds.SiteID != site.Name:
		site.Status.AccountID = creds.AccountID
		setReady(&site, metav1.ConditionFalse, v1alpha1.ReasonSiteMismatch, fmt.Sprintf(
			"the certificate in Secret %s/%s is for site %q, not %q",
			r.Namespace, site.Spec.CredentialsSecretName, creds.SiteID, site.Name))
	default:
		site.Status.AccountID = creds.AccountID

		now := r.now()
		due := creds.RenewDue()
		switch {
		case !now.Before(due):
			renewed, err := r.DataPlane.Renew(ctx, site.Name, creds)
			switch {
			case err != nil:
				logger.Info("renewing the site's certificate failed", "error", err.Error())
				setCondition(&site, v1alpha1.ConditionCertificateRenewed, metav1.ConditionFalse,
					v1alpha1.ReasonRenewalFailed, grpcMessage("renewal failed", err))
			default:
				// Update is atomic, so if storing fails the Secret still holds
				// the old credentials, which are still valid: keep using them,
				// report it, and return the error once status is written so
				// the write is retried.
				if storeErr = r.store(ctx, secret, renewed); storeErr != nil {
					setCondition(&site, v1alpha1.ConditionCertificateRenewed, metav1.ConditionFalse,
						v1alpha1.ReasonRenewalFailed, storeErr.Error())
					break
				}
				creds, due = renewed, renewed.RenewDue()
				setCondition(&site, v1alpha1.ConditionCertificateRenewed, metav1.ConditionTrue, v1alpha1.ReasonRenewed,
					"renewed; valid until "+creds.Certificate.Leaf.NotAfter.UTC().Format(time.RFC3339))
			}
		case meta.IsStatusConditionFalse(site.Status.Conditions, v1alpha1.ConditionCertificateRenewed):
			// An earlier renewal failed, but the certificate in the Secret
			// now isn't due (e.g. an admin replaced it), so that failure no
			// longer applies.
			setCondition(&site, v1alpha1.ConditionCertificateRenewed, metav1.ConditionTrue, v1alpha1.ReasonRenewed,
				"valid until "+creds.Certificate.Leaf.NotAfter.UTC().Format(time.RFC3339))
		}

		if wait := due.Sub(now); wait > 0 && wait < interval {
			result.RequeueAfter = wait
		}

		var hbTasks dataplane.HeartbeatTasks
		if tasksEnabled {
			hbTasks = dataplane.HeartbeatTasks{Enabled: true, AllowedImages: site.Spec.Tasks.AllowedImages}
		}

		hb, err := r.DataPlane.Heartbeat(ctx, site.Name, creds, r.OperatorVersion, hbTasks)
		if err != nil {
			logger.Info("heartbeat failed", "error", err.Error())
			setCondition(&site, v1alpha1.ConditionHeartbeating, metav1.ConditionFalse,
				v1alpha1.ReasonHeartbeatFailed, grpcMessage("heartbeat failed", err))
		} else {
			setCondition(&site, v1alpha1.ConditionHeartbeating, metav1.ConditionTrue,
				v1alpha1.ReasonHeartbeating, "the data plane accepted the last heartbeat")

			if tasksEnabled {
				taskErr = r.applyTasks(ctx, &site, hb)
			}
		}

		setReadyFromConditions(&site)
	}

	site.Status.ObservedGeneration = site.Generation
	if !equality.Semantic.DeepEqual(orig, &site.Status) {
		if err := r.Status().Update(ctx, &site); err != nil {
			return ctrl.Result{}, errors.Join(storeErr, fmt.Errorf("updating status for site %s: %w", req.Name, err))
		}
	}

	if err := errors.Join(storeErr, taskErr); err != nil {
		return ctrl.Result{}, err
	}

	return result, nil
}

// SetupWithManager registers the reconciler with the manager. Besides Sites,
// it watches Secrets in r.Namespace, so a created or fixed credentials Secret
// is picked up at once rather than at the next interval.
func (r *Reconciler) SetupWithManager(mgr ctrl.Manager) error {
	if err := mgr.GetFieldIndexer().IndexField(context.Background(), &v1alpha1.Site{}, credentialsSecretIndex,
		func(obj client.Object) []string {
			return []string{obj.(*v1alpha1.Site).Spec.CredentialsSecretName}
		}); err != nil {
		return fmt.Errorf("indexing sites by credentials Secret: %w", err)
	}

	return ctrl.NewControllerManagedBy(mgr).
		For(&v1alpha1.Site{}).
		Watches(&corev1.Secret{}, handler.EnqueueRequestsFromMapFunc(r.sitesForSecret)).
		Named("site").
		Complete(r)
}

// credentials reads and parses site's credentials Secret. An error wrapped in
// invalidCredentialsError means the Secret is missing or unusable; any other
// error is the API server's.
func (r *Reconciler) credentials(ctx context.Context, site *v1alpha1.Site) (*corev1.Secret, *dataplane.Credentials, error) {
	key := types.NamespacedName{Namespace: r.Namespace, Name: site.Spec.CredentialsSecretName}

	var secret corev1.Secret
	if err := r.Get(ctx, key, &secret); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, nil, invalidCredentialsError{fmt.Errorf("secret %s not found", key)}
		}
		return nil, nil, fmt.Errorf("reading Secret %s: %w", key, err)
	}

	creds, err := dataplane.ParseCredentials(
		secret.Data[corev1.TLSCertKey], secret.Data[corev1.TLSPrivateKeyKey], secret.ResourceVersion)
	if err != nil {
		return nil, nil, invalidCredentialsError{fmt.Errorf("secret %s: %w", key, err)}
	}

	return &secret, creds, nil
}

// setTasksEnabled sets site's TasksEnabled condition and reports whether
// tasks are enabled: the operator has a task namespace and the Site has
// spec.tasks.
func (r *Reconciler) setTasksEnabled(site *v1alpha1.Site) bool {
	switch {
	case r.TaskNamespace == "":
		setCondition(site, v1alpha1.ConditionTasksEnabled, metav1.ConditionFalse, v1alpha1.ReasonNoTaskNamespace,
			"the operator has no --task-namespace")
	case site.Spec.Tasks == nil:
		setCondition(site, v1alpha1.ConditionTasksEnabled, metav1.ConditionFalse, v1alpha1.ReasonNotConfigured,
			"the Site has no spec.tasks")
	default:
		setCondition(site, v1alpha1.ConditionTasksEnabled, metav1.ConditionTrue, v1alpha1.ReasonTasksEnabled,
			"tasks run in namespace "+r.TaskNamespace)
		return true
	}

	return false
}

// applyTasks creates a Task for each delivery in hb and cancels the Tasks hb
// names. It tries every one and returns the failures joined, which are
// retried: the data plane sends a delivery or cancellation again until it
// sees the effect.
func (r *Reconciler) applyTasks(ctx context.Context, site *v1alpha1.Site, hb *dataplane.HeartbeatResult) error {
	var errs []error

	for _, d := range hb.Tasks {
		if err := r.createTask(ctx, site, d); err != nil {
			log.FromContext(ctx).Error(err, "delivering task", "task", d.ID)
			errs = append(errs, err)
		}
	}

	for _, id := range hb.Cancel {
		if err := r.cancelTask(ctx, site, id); err != nil {
			log.FromContext(ctx).Error(err, "cancelling task", "task", id)
			errs = append(errs, err)
		}
	}

	return errors.Join(errs...)
}

// createTask creates the Task for delivery d. Deliveries are at least once,
// so a Task that exists is left alone, whatever its spec.
func (r *Reconciler) createTask(ctx context.Context, site *v1alpha1.Site, d dataplane.Delivery) error {
	spec := v1alpha1.TaskSpec{
		SiteName: site.Name,
		Kind:     d.Kind,
		Manifest: string(d.Manifest),
	}
	for _, p := range d.Permissions {
		spec.Permissions = append(spec.Permissions,
			v1alpha1.TaskPermission{Verb: p.Verb, Group: p.Group, Resource: p.Resource, Name: p.Name})
	}
	if d.Retention != nil {
		spec.Retention = &metav1.Duration{Duration: *d.Retention}
	}

	task := &v1alpha1.Task{
		Namespace: r.TaskNamespace, Name: d.ID,
		Spec: spec,
	}
	if err := r.Create(ctx, task); err != nil && !apierrors.IsAlreadyExists(err) {
		return fmt.Errorf("creating Task %q in namespace %s: %w", d.ID, r.TaskNamespace, err)
	}

	return nil
}

// cancelTask sets spec.cancel on the Task named id, if site owns it. A
// missing Task is ignored: the data plane may be cancelling a task this
// operator never received.
func (r *Reconciler) cancelTask(ctx context.Context, site *v1alpha1.Site, id string) error {
	key := types.NamespacedName{Namespace: r.TaskNamespace, Name: id}

	var task v1alpha1.Task
	if err := r.Get(ctx, key, &task); err != nil {
		if apierrors.IsNotFound(err) {
			return nil
		}
		return fmt.Errorf("reading Task %s to cancel it: %w", key, err)
	}

	if task.Spec.SiteName != site.Name || task.Spec.Cancel {
		return nil
	}

	patch := client.MergeFrom(task.DeepCopy())
	task.Spec.Cancel = true
	if err := r.Patch(ctx, &task, patch); err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("cancelling Task %s: %w", key, err)
	}

	return nil
}

// now returns the current time.
func (r *Reconciler) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

// sitesForSecret returns a request for every Site that uses secret.
func (r *Reconciler) sitesForSecret(ctx context.Context, secret client.Object) []reconcile.Request {
	if secret.GetNamespace() != r.Namespace {
		return nil
	}

	var list v1alpha1.SiteList
	if err := r.List(ctx, &list, client.MatchingFields{credentialsSecretIndex: secret.GetName()}); err != nil {
		log.FromContext(ctx).Error(err, "listing sites for Secret", "secret", secret.GetName())
		return nil
	}

	reqs := make([]reconcile.Request, 0, len(list.Items))
	for _, s := range list.Items {
		reqs = append(reqs, reconcile.Request{Name: s.Name})
	}
	return reqs
}

// store writes renewed credentials into secret, and records the Secret's new
// resourceVersion on them.
func (r *Reconciler) store(ctx context.Context, secret *corev1.Secret, renewed *dataplane.Credentials) error {
	if secret.Data == nil {
		secret.Data = map[string][]byte{}
	}
	secret.Data[corev1.TLSCertKey] = renewed.CertPEM
	secret.Data[corev1.TLSPrivateKeyKey] = renewed.KeyPEM

	if err := r.Update(ctx, secret); err != nil {
		return fmt.Errorf("storing the renewed certificate in Secret %s/%s: %w", secret.Namespace, secret.Name, err)
	}

	renewed.Version = secret.ResourceVersion
	return nil
}

// Unwrap returns the underlying error.
func (e invalidCredentialsError) Unwrap() error { return e.error }

// grpcMessage describes a data plane error with its gRPC code.
func grpcMessage(what string, err error) string {
	st := status.Convert(err)
	return fmt.Sprintf("%s: %s: %s", what, st.Code(), st.Message())
}

// isInvalidCredentials reports whether err means the credentials Secret is
// missing or unusable.
func isInvalidCredentials(err error) bool {
	var invalid invalidCredentialsError
	return errors.As(err, &invalid)
}

// setCondition sets a condition on site, for its current generation.
func setCondition(site *v1alpha1.Site, condType string, s metav1.ConditionStatus, reason, msg string) {
	meta.SetStatusCondition(&site.Status.Conditions, metav1.Condition{
		Type:               condType,
		Status:             s,
		Reason:             reason,
		Message:            msg,
		ObservedGeneration: site.Generation,
	})
}

// setReady sets site's Ready condition.
func setReady(site *v1alpha1.Site, s metav1.ConditionStatus, reason, msg string) {
	setCondition(site, v1alpha1.ConditionReady, s, reason, msg)
}

// setReadyFromConditions sets Ready from the renewal and heartbeat
// conditions: False with a failed renewal's reason first, then a failed
// heartbeat's, and True otherwise.
func setReadyFromConditions(site *v1alpha1.Site) {
	for _, t := range []string{v1alpha1.ConditionCertificateRenewed, v1alpha1.ConditionHeartbeating} {
		if c := meta.FindStatusCondition(site.Status.Conditions, t); c != nil && c.Status == metav1.ConditionFalse {
			setReady(site, metav1.ConditionFalse, c.Reason, c.Message)
			return
		}
	}

	setReady(site, metav1.ConditionTrue, v1alpha1.ReasonHeartbeating, "heartbeating to the data plane")
}
