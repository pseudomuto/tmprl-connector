package sites_test

import (
	"context"
	"crypto/tls"
	"encoding/pem"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	"github.com/pseudomuto/tmprl-connector/internal/identity/identitytest"
	"github.com/pseudomuto/tmprl-connector/internal/sitehealth"
	"github.com/pseudomuto/tmprl-connector/operator/api/v1alpha1"
	"github.com/pseudomuto/tmprl-connector/operator/internal/dataplane"
	"github.com/pseudomuto/tmprl-connector/operator/internal/reconciler/sites"
)

func TestReconcilerHeartbeats(t *testing.T) {
	t.Parallel()

	issuing := newIssuing(t)

	createSecret(t, "hb-site-tls", issuing.IssueSite(t, "acmeco", "hb-site"))
	site := createSite(t, "hb-site", "hb-site-tls")

	got := waitForCondition(t, site.Name, v1alpha1.ConditionReady, metav1.ConditionTrue, v1alpha1.ReasonHeartbeating)
	require.Equal(t, "acmeco", got.Status.AccountID)
	require.Equal(t, got.Generation, got.Status.ObservedGeneration)
	requireCondition(t, got, v1alpha1.ConditionHeartbeating, metav1.ConditionTrue, v1alpha1.ReasonHeartbeating)
	require.Nil(t, meta.FindStatusCondition(got.Status.Conditions, v1alpha1.ConditionCertificateRenewed),
		"no renewal has been attempted")

	calls := fakeDP.heartbeatsFor(site.Name)
	require.NotEmpty(t, calls)
	require.Equal(t, heartbeatCall{siteID: "hb-site", version: "test"}, calls[0])
}

func TestReconcilerReportsMissingCredentials(t *testing.T) {
	t.Parallel()

	issuing := newIssuing(t)

	site := createSite(t, "late-secret", "late-secret-tls")
	got := waitForCondition(t, site.Name, v1alpha1.ConditionReady, metav1.ConditionFalse, v1alpha1.ReasonCredentialsInvalid)
	require.Contains(t, readyMessage(got), "late-secret-tls")
	require.Empty(t, fakeDP.heartbeatsFor(site.Name))

	// The Secret watch picks it up well before the 30s interval.
	createSecret(t, "late-secret-tls", issuing.IssueSite(t, "acmeco", "late-secret"))
	waitForCondition(t, site.Name, v1alpha1.ConditionReady, metav1.ConditionTrue, v1alpha1.ReasonHeartbeating)
}

func TestReconcilerReportsInvalidCredentials(t *testing.T) {
	t.Parallel()

	issuing := newIssuing(t)

	good := issuing.IssueSite(t, "acmeco", "bad-creds")
	goodCert, goodKey := identitytest.KeyPairPEM(t, good)
	_, otherKey := identitytest.KeyPairPEM(t, issuing.IssueSite(t, "acmeco", "bad-creds"))
	leafOnly, _ := pem.Decode(goodCert)
	expiredCert, expiredKey := identitytest.KeyPairPEM(t, issuing.IssueExpiredSite(t, "acmeco", "bad-creds"))

	tests := []struct {
		name    string
		site    string
		data    map[string][]byte
		wantMsg string
	}{
		{name: "no tls.key", site: "bad-creds-1", data: map[string][]byte{"tls.crt": goodCert}, wantMsg: "tls.key"},
		{
			name:    "a key that doesn't match",
			site:    "bad-creds-2",
			data:    map[string][]byte{"tls.crt": goodCert, "tls.key": otherKey},
			wantMsg: "doesn't match",
		},
		{
			name:    "a chain without the issuing CA",
			site:    "bad-creds-3",
			data:    map[string][]byte{"tls.crt": pem.EncodeToMemory(leafOnly), "tls.key": goodKey},
			wantMsg: "issuing CA",
		},
		{
			name:    "an expired leaf",
			site:    "bad-creds-4",
			data:    map[string][]byte{"tls.crt": expiredCert, "tls.key": expiredKey},
			wantMsg: "expired",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			createSecretData(t, tt.site+"-tls", tt.data)
			createSite(t, tt.site, tt.site+"-tls")

			got := waitForCondition(t, tt.site, v1alpha1.ConditionReady, metav1.ConditionFalse, v1alpha1.ReasonCredentialsInvalid)
			require.Contains(t, readyMessage(got), tt.wantMsg)
			require.Empty(t, fakeDP.heartbeatsFor(tt.site))
		})
	}
}

func TestReconcilerRejectsMismatchedSites(t *testing.T) {
	t.Parallel()

	issuing := newIssuing(t)

	createSecret(t, "shared-tls", issuing.IssueSite(t, "acmeco", "shared-a"))
	createSite(t, "shared-a", "shared-tls")
	createSite(t, "shared-b", "shared-tls")

	waitForCondition(t, "shared-a", v1alpha1.ConditionReady, metav1.ConditionTrue, v1alpha1.ReasonHeartbeating)
	got := waitForCondition(t, "shared-b", v1alpha1.ConditionReady, metav1.ConditionFalse, v1alpha1.ReasonSiteMismatch)
	require.Contains(t, readyMessage(got), "shared-a")
	require.Empty(t, fakeDP.heartbeatsFor("shared-b"))
}

func TestReconcilerReportsHeartbeatFailures(t *testing.T) {
	t.Parallel()

	issuing := newIssuing(t)

	fakeDP.script("hb-fails", status.Error(codes.Unauthenticated, "denied"), nil, nil)
	createSecret(t, "hb-fails-tls", issuing.IssueSite(t, "acmeco", "hb-fails"))
	createSite(t, "hb-fails", "hb-fails-tls")

	got := waitForCondition(t, "hb-fails", v1alpha1.ConditionReady, metav1.ConditionFalse, v1alpha1.ReasonHeartbeatFailed)
	require.Contains(t, readyMessage(got), "Unauthenticated")
	requireCondition(t, got, v1alpha1.ConditionHeartbeating, metav1.ConditionFalse, v1alpha1.ReasonHeartbeatFailed)
}

func TestReconcilerRenewsCertificates(t *testing.T) {
	t.Parallel()

	issuing := newIssuing(t)

	fakeDP.script("renews", nil, nil, credentials(t, issuing.IssueSite(t, "acmeco", "renews")))
	old := dueForRenewal(t, issuing, "renews")
	createSecret(t, "renews-tls", old)
	createSite(t, "renews", "renews-tls")

	got := waitForCondition(t, "renews", v1alpha1.ConditionCertificateRenewed, metav1.ConditionTrue, v1alpha1.ReasonRenewed)
	requireCondition(t, got, v1alpha1.ConditionReady, metav1.ConditionTrue, v1alpha1.ReasonHeartbeating)

	var secret corev1.Secret
	require.NoError(t, k8sClient.Get(t.Context(), types.NamespacedName{Namespace: namespace, Name: "renews-tls"}, &secret))
	oldCert, oldKey := identitytest.KeyPairPEM(t, old)
	require.NotEqual(t, oldCert, secret.Data[corev1.TLSCertKey])
	require.NotEqual(t, oldKey, secret.Data[corev1.TLSPrivateKeyKey])
	require.Equal(t, 1, fakeDP.renewalsFor("renews"), "the renewed certificate isn't due again")
}

func TestReconcilerReportsRenewalFailures(t *testing.T) {
	t.Parallel()

	issuing := newIssuing(t)

	fakeDP.script("renew-fails", nil, status.Error(codes.Unavailable, "down"), nil)
	createSecret(t, "renew-fails-tls", dueForRenewal(t, issuing, "renew-fails"))
	createSite(t, "renew-fails", "renew-fails-tls")

	got := waitForCondition(t, "renew-fails", v1alpha1.ConditionReady, metav1.ConditionFalse, v1alpha1.ReasonRenewalFailed)
	requireCondition(t, got, v1alpha1.ConditionCertificateRenewed, metav1.ConditionFalse, v1alpha1.ReasonRenewalFailed)
	requireCondition(t, got, v1alpha1.ConditionHeartbeating, metav1.ConditionTrue, v1alpha1.ReasonHeartbeating)
	require.NotEmpty(t, fakeDP.heartbeatsFor("renew-fails"), "heartbeats continue with the old certificate")
}

func TestReconcilerIgnoresDeletedSite(t *testing.T) {
	t.Parallel()

	// A Site deleted between being queued and reconciled is a normal race, not
	// an error, so the controller shouldn't requeue it.
	r := &sites.Reconciler{Client: k8sClient, Scheme: k8sClient.Scheme(), DataPlane: newFakeDataPlane(), Namespace: namespace}

	res, err := r.Reconcile(t.Context(), ctrl.Request{Name: "deleted-site"})

	require.NoError(t, err)
	require.Equal(t, ctrl.Result{}, res)
}

func TestReconcilerRequeues(t *testing.T) {
	t.Parallel()

	issuing := newIssuing(t)

	now := time.Now().Truncate(time.Second)
	lifetime := 3 * time.Hour

	tests := []struct {
		name      string
		notBefore time.Time
		renewErr  error
		want      time.Duration
	}{
		{name: "renewal far off waits the interval", notBefore: now.Add(-time.Minute), want: 45 * time.Second},
		{name: "renewal due sooner waits for it", notBefore: now.Add(-2*time.Hour + 10*time.Second), want: 10 * time.Second},
		{
			name:      "a failed due renewal waits the interval",
			notBefore: now.Add(-2*time.Hour - time.Minute),
			renewErr:  status.Error(codes.Unavailable, "down"),
			want:      45 * time.Second,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			dp := newFakeDataPlane()
			dp.script("edge-1", nil, tt.renewErr, nil)
			c := fakeClient(t, "edge-1", 45*time.Second,
				issuing.IssueSiteValidFor(t, "acmeco", "edge-1", tt.notBefore, tt.notBefore.Add(lifetime)), interceptor.Funcs{})
			r := &sites.Reconciler{Client: c, Scheme: c.Scheme(), DataPlane: dp, Namespace: namespace,
				Now: func() time.Time { return now }}

			res, err := r.Reconcile(t.Context(), siteRequest("edge-1"))
			require.NoError(t, err)
			require.Equal(t, tt.want, res.RequeueAfter)
		})
	}
}

func TestReconcilerSkipsUnchangedStatus(t *testing.T) {
	t.Parallel()

	issuing := newIssuing(t)

	var updates atomic.Int32
	c := fakeClient(t, "edge-1", 30*time.Second, issuing.IssueSite(t, "acmeco", "edge-1"), interceptor.Funcs{
		SubResourceUpdate: func(ctx context.Context, c client.Client, sub string, obj client.Object, opts ...client.SubResourceUpdateOption) error {
			updates.Add(1)
			return c.SubResource(sub).Update(ctx, obj, opts...)
		},
	})
	r := &sites.Reconciler{Client: c, Scheme: c.Scheme(), DataPlane: newFakeDataPlane(), Namespace: namespace}

	for range 2 {
		_, err := r.Reconcile(t.Context(), siteRequest("edge-1"))
		require.NoError(t, err)
	}

	require.Equal(t, int32(1), updates.Load())
}

func TestReconcilerReportsSecretWriteErrors(t *testing.T) {
	t.Parallel()

	issuing := newIssuing(t)

	// Update is atomic, so a failed write leaves the old, still valid
	// credentials in place: keep heartbeating with them, say why renewal
	// failed, and return the error so the write is retried.
	errWrite := errors.New("secret is immutable")
	dp := newFakeDataPlane()
	dp.script("edge-1", nil, nil, credentials(t, issuing.IssueSite(t, "acmeco", "edge-1")))
	c := fakeClient(t, "edge-1", 30*time.Second, dueForRenewal(t, issuing, "edge-1"), interceptor.Funcs{
		Update: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.UpdateOption) error {
			if _, ok := obj.(*corev1.Secret); ok {
				return errWrite
			}
			return c.Update(ctx, obj, opts...)
		},
	})
	r := &sites.Reconciler{Client: c, Scheme: c.Scheme(), DataPlane: dp, Namespace: namespace}

	_, err := r.Reconcile(t.Context(), siteRequest("edge-1"))

	require.ErrorIs(t, err, errWrite)
	require.Len(t, dp.heartbeatsFor("edge-1"), 1, "heartbeats continue with the old credentials")

	var got v1alpha1.Site
	require.NoError(t, c.Get(t.Context(), types.NamespacedName{Name: "edge-1"}, &got))
	requireCondition(t, &got, v1alpha1.ConditionCertificateRenewed, metav1.ConditionFalse, v1alpha1.ReasonRenewalFailed)
	requireCondition(t, &got, v1alpha1.ConditionReady, metav1.ConditionFalse, v1alpha1.ReasonRenewalFailed)
	require.Contains(t, readyMessage(&got), "storing the renewed certificate")
}

func TestReconcilerClearsAStaleRenewalFailure(t *testing.T) {
	t.Parallel()

	issuing := newIssuing(t)

	// After a failed renewal, an admin replaces the Secret with a fresh
	// certificate. Renewal isn't due for a while, but the old failure no
	// longer applies.
	c := fakeClient(t, "edge-1", 30*time.Second, issuing.IssueSite(t, "acmeco", "edge-1"), interceptor.Funcs{})
	var site v1alpha1.Site
	require.NoError(t, c.Get(t.Context(), types.NamespacedName{Name: "edge-1"}, &site))
	meta.SetStatusCondition(&site.Status.Conditions, metav1.Condition{
		Type: v1alpha1.ConditionCertificateRenewed, Status: metav1.ConditionFalse,
		Reason: v1alpha1.ReasonRenewalFailed, Message: "renewal failed: Unavailable: down",
	})
	require.NoError(t, c.Status().Update(t.Context(), &site))
	r := &sites.Reconciler{Client: c, Scheme: c.Scheme(), DataPlane: newFakeDataPlane(), Namespace: namespace}

	_, err := r.Reconcile(t.Context(), siteRequest("edge-1"))
	require.NoError(t, err)

	var got v1alpha1.Site
	require.NoError(t, c.Get(t.Context(), types.NamespacedName{Name: "edge-1"}, &got))
	requireCondition(t, &got, v1alpha1.ConditionCertificateRenewed, metav1.ConditionTrue, v1alpha1.ReasonRenewed)
	requireCondition(t, &got, v1alpha1.ConditionReady, metav1.ConditionTrue, v1alpha1.ReasonHeartbeating)
}

func TestReconcilerReturnsStatusUpdateErrors(t *testing.T) {
	t.Parallel()

	issuing := newIssuing(t)

	// Returning the error makes controller-runtime requeue the Site, so a
	// failed status write (e.g. a conflict) is retried rather than dropped.
	errUpdate := errors.New("conflict")
	c := fakeClient(t, "edge-1", 30*time.Second, issuing.IssueSite(t, "acmeco", "edge-1"), interceptor.Funcs{
		SubResourceUpdate: func(context.Context, client.Client, string, client.Object, ...client.SubResourceUpdateOption) error {
			return errUpdate
		},
	})
	r := &sites.Reconciler{Client: c, Scheme: c.Scheme(), DataPlane: newFakeDataPlane(), Namespace: namespace}

	_, err := r.Reconcile(t.Context(), siteRequest("edge-1"))

	require.ErrorIs(t, err, errUpdate)
	require.ErrorContains(t, err, "updating status for site edge-1")
}

func TestReconcilerReportsClusterAvailability(t *testing.T) {
	t.Parallel()

	issuing := newIssuing(t)
	limits := func(namespaces ...string) *v1alpha1.SiteClusters {
		return &v1alpha1.SiteClusters{
			Namespaces:    namespaces,
			AllowedImages: []string{"temporalio/server@sha256:" + strings.Repeat("a", 64)},
			MaxReplicas:   v1alpha1.ClusterReplicas{Frontend: 1, History: 1, Matching: 1, Worker: 1},
		}
	}

	tests := []struct {
		name       string
		managed    []string
		clusters   *v1alpha1.SiteClusters
		others     []client.Object
		wantStatus metav1.ConditionStatus
		wantReason string
		wantMsg    string
	}{
		{
			name:       "no managed namespaces disables clusters",
			clusters:   limits("temporal-a"),
			wantStatus: metav1.ConditionFalse,
			wantReason: v1alpha1.ReasonNoManagedNamespaces,
			wantMsg:    "the operator has no --managed-namespaces",
		},
		{
			name:       "managed namespaces without spec.clusters disables clusters",
			managed:    []string{"temporal-a"},
			wantStatus: metav1.ConditionFalse,
			wantReason: v1alpha1.ReasonNotConfigured,
			wantMsg:    "the Site has no spec.clusters",
		},
		{
			name:       "a namespace the operator doesn't manage is named",
			managed:    []string{"temporal-a"},
			clusters:   limits("temporal-a", "temporal-z"),
			wantStatus: metav1.ConditionFalse,
			wantReason: v1alpha1.ReasonNamespaceNotManaged,
			wantMsg:    `namespace "temporal-z" isn't one of the operator's managed namespaces`,
		},
		{
			// Both Sites have the fake client's zero creation time, so the
			// tie goes to the lower name.
			name:     "a namespace another Site owns is named with its owner",
			managed:  []string{"temporal-a", "temporal-b"},
			clusters: limits("temporal-b", "temporal-a"),
			others: []client.Object{&v1alpha1.Site{
				Name: "alpha",
				Spec: v1alpha1.SiteSpec{CredentialsSecretName: "alpha-tls", Clusters: limits("temporal-a")},
			}},
			wantStatus: metav1.ConditionFalse,
			wantReason: v1alpha1.ReasonNamespaceClaimed,
			wantMsg:    `namespace "temporal-a" belongs to Site "alpha"`,
		},
		{
			name:     "managed namespaces this Site owns enable clusters",
			managed:  []string{"temporal-a", "temporal-b"},
			clusters: limits("temporal-a", "temporal-b"),
			others: []client.Object{&v1alpha1.Site{
				Name: "zulu",
				Spec: v1alpha1.SiteSpec{CredentialsSecretName: "zulu-tls", Clusters: limits("temporal-a")},
			}},
			wantStatus: metav1.ConditionTrue,
			wantReason: v1alpha1.ReasonClustersEnabled,
			wantMsg:    "managed clusters may use namespaces temporal-a, temporal-b",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			dp := newFakeDataPlane()
			c := fakeClient(t, "edge-1", 30*time.Second, issuing.IssueSite(t, "acmeco", "edge-1"), interceptor.Funcs{})
			for _, obj := range tt.others {
				require.NoError(t, c.Create(t.Context(), obj))
			}
			var site v1alpha1.Site
			require.NoError(t, c.Get(t.Context(), types.NamespacedName{Name: "edge-1"}, &site))
			site.Spec.Clusters = tt.clusters
			require.NoError(t, c.Update(t.Context(), &site))
			r := &sites.Reconciler{Client: c, Scheme: c.Scheme(), DataPlane: dp, Namespace: namespace,
				ManagedNamespaces: tt.managed}

			_, err := r.Reconcile(t.Context(), siteRequest("edge-1"))
			require.NoError(t, err)

			require.Len(t, dp.heartbeatsFor("edge-1"), 1)

			var got v1alpha1.Site
			require.NoError(t, c.Get(t.Context(), types.NamespacedName{Name: "edge-1"}, &got))
			requireCondition(t, &got, v1alpha1.ConditionClustersEnabled, tt.wantStatus, tt.wantReason)
			require.Equal(t, tt.wantMsg, meta.FindStatusCondition(got.Status.Conditions,
				v1alpha1.ConditionClustersEnabled).Message)
			requireCondition(t, &got, v1alpha1.ConditionReady, metav1.ConditionTrue, v1alpha1.ReasonHeartbeating)
		})
	}
}

func TestReconcilerReportsTaskAvailability(t *testing.T) {
	t.Parallel()

	issuing := newIssuing(t)
	tasks := &v1alpha1.SiteTasks{ServiceAccountName: "runner", AllowedImages: []string{"busybox", "alpine"}}

	tests := []struct {
		name          string
		taskNamespace string
		tasks         *v1alpha1.SiteTasks
		wantReason    string
		wantStatus    metav1.ConditionStatus
		wantHeartbeat dataplane.HeartbeatTasks
	}{
		{
			name:       "no task namespace disables tasks",
			tasks:      tasks,
			wantReason: v1alpha1.ReasonNoTaskNamespace,
			wantStatus: metav1.ConditionFalse,
		},
		{
			name:          "a task namespace without spec.tasks disables tasks",
			taskNamespace: "tasks",
			wantReason:    v1alpha1.ReasonNotConfigured,
			wantStatus:    metav1.ConditionFalse,
		},
		{
			name:          "a task namespace and spec.tasks enable tasks with the allowlist",
			taskNamespace: "tasks",
			tasks:         tasks,
			wantReason:    v1alpha1.ReasonTasksEnabled,
			wantStatus:    metav1.ConditionTrue,
			wantHeartbeat: dataplane.HeartbeatTasks{Enabled: true, AllowedImages: []string{"busybox", "alpine"}},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			dp := newFakeDataPlane()
			c := fakeClient(t, "edge-1", 30*time.Second, issuing.IssueSite(t, "acmeco", "edge-1"), interceptor.Funcs{})
			setTasks(t, c, "edge-1", tt.tasks)
			r := &sites.Reconciler{Client: c, Scheme: c.Scheme(), DataPlane: dp, Namespace: namespace,
				TaskNamespace: tt.taskNamespace}

			_, err := r.Reconcile(t.Context(), siteRequest("edge-1"))
			require.NoError(t, err)

			calls := dp.heartbeatsFor("edge-1")
			require.Len(t, calls, 1)
			require.Equal(t, tt.wantHeartbeat, calls[0].tasks)

			var got v1alpha1.Site
			require.NoError(t, c.Get(t.Context(), types.NamespacedName{Name: "edge-1"}, &got))
			requireCondition(t, &got, v1alpha1.ConditionTasksEnabled, tt.wantStatus, tt.wantReason)
		})
	}
}

func TestReconcilerCreatesTasksFromDeliveries(t *testing.T) {
	t.Parallel()

	issuing := newIssuing(t)

	const id = "6f1c1d0e-3b5a-4c52-9a55-0a2f1d3c4b5e"
	retention := 2 * time.Hour
	delivery := dataplane.Delivery{
		ID:       id,
		Kind:     "noop",
		Manifest: []byte(`{"image":"busybox"}`),
		Permissions: []dataplane.Permission{
			{Verb: "get", Group: "apps", Resource: "deployments", Name: "web"},
			{Verb: "list", Resource: "pods"},
		},
		Retention: &retention,
	}

	t.Run("a delivery becomes a Task with its spec copied", func(t *testing.T) {
		t.Parallel()

		dp := newFakeDataPlane()
		dp.scriptResult("edge-1", &dataplane.HeartbeatResult{Tasks: []dataplane.Delivery{delivery}})
		r, c := taskReconciler(t, issuing, dp, interceptor.Funcs{})

		_, err := r.Reconcile(t.Context(), siteRequest("edge-1"))
		require.NoError(t, err)

		got := getTask(t, c, id)
		require.Equal(t, v1alpha1.TaskSpec{
			SiteName: "edge-1",
			Kind:     "noop",
			Manifest: `{"image":"busybox"}`,
			Permissions: []v1alpha1.TaskPermission{
				{Verb: "get", Group: "apps", Resource: "deployments", Name: "web"},
				{Verb: "list", Resource: "pods"},
			},
			Retention: &metav1.Duration{Duration: retention},
		}, got.Spec)

		var site v1alpha1.Site
		require.NoError(t, c.Get(t.Context(), types.NamespacedName{Name: "edge-1"}, &site))
		requireCondition(t, &site, v1alpha1.ConditionTasksDelivered, metav1.ConditionTrue, v1alpha1.ReasonDelivered)
	})

	t.Run("a delivery's Temporal access reaches the Task", func(t *testing.T) {
		t.Parallel()

		d := delivery
		d.TemporalAccess = true
		dp := newFakeDataPlane()
		dp.scriptResult("edge-1", &dataplane.HeartbeatResult{Tasks: []dataplane.Delivery{d}})
		r, c := taskReconciler(t, issuing, dp, interceptor.Funcs{})

		_, err := r.Reconcile(t.Context(), siteRequest("edge-1"))
		require.NoError(t, err)

		require.True(t, getTask(t, c, id).Spec.TemporalAccess)
	})

	t.Run("a delivery without Temporal access leaves it off", func(t *testing.T) {
		t.Parallel()

		dp := newFakeDataPlane()
		dp.scriptResult("edge-1", &dataplane.HeartbeatResult{Tasks: []dataplane.Delivery{delivery}})
		r, c := taskReconciler(t, issuing, dp, interceptor.Funcs{})

		_, err := r.Reconcile(t.Context(), siteRequest("edge-1"))
		require.NoError(t, err)

		require.False(t, getTask(t, c, id).Spec.TemporalAccess)
	})

	t.Run("a delivery without retention leaves it unset", func(t *testing.T) {
		t.Parallel()

		d := delivery
		d.Retention = nil
		dp := newFakeDataPlane()
		dp.scriptResult("edge-1", &dataplane.HeartbeatResult{Tasks: []dataplane.Delivery{d}})
		r, c := taskReconciler(t, issuing, dp, interceptor.Funcs{})

		_, err := r.Reconcile(t.Context(), siteRequest("edge-1"))
		require.NoError(t, err)

		require.Nil(t, getTask(t, c, id).Spec.Retention)
	})

	t.Run("a delivery whose Task exists leaves it untouched", func(t *testing.T) {
		t.Parallel()

		dp := newFakeDataPlane()
		dp.scriptResult("edge-1", &dataplane.HeartbeatResult{Tasks: []dataplane.Delivery{delivery}})
		existing := &v1alpha1.Task{
			Namespace: "tasks", Name: id,
			Spec: v1alpha1.TaskSpec{SiteName: "edge-1", Kind: "original", Manifest: `{}`},
		}
		r, c := taskReconciler(t, issuing, dp, interceptor.Funcs{}, existing)

		_, err := r.Reconcile(t.Context(), siteRequest("edge-1"))
		require.NoError(t, err)

		require.Equal(t, existing.Spec, getTask(t, c, id).Spec)
	})

	t.Run("deliveries are ignored when tasks are disabled", func(t *testing.T) {
		t.Parallel()

		dp := newFakeDataPlane()
		dp.scriptResult("edge-1", &dataplane.HeartbeatResult{Tasks: []dataplane.Delivery{delivery}})
		r, c := taskReconciler(t, issuing, dp, interceptor.Funcs{})
		setTasks(t, c, "edge-1", nil)

		_, err := r.Reconcile(t.Context(), siteRequest("edge-1"))
		require.NoError(t, err)

		var list v1alpha1.TaskList
		require.NoError(t, c.List(t.Context(), &list))
		require.Empty(t, list.Items)

		var site v1alpha1.Site
		require.NoError(t, c.Get(t.Context(), types.NamespacedName{Name: "edge-1"}, &site))
		require.Nil(t, meta.FindStatusCondition(site.Status.Conditions, v1alpha1.ConditionTasksDelivered))
	})

	t.Run("TasksDelivered recovers to True when a failed delivery is sent again and applied", func(t *testing.T) {
		t.Parallel()

		var failCreates atomic.Bool
		failCreates.Store(true)
		dp := newFakeDataPlane()
		dp.scriptResult("edge-1", &dataplane.HeartbeatResult{Tasks: []dataplane.Delivery{delivery}})
		r, c := taskReconciler(t, issuing, dp, interceptor.Funcs{
			Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
				if _, ok := obj.(*v1alpha1.Task); ok && failCreates.Load() {
					return errors.New("the API server is unavailable")
				}
				return c.Create(ctx, obj, opts...)
			},
		})

		_, err := r.Reconcile(t.Context(), siteRequest("edge-1"))
		require.NoError(t, err)

		var site v1alpha1.Site
		require.NoError(t, c.Get(t.Context(), types.NamespacedName{Name: "edge-1"}, &site))
		requireCondition(t, &site, v1alpha1.ConditionTasksDelivered, metav1.ConditionFalse, v1alpha1.ReasonDeliveryFailed)

		failCreates.Store(false)
		_, err = r.Reconcile(t.Context(), siteRequest("edge-1"))
		require.NoError(t, err)

		getTask(t, c, id)
		require.NoError(t, c.Get(t.Context(), types.NamespacedName{Name: "edge-1"}, &site))
		requireCondition(t, &site, v1alpha1.ConditionTasksDelivered, metav1.ConditionTrue, v1alpha1.ReasonDelivered)
	})

	t.Run("turning tasks off removes a TasksDelivered condition that was set", func(t *testing.T) {
		t.Parallel()

		dp := newFakeDataPlane()
		dp.scriptResult("edge-1", &dataplane.HeartbeatResult{Tasks: []dataplane.Delivery{delivery}})
		r, c := taskReconciler(t, issuing, dp, interceptor.Funcs{})

		_, err := r.Reconcile(t.Context(), siteRequest("edge-1"))
		require.NoError(t, err)

		var site v1alpha1.Site
		require.NoError(t, c.Get(t.Context(), types.NamespacedName{Name: "edge-1"}, &site))
		requireCondition(t, &site, v1alpha1.ConditionTasksDelivered, metav1.ConditionTrue, v1alpha1.ReasonDelivered)

		setTasks(t, c, "edge-1", nil)
		_, err = r.Reconcile(t.Context(), siteRequest("edge-1"))
		require.NoError(t, err)

		require.NoError(t, c.Get(t.Context(), types.NamespacedName{Name: "edge-1"}, &site))
		require.Nil(t, meta.FindStatusCondition(site.Status.Conditions, v1alpha1.ConditionTasksDelivered))
		requireCondition(t, &site, v1alpha1.ConditionTasksEnabled, metav1.ConditionFalse, v1alpha1.ReasonNotConfigured)
	})

	t.Run("a Task that can't be created is reported without failing the reconcile", func(t *testing.T) {
		t.Parallel()

		errCreate := errors.New("name is invalid")
		dp := newFakeDataPlane()
		dp.scriptResult("edge-1", &dataplane.HeartbeatResult{Tasks: []dataplane.Delivery{
			{ID: "bad", Kind: "noop", Manifest: []byte(`{}`)},
			delivery,
		}})
		r, c := taskReconciler(t, issuing, dp, interceptor.Funcs{
			Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
				if task, ok := obj.(*v1alpha1.Task); ok && task.Name == "bad" {
					return errCreate
				}
				return c.Create(ctx, obj, opts...)
			},
		})

		result, err := r.Reconcile(t.Context(), siteRequest("edge-1"))

		// An error would make controller-runtime back off for minutes, past
		// the heartbeat interval; redelivery is the retry.
		require.NoError(t, err)
		require.Equal(t, v1alpha1.DefaultHeartbeatInterval, result.RequeueAfter)
		getTask(t, c, id)

		var got v1alpha1.Site
		require.NoError(t, c.Get(t.Context(), types.NamespacedName{Name: "edge-1"}, &got))
		requireCondition(t, &got, v1alpha1.ConditionHeartbeating, metav1.ConditionTrue, v1alpha1.ReasonHeartbeating)
		requireCondition(t, &got, v1alpha1.ConditionReady, metav1.ConditionTrue, v1alpha1.ReasonHeartbeating)
		requireCondition(t, &got, v1alpha1.ConditionTasksDelivered, metav1.ConditionFalse, v1alpha1.ReasonDeliveryFailed)

		cond := meta.FindStatusCondition(got.Status.Conditions, v1alpha1.ConditionTasksDelivered)
		require.Equal(t, "1 of 2 task deliveries and cancellations failed; they are sent again", cond.Message)
		require.NotContains(t, cond.Message, errCreate.Error(), "the cause is only logged")
	})
}

func TestReconcilerCancelsTasks(t *testing.T) {
	t.Parallel()

	issuing := newIssuing(t)

	const id = "6f1c1d0e-3b5a-4c52-9a55-0a2f1d3c4b5e"
	task := func(site string) *v1alpha1.Task {
		return &v1alpha1.Task{
			Namespace: "tasks", Name: id,
			Spec: v1alpha1.TaskSpec{SiteName: site, Kind: "noop", Manifest: `{}`},
		}
	}

	t.Run("a cancellation sets spec.cancel on the Site's Task", func(t *testing.T) {
		t.Parallel()

		dp := newFakeDataPlane()
		dp.scriptResult("edge-1", &dataplane.HeartbeatResult{Cancel: []string{id}})
		r, c := taskReconciler(t, issuing, dp, interceptor.Funcs{}, task("edge-1"))

		_, err := r.Reconcile(t.Context(), siteRequest("edge-1"))
		require.NoError(t, err)

		require.True(t, getTask(t, c, id).Spec.Cancel)
	})

	t.Run("a cancellation for an unknown Task is ignored", func(t *testing.T) {
		t.Parallel()

		dp := newFakeDataPlane()
		dp.scriptResult("edge-1", &dataplane.HeartbeatResult{Cancel: []string{id}})
		r, _ := taskReconciler(t, issuing, dp, interceptor.Funcs{})

		_, err := r.Reconcile(t.Context(), siteRequest("edge-1"))
		require.NoError(t, err)
	})

	t.Run("a cancellation leaves another Site's Task alone", func(t *testing.T) {
		t.Parallel()

		dp := newFakeDataPlane()
		dp.scriptResult("edge-1", &dataplane.HeartbeatResult{Cancel: []string{id}})
		r, c := taskReconciler(t, issuing, dp, interceptor.Funcs{}, task("edge-2"))

		_, err := r.Reconcile(t.Context(), siteRequest("edge-1"))
		require.NoError(t, err)

		require.False(t, getTask(t, c, id).Spec.Cancel)
	})

	t.Run("a Task that can't be cancelled is reported without failing the reconcile", func(t *testing.T) {
		t.Parallel()

		errPatch := errors.New("the API server refused the patch")
		dp := newFakeDataPlane()
		dp.scriptResult("edge-1", &dataplane.HeartbeatResult{Cancel: []string{id}})
		r, c := taskReconciler(t, issuing, dp, interceptor.Funcs{
			Patch: func(context.Context, client.WithWatch, client.Object, client.Patch, ...client.PatchOption) error {
				return errPatch
			},
		}, task("edge-1"))

		result, err := r.Reconcile(t.Context(), siteRequest("edge-1"))

		require.NoError(t, err)
		require.Equal(t, v1alpha1.DefaultHeartbeatInterval, result.RequeueAfter)

		var got v1alpha1.Site
		require.NoError(t, c.Get(t.Context(), types.NamespacedName{Name: "edge-1"}, &got))
		requireCondition(t, &got, v1alpha1.ConditionHeartbeating, metav1.ConditionTrue, v1alpha1.ReasonHeartbeating)
		requireCondition(t, &got, v1alpha1.ConditionTasksDelivered, metav1.ConditionFalse, v1alpha1.ReasonDeliveryFailed)
	})
}

func TestReconcilerDeliversTasksThroughTheAPIServer(t *testing.T) {
	t.Parallel()

	issuing := newIssuing(t)

	const (
		image       = "busybox@sha256:0000000000000000000000000000000000000000000000000000000000000000"
		newID       = "0b9d5a52-6b3f-4a51-8d0e-6a1d8d6a7a11"
		cancelledID = "7c2e6b63-7c40-4b62-9e1f-7b2e9e7b8b22"
	)

	// The manager's reconciler runs against the real API server, so this
	// also proves the Task CRD accepts what the reconciler writes.
	require.NoError(t, k8sClient.Create(t.Context(), &v1alpha1.Task{
		Namespace: taskNamespace, Name: cancelledID,
		Spec: v1alpha1.TaskSpec{SiteName: "task-site", Kind: "noop", Manifest: `{}`},
	}))

	retention := time.Hour
	fakeDP.scriptResult("task-site", &dataplane.HeartbeatResult{
		Tasks: []dataplane.Delivery{{
			ID: newID, Kind: "noop", Manifest: []byte(`{"image":"busybox"}`),
			Permissions: []dataplane.Permission{{Verb: "get", Resource: "pods"}},
			Retention:   &retention,
		}},
		Cancel: []string{cancelledID},
	})
	createSecret(t, "task-site-tls", issuing.IssueSite(t, "acmeco", "task-site"))
	site := &v1alpha1.Site{
		Name: "task-site",
		Spec: v1alpha1.SiteSpec{
			CredentialsSecretName: "task-site-tls",
			Tasks:                 &v1alpha1.SiteTasks{ServiceAccountName: "runner", AllowedImages: []string{image}},
		},
	}
	require.NoError(t, k8sClient.Create(t.Context(), site))
	t.Cleanup(func() { _ = k8sClient.Delete(context.Background(), site) })

	got := waitForCondition(t, "task-site", v1alpha1.ConditionTasksEnabled, metav1.ConditionTrue, v1alpha1.ReasonTasksEnabled)
	requireCondition(t, got, v1alpha1.ConditionReady, metav1.ConditionTrue, v1alpha1.ReasonHeartbeating)

	var created, cancelled v1alpha1.Task
	require.Eventually(t, func() bool {
		return k8sClient.Get(t.Context(), types.NamespacedName{Namespace: taskNamespace, Name: newID}, &created) == nil &&
			k8sClient.Get(t.Context(), types.NamespacedName{Namespace: taskNamespace, Name: cancelledID}, &cancelled) == nil &&
			cancelled.Spec.Cancel
	}, 10*time.Second, 50*time.Millisecond)
	require.Equal(t, "task-site", created.Spec.SiteName)
	require.Equal(t, `{"image":"busybox"}`, created.Spec.Manifest)
	require.Equal(t, []v1alpha1.TaskPermission{{Verb: "get", Resource: "pods"}}, created.Spec.Permissions)
	require.Equal(t, &metav1.Duration{Duration: time.Hour}, created.Spec.Retention)

	calls := fakeDP.heartbeatsFor("task-site")
	require.NotEmpty(t, calls)
	require.Equal(t, dataplane.HeartbeatTasks{Enabled: true, AllowedImages: []string{image}}, calls[0].tasks)
}

// setTasks sets spec.tasks on the named Site.
func setTasks(t *testing.T, c client.Client, name string, tasks *v1alpha1.SiteTasks) {
	t.Helper()

	var site v1alpha1.Site
	require.NoError(t, c.Get(t.Context(), types.NamespacedName{Name: name}, &site))
	site.Spec.Tasks = tasks
	require.NoError(t, c.Update(t.Context(), &site))
}

// taskReconciler returns a reconciler for Site edge-1 with tasks enabled in
// namespace "tasks", over a fake client holding objs.
func taskReconciler(t *testing.T, issuing *identitytest.CA, dp sites.DataPlane, funcs interceptor.Funcs,
	objs ...client.Object) (*sites.Reconciler, client.WithWatch) {
	t.Helper()

	base := fakeClient(t, "edge-1", 30*time.Second, issuing.IssueSite(t, "acmeco", "edge-1"), interceptor.Funcs{})
	for _, obj := range objs {
		require.NoError(t, base.Create(t.Context(), obj))
	}
	setTasks(t, base, "edge-1", &v1alpha1.SiteTasks{ServiceAccountName: "runner", AllowedImages: []string{"busybox"}})

	c := interceptor.NewClient(base, funcs)
	return &sites.Reconciler{Client: c, Scheme: c.Scheme(), DataPlane: dp, Namespace: namespace,
		TaskNamespace: "tasks"}, c
}

// getTask returns the Task named id in the "tasks" namespace.
func getTask(t *testing.T, c client.Client, id string) *v1alpha1.Task {
	t.Helper()

	var task v1alpha1.Task
	require.NoError(t, c.Get(t.Context(), types.NamespacedName{Namespace: "tasks", Name: id}, &task))
	return &task
}

// createSite creates a Site using the named Secret, deleted when the test
// ends.
func createSite(t *testing.T, name, secretName string) *v1alpha1.Site {
	t.Helper()

	site := &v1alpha1.Site{
		Name: name,
		Spec: v1alpha1.SiteSpec{CredentialsSecretName: secretName},
	}
	require.NoError(t, k8sClient.Create(t.Context(), site))
	t.Cleanup(func() { _ = k8sClient.Delete(context.Background(), site) })

	return site
}

// createSecret creates a kubernetes.io/tls Secret holding cert.
func createSecret(t *testing.T, name string, cert tls.Certificate) {
	t.Helper()

	certPEM, keyPEM := identitytest.KeyPairPEM(t, cert)
	createSecretData(t, name, map[string][]byte{corev1.TLSCertKey: certPEM, corev1.TLSPrivateKeyKey: keyPEM})
}

// createSecretData creates a Secret with data in the operator's namespace,
// deleted when the test ends.
func createSecretData(t *testing.T, name string, data map[string][]byte) {
	t.Helper()

	secret := &corev1.Secret{
		Namespace: namespace, Name: name,
		Type: corev1.SecretTypeOpaque,
		Data: data,
	}
	require.NoError(t, k8sClient.Create(t.Context(), secret))
	t.Cleanup(func() { _ = k8sClient.Delete(context.Background(), secret) })
}

// credentials parses cert as the data plane would return it from a renewal.
func credentials(t *testing.T, cert tls.Certificate) *dataplane.Credentials {
	t.Helper()

	certPEM, keyPEM := identitytest.KeyPairPEM(t, cert)
	creds, err := dataplane.ParseCredentials(certPEM, keyPEM, "")
	require.NoError(t, err)
	return creds
}

// dueForRenewal issues a certificate for site that's past its renewal point
// but not expired.
func dueForRenewal(t *testing.T, issuing *identitytest.CA, site string) tls.Certificate {
	t.Helper()

	start := time.Now().Add(-150 * time.Minute)
	return issuing.IssueSiteValidFor(t, "acmeco", site, start, start.Add(3*time.Hour))
}

// fakeClient returns a fake API client holding a Site named site with the
// given interval and a Secret holding cert, with funcs intercepting calls.
func fakeClient(t *testing.T, site string, interval time.Duration, cert tls.Certificate, funcs interceptor.Funcs) client.WithWatch {
	t.Helper()

	certPEM, keyPEM := identitytest.KeyPairPEM(t, cert)
	return fake.NewClientBuilder().
		WithScheme(k8sClient.Scheme()).
		WithStatusSubresource(&v1alpha1.Site{}).
		WithObjects(
			&v1alpha1.Site{
				Name: site,
				Spec: v1alpha1.SiteSpec{
					CredentialsSecretName: site + "-tls",
					HeartbeatInterval:     &metav1.Duration{Duration: interval},
				},
			},
			&corev1.Secret{
				Namespace: namespace, Name: site + "-tls",
				Data: map[string][]byte{corev1.TLSCertKey: certPEM, corev1.TLSPrivateKeyKey: keyPEM},
			},
		).
		WithInterceptorFuncs(funcs).
		Build()
}

// siteRequest is the reconcile request for the named Site.
func siteRequest(name string) ctrl.Request {
	return ctrl.Request{Name: name}
}

// waitForCondition waits until the named Site has the condition with the
// given status and reason, and returns the Site.
func waitForCondition(t *testing.T, name, condType string, want metav1.ConditionStatus, reason string) *v1alpha1.Site {
	t.Helper()

	var site v1alpha1.Site
	require.Eventually(t, func() bool {
		if err := k8sClient.Get(t.Context(), types.NamespacedName{Name: name}, &site); err != nil {
			return false
		}
		c := meta.FindStatusCondition(site.Status.Conditions, condType)
		return c != nil && c.Status == want && c.Reason == reason
	}, 10*time.Second, 50*time.Millisecond, "site %s never had %s=%s (%s); conditions: %+v",
		name, condType, want, reason, site.Status.Conditions)

	return &site
}

// requireCondition asserts site has the condition with the given status and
// reason.
func requireCondition(t *testing.T, site *v1alpha1.Site, condType string, want metav1.ConditionStatus, reason string) {
	t.Helper()

	c := meta.FindStatusCondition(site.Status.Conditions, condType)
	require.NotNil(t, c, "no %s condition; conditions: %+v", condType, site.Status.Conditions)
	require.Equal(t, want, c.Status, "%s: %+v", condType, c)
	require.Equal(t, reason, c.Reason, "%s: %+v", condType, c)
}

// readyMessage returns the message on site's Ready condition.
func readyMessage(site *v1alpha1.Site) string {
	if c := meta.FindStatusCondition(site.Status.Conditions, v1alpha1.ConditionReady); c != nil {
		return c.Message
	}
	return ""
}

// newIssuing returns an issuing CA for the test's site certificates. The fake
// data plane never verifies chains, so any CA will do.
func newIssuing(t *testing.T) *identitytest.CA {
	t.Helper()

	return identitytest.NewRoot(t, "root").NewIssuingCA(t, "issuing")
}

func TestReconcilerRelaysSiteHealth(t *testing.T) {
	t.Parallel()

	issuing := newIssuing(t)
	createSecret(t, "health-site-tls", issuing.IssueSite(t, "acmeco", "health-site"))
	site := &v1alpha1.Site{
		Name: "health-site",
		Spec: v1alpha1.SiteSpec{
			CredentialsSecretName: "health-site-tls",
			Temporal:              &v1alpha1.SiteTemporal{HostPort: "t:7233"},
			Monitoring:            &v1alpha1.SiteMonitoring{Enabled: true},
		},
	}
	require.NoError(t, k8sClient.Create(t.Context(), site))
	t.Cleanup(func() { _ = k8sClient.Delete(context.Background(), site) })

	sh := &v1alpha1.SiteHealth{Name: site.Name}
	require.NoError(t, controllerutil.SetControllerReference(site, sh, k8sClient.Scheme()))
	require.NoError(t, k8sClient.Create(t.Context(), sh))
	t.Cleanup(func() { _ = k8sClient.Delete(context.Background(), sh) })
	observed := metav1.Now()
	sh.Status = v1alpha1.SiteHealthStatus{ObservedTime: &observed, Checks: []v1alpha1.SiteHealthCheck{
		{Name: "frontend", State: "HEALTHY", Reason: "frontend is answering", LastTransitionTime: observed},
	}}
	require.NoError(t, k8sClient.Status().Update(t.Context(), sh))

	got := waitForCondition(t, site.Name, v1alpha1.ConditionMonitoring, metav1.ConditionTrue,
		v1alpha1.ReasonMonitorReporting)
	requireCondition(t, got, v1alpha1.ConditionReady, metav1.ConditionTrue, v1alpha1.ReasonHeartbeating)

	require.Eventually(t, func() bool {
		for _, c := range fakeDP.heartbeatsFor(site.Name) {
			if c.health != nil && len(c.health.Checks) == 1 && c.health.Checks[0].Name == "frontend" &&
				c.health.Checks[0].State == sitehealth.Healthy {
				return true
			}
		}
		return false
	}, 10*time.Second, 50*time.Millisecond, "no heartbeat carried the site's health")
}

func TestReconcilerMonitoringCondition(t *testing.T) {
	t.Parallel()

	monitoredSite := func(t *testing.T, name string, observedAgo time.Duration) *v1alpha1.Site {
		t.Helper()

		createSecret(t, name+"-tls", newIssuing(t).IssueSite(t, "acmeco", name))
		site := &v1alpha1.Site{
			Name: name,
			Spec: v1alpha1.SiteSpec{
				CredentialsSecretName: name + "-tls",
				Temporal:              &v1alpha1.SiteTemporal{HostPort: "t:7233"},
				Monitoring:            &v1alpha1.SiteMonitoring{Enabled: true},
			},
		}
		require.NoError(t, k8sClient.Create(t.Context(), site))
		t.Cleanup(func() { _ = k8sClient.Delete(context.Background(), site) })

		sh := &v1alpha1.SiteHealth{Name: name}
		require.NoError(t, controllerutil.SetControllerReference(site, sh, k8sClient.Scheme()))
		require.NoError(t, k8sClient.Create(t.Context(), sh))
		t.Cleanup(func() { _ = k8sClient.Delete(context.Background(), sh) })
		observed := metav1.NewTime(time.Now().Add(-observedAgo))
		sh.Status = v1alpha1.SiteHealthStatus{ObservedTime: &observed, Checks: []v1alpha1.SiteHealthCheck{
			{Name: "frontend", State: "HEALTHY", LastTransitionTime: observed},
		}}
		require.NoError(t, k8sClient.Status().Update(t.Context(), sh))
		return site
	}

	t.Run("a stale SiteHealth still heartbeats, relaying the monitor as stale", func(t *testing.T) {
		t.Parallel()

		site := monitoredSite(t, "stale-health", 5*time.Minute)
		got := waitForCondition(t, site.Name, v1alpha1.ConditionMonitoring, metav1.ConditionFalse,
			v1alpha1.ReasonMonitorStale)
		requireCondition(t, got, v1alpha1.ConditionHeartbeating, metav1.ConditionTrue, v1alpha1.ReasonHeartbeating)
		require.Eventually(t, func() bool {
			for _, c := range fakeDP.heartbeatsFor(site.Name) {
				if c.health != nil && c.health.Checks[0].Reason == "monitor stale" {
					return true
				}
			}
			return false
		}, 10*time.Second, 50*time.Millisecond)
	})

	t.Run("turning monitoring off removes the condition", func(t *testing.T) {
		t.Parallel()

		site := monitoredSite(t, "monitoring-turned-off", 0)
		waitForCondition(t, site.Name, v1alpha1.ConditionMonitoring, metav1.ConditionTrue,
			v1alpha1.ReasonMonitorReporting)

		require.Eventually(t, func() bool {
			var cur v1alpha1.Site
			if err := k8sClient.Get(t.Context(), client.ObjectKeyFromObject(site), &cur); err != nil {
				return false
			}
			cur.Spec.Monitoring.Enabled = false
			return k8sClient.Update(t.Context(), &cur) == nil
		}, 10*time.Second, 50*time.Millisecond)
		require.Eventually(t, func() bool {
			var cur v1alpha1.Site
			return k8sClient.Get(t.Context(), client.ObjectKeyFromObject(site), &cur) == nil &&
				meta.FindStatusCondition(cur.Status.Conditions, v1alpha1.ConditionMonitoring) == nil
		}, 10*time.Second, 50*time.Millisecond)
	})

	t.Run("credentials that break remove the condition, since no heartbeat relays anything", func(t *testing.T) {
		t.Parallel()

		site := monitoredSite(t, "creds-break", 0)
		waitForCondition(t, site.Name, v1alpha1.ConditionMonitoring, metav1.ConditionTrue,
			v1alpha1.ReasonMonitorReporting)

		secret := &corev1.Secret{Namespace: namespace, Name: site.Spec.CredentialsSecretName}
		require.NoError(t, k8sClient.Delete(t.Context(), secret))
		got := waitForCondition(t, site.Name, v1alpha1.ConditionReady, metav1.ConditionFalse,
			v1alpha1.ReasonCredentialsInvalid)
		require.Nil(t, meta.FindStatusCondition(got.Status.Conditions, v1alpha1.ConditionMonitoring))
	})
}
