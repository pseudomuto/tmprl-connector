package temporalclusters

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/pseudomuto/tmprl-connector/operator/api/v1alpha1"
	"github.com/pseudomuto/tmprl-connector/operator/internal/clusters"
	"github.com/pseudomuto/tmprl-connector/operator/internal/clusters/build"
	"github.com/pseudomuto/tmprl-connector/operator/internal/clusters/pki"
)

const (
	// fieldOwner is the server-side apply field manager.
	fieldOwner = "tmprl-operator"

	// requeueAfter is how long a cluster that isn't Ready waits before the
	// reconciler looks at it again, for what no watch reports (a database
	// Secret fixed, say).
	requeueAfter = 30 * time.Second

	// readyRequeueAfter is how long a Ready cluster waits before the
	// reconciler looks at it again. Nothing watches Secrets, so this is what
	// makes it notice a leaf entering its renewal window, instead of waiting
	// for the manager's resync (about 10 hours).
	readyRequeueAfter = 12 * time.Hour

	// renewBefore is how long before a leaf expires the reconciler replaces
	// it. Leaves last 90 days, so they renew at two thirds of their life,
	// with 30 days to spare if the operator is down or the pods are slow to
	// roll.
	renewBefore = 30 * 24 * time.Hour

	// Reasons the Ready and Accepted conditions use besides the API's.
	reasonAccepted    = "Accepted"
	reasonSchemaDone  = "SchemaComplete"
	reasonReady       = "Ready"
	reasonProgressing = "Progressing"
	reasonCAInvalid   = "CAInvalid"
)

// databaseKeys are the keys the database Secret must hold, non-empty.
var databaseKeys = []string{"host", "port", "user", "password", "database", "visibilityDatabase"}

type (
	// Reconciler builds managed Temporal clusters from TemporalClusters.
	Reconciler struct {
		// Client reads and writes the API server.
		Client client.Client

		// APIReader reads Secrets straight from the API server. Secrets in
		// managed namespaces are never cached, so every Secret read goes
		// through it; Client only creates and updates them.
		APIReader client.Reader

		// Namespaces are the operator's managed namespaces. A TemporalCluster
		// anywhere else is ignored.
		Namespaces []string

		// Now returns the current time. It defaults to time.Now.
		Now func() time.Time
	}

	// nameConflict is returned when an object the cluster needs exists but
	// carries another cluster's label, or none.
	nameConflict struct{ kind, name string }

	// leaf describes one TLS Secret the cluster needs.
	leaf struct {
		secret string
		pki.Leaf
	}
)

// +kubebuilder:rbac:groups=tmprl.pseudomuto.com,resources=sites,verbs=get;list;watch

// Reconcile builds the cluster's objects, in order, stopping with a condition
// at the first step that can't proceed. It never deletes anything: a cluster
// that is deleted or loses its authority keeps what was built.
func (r *Reconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	if !slices.Contains(r.Namespaces, req.Namespace) {
		return ctrl.Result{}, nil
	}

	var tc v1alpha1.TemporalCluster
	if err := r.Client.Get(ctx, req.NamespacedName, &tc); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	before := tc.Status.DeepCopy()
	ready, err := r.build(ctx, &tc)
	if conflict, ok := errors.AsType[*nameConflict](err); ok {
		setCondition(&tc, v1alpha1.ConditionReady, metav1.ConditionFalse, v1alpha1.ReasonNameConflict,
			fmt.Sprintf("%s %q exists but doesn't belong to this cluster (it lacks the label %s=%s); "+
				"remove or rename it, and the operator touches nothing until then",
				conflict.kind, conflict.name, build.ClusterLabel, tc.Name))
		ready, err = false, nil
	}

	if !equality.Semantic.DeepEqual(before, &tc.Status) {
		if updateErr := r.Client.Status().Update(ctx, &tc); updateErr != nil {
			return ctrl.Result{}, errors.Join(err, fmt.Errorf("updating status: %w", updateErr))
		}
	}
	if err != nil {
		return ctrl.Result{}, err
	}
	if !ready {
		return ctrl.Result{RequeueAfter: requeueAfter}, nil
	}

	return ctrl.Result{RequeueAfter: readyRequeueAfter}, nil
}

func (e *nameConflict) Error() string {
	return fmt.Sprintf("%s %q belongs to something else", e.kind, e.name)
}

// SetupWithManager registers the reconciler with the manager. Besides
// TemporalClusters it watches the Jobs and Deployments carrying a cluster's
// label, and Sites, which decide what a cluster may do.
func (r *Reconciler) SetupWithManager(mgr ctrl.Manager) error {
	if r.Client == nil {
		return errors.New("temporalclusters.Reconciler needs a Client")
	}
	if r.APIReader == nil {
		return errors.New("temporalclusters.Reconciler needs an APIReader: Secrets are never cached")
	}

	byLabel := handler.EnqueueRequestsFromMapFunc(func(_ context.Context, obj client.Object) []reconcile.Request {
		name := obj.GetLabels()[build.ClusterLabel]
		if name == "" {
			return nil
		}
		return []reconcile.Request{{Namespace: obj.GetNamespace(), Name: name}}
	})

	return ctrl.NewControllerManagedBy(mgr).
		For(&v1alpha1.TemporalCluster{}).
		Watches(&batchv1.Job{}, byLabel).
		Watches(&appsv1.Deployment{}, byLabel).
		Watches(&v1alpha1.Site{}, handler.EnqueueRequestsFromMapFunc(r.clustersForSite)).
		Named("temporalcluster").
		Complete(r)
}

// build runs the steps and reports whether the cluster is Ready. Conditions
// are set on tc; the caller writes them.
func (r *Reconciler) build(ctx context.Context, tc *v1alpha1.TemporalCluster) (bool, error) {
	var site v1alpha1.Site
	if err := r.Client.Get(ctx, types.NamespacedName{Name: tc.Spec.SiteName}, &site); err != nil {
		if apierrors.IsNotFound(err) {
			blockAccepted(tc, v1alpha1.ReasonSiteNotFound, fmt.Sprintf("Site %q doesn't exist", tc.Spec.SiteName))
			return false, nil
		}
		return false, fmt.Errorf("getting Site %q: %w", tc.Spec.SiteName, err)
	}

	var sites v1alpha1.SiteList
	if err := r.Client.List(ctx, &sites); err != nil {
		return false, fmt.Errorf("listing Sites: %w", err)
	}
	if refusal := clusters.Check(tc, &site, sites.Items); refusal != nil {
		blockAccepted(tc, refusal.Reason, refusal.Message)
		return false, nil
	}
	setCondition(tc, v1alpha1.ConditionAccepted, metav1.ConditionTrue, reasonAccepted, "the cluster is within its Site's limits")

	ca, ok, err := r.ensureCA(ctx, tc)
	if err != nil || !ok {
		return false, err
	}
	serverCerts, uiCert, err := r.ensureLeaves(ctx, tc, ca)
	if err != nil {
		return false, err
	}

	dbTLS, ok, err := r.checkDatabase(ctx, tc)
	if err != nil || !ok {
		return false, err
	}

	configHash, err := r.applyConfig(ctx, tc, dbTLS, serverCerts)
	if err != nil {
		return false, err
	}

	if done, err := r.ensureSchema(ctx, tc, dbTLS); err != nil || !done {
		return false, err
	}

	return r.applyWorkloads(ctx, tc, dbTLS, configHash, uiCert)
}

// ensureCA returns the cluster's CA, creating its Secret when there is none.
// A Secret that exists is never changed: one that can't be parsed stops the
// reconcile, since replacing it would invalidate every leaf.
func (r *Reconciler) ensureCA(ctx context.Context, tc *v1alpha1.TemporalCluster) (*pki.CA, bool, error) {
	name := types.NamespacedName{Namespace: tc.Namespace, Name: build.Name(tc.Name, "ca")}

	var secret corev1.Secret
	err := r.APIReader.Get(ctx, name, &secret)
	switch {
	case err == nil:
		if secret.Labels[build.ClusterLabel] != tc.Name {
			return nil, false, &nameConflict{"Secret", name.Name}
		}
		ca, parseErr := pki.ParseCA(secret.Data[corev1.TLSCertKey], secret.Data[corev1.TLSPrivateKeyKey])
		if parseErr != nil {
			setCondition(tc, v1alpha1.ConditionReady, metav1.ConditionFalse, reasonCAInvalid,
				fmt.Sprintf("Secret %q isn't a usable CA (needs tls.crt and tls.key); the operator never replaces it", name.Name))
			return nil, false, nil
		}
		return ca, true, nil
	case !apierrors.IsNotFound(err):
		return nil, false, fmt.Errorf("getting CA Secret %q: %w", name.Name, err)
	}

	ca, err := pki.NewCA(tc.Name, r.now())
	if err != nil {
		return nil, false, fmt.Errorf("creating the CA: %w", err)
	}
	certPEM, keyPEM, err := ca.PEM()
	if err != nil {
		return nil, false, fmt.Errorf("encoding the CA: %w", err)
	}
	if err := r.Client.Create(ctx, tlsSecret(tc, name.Name, "ca", certPEM, keyPEM, nil)); err != nil {
		// Our cache may not have seen a Secret created a moment ago. Let
		// the next pass read it rather than risk replacing it.
		if apierrors.IsAlreadyExists(err) {
			setCondition(tc, v1alpha1.ConditionReady, metav1.ConditionFalse, reasonProgressing, "waiting for the CA Secret")
			return nil, false, nil
		}
		return nil, false, fmt.Errorf("creating CA Secret %q: %w", name.Name, err)
	}

	return ca, true, nil
}

// ensureLeaves creates the cluster's TLS Secrets, and replaces one only when
// ca didn't sign its certificate or it expires within renewBefore. It returns
// hashes of the certificates (public data, never the keys): one over the
// internode and frontend leaves, which the server Pods mount, and one over the
// UI leaf. They go on the Pod templates, so a renewed leaf rolls the Pods
// that hold the old one in memory.
func (r *Reconciler) ensureLeaves(ctx context.Context, tc *v1alpha1.TemporalCluster, ca *pki.CA) (serverCerts, uiCert string, err error) {
	caPEM, _, err := ca.PEM()
	if err != nil {
		return "", "", fmt.Errorf("encoding the CA: %w", err)
	}

	leaves := []leaf{
		{build.Name(tc.Name, "internode"), pki.Leaf{
			CommonName: build.Name(tc.Name, "internode"), DNSNames: []string{build.Name(tc.Name, "internode")},
			Server: true, Client: true,
		}},
		{build.Name(tc.Name, "frontend-tls"), pki.Leaf{
			CommonName: build.Name(tc.Name, "frontend"),
			DNSNames:   []string{build.FrontendHost(tc), build.Name(tc.Name, "frontend")},
			Server:     true, Client: true,
		}},
		{build.Name(tc.Name, "ui-tls"), pki.Leaf{CommonName: build.Name(tc.Name, "ui"), Client: true}},
	}

	now := r.now()
	certs := map[string][]byte{}
	for _, l := range leaves {
		var existing corev1.Secret
		err := r.APIReader.Get(ctx, types.NamespacedName{Namespace: tc.Namespace, Name: l.secret}, &existing)
		if err == nil && existing.Labels[build.ClusterLabel] != tc.Name {
			return "", "", &nameConflict{"Secret", l.secret}
		}
		if err == nil && ca.Signed(existing.Data[corev1.TLSCertKey], now.Add(renewBefore)) &&
			len(existing.Data[corev1.TLSPrivateKeyKey]) > 0 {
			certs[l.secret] = existing.Data[corev1.TLSCertKey]
			continue
		}
		if err != nil && !apierrors.IsNotFound(err) {
			return "", "", fmt.Errorf("getting Secret %q: %w", l.secret, err)
		}

		certPEM, keyPEM, issueErr := ca.Issue(l.Leaf, now)
		if issueErr != nil {
			return "", "", fmt.Errorf("issuing the certificate for Secret %q: %w", l.secret, issueErr)
		}
		desired := tlsSecret(tc, l.secret, strings.TrimPrefix(l.secret, tc.Name+"-"), certPEM, keyPEM, caPEM)

		if err == nil {
			existing.Type, existing.Data, existing.Labels = desired.Type, desired.Data, desired.Labels
			if err := r.Client.Update(ctx, &existing); err != nil {
				return "", "", fmt.Errorf("replacing Secret %q: %w", l.secret, err)
			}
			certs[l.secret] = certPEM
			continue
		}
		if err := r.Client.Create(ctx, desired); err != nil && !apierrors.IsAlreadyExists(err) {
			return "", "", fmt.Errorf("creating Secret %q: %w", l.secret, err)
		}
		certs[l.secret] = certPEM
	}

	hash := func(names ...string) string {
		sum := sha256.New()
		for _, n := range names {
			sum.Write(certs[n])
		}
		return hex.EncodeToString(sum.Sum(nil))
	}

	return hash(build.Name(tc.Name, "internode"), build.Name(tc.Name, "frontend-tls")),
		hash(build.Name(tc.Name, "ui-tls")), nil
}

// checkDatabase checks the database Secret holds every required key, without
// keeping or logging any value, and reports whether TLS to the database is on
// (it has a ca.crt).
func (r *Reconciler) checkDatabase(ctx context.Context, tc *v1alpha1.TemporalCluster) (dbTLS, ok bool, err error) {
	name := tc.Spec.Database.SecretName

	var secret corev1.Secret
	if err := r.APIReader.Get(ctx, types.NamespacedName{Namespace: tc.Namespace, Name: name}, &secret); err != nil {
		if apierrors.IsNotFound(err) {
			blockSchema(tc, v1alpha1.ReasonDatabaseSecretInvalid, fmt.Sprintf("database Secret %q doesn't exist", name))
			return false, false, nil
		}
		return false, false, fmt.Errorf("getting database Secret %q: %w", name, err)
	}

	for _, key := range databaseKeys {
		if len(secret.Data[key]) == 0 {
			blockSchema(tc, v1alpha1.ReasonDatabaseSecretInvalid,
				fmt.Sprintf("database Secret %q has no value for key %q", name, key))
			return false, false, nil
		}
	}

	return len(secret.Data["ca.crt"]) > 0, true, nil
}

// applyConfig applies the server config and dynamic config ConfigMaps and
// returns a hash of both and of certs (the server leaves' certificates),
// which the server Pods carry so they restart when any of them changes.
func (r *Reconciler) applyConfig(ctx context.Context, tc *v1alpha1.TemporalCluster, dbTLS bool, certs string) (string, error) {
	config := build.Config(tc, dbTLS)
	dynamic := []byte("{}\n")

	for _, cm := range []struct {
		name, key string
		data      []byte
	}{
		{build.Name(tc.Name, "config"), build.ConfigFile, config},
		{build.Name(tc.Name, "dynamicconfig"), build.DynamicConfigFile, dynamic},
	} {
		obj := &corev1.ConfigMap{
			Name: cm.name, Namespace: tc.Namespace, Labels: labels(tc, "config"),
			Data: map[string]string{cm.key: string(cm.data)},
		}
		if err := r.apply(ctx, obj); err != nil {
			return "", err
		}
	}

	sum := sha256.New()
	sum.Write(config)
	sum.Write(dynamic)
	sum.Write([]byte(certs))

	return hex.EncodeToString(sum.Sum(nil)), nil
}

// ensureSchema creates the schema Job for the cluster's version when there is
// none, and reports whether it has succeeded. An existing Job is only read:
// its template is immutable.
func (r *Reconciler) ensureSchema(ctx context.Context, tc *v1alpha1.TemporalCluster, dbTLS bool) (bool, error) {
	want := build.SchemaJob(tc, dbTLS)

	var job batchv1.Job
	err := r.Client.Get(ctx, client.ObjectKeyFromObject(want), &job)
	switch {
	case apierrors.IsNotFound(err):
		if err := r.Client.Create(ctx, want); err != nil && !apierrors.IsAlreadyExists(err) {
			return false, fmt.Errorf("creating schema Job %q: %w", want.Name, err)
		}
		blockSchema(tc, v1alpha1.ReasonSchemaRunning, fmt.Sprintf("schema Job %q is running", want.Name))
		return false, nil
	case err != nil:
		return false, fmt.Errorf("getting schema Job %q: %w", want.Name, err)
	case job.Labels[build.ClusterLabel] != tc.Name:
		return false, &nameConflict{"Job", want.Name}
	}

	switch {
	case jobCondition(&job, batchv1.JobComplete) || job.Status.Succeeded > 0:
		setCondition(tc, v1alpha1.ConditionSchemaReady, metav1.ConditionTrue, reasonSchemaDone,
			fmt.Sprintf("schema Job %q succeeded", job.Name))
		return true, nil
	case jobCondition(&job, batchv1.JobFailed):
		blockSchema(tc, v1alpha1.ReasonSchemaFailed, fmt.Sprintf("schema Job %q failed; delete it to retry", job.Name))
	default:
		blockSchema(tc, v1alpha1.ReasonSchemaRunning, fmt.Sprintf("schema Job %q is running", job.Name))
	}

	return false, nil
}

// applyWorkloads applies the Services and Deployments, and reports whether
// every Deployment has all its replicas available.
func (r *Reconciler) applyWorkloads(ctx context.Context, tc *v1alpha1.TemporalCluster, dbTLS bool, configHash, uiCert string) (bool, error) {
	for _, svc := range build.ServicesFor(tc) {
		if err := r.apply(ctx, svc); err != nil {
			return false, err
		}
	}

	deployments := []*appsv1.Deployment{}
	for _, service := range build.Services {
		deployments = append(deployments, build.ServerDeployment(tc, service, dbTLS, configHash))
	}
	deployments = append(deployments, build.UIDeployment(tc, uiCert))

	var waiting []string
	for _, d := range deployments {
		if err := r.apply(ctx, d); err != nil {
			return false, err
		}

		var got appsv1.Deployment
		if err := r.Client.Get(ctx, client.ObjectKeyFromObject(d), &got); err != nil {
			if apierrors.IsNotFound(err) {
				waiting = append(waiting, d.Name)
				continue
			}
			return false, fmt.Errorf("getting Deployment %q: %w", d.Name, err)
		}
		if !rolledOut(&got, d) {
			waiting = append(waiting, d.Name)
		}
	}

	if len(waiting) > 0 {
		setCondition(tc, v1alpha1.ConditionReady, metav1.ConditionFalse, reasonProgressing,
			"waiting for Deployments: "+strings.Join(waiting, ", "))
		return false, nil
	}

	setCondition(tc, v1alpha1.ConditionReady, metav1.ConditionTrue, reasonReady, "every Deployment is available")
	tc.Status.Version = tc.Spec.Version
	tc.Status.ObservedGeneration = tc.Generation

	return true, nil
}

// apply server-side applies obj, which the builders leave without a kind. It
// refuses to touch an existing object that doesn't carry obj's cluster label. The
// builders' objects are fully specified, so sending their zero values (apart
// from the empty status and null creation time, dropped here) claims no field
// the builders don't mean to own.
func (r *Reconciler) apply(ctx context.Context, obj client.Object) error {
	gvk, err := r.Client.GroupVersionKindFor(obj)
	if err != nil {
		return fmt.Errorf("finding the kind of %T: %w", obj, err)
	}

	existing, err := r.Client.Scheme().New(gvk)
	if err != nil {
		return fmt.Errorf("finding the type of %s: %w", gvk.Kind, err)
	}
	current := existing.(client.Object)
	switch err := r.Client.Get(ctx, client.ObjectKeyFromObject(obj), current); {
	case apierrors.IsNotFound(err):
	case err != nil:
		return fmt.Errorf("getting %s %q: %w", gvk.Kind, obj.GetName(), err)
	case current.GetLabels()[build.ClusterLabel] != obj.GetLabels()[build.ClusterLabel]:
		return &nameConflict{gvk.Kind, obj.GetName()}
	}

	fields, err := runtime.DefaultUnstructuredConverter.ToUnstructured(obj)
	if err != nil {
		return fmt.Errorf("converting %s %q: %w", gvk.Kind, obj.GetName(), err)
	}
	delete(fields, "status")
	unstructured.RemoveNestedField(fields, "metadata", "creationTimestamp")

	u := &unstructured.Unstructured{Object: fields}
	u.SetGroupVersionKind(gvk)

	if err := r.Client.Apply(ctx, client.ApplyConfigurationFromUnstructured(u),
		client.FieldOwner(fieldOwner), client.ForceOwnership); err != nil {
		return fmt.Errorf("applying %s %q: %w", gvk.Kind, obj.GetName(), err)
	}

	return nil
}

// clustersForSite maps a Site to the clusters it might decide for: those
// naming it and those in the namespaces it lists.
func (r *Reconciler) clustersForSite(ctx context.Context, obj client.Object) []reconcile.Request {
	site, ok := obj.(*v1alpha1.Site)
	if !ok {
		return nil
	}

	var namespaces []string
	if site.Spec.Clusters != nil {
		namespaces = site.Spec.Clusters.Namespaces
	}

	var out []reconcile.Request
	for _, ns := range r.Namespaces {
		var list v1alpha1.TemporalClusterList
		if err := r.Client.List(ctx, &list, client.InNamespace(ns)); err != nil {
			continue
		}
		for _, tc := range list.Items {
			if tc.Spec.SiteName == site.Name || slices.Contains(namespaces, tc.Namespace) {
				out = append(out, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(&tc)})
			}
		}
	}

	return out
}

func (r *Reconciler) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

// labels returns the labels every object of component carries.
func labels(tc *v1alpha1.TemporalCluster, component string) map[string]string {
	return map[string]string{build.ClusterLabel: tc.Name, build.ComponentLabel: component}
}

// tlsSecret returns a kubernetes.io/tls Secret. ca is ca.crt, left out when
// nil.
func tlsSecret(tc *v1alpha1.TemporalCluster, name, component string, cert, key, ca []byte) *corev1.Secret {
	data := map[string][]byte{corev1.TLSCertKey: cert, corev1.TLSPrivateKeyKey: key}
	if ca != nil {
		data["ca.crt"] = ca
	}

	return &corev1.Secret{
		Name: name, Namespace: tc.Namespace, Labels: labels(tc, component),
		Type: corev1.SecretTypeTLS, Data: data,
	}
}

// jobCondition reports whether job has condition t set to True.
func jobCondition(job *batchv1.Job, t batchv1.JobConditionType) bool {
	for _, c := range job.Status.Conditions {
		if c.Type == t && c.Status == corev1.ConditionTrue {
			return true
		}
	}
	return false
}

// blockAccepted marks tc not accepted, and so not Ready.
func blockAccepted(tc *v1alpha1.TemporalCluster, reason, message string) {
	setCondition(tc, v1alpha1.ConditionAccepted, metav1.ConditionFalse, reason, message)
	setCondition(tc, v1alpha1.ConditionReady, metav1.ConditionFalse, reason, message)
}

// blockSchema marks tc's schema not ready, and so tc not Ready.
func blockSchema(tc *v1alpha1.TemporalCluster, reason, message string) {
	setCondition(tc, v1alpha1.ConditionSchemaReady, metav1.ConditionFalse, reason, message)
	setCondition(tc, v1alpha1.ConditionReady, metav1.ConditionFalse, reason, message)
}

func setCondition(tc *v1alpha1.TemporalCluster, condType string, status metav1.ConditionStatus, reason, message string) {
	meta.SetStatusCondition(&tc.Status.Conditions, metav1.Condition{
		Type: condType, Status: status, Reason: reason, Message: message, ObservedGeneration: tc.Generation,
	})
}

// rolledOut reports whether got, as read back after applying want, has
// finished rolling out want. The read may come from a cache that hasn't seen
// the apply yet, whose status then describes the previous rollout, so got
// must also already carry want's replicas, image, and config hash.
func rolledOut(got, want *appsv1.Deployment) bool {
	replicas := *want.Spec.Replicas

	gotSpec, wantSpec := got.Spec.Template, want.Spec.Template
	if got.Spec.Replicas == nil || *got.Spec.Replicas != replicas ||
		len(gotSpec.Spec.Containers) != len(wantSpec.Spec.Containers) ||
		gotSpec.Annotations[build.ConfigHashAnnotation] != wantSpec.Annotations[build.ConfigHashAnnotation] {
		return false
	}
	for i, c := range wantSpec.Spec.Containers {
		if gotSpec.Spec.Containers[i].Image != c.Image {
			return false
		}
	}

	return got.Status.ObservedGeneration >= got.Generation &&
		got.Status.Replicas == replicas && got.Status.UpdatedReplicas == replicas &&
		got.Status.AvailableReplicas == replicas
}
