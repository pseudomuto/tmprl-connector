package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// Condition types and reasons on a TemporalCluster's status. ConditionReady
// and the Site reason ReasonSiteNotFound apply to TemporalClusters too.
const (
	// ConditionAccepted reports whether the cluster passed the operator's
	// checks against its Site. It's False with a reason saying which check
	// failed, and nothing is built until it's True.
	ConditionAccepted = "Accepted"

	// ConditionSchemaReady reports whether the cluster's database schema is
	// set up. It's False with a reason while the schema Job runs or after it
	// fails, or when the database Secret is unusable.
	ConditionSchemaReady = "SchemaReady"

	// ReasonClustersDisabled means the Site doesn't have managed clusters
	// enabled.
	ReasonClustersDisabled = "ClustersDisabled"

	// ReasonNamespaceNotOwned means the cluster's namespace isn't one the
	// Site manages.
	ReasonNamespaceNotOwned = "NamespaceNotOwned"

	// ReasonUnsupportedVersion means the operator doesn't support the
	// cluster's spec.version.
	ReasonUnsupportedVersion = "UnsupportedVersion"

	// ReasonImageNotAllowed means one of the cluster's images isn't in the
	// Site's clusters.allowedImages.
	ReasonImageNotAllowed = "ImageNotAllowed"

	// ReasonReplicasOverLimit means a service's replicas exceed the Site's
	// clusters.maxReplicas.
	ReasonReplicasOverLimit = "ReplicasOverLimit"

	// ReasonSchemaRunning means the schema Job hasn't finished.
	ReasonSchemaRunning = "SchemaRunning"

	// ReasonSchemaFailed means the schema Job failed.
	ReasonSchemaFailed = "SchemaFailed"

	// ReasonDatabaseSecretInvalid means the database Secret is missing or
	// lacks a required key.
	ReasonDatabaseSecretInvalid = "DatabaseSecretInvalid"

	// ReasonNameConflict means an object the cluster needs already exists
	// under its name but belongs to something else. The operator touches
	// nothing until it's removed or renamed.
	ReasonNameConflict = "NameConflict"
)

type (
	// TemporalClusterSpec defines a Temporal cluster the operator builds for a
	// Site. The Site's spec.clusters decides what's allowed. Every new spec
	// field that must not change needs its own immutability rule.
	TemporalClusterSpec struct {
		// SiteName names the Site, in the operator's namespace, that this
		// cluster belongs to.
		// +kubebuilder:validation:MinLength=1
		// +kubebuilder:validation:MaxLength=63
		// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`
		// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="siteName is immutable"
		SiteName string `json:"siteName"`

		// Version is the Temporal server version, as major.minor.patch.
		// At most 10 characters: the schema Job's name carries it, and
		// build.MaxClusterNameLength documents the arithmetic.
		// +kubebuilder:validation:MaxLength=10
		// +kubebuilder:validation:Pattern=`^[0-9]+\.[0-9]+\.[0-9]+$`
		Version string `json:"version"`

		// Images are the images the cluster runs.
		Images ClusterImages `json:"images"`

		// Replicas is the replica count of each Temporal service.
		Replicas ClusterReplicas `json:"replicas"`

		// HistoryShards is the number of history shards. Temporal fixes it
		// when the cluster is created, so it can't change.
		// +kubebuilder:validation:Minimum=1
		// +kubebuilder:validation:Maximum=16384
		// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="historyShards is immutable"
		HistoryShards int32 `json:"historyShards"`

		// Database says where the cluster's Postgres database is.
		Database ClusterDatabase `json:"database"`
	}

	// ClusterImages holds the images of a cluster, each pinned by digest
	// (name@sha256:<64 hex digits>).
	ClusterImages struct {
		// Server is the Temporal server image.
		// +kubebuilder:validation:Pattern=`^.+@sha256:[0-9a-f]{64}$`
		Server string `json:"server"`

		// AdminTools is the admin tools image, used for schema setup.
		// +kubebuilder:validation:Pattern=`^.+@sha256:[0-9a-f]{64}$`
		AdminTools string `json:"adminTools"`

		// UI is the Temporal web UI image.
		// +kubebuilder:validation:Pattern=`^.+@sha256:[0-9a-f]{64}$`
		UI string `json:"ui"`
	}

	// ClusterDatabase points at the Secret holding a cluster's database
	// connection details.
	ClusterDatabase struct {
		// SecretName names a Secret in the cluster's namespace. Its keys are
		// host, port, user, password, database, and visibilityDatabase
		// (all required), plus ca.crt, which turns on TLS to Postgres with
		// host verification, and serverName, the name to verify the host
		// against (both optional).
		// +kubebuilder:validation:MinLength=1
		// +kubebuilder:validation:MaxLength=253
		// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$`
		SecretName string `json:"secretName"`
	}

	// TemporalClusterStatus is the observed state of a TemporalCluster.
	TemporalClusterStatus struct {
		// ObservedGeneration is the last spec generation the operator acted on.
		// +optional
		ObservedGeneration int64 `json:"observedGeneration,omitempty"`

		// Version is the Temporal version running. It's empty until the
		// cluster is first Ready.
		// +optional
		Version string `json:"version,omitempty"`

		// Conditions represent the latest available observations of the
		// cluster's state.
		// +optional
		// +listType=map
		// +listMapKey=type
		Conditions []metav1.Condition `json:"conditions,omitempty"`
	}

	// +kubebuilder:object:root=true
	// +kubebuilder:subresource:status
	// +kubebuilder:validation:XValidation:rule="self.metadata.name.matches('^[a-z]([-a-z0-9]*[a-z0-9])?$') && self.metadata.name.size() <= 45",message="name must be a DNS-1035 label (start with a letter; lowercase letters, digits and '-' only) of at most 45 characters"
	// +kubebuilder:printcolumn:name="Site",type="string",JSONPath=".spec.siteName"
	// +kubebuilder:printcolumn:name="Version",type="string",JSONPath=".spec.version"
	// +kubebuilder:printcolumn:name="Ready",type="string",JSONPath=`.status.conditions[?(@.type=="Ready")].status`
	// +kubebuilder:printcolumn:name="Age",type="date",JSONPath=".metadata.creationTimestamp"

	// TemporalCluster is the Schema for the temporalclusters API.
	//
	// It lives in a namespace its Site manages, and the operator builds a
	// Temporal cluster there.
	TemporalCluster struct {
		metav1.TypeMeta   `json:",inline"`
		metav1.ObjectMeta `json:"metadata,omitempty"`

		// Spec is the cluster the user asked for.
		Spec TemporalClusterSpec `json:"spec"`

		// Status is the observed state of the cluster.
		Status TemporalClusterStatus `json:"status,omitempty"`
	}

	// +kubebuilder:object:root=true

	// TemporalClusterList contains a list of TemporalCluster.
	TemporalClusterList struct {
		metav1.TypeMeta `json:",inline"`
		metav1.ListMeta `json:"metadata,omitempty"`

		// Items are the TemporalClusters in the list.
		Items []TemporalCluster `json:"items"`
	}
)
