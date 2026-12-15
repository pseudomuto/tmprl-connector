package temporalclusters_test

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/pseudomuto/tmprl-connector/operator/api/v1alpha1"
	"github.com/pseudomuto/tmprl-connector/operator/internal/clusters/pki"
	"github.com/pseudomuto/tmprl-connector/operator/internal/reconciler/temporalclusters"
)

const (
	clusterName = "tc"
	dbSecret    = "temporal-db"
)

var (
	serverImage = "temporalio/server@sha256:" + strings.Repeat("a", 64)
	toolsImage  = "temporalio/admin-tools@sha256:" + strings.Repeat("b", 64)
	uiImage     = "temporalio/ui@sha256:" + strings.Repeat("c", 64)
)

func TestReconcilerRefusals(t *testing.T) {
	t.Parallel()

	t.Run("a cluster for a missing Site is refused", func(t *testing.T) {
		t.Parallel()

		ns := "tc-missing-site"
		tc := newCluster(ns, "no-such-site")
		require.NoError(t, k8sClient.Create(t.Context(), tc))

		waitForCondition(t, ns, v1alpha1.ConditionAccepted, metav1.ConditionFalse, v1alpha1.ReasonSiteNotFound)
	})

	t.Run("a cluster outside its Site's limits creates nothing", func(t *testing.T) {
		t.Parallel()

		ns := "tc-over-limit"
		createSite(t, ns)
		tc := newCluster(ns, "site-"+ns)
		tc.Spec.Replicas.History = 3
		require.NoError(t, k8sClient.Create(t.Context(), tc))

		waitForCondition(t, ns, v1alpha1.ConditionAccepted, metav1.ConditionFalse, v1alpha1.ReasonReplicasOverLimit)

		var secrets corev1.SecretList
		require.NoError(t, k8sClient.List(t.Context(), &secrets, client.InNamespace(ns)))
		require.Empty(t, secrets.Items)
	})

	t.Run("a cluster outside the managed namespaces is ignored", func(t *testing.T) {
		t.Parallel()

		createSite(t, unmanagedNamespace)
		tc := newCluster(unmanagedNamespace, "site-"+unmanagedNamespace)
		require.NoError(t, k8sClient.Create(t.Context(), tc))

		require.Never(t, func() bool {
			var got v1alpha1.TemporalCluster
			if err := k8sClient.Get(t.Context(), key(unmanagedNamespace), &got); err != nil {
				return true
			}
			var secrets corev1.SecretList
			if err := k8sClient.List(t.Context(), &secrets, client.InNamespace(unmanagedNamespace)); err != nil {
				return true
			}
			return len(got.Status.Conditions) > 0 || len(secrets.Items) > 0
		}, time.Second, 50*time.Millisecond)
	})
}

func TestReconcilerCertificates(t *testing.T) {
	t.Parallel()

	t.Run("the CA is created once and survives later reconciles", func(t *testing.T) {
		t.Parallel()

		ns := "tc-ca-once"
		createSite(t, ns)
		require.NoError(t, k8sClient.Create(t.Context(), newCluster(ns, "site-"+ns)))

		var first corev1.Secret
		require.Eventually(t, func() bool {
			return k8sClient.Get(t.Context(), types.NamespacedName{Namespace: ns, Name: "tc-ca"}, &first) == nil
		}, 10*time.Second, 50*time.Millisecond)
		require.Equal(t, corev1.SecretTypeTLS, first.Type)

		for i := range 3 {
			poke(t, ns, i)
		}

		require.Never(t, func() bool {
			var got corev1.Secret
			err := k8sClient.Get(t.Context(), types.NamespacedName{Namespace: ns, Name: "tc-ca"}, &got)
			return err != nil || !bytes.Equal(got.Data[corev1.TLSPrivateKeyKey], first.Data[corev1.TLSPrivateKeyKey]) ||
				!bytes.Equal(got.Data[corev1.TLSCertKey], first.Data[corev1.TLSCertKey])
		}, time.Second, 50*time.Millisecond)
	})

	t.Run("an existing CA is kept and leaves it didn't sign are reissued", func(t *testing.T) {
		t.Parallel()

		ns := "tc-ca-existing"
		createSite(t, ns)

		ca, err := pki.NewCA("tc", time.Now())
		require.NoError(t, err)
		caCert, caKey, err := ca.PEM()
		require.NoError(t, err)
		createTLSSecret(t, ns, "tc-ca", caCert, caKey, nil, true)

		other, err := pki.NewCA("other", time.Now())
		require.NoError(t, err)
		foreignCert, foreignKey, err := other.Issue(pki.Leaf{CommonName: "x", DNSNames: []string{"x"}, Server: true}, time.Now())
		require.NoError(t, err)
		createTLSSecret(t, ns, "tc-frontend-tls", foreignCert, foreignKey, caCert, true)

		require.NoError(t, k8sClient.Create(t.Context(), newCluster(ns, "site-"+ns)))

		require.Eventually(t, func() bool {
			for _, name := range []string{"tc-frontend-tls", "tc-internode", "tc-ui-tls"} {
				var s corev1.Secret
				if err := k8sClient.Get(t.Context(), types.NamespacedName{Namespace: ns, Name: name}, &s); err != nil ||
					!ca.Signed(s.Data[corev1.TLSCertKey], time.Now()) || !bytes.Equal(s.Data["ca.crt"], caCert) {
					return false
				}
			}
			return true
		}, 10*time.Second, 50*time.Millisecond)

		var got corev1.Secret
		require.NoError(t, k8sClient.Get(t.Context(), types.NamespacedName{Namespace: ns, Name: "tc-ca"}, &got))
		require.Equal(t, caKey, got.Data[corev1.TLSPrivateKeyKey])
		require.Equal(t, caCert, got.Data[corev1.TLSCertKey])
	})
}

func TestReconcilerSchema(t *testing.T) {
	t.Parallel()

	t.Run("a database Secret missing a key is named and stops before the schema Job", func(t *testing.T) {
		t.Parallel()

		ns := "tc-db-secret"
		createSite(t, ns)
		createDatabaseSecret(t, ns, "port")
		require.NoError(t, k8sClient.Create(t.Context(), newCluster(ns, "site-"+ns)))

		got := waitForCondition(t, ns, v1alpha1.ConditionSchemaReady, metav1.ConditionFalse, v1alpha1.ReasonDatabaseSecretInvalid)
		require.Contains(t, meta.FindStatusCondition(got.Status.Conditions, v1alpha1.ConditionSchemaReady).Message, `"port"`)

		requireNone(t, ns, &batchv1.JobList{}, &corev1.ConfigMapList{})
	})

	t.Run("a missing database Secret is named and stops before the schema Job", func(t *testing.T) {
		t.Parallel()

		ns := "tc-db-missing"
		createSite(t, ns)
		require.NoError(t, k8sClient.Create(t.Context(), newCluster(ns, "site-"+ns)))

		got := waitForCondition(t, ns, v1alpha1.ConditionSchemaReady, metav1.ConditionFalse, v1alpha1.ReasonDatabaseSecretInvalid)
		require.Contains(t, meta.FindStatusCondition(got.Status.Conditions, v1alpha1.ConditionSchemaReady).Message, `"temporal-db"`)
		requireNone(t, ns, &batchv1.JobList{}, &corev1.ConfigMapList{})
	})

	t.Run("services wait for the schema Job", func(t *testing.T) {
		t.Parallel()

		ns := "tc-schema-wait"
		createSite(t, ns)
		createDatabaseSecret(t, ns, "")
		require.NoError(t, k8sClient.Create(t.Context(), newCluster(ns, "site-"+ns)))

		waitForCondition(t, ns, v1alpha1.ConditionSchemaReady, metav1.ConditionFalse, v1alpha1.ReasonSchemaRunning)

		requireNone(t, ns, &appsv1.DeploymentList{}, &corev1.ServiceList{})

		finishJob(t, ns, batchv1.JobComplete)

		require.Eventually(t, func() bool {
			var deployments appsv1.DeploymentList
			var services corev1.ServiceList
			return k8sClient.List(t.Context(), &deployments, client.InNamespace(ns)) == nil && len(deployments.Items) == 5 &&
				k8sClient.List(t.Context(), &services, client.InNamespace(ns)) == nil && len(services.Items) == 6
		}, 10*time.Second, 50*time.Millisecond)
	})

	t.Run("a failed schema Job is reported by name", func(t *testing.T) {
		t.Parallel()

		ns := "tc-schema-failed"
		createSite(t, ns)
		createDatabaseSecret(t, ns, "")
		require.NoError(t, k8sClient.Create(t.Context(), newCluster(ns, "site-"+ns)))

		waitForCondition(t, ns, v1alpha1.ConditionSchemaReady, metav1.ConditionFalse, v1alpha1.ReasonSchemaRunning)
		finishJob(t, ns, batchv1.JobFailed)

		got := waitForCondition(t, ns, v1alpha1.ConditionSchemaReady, metav1.ConditionFalse, v1alpha1.ReasonSchemaFailed)
		require.Contains(t, meta.FindStatusCondition(got.Status.Conditions, v1alpha1.ConditionSchemaReady).Message, "tc-schema-1-31-1")
		requireNone(t, ns, &appsv1.DeploymentList{}, &corev1.ServiceList{})
	})
}

func TestReconcilerOwnership(t *testing.T) {
	t.Parallel()

	t.Run("every created object has no owner references", func(t *testing.T) {
		t.Parallel()

		ns := "tc-no-owners"
		buildCluster(t, ns)

		for _, obj := range listAll(t, ns) {
			require.Empty(t, obj.GetOwnerReferences(), "%T %s", obj, obj.GetName())
			require.Equal(t, clusterName, obj.GetLabels()["tmprl.pseudomuto.com/cluster"], "%T %s", obj, obj.GetName())
		}
	})

	t.Run("deleting the TemporalCluster leaves its objects", func(t *testing.T) {
		t.Parallel()

		ns := "tc-delete"
		tc := buildCluster(t, ns)
		before := len(listAll(t, ns))
		require.Positive(t, before)

		require.NoError(t, k8sClient.Delete(t.Context(), tc))
		require.Eventually(t, func() bool {
			return k8sClient.Get(t.Context(), key(ns), &v1alpha1.TemporalCluster{}) != nil
		}, 10*time.Second, 50*time.Millisecond)

		require.Never(t, func() bool {
			got, err := listObjects(context.Background(), ns)
			return err != nil || len(got) != before
		}, time.Second, 50*time.Millisecond)
	})
}

func TestReconcilerAuthority(t *testing.T) {
	t.Parallel()

	refused := func(t *testing.T, ns string, reason string) {
		t.Helper()

		waitForCondition(t, ns, v1alpha1.ConditionAccepted, metav1.ConditionFalse, reason)
		requireNone(t, ns, &corev1.SecretList{}, &corev1.ConfigMapList{}, &corev1.ServiceList{},
			&appsv1.DeploymentList{}, &batchv1.JobList{})
	}

	t.Run("a cluster whose Site has no clusters is refused", func(t *testing.T) {
		t.Parallel()

		ns := "tc-no-clusters"
		createSite(t, ns)
		var site v1alpha1.Site
		require.NoError(t, k8sClient.Get(t.Context(), types.NamespacedName{Name: "site-" + ns}, &site))
		site.Spec.Clusters = nil
		require.NoError(t, k8sClient.Update(t.Context(), &site))
		require.NoError(t, k8sClient.Create(t.Context(), newCluster(ns, "site-"+ns)))

		refused(t, ns, v1alpha1.ReasonClustersDisabled)
	})

	t.Run("a cluster in a namespace its Site doesn't list is refused", func(t *testing.T) {
		t.Parallel()

		ns := "tc-unlisted"
		createSite(t, "elsewhere-"+ns)
		require.NoError(t, k8sClient.Create(t.Context(), newCluster(ns, "site-elsewhere-"+ns)))

		refused(t, ns, v1alpha1.ReasonNamespaceNotOwned)
	})

	t.Run("a cluster in a namespace an older Site owns is refused", func(t *testing.T) {
		t.Parallel()

		ns := "tc-older-owner"
		// The claiming Site is created first and has the lowest name, so
		// both the creation time and the name tiebreak make it the owner.
		owner := &v1alpha1.Site{
			Name: "aaa-older-" + ns,
			Spec: v1alpha1.SiteSpec{
				CredentialsSecretName: "unused",
				Clusters: &v1alpha1.SiteClusters{
					Namespaces:    []string{ns},
					AllowedImages: []string{serverImage, toolsImage, uiImage},
					MaxReplicas:   v1alpha1.ClusterReplicas{Frontend: 2, History: 2, Matching: 2, Worker: 2},
				},
			},
		}
		require.NoError(t, k8sClient.Create(t.Context(), owner))
		t.Cleanup(func() { _ = k8sClient.Delete(context.Background(), owner) })

		// Creation times have one-second precision: wait for the next
		// second so the cluster's Site is strictly younger.
		require.Eventually(t, func() bool {
			return time.Now().Unix() > owner.CreationTimestamp.Unix()
		}, 5*time.Second, 50*time.Millisecond)
		createSite(t, ns)
		require.NoError(t, k8sClient.Create(t.Context(), newCluster(ns, "site-"+ns)))

		refused(t, ns, v1alpha1.ReasonNamespaceNotOwned)
	})

	t.Run("a built cluster that loses ownership is frozen", func(t *testing.T) {
		t.Parallel()

		ns := "tc-frozen"
		buildCluster(t, ns)
		before := snapshot(t, ns)
		require.Positive(t, len(before))

		var site v1alpha1.Site
		require.NoError(t, k8sClient.Get(t.Context(), types.NamespacedName{Name: "site-" + ns}, &site))
		site.Spec.Clusters = nil
		require.NoError(t, k8sClient.Update(t.Context(), &site))

		waitForCondition(t, ns, v1alpha1.ConditionAccepted, metav1.ConditionFalse, v1alpha1.ReasonClustersDisabled)
		require.Never(t, func() bool {
			got, err := listObjects(context.Background(), ns)
			if err != nil || len(got) != len(before) {
				return true
			}
			for _, obj := range got {
				if before[objectKey(obj)] != obj.GetResourceVersion() {
					return true
				}
			}
			return false
		}, time.Second, 50*time.Millisecond)
	})
}

func TestReconcilerLeaves(t *testing.T) {
	t.Parallel()

	t.Run("a valid leaf is kept across reconciles", func(t *testing.T) {
		t.Parallel()

		ns := "tc-leaf-kept"
		createSite(t, ns)
		require.NoError(t, k8sClient.Create(t.Context(), newCluster(ns, "site-"+ns)))

		name := types.NamespacedName{Namespace: ns, Name: "tc-frontend-tls"}
		var first corev1.Secret
		require.Eventually(t, func() bool {
			return k8sClient.Get(t.Context(), name, &first) == nil && len(first.Data[corev1.TLSCertKey]) > 0
		}, 10*time.Second, 50*time.Millisecond)

		for i := range 3 {
			poke(t, ns, i)
		}

		require.Never(t, func() bool {
			var got corev1.Secret
			return k8sClient.Get(context.Background(), name, &got) != nil ||
				!bytes.Equal(got.Data[corev1.TLSCertKey], first.Data[corev1.TLSCertKey]) ||
				!bytes.Equal(got.Data[corev1.TLSPrivateKeyKey], first.Data[corev1.TLSPrivateKeyKey])
		}, time.Second, 50*time.Millisecond)
	})

	t.Run("a foreign Secret with a leaf's name is not replaced", func(t *testing.T) {
		t.Parallel()

		ns := "tc-conflict-secret"
		createSite(t, ns)
		createDatabaseSecret(t, ns, "")
		foreign := &corev1.Secret{Name: "tc-frontend-tls", Namespace: ns, Data: map[string][]byte{"mine": []byte("keep")}}
		require.NoError(t, k8sClient.Create(t.Context(), foreign))
		require.NoError(t, k8sClient.Create(t.Context(), newCluster(ns, "site-"+ns)))

		got := waitForCondition(t, ns, v1alpha1.ConditionReady, metav1.ConditionFalse, v1alpha1.ReasonNameConflict)
		msg := meta.FindStatusCondition(got.Status.Conditions, v1alpha1.ConditionReady).Message
		require.Contains(t, msg, "Secret")
		require.Contains(t, msg, "tc-frontend-tls")

		var after corev1.Secret
		require.NoError(t, k8sClient.Get(t.Context(), types.NamespacedName{Namespace: ns, Name: "tc-frontend-tls"}, &after))
		require.Equal(t, map[string][]byte{"mine": []byte("keep")}, after.Data)
		require.Empty(t, after.Labels)
	})
}

func TestReconcilerNameConflicts(t *testing.T) {
	t.Parallel()

	t.Run("an object another cluster owns is not taken over", func(t *testing.T) {
		t.Parallel()

		ns := "tc-conflict-config"
		createSite(t, ns)
		createDatabaseSecret(t, ns, "")
		other := &corev1.ConfigMap{
			Name: "tc-config", Namespace: ns,
			Labels: map[string]string{"tmprl.pseudomuto.com/cluster": "someone-else"},
			Data:   map[string]string{"config.yaml": "theirs"},
		}
		require.NoError(t, k8sClient.Create(t.Context(), other))
		require.NoError(t, k8sClient.Create(t.Context(), newCluster(ns, "site-"+ns)))

		got := waitForCondition(t, ns, v1alpha1.ConditionReady, metav1.ConditionFalse, v1alpha1.ReasonNameConflict)
		msg := meta.FindStatusCondition(got.Status.Conditions, v1alpha1.ConditionReady).Message
		require.Contains(t, msg, "ConfigMap")
		require.Contains(t, msg, "tc-config")

		var after corev1.ConfigMap
		require.NoError(t, k8sClient.Get(t.Context(), types.NamespacedName{Namespace: ns, Name: "tc-config"}, &after))
		require.Equal(t, map[string]string{"config.yaml": "theirs"}, after.Data)
		require.Equal(t, other.ResourceVersion, after.ResourceVersion)
	})

	t.Run("clusters a and a-dynamic in one namespace both build", func(t *testing.T) {
		t.Parallel()

		ns := "tc-two-clusters"
		createSite(t, ns)
		createDatabaseSecret(t, ns, "")
		for _, name := range []string{"a", "a-dynamic"} {
			tc := newCluster(ns, "site-"+ns)
			tc.Name = name
			require.NoError(t, k8sClient.Create(t.Context(), tc))
			finishJobNamed(t, ns, name+"-schema-1-31-1", batchv1.JobComplete)
		}

		require.Eventually(t, func() bool {
			var deployments appsv1.DeploymentList
			return k8sClient.List(t.Context(), &deployments, client.InNamespace(ns)) == nil && len(deployments.Items) == 10
		}, 10*time.Second, 50*time.Millisecond)

		for _, name := range []string{"a", "a-dynamic"} {
			var tc v1alpha1.TemporalCluster
			require.NoError(t, k8sClient.Get(t.Context(), types.NamespacedName{Namespace: ns, Name: name}, &tc))
			c := meta.FindStatusCondition(tc.Status.Conditions, v1alpha1.ConditionReady)
			require.NotNil(t, c, name)
			require.NotEqual(t, v1alpha1.ReasonNameConflict, c.Reason, name)
		}
	})
}

func TestReconcilerRenewal(t *testing.T) {
	t.Parallel()

	// staleLeaf pre-creates a labelled CA and a labelled frontend leaf
	// issued age ago, and returns the CA's and the leaf's certificates.
	staleLeaf := func(t *testing.T, ns string, age time.Duration) (caCert, leafCert []byte) {
		t.Helper()

		issued := time.Now().Add(-age)
		ca, err := pki.NewCA("tc", issued)
		require.NoError(t, err)
		caCert, caKey, err := ca.PEM()
		require.NoError(t, err)
		createTLSSecret(t, ns, "tc-ca", caCert, caKey, nil, true)

		leafCert, leafKey, err := ca.Issue(pki.Leaf{CommonName: "tc-frontend", DNSNames: []string{"tc-frontend"}, Server: true, Client: true}, issued)
		require.NoError(t, err)
		createTLSSecret(t, ns, "tc-frontend-tls", leafCert, leafKey, caCert, true)

		return caCert, leafCert
	}
	frontend := func(ns string) types.NamespacedName {
		return types.NamespacedName{Namespace: ns, Name: "tc-frontend-tls"}
	}

	t.Run("a leaf within 30 days of expiry is reissued", func(t *testing.T) {
		t.Parallel()

		ns := "tc-renew"
		createSite(t, ns)
		caCert, old := staleLeaf(t, ns, 70*24*time.Hour)
		require.NoError(t, k8sClient.Create(t.Context(), newCluster(ns, "site-"+ns)))

		require.Eventually(t, func() bool {
			var got corev1.Secret
			return k8sClient.Get(t.Context(), frontend(ns), &got) == nil && !bytes.Equal(got.Data[corev1.TLSCertKey], old)
		}, 10*time.Second, 50*time.Millisecond)

		var ca corev1.Secret
		require.NoError(t, k8sClient.Get(t.Context(), types.NamespacedName{Namespace: ns, Name: "tc-ca"}, &ca))
		require.Equal(t, caCert, ca.Data[corev1.TLSCertKey])
	})

	t.Run("a leaf with more than 30 days left is kept", func(t *testing.T) {
		t.Parallel()

		ns := "tc-keep"
		createSite(t, ns)
		_, old := staleLeaf(t, ns, 50*24*time.Hour)
		require.NoError(t, k8sClient.Create(t.Context(), newCluster(ns, "site-"+ns)))

		// The other leaves appear in the same pass, so the reconciler has
		// looked at this one by then.
		require.Eventually(t, func() bool {
			return k8sClient.Get(t.Context(), types.NamespacedName{Namespace: ns, Name: "tc-ui-tls"}, &corev1.Secret{}) == nil
		}, 10*time.Second, 50*time.Millisecond)
		for i := range 3 {
			poke(t, ns, i)
		}

		require.Never(t, func() bool {
			var got corev1.Secret
			return k8sClient.Get(context.Background(), frontend(ns), &got) != nil || !bytes.Equal(got.Data[corev1.TLSCertKey], old)
		}, time.Second, 50*time.Millisecond)
	})

	t.Run("a renewed leaf rolls the pods", func(t *testing.T) {
		t.Parallel()

		ns := "tc-roll"
		buildCluster(t, ns)

		hashes := func() (server, ui string) {
			var fe, u appsv1.Deployment
			require.NoError(t, k8sClient.Get(t.Context(), types.NamespacedName{Namespace: ns, Name: "tc-frontend"}, &fe))
			require.NoError(t, k8sClient.Get(t.Context(), types.NamespacedName{Namespace: ns, Name: "tc-ui"}, &u))
			return fe.Spec.Template.Annotations["tmprl.pseudomuto.com/config-hash"],
				u.Spec.Template.Annotations["tmprl.pseudomuto.com/config-hash"]
		}
		serverBefore, uiBefore := hashes()
		require.NotEmpty(t, uiBefore)

		// Age the frontend and UI leaves into their renewal window.
		var caSecret corev1.Secret
		require.NoError(t, k8sClient.Get(t.Context(), types.NamespacedName{Namespace: ns, Name: "tc-ca"}, &caSecret))
		ca, err := pki.ParseCA(caSecret.Data[corev1.TLSCertKey], caSecret.Data[corev1.TLSPrivateKeyKey])
		require.NoError(t, err)
		for _, name := range []string{"tc-frontend-tls", "tc-ui-tls"} {
			cert, privateKey, err := ca.Issue(pki.Leaf{CommonName: name, DNSNames: []string{name}, Server: true, Client: true},
				time.Now().Add(-70*24*time.Hour))
			require.NoError(t, err)

			var s corev1.Secret
			require.NoError(t, k8sClient.Get(t.Context(), types.NamespacedName{Namespace: ns, Name: name}, &s))
			s.Data[corev1.TLSCertKey], s.Data[corev1.TLSPrivateKeyKey] = cert, privateKey
			require.NoError(t, k8sClient.Update(t.Context(), &s))
		}
		poke(t, ns, 0)

		require.Eventually(t, func() bool {
			server, ui := hashes()
			return server != serverBefore && ui != uiBefore
		}, 10*time.Second, 50*time.Millisecond)
	})

	t.Run("a Ready cluster is requeued in 12 hours", func(t *testing.T) {
		t.Parallel()

		ns := "tc-requeue"
		buildCluster(t, ns)
		rollOut(t, ns, func(*appsv1.Deployment) bool { return true })

		// The manager's reconciler works on the same cluster, so a pass may
		// lose a status write to it; one that doesn't must ask for 12h.
		r := &temporalclusters.Reconciler{Client: k8sClient, APIReader: k8sClient, Namespaces: []string{ns}, Now: time.Now}
		require.Eventually(t, func() bool {
			res, err := r.Reconcile(t.Context(), ctrl.Request{NamespacedName: key(ns)})
			return err == nil && res.RequeueAfter == 12*time.Hour
		}, 10*time.Second, 100*time.Millisecond)
	})
}

func TestReconcilerRollout(t *testing.T) {
	t.Parallel()

	t.Run("Ready waits for every Deployment to roll out", func(t *testing.T) {
		t.Parallel()

		ns := "tc-rollout"
		buildCluster(t, ns)

		// Every Deployment but the UI has rolled out; the UI's status
		// still describes an older generation.
		rollOut(t, ns, func(d *appsv1.Deployment) bool { return d.Name != "tc-ui" })
		var ui appsv1.Deployment
		require.NoError(t, k8sClient.Get(t.Context(), types.NamespacedName{Namespace: ns, Name: "tc-ui"}, &ui))
		ui.Status.ObservedGeneration = ui.Generation - 1
		ui.Status.Replicas, ui.Status.ReadyReplicas = 1, 1
		ui.Status.UpdatedReplicas, ui.Status.AvailableReplicas = 1, 1
		require.NoError(t, k8sClient.Status().Update(t.Context(), &ui))

		waitForCondition(t, ns, v1alpha1.ConditionReady, metav1.ConditionFalse, "Progressing")
		require.Never(t, func() bool {
			var tc v1alpha1.TemporalCluster
			return k8sClient.Get(context.Background(), key(ns), &tc) != nil || meta.IsStatusConditionTrue(tc.Status.Conditions, v1alpha1.ConditionReady)
		}, time.Second, 50*time.Millisecond)
	})

	t.Run("Ready sets status.version", func(t *testing.T) {
		t.Parallel()

		ns := "tc-version"
		buildCluster(t, ns)
		rollOut(t, ns, func(*appsv1.Deployment) bool { return true })

		var got v1alpha1.TemporalCluster
		require.Eventually(t, func() bool {
			return k8sClient.Get(t.Context(), key(ns), &got) == nil && meta.IsStatusConditionTrue(got.Status.Conditions, v1alpha1.ConditionReady)
		}, 10*time.Second, 50*time.Millisecond)
		require.Equal(t, "1.31.1", got.Status.Version)
		require.Equal(t, got.Generation, got.Status.ObservedGeneration)
	})
}

// rollOut marks every Deployment in ns that pick accepts as fully rolled out,
// since envtest runs no Deployment controller.
func rollOut(t *testing.T, ns string, pick func(*appsv1.Deployment) bool) {
	t.Helper()

	var list appsv1.DeploymentList
	require.NoError(t, k8sClient.List(t.Context(), &list, client.InNamespace(ns)))
	for i := range list.Items {
		d := &list.Items[i]
		if !pick(d) {
			continue
		}
		d.Status.ObservedGeneration = d.Generation
		d.Status.Replicas, d.Status.ReadyReplicas = *d.Spec.Replicas, *d.Spec.Replicas
		d.Status.UpdatedReplicas, d.Status.AvailableReplicas = *d.Spec.Replicas, *d.Spec.Replicas
		require.NoError(t, k8sClient.Status().Update(t.Context(), d))
	}
}

// requireNone requires that ns has no objects of any of the list kinds.
func requireNone(t *testing.T, ns string, lists ...client.ObjectList) {
	t.Helper()

	for _, l := range lists {
		require.NoError(t, k8sClient.List(t.Context(), l, client.InNamespace(ns)))
		require.Zero(t, meta.LenList(l), "%T", l)
	}
}

// snapshot maps every reconciler-created object in ns to its resourceVersion.
func snapshot(t *testing.T, ns string) map[string]string {
	t.Helper()

	out := map[string]string{}
	for _, obj := range listAll(t, ns) {
		out[objectKey(obj)] = obj.GetResourceVersion()
	}

	return out
}

func objectKey(obj client.Object) string {
	return fmt.Sprintf("%T/%s", obj, obj.GetName())
}

// newCluster returns a valid TemporalCluster in ns for the Site siteName.
func newCluster(ns, siteName string) *v1alpha1.TemporalCluster {
	return &v1alpha1.TemporalCluster{
		Name:      clusterName,
		Namespace: ns,
		Spec: v1alpha1.TemporalClusterSpec{
			SiteName:      siteName,
			Version:       "1.31.1",
			Images:        v1alpha1.ClusterImages{Server: serverImage, AdminTools: toolsImage, UI: uiImage},
			Replicas:      v1alpha1.ClusterReplicas{Frontend: 1, History: 1, Matching: 1, Worker: 1},
			HistoryShards: 4,
			Database:      v1alpha1.ClusterDatabase{SecretName: dbSecret},
		},
	}
}

// createSite creates the Site "site-<ns>", which lists only ns.
func createSite(t *testing.T, ns string) *v1alpha1.Site {
	t.Helper()

	site := &v1alpha1.Site{
		Name: "site-" + ns,
		Spec: v1alpha1.SiteSpec{
			CredentialsSecretName: "unused",
			Clusters: &v1alpha1.SiteClusters{
				Namespaces:    []string{ns},
				AllowedImages: []string{serverImage, toolsImage, uiImage},
				MaxReplicas:   v1alpha1.ClusterReplicas{Frontend: 2, History: 2, Matching: 2, Worker: 2},
			},
		},
	}
	require.NoError(t, k8sClient.Create(t.Context(), site))
	t.Cleanup(func() { _ = k8sClient.Delete(context.Background(), site) })

	return site
}

// createDatabaseSecret creates the cluster's database Secret in ns without
// the key named omit (none when empty).
func createDatabaseSecret(t *testing.T, ns, omit string) {
	t.Helper()

	data := map[string][]byte{
		"host": []byte("db.example.com"), "port": []byte("5432"), "user": []byte("temporal"),
		"password": []byte("hunter2"), "database": []byte("temporal"), "visibilityDatabase": []byte("temporal_visibility"),
	}
	delete(data, omit)
	require.NoError(t, k8sClient.Create(t.Context(), &corev1.Secret{Name: dbSecret, Namespace: ns, Data: data}))
}

// createTLSSecret creates a kubernetes.io/tls Secret, with a ca.crt when ca
// isn't nil.
func createTLSSecret(t *testing.T, ns, name string, cert, privateKey, ca []byte, owned bool) {
	t.Helper()

	data := map[string][]byte{corev1.TLSCertKey: cert, corev1.TLSPrivateKeyKey: privateKey}
	if ca != nil {
		data["ca.crt"] = ca
	}
	secret := &corev1.Secret{Name: name, Namespace: ns, Type: corev1.SecretTypeTLS, Data: data}
	if owned {
		secret.Labels = map[string]string{"tmprl.pseudomuto.com/cluster": clusterName}
	}
	require.NoError(t, k8sClient.Create(t.Context(), secret))
}

// finishJob waits for the cluster's schema Job in ns and gives it the
// terminal condition condType (JobComplete or JobFailed).
func finishJob(t *testing.T, ns string, condType batchv1.JobConditionType) {
	t.Helper()

	finishJobNamed(t, ns, "tc-schema-1-31-1", condType)
}

// finishJobNamed is finishJob for the Job called name.
func finishJobNamed(t *testing.T, ns, name string, condType batchv1.JobConditionType) {
	t.Helper()

	var job batchv1.Job
	require.Eventually(t, func() bool {
		return k8sClient.Get(t.Context(), types.NamespacedName{Namespace: ns, Name: name}, &job) == nil
	}, 10*time.Second, 50*time.Millisecond)

	now := metav1.Now()
	job.Status.StartTime = &now
	switch condType {
	case batchv1.JobComplete:
		job.Status.Succeeded = 1
		job.Status.CompletionTime = &now
		job.Status.Conditions = []batchv1.JobCondition{
			{Type: batchv1.JobSuccessCriteriaMet, Status: corev1.ConditionTrue},
			{Type: batchv1.JobComplete, Status: corev1.ConditionTrue},
		}
	default:
		job.Status.Failed = 4
		job.Status.Conditions = []batchv1.JobCondition{
			{Type: batchv1.JobFailureTarget, Status: corev1.ConditionTrue, Reason: "BackoffLimitExceeded"},
			{Type: batchv1.JobFailed, Status: corev1.ConditionTrue, Reason: "BackoffLimitExceeded"},
		}
	}
	require.NoError(t, k8sClient.Status().Update(t.Context(), &job))
}

// buildCluster creates a Site and cluster in ns, finishes the schema Job, and
// waits for the Deployments, so every kind of object exists.
func buildCluster(t *testing.T, ns string) *v1alpha1.TemporalCluster {
	t.Helper()

	createSite(t, ns)
	createDatabaseSecret(t, ns, "")
	tc := newCluster(ns, "site-"+ns)
	require.NoError(t, k8sClient.Create(t.Context(), tc))

	finishJob(t, ns, batchv1.JobComplete)

	require.Eventually(t, func() bool {
		var deployments appsv1.DeploymentList
		var services corev1.ServiceList
		return k8sClient.List(t.Context(), &deployments, client.InNamespace(ns)) == nil && len(deployments.Items) == 5 &&
			k8sClient.List(t.Context(), &services, client.InNamespace(ns)) == nil && len(services.Items) == 6
	}, 10*time.Second, 50*time.Millisecond)

	return tc
}

// listAll returns the Secrets, ConfigMaps, Services, Deployments, and Jobs in
// ns that the reconciler created (every one but the test's database Secret
// and the namespace's default ConfigMap and ServiceAccount token).
func listAll(t *testing.T, ns string) []client.Object {
	t.Helper()

	out, err := listObjects(t.Context(), ns)
	require.NoError(t, err)

	return out
}

// listObjects is listAll for callers that can't fail the test, such as
// conditions polled in another goroutine.
func listObjects(ctx context.Context, ns string) ([]client.Object, error) {
	var (
		secrets     corev1.SecretList
		configMaps  corev1.ConfigMapList
		services    corev1.ServiceList
		deployments appsv1.DeploymentList
		jobs        batchv1.JobList
		out         []client.Object
	)
	for _, l := range []client.ObjectList{&secrets, &configMaps, &services, &deployments, &jobs} {
		if err := k8sClient.List(ctx, l, client.InNamespace(ns)); err != nil {
			return nil, err
		}
	}
	for i := range secrets.Items {
		if secrets.Items[i].Name != dbSecret {
			out = append(out, &secrets.Items[i])
		}
	}
	for i := range configMaps.Items {
		if strings.HasPrefix(configMaps.Items[i].Name, clusterName+"-") {
			out = append(out, &configMaps.Items[i])
		}
	}
	for i := range services.Items {
		out = append(out, &services.Items[i])
	}
	for i := range deployments.Items {
		out = append(out, &deployments.Items[i])
	}
	for i := range jobs.Items {
		out = append(out, &jobs.Items[i])
	}

	return out, nil
}

// poke changes an annotation on the cluster in ns, which requeues it. It
// patches rather than updates: the reconciler writes the cluster's status
// concurrently, so an update can lose on a stale resourceVersion.
func poke(t *testing.T, ns string, i int) {
	t.Helper()

	var tc v1alpha1.TemporalCluster
	require.NoError(t, k8sClient.Get(t.Context(), key(ns), &tc))
	base := tc.DeepCopy()
	if tc.Annotations == nil {
		tc.Annotations = map[string]string{}
	}
	tc.Annotations["poke"] = string(rune('a' + i))
	require.NoError(t, k8sClient.Patch(t.Context(), &tc, client.MergeFrom(base)))
}

func key(ns string) types.NamespacedName {
	return types.NamespacedName{Namespace: ns, Name: clusterName}
}

// waitForCondition waits for the cluster in ns to have the condition.
func waitForCondition(t *testing.T, ns, condType string, want metav1.ConditionStatus, reason string) *v1alpha1.TemporalCluster {
	t.Helper()

	var tc v1alpha1.TemporalCluster
	require.Eventually(t, func() bool {
		if err := k8sClient.Get(t.Context(), key(ns), &tc); err != nil {
			return false
		}
		c := meta.FindStatusCondition(tc.Status.Conditions, condType)
		return c != nil && c.Status == want && c.Reason == reason
	}, 10*time.Second, 50*time.Millisecond, "cluster in %s never had %s=%s (%s); conditions: %+v",
		ns, condType, want, reason, tc.Status.Conditions)

	return &tc
}
