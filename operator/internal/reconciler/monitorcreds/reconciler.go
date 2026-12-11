package monitorcreds

import (
	"context"
	"errors"
	"fmt"
	"maps"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/pseudomuto/tmprl-connector/internal/taskruntime"
	"github.com/pseudomuto/tmprl-connector/operator/api/v1alpha1"
	"github.com/pseudomuto/tmprl-connector/operator/internal/reconciler/sitecreds"
)

const (
	// sourceIndex indexes Sites by spec.temporal.credentialsSecretName, so a
	// change to a source Secret finds every Site that copies it.
	sourceIndex = "spec.temporal.credentialsSecretName"

	// labelManagedBy and SiteLabel mark a copy, for people looking at the
	// monitor namespace; ownership is decided by the controller reference.
	labelManagedBy = "app.kubernetes.io/managed-by"
	managedBy      = "tmprl-connector"

	// The reasons of the Warning Events recorded on a Site whose copy can't
	// be made, so the cause shows in `kubectl describe site`. Notes name
	// Secrets, never their data.
	reasonMissing   = "TemporalCredentialsMissing"
	reasonEmpty     = "TemporalCredentialsEmpty"
	reasonIdentity  = "TemporalCredentialsAreIdentity"
	reasonNameTaken = "TemporalCredentialsCopyNameTaken"

	// eventAction is the events.k8s.io action of every Event recorded here.
	eventAction = "CopyTemporalCredentials"
)

// Reconciler keeps each opted-in Site's Temporal credentials copy in the
// monitor namespace. See the package doc.
type Reconciler struct {
	client.Client
	Scheme *runtime.Scheme

	// APIReader reads the monitor namespace's Secrets live, bypassing the
	// cache, which holds only the labeled copies: it finds a Secret with a
	// copy's name that the cache can't see (a foreign one, or a copy that
	// lost its labels). Nil means Client.
	APIReader client.Reader

	// Namespace is the operator's namespace, where the source Secrets live.
	Namespace string

	// MonitorNamespace is where the copies go. It must differ from
	// Namespace.
	MonitorNamespace string

	// Recorder records Warning Events on a Site whose copy can't be made.
	// SetupWithManager sets the manager's when it's nil.
	Recorder events.EventRecorder
}

// +kubebuilder:rbac:groups=events.k8s.io,resources=events,verbs=create;patch

// SiteLabel names the Site a credentials copy belongs to, so the monitor
// can map a copy back to its Site.
const SiteLabel = "tmprl.pseudomuto.com/site"

// SecretName is the name of site's credentials copy in the monitor
// namespace.
func SecretName(site string) string {
	return "site-" + site + "-temporal"
}

// CacheSelector selects the copies among the monitor namespace's Secrets,
// for a cache that holds only those. Ownership is still decided by each
// copy's controller reference, never by its labels.
func CacheSelector() labels.Selector {
	return labels.SelectorFromSet(labels.Set{labelManagedBy: managedBy})
}

// Reconcile creates, updates, or deletes the copy for the Site named in req.
func (r *Reconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	logger := log.FromContext(ctx).WithValues("site", req.Name)

	var site v1alpha1.Site
	if err := r.Get(ctx, types.NamespacedName{Name: req.Name}, &site); err != nil {
		if apierrors.IsNotFound(err) {
			return ctrl.Result{}, r.deleteCopy(ctx, req.Name, func(s *corev1.Secret) bool {
				ref := metav1.GetControllerOf(s)
				return ref != nil && ref.Kind == "Site" && ref.APIVersion == v1alpha1.GroupVersion.String() &&
					ref.Name == req.Name
			})
		}
		return ctrl.Result{}, fmt.Errorf("reading site %s: %w", req.Name, err)
	}

	controlled := func(s *corev1.Secret) bool { return metav1.IsControlledBy(s, &site) }
	source := sourceName(&site)
	if source == "" {
		return ctrl.Result{}, r.deleteCopy(ctx, site.Name, controlled)
	}

	var secret corev1.Secret
	if err := r.Get(ctx, types.NamespacedName{Namespace: r.Namespace, Name: source}, &secret); err != nil {
		if !apierrors.IsNotFound(err) {
			return ctrl.Result{}, fmt.Errorf("reading Temporal credentials %s/%s: %w", r.Namespace, source, err)
		}
		logger.Info("not copying Temporal credentials: the Secret doesn't exist", "secret", source)
		r.warn(&site, reasonMissing, "Temporal credentials Secret %s/%s doesn't exist", r.Namespace, source)
		return ctrl.Result{}, r.deleteCopy(ctx, site.Name, controlled)
	}

	identity, err := sitecreds.IsIdentity(ctx, r.Client, r.Namespace, &secret)
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("checking Temporal credentials %s/%s: %w", r.Namespace, source, err)
	}
	if identity {
		logger.Info("not copying Temporal credentials: the Secret is a site's identity Secret", "secret", source)
		r.warn(&site, reasonIdentity, "Temporal credentials Secret %s/%s is a site's identity Secret and is never copied",
			r.Namespace, source)
		return ctrl.Result{}, r.deleteCopy(ctx, site.Name, controlled)
	}

	data := credentials(&secret)
	if len(data) == 0 {
		logger.Info("not copying Temporal credentials: the Secret has none of the recognized keys", "secret", source)
		r.warn(&site, reasonEmpty, "Temporal credentials Secret %s/%s holds no recognized keys", r.Namespace, source)
		return ctrl.Result{}, r.deleteCopy(ctx, site.Name, controlled)
	}

	return ctrl.Result{}, r.ensureCopy(ctx, &site, data)
}

// SetupWithManager registers the reconciler with mgr. It refuses an empty
// namespace or a monitor namespace equal to the operator's.
func (r *Reconciler) SetupWithManager(mgr ctrl.Manager) error {
	switch {
	case r.Namespace == "":
		return errors.New("monitorcreds: no operator namespace")
	case r.MonitorNamespace == "":
		return errors.New("monitorcreds: no monitor namespace")
	case r.MonitorNamespace == r.Namespace:
		return errors.New("monitorcreds: the monitor namespace must differ from the operator's, which holds the site credentials")
	}

	if r.Recorder == nil {
		r.Recorder = mgr.GetEventRecorder("site-monitoring")
	}

	err := mgr.GetFieldIndexer().IndexField(context.Background(), &v1alpha1.Site{}, sourceIndex,
		func(o client.Object) []string {
			if name := sourceName(o.(*v1alpha1.Site)); name != "" {
				return []string{name}
			}
			return nil
		})
	if err != nil {
		return fmt.Errorf("indexing sites by Temporal credentials Secret: %w", err)
	}

	return ctrl.NewControllerManagedBy(mgr).
		For(&v1alpha1.Site{}).
		Owns(&corev1.Secret{}).
		Watches(&corev1.Secret{}, handler.EnqueueRequestsFromMapFunc(r.sitesForSource)).
		Watches(&v1alpha1.Site{}, handler.EnqueueRequestsFromMapFunc(r.sitesForIdentity)).
		Named("site-monitoring").
		Complete(r)
}

// ensureCopy creates site's copy holding data, or updates it to data and
// the labels. A Secret with the copy's name that site doesn't control is
// left alone and reported.
func (r *Reconciler) ensureCopy(ctx context.Context, site *v1alpha1.Site, data map[string][]byte) error {
	key := types.NamespacedName{Namespace: r.MonitorNamespace, Name: SecretName(site.Name)}
	copyLabels := map[string]string{labelManagedBy: managedBy, SiteLabel: site.Name}

	var existing corev1.Secret
	err := r.Get(ctx, key, &existing)
	switch {
	case apierrors.IsNotFound(err):
		secret := &corev1.Secret{
			Namespace: key.Namespace,
			Name:      key.Name,
			Labels:    copyLabels,
			Type:      corev1.SecretTypeOpaque,
			Data:      data,
		}
		if err := controllerutil.SetControllerReference(site, secret, r.Scheme); err != nil {
			return fmt.Errorf("owning Temporal credentials copy %s: %w", key, err)
		}
		err := r.Create(ctx, secret)
		if err == nil {
			return nil
		}
		if !apierrors.IsAlreadyExists(err) {
			return fmt.Errorf("creating Temporal credentials copy %s: %w", key, err)
		}
		// The cache couldn't see it: read it live and treat it as below.
		if err := r.reader().Get(ctx, key, &existing); err != nil {
			return fmt.Errorf("reading Temporal credentials copy %s: %w", key, err)
		}
	case err != nil:
		return fmt.Errorf("reading Temporal credentials copy %s: %w", key, err)
	}

	if !metav1.IsControlledBy(&existing, site) {
		r.warn(site, reasonNameTaken, "Secret %s exists and isn't this site's copy, so it's left alone", key)
		return fmt.Errorf("secret %s exists and isn't controlled by site %s, so it's left alone", key, site.Name)
	}
	if maps.EqualFunc(existing.Data, data, bytesEqual) && maps.Equal(existing.Labels, copyLabels) {
		return nil
	}

	existing.Data = data
	existing.Labels = copyLabels
	if err := r.Update(ctx, &existing); err != nil {
		return fmt.Errorf("updating Temporal credentials copy %s: %w", key, err)
	}
	return nil
}

// deleteCopy deletes site's copy when owned reports it's the Site's. No copy
// is success. It reads live, so a copy that lost its labels (and so isn't
// cached) still goes. The delete is conditional on the UID read, so it can't
// remove a Secret that replaced the copy in between.
func (r *Reconciler) deleteCopy(ctx context.Context, site string, owned func(*corev1.Secret) bool) error {
	key := types.NamespacedName{Namespace: r.MonitorNamespace, Name: SecretName(site)}

	var secret corev1.Secret
	if err := r.reader().Get(ctx, key, &secret); err != nil {
		if apierrors.IsNotFound(err) {
			return nil
		}
		return fmt.Errorf("reading Temporal credentials copy %s: %w", key, err)
	}
	if !owned(&secret) {
		return nil
	}

	err := r.Delete(ctx, &secret, client.Preconditions{UID: &secret.UID})
	if err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("deleting Temporal credentials copy %s: %w", key, err)
	}
	return nil
}

// reader returns APIReader, or Client when it's nil.
func (r *Reconciler) reader() client.Reader {
	if r.APIReader != nil {
		return r.APIReader
	}
	return r.Client
}

// warn records a Warning Event on site.
func (r *Reconciler) warn(site *v1alpha1.Site, reason, note string, args ...any) {
	if r.Recorder != nil {
		r.Recorder.Eventf(site, nil, corev1.EventTypeWarning, reason, eventAction, note, args...)
	}
}

// sitesForSource maps a Secret in the operator's namespace to the Sites
// that copy it.
func (r *Reconciler) sitesForSource(ctx context.Context, o client.Object) []reconcile.Request {
	if o.GetNamespace() != r.Namespace {
		return nil
	}

	var sites v1alpha1.SiteList
	if err := r.List(ctx, &sites, client.MatchingFields{sourceIndex: o.GetName()}); err != nil {
		log.FromContext(ctx).Error(err, "listing sites for a Temporal credentials Secret", "secret", o.GetName())
		return nil
	}

	reqs := make([]reconcile.Request, 0, len(sites.Items))
	for _, s := range sites.Items {
		reqs = append(reqs, reconcile.Request{Name: s.Name})
	}
	return reqs
}

// sitesForIdentity maps a Site to the Sites whose Temporal credentials
// source is its credentials Secret, so a source that becomes a site's
// identity Secret loses its copy as soon as that Site names it.
func (r *Reconciler) sitesForIdentity(ctx context.Context, o client.Object) []reconcile.Request {
	name := o.(*v1alpha1.Site).Spec.CredentialsSecretName
	if name == "" {
		return nil
	}

	var sites v1alpha1.SiteList
	if err := r.List(ctx, &sites, client.MatchingFields{sourceIndex: name}); err != nil {
		log.FromContext(ctx).Error(err, "listing sites for a site's credentials Secret", "secret", name)
		return nil
	}

	reqs := make([]reconcile.Request, 0, len(sites.Items))
	for _, s := range sites.Items {
		reqs = append(reqs, reconcile.Request{Name: s.Name})
	}
	return reqs
}

// sourceName is the Temporal credentials Secret site wants copied, or empty
// when it wants no copy.
func sourceName(site *v1alpha1.Site) string {
	if site.Spec.Monitoring == nil || !site.Spec.Monitoring.Enabled || site.Spec.Temporal == nil {
		return ""
	}
	return site.Spec.Temporal.CredentialsSecretName
}

// credentials returns the recognized keys of source and their values, and
// nothing else.
func credentials(source *corev1.Secret) map[string][]byte {
	data := map[string][]byte{}
	for _, k := range taskruntime.CredentialFiles() {
		if v, ok := source.Data[k]; ok {
			data[k] = v
		}
	}
	return data
}

func bytesEqual(a, b []byte) bool { return string(a) == string(b) }
