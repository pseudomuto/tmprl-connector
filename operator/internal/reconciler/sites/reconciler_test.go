package sites_test

import (
	"context"
	"crypto/tls"
	"encoding/pem"
	"errors"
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

	"github.com/pseudomuto/tmprl-connector/internal/identity/identitytest"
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
