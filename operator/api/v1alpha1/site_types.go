package v1alpha1

import (
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// Condition types and reasons on a Site's status. Ready is True only when
// Heartbeating is True and CertificateRenewed isn't False; otherwise it
// carries the failing reason.
const (
	// ConditionReady summarizes whether the Site is working.
	ConditionReady = "Ready"

	// ConditionHeartbeating reports the last heartbeat to the data plane.
	ConditionHeartbeating = "Heartbeating"

	// ConditionCertificateRenewed reports the last certificate renewal. It's
	// absent until the first renewal is attempted.
	ConditionCertificateRenewed = "CertificateRenewed"

	// ConditionTasksEnabled reports whether the Site runs tasks. It's False
	// until the operator has a task namespace and spec.tasks is set.
	ConditionTasksEnabled = "TasksEnabled"

	// ConditionTasksDelivered reports whether the tasks and cancellations in
	// the last heartbeat's response were applied. It's absent while tasks
	// are off, and it doesn't affect Ready: the data plane sends a delivery
	// or cancellation again until it sees the effect.
	ConditionTasksDelivered = "TasksDelivered"

	// ConditionMonitoring reports whether the site health monitor's results
	// are being relayed on the heartbeat. It's absent while spec.monitoring
	// is off, and it doesn't affect Ready.
	ConditionMonitoring = "Monitoring"

	// ConditionClustersEnabled reports whether the Site can use managed
	// Temporal clusters: the operator has managed namespaces, and every
	// namespace in spec.clusters is one of them and belongs to this Site.
	// It doesn't affect Ready.
	ConditionClustersEnabled = "ClustersEnabled"

	// ReasonNoManagedNamespaces means the operator has no
	// --managed-namespaces, so no Site can use managed clusters.
	ReasonNoManagedNamespaces = "NoManagedNamespaces"

	// ReasonNamespaceNotManaged means spec.clusters lists a namespace that
	// isn't one of the operator's managed namespaces.
	ReasonNamespaceNotManaged = "NamespaceNotManaged"

	// ReasonNamespaceClaimed means spec.clusters lists a namespace an older
	// Site also lists, which makes it that Site's.
	ReasonNamespaceClaimed = "NamespaceClaimed"

	// ReasonClustersEnabled means the Site can use managed clusters.
	ReasonClustersEnabled = "Enabled"

	// ReasonMonitorReporting means the monitor's latest results are relayed.
	ReasonMonitorReporting = "MonitorReporting"

	// ReasonMonitorStale means the monitor's latest results are over a
	// minute old, so the heartbeat reports the monitor as unknown instead.
	ReasonMonitorStale = "MonitorStale"

	// ReasonMonitorNotReporting means there are no results to relay: no
	// SiteHealth this Site controls, or one with no results yet.
	ReasonMonitorNotReporting = "MonitorNotReporting"

	// ReasonSlowHeartbeat means spec.heartbeatInterval is over a minute, so
	// the control plane would read the relayed health as stale.
	ReasonSlowHeartbeat = "SlowHeartbeat"

	// ReasonNoTaskNamespace means the operator has no --task-namespace, so no
	// Site runs tasks.
	ReasonNoTaskNamespace = "NoTaskNamespace"

	// ReasonNotConfigured means the operator has a task namespace but the
	// Site's spec.tasks is unset.
	ReasonNotConfigured = "NotConfigured"

	// ReasonTasksEnabled means the Site runs tasks.
	ReasonTasksEnabled = "Enabled"

	// ReasonDelivered means every task and cancellation in the last
	// heartbeat's response was applied.
	ReasonDelivered = "Delivered"

	// ReasonDeliveryFailed means some task or cancellation in the last
	// heartbeat's response couldn't be applied. It's sent again on the next
	// heartbeat; the operator's logs have the cause.
	ReasonDeliveryFailed = "DeliveryFailed"

	// ReasonHeartbeating means the last heartbeat succeeded.
	ReasonHeartbeating = "Heartbeating"

	// ReasonHeartbeatFailed means the last heartbeat failed; the message has
	// the gRPC code.
	ReasonHeartbeatFailed = "HeartbeatFailed"

	// ReasonRenewed means the last renewal succeeded.
	ReasonRenewed = "Renewed"

	// ReasonRenewalFailed means the last renewal failed. Heartbeats continue
	// with the old certificate until it expires.
	ReasonRenewalFailed = "RenewalFailed"

	// ReasonCredentialsInvalid means the credentials Secret is missing or
	// doesn't hold a usable site certificate and key.
	ReasonCredentialsInvalid = "CredentialsInvalid"

	// ReasonSiteMismatch means the certificate is for a different site than
	// the Site's name.
	ReasonSiteMismatch = "SiteMismatch"

	// DefaultHeartbeatInterval is spec.heartbeatInterval's default. Keep it
	// in sync with the field's +kubebuilder:default marker.
	DefaultHeartbeatInterval = 30 * time.Second

	// DefaultTaskRetention is spec.tasks.retention's default. Keep it in sync
	// with the field's +kubebuilder:default marker.
	DefaultTaskRetention = 24 * time.Hour
)

type (
	// SiteSpec defines the desired state of a Site.
	// +kubebuilder:validation:XValidation:rule="!has(self.temporal) || !has(self.temporal.allowedImages) || (has(self.tasks) && has(self.tasks.allowedImages) && self.temporal.allowedImages.all(i, i in self.tasks.allowedImages))",message="spec.temporal.allowedImages must all be in spec.tasks.allowedImages"
	// +kubebuilder:validation:XValidation:rule="!has(self.monitoring) || !has(self.monitoring.enabled) || !self.monitoring.enabled || has(self.temporal)",message="spec.monitoring needs spec.temporal"
	// +kubebuilder:validation:XValidation:rule="!has(self.temporal) || !has(self.temporal.credentialsSecretName) || self.temporal.credentialsSecretName != self.credentialsSecretName",message="spec.temporal.credentialsSecretName can't be the site's own credentials Secret"
	SiteSpec struct {
		// Description is a brief description of this site.
		// +optional
		Description string `json:"description,omitempty"`

		// HeartbeatInterval is how often the operator sends a heartbeat to the
		// data plane. At least 5s.
		// +kubebuilder:default="30s"
		// +kubebuilder:validation:XValidation:rule="duration(self) >= duration('5s')",message="must be at least 5s"
		// +optional
		HeartbeatInterval *metav1.Duration `json:"heartbeatInterval,omitempty"`

		// CredentialsSecretName names a kubernetes.io/tls Secret in the
		// operator's namespace holding the site's certificate chain (tls.crt:
		// the leaf, then the issuing CA) and key (tls.key). The operator
		// renews the certificate in place.
		// +kubebuilder:validation:MinLength=1
		CredentialsSecretName string `json:"credentialsSecretName"`

		// Tasks turns on tasks for this Site: the operator runs the tasks the
		// data plane delivers as Jobs in its task namespace. Tasks stay off
		// while this is unset.
		// +optional
		Tasks *SiteTasks `json:"tasks,omitempty"`

		// Temporal describes the site's own Temporal cluster, for the tasks
		// that need to talk to it and for the site health monitor. It's
		// separate from Tasks because it describes the site's cluster, not
		// how tasks run. While it's unset, the Site shares Temporal access
		// with no task and can't be monitored.
		// +optional
		Temporal *SiteTemporal `json:"temporal,omitempty"`

		// Monitoring is the Site's consent to the site health monitor, which
		// checks its Temporal cluster through spec.temporal. While it's
		// enabled, the operator copies spec.temporal's credentials into the
		// monitor's own namespace, so the monitor never reads the operator's.
		// It needs spec.temporal.
		// +optional
		Monitoring *SiteMonitoring `json:"monitoring,omitempty"`

		// Clusters is the Site's consent to managed Temporal clusters, which
		// the control plane asks for and the operator builds, and the
		// Site's limits on them. Managed clusters stay off while it's unset.
		// See ADR-0016.
		// +optional
		Clusters *SiteClusters `json:"clusters,omitempty"`
	}

	// SiteClusters holds a Site's limits on its managed Temporal clusters.
	// The operator refuses anything the control plane asks for outside
	// them.
	SiteClusters struct {
		// Namespaces lists the namespaces this Site's managed clusters may
		// live in, one cluster each. Each must be one of the operator's
		// managed namespaces (the chart's temporal.managedNamespaces), and
		// belongs to the oldest Site listing it.
		// +kubebuilder:validation:MinItems=1
		// +kubebuilder:validation:MaxItems=20
		// +kubebuilder:validation:items:MaxLength=63
		// +kubebuilder:validation:items:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`
		// +listType=set
		Namespaces []string `json:"namespaces"`

		// AllowedImages lists the Temporal server, admin-tools, and UI
		// images managed clusters may run, each pinned by digest
		// (name@sha256:<64 hex digits>).
		// +kubebuilder:validation:MinItems=1
		// +kubebuilder:validation:MaxItems=100
		// +kubebuilder:validation:items:Pattern=`^.+@sha256:[0-9a-f]{64}$`
		// +listType=set
		AllowedImages []string `json:"allowedImages"`

		// MaxReplicas caps each service's replicas in every managed cluster
		// of this Site.
		MaxReplicas ClusterReplicas `json:"maxReplicas"`
	}

	// ClusterReplicas holds a replica count per Temporal service.
	ClusterReplicas struct {
		// Frontend is the frontend service's replicas.
		// +kubebuilder:validation:Minimum=1
		// +kubebuilder:validation:Maximum=100
		Frontend int32 `json:"frontend"`

		// History is the history service's replicas.
		// +kubebuilder:validation:Minimum=1
		// +kubebuilder:validation:Maximum=100
		History int32 `json:"history"`

		// Matching is the matching service's replicas.
		// +kubebuilder:validation:Minimum=1
		// +kubebuilder:validation:Maximum=100
		Matching int32 `json:"matching"`

		// Worker is the internal worker service's replicas.
		// +kubebuilder:validation:Minimum=1
		// +kubebuilder:validation:Maximum=100
		Worker int32 `json:"worker"`
	}

	// SiteMonitoring holds a Site's site health monitoring settings.
	SiteMonitoring struct {
		// Enabled turns on the site health monitor for this Site.
		// +optional
		Enabled bool `json:"enabled,omitempty"`
	}

	// SiteTemporal holds the connection details of the site's Temporal
	// cluster. Tasks that ask for Temporal access get them only through
	// AllowedImages, and the site health monitor only through
	// spec.monitoring. The operator itself never connects to Temporal.
	SiteTemporal struct {
		// HostPort is the address of the Temporal frontend, such as
		// temporal-frontend.temporal.svc:7233.
		// +kubebuilder:validation:MinLength=1
		// +kubebuilder:validation:MaxLength=255
		HostPort string `json:"hostPort"`

		// ServerName is the name to use for TLS SNI and server certificate
		// verification.
		// +kubebuilder:validation:MaxLength=253
		// +optional
		ServerName string `json:"serverName,omitempty"`

		// TLS turns on TLS for the connection.
		// +optional
		TLS bool `json:"tls,omitempty"`

		// CredentialsSecretName names an Opaque Secret in the operator's
		// namespace holding the credentials tasks use. Leave it unset for a
		// cluster with no auth. It can't be the Site's own
		// spec.credentialsSecretName, whose key is the site's identity.
		// Recognized keys, all optional: tls.crt and tls.key (client
		// certificate), ca.crt (server CA), token (bearer token for a custom
		// authorizer), prometheus-token, and prometheus-ca.crt. Other keys
		// are not copied.
		// +kubebuilder:validation:MaxLength=253
		// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$`
		// +optional
		CredentialsSecretName string `json:"credentialsSecretName,omitempty"`

		// AllowedImages is the site's own gate on its Temporal access: only
		// containers running one of these images (exact strings, each pinned
		// by digest, name@sha256:<64 hex digits>) get the connection details
		// and credentials. The control plane's request for access only asks;
		// this list decides. Each must also be in spec.tasks.allowedImages.
		// Leave it unset to share access with no task, such as on a Site that
		// only shares spec.temporal with the monitor.
		// +kubebuilder:validation:MinItems=1
		// +kubebuilder:validation:MaxItems=100
		// +kubebuilder:validation:items:Pattern=`^.+@sha256:[0-9a-f]{64}$`
		// +listType=set
		// +optional
		AllowedImages []string `json:"allowedImages,omitempty"`

		// Prometheus is where tasks can read the Temporal server's metrics.
		// Tasks that need them fall back to estimates while it's unset.
		// +optional
		Prometheus *SitePrometheus `json:"prometheus,omitempty"`
	}

	// SitePrometheus describes the Prometheus that scrapes the site's Temporal
	// cluster.
	// +kubebuilder:validation:XValidation:rule="!self.url.matches('^https?://[^/]*@')",message="prometheus.url can't carry credentials"
	SitePrometheus struct {
		// URL is the base URL of the Prometheus (or Thanos or Mimir) API. It
		// can't carry credentials (user:pass@); put a bearer token in the
		// credentials Secret's prometheus-token instead.
		// +kubebuilder:validation:MaxLength=2048
		// +kubebuilder:validation:Pattern=`^https?://`
		URL string `json:"url"`

		// Selector is added to every PromQL selector, so a Prometheus that
		// scrapes several Temporal clusters reports only this one's. Set it
		// whenever Prometheus sees more than one cluster. It's one or more
		// comma-separated label matchers, such as cluster="prod".
		// +kubebuilder:validation:MaxLength=1024
		// +kubebuilder:validation:Pattern=`^[a-zA-Z_][a-zA-Z0-9_]*(=|!=|=~|!~)"[^"\\]*"(,[a-zA-Z_][a-zA-Z0-9_]*(=|!=|=~|!~)"[^"\\]*")*$`
		// +optional
		Selector string `json:"selector,omitempty"`
	}

	// SiteTasks configures how a Site runs tasks.
	SiteTasks struct {
		// ServiceAccountName names the ServiceAccount, in the operator's task
		// namespace, every task Job runs as. A task's manifest can't pick
		// another.
		// +kubebuilder:validation:MinLength=1
		// +kubebuilder:validation:MaxLength=253
		// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$`
		ServiceAccountName string `json:"serviceAccountName"`

		// AllowedImages lists the images tasks may run, each pinned by digest
		// (name@sha256:<64 hex digits>). A task using any other image is
		// refused.
		// +kubebuilder:validation:MaxItems=100
		// +kubebuilder:validation:items:Pattern=`^.+@sha256:[0-9a-f]{64}$`
		// +listType=set
		// +optional
		AllowedImages []string `json:"allowedImages,omitempty"`

		// Retention is how long a finished task's Task, Job, and result are
		// kept, unless the task sets its own. At least 1m.
		// +kubebuilder:default="24h"
		// +kubebuilder:validation:XValidation:rule="duration(self) >= duration('1m')",message="must be at least 1m"
		// +optional
		Retention *metav1.Duration `json:"retention,omitempty"`
	}

	// SiteStatus defines the observed state of a Site.
	SiteStatus struct {
		// AccountID is the account the site's certificate belongs to.
		// +optional
		AccountID string `json:"accountId,omitempty"`

		// ObservedGeneration is the most recent generation observed by the
		// controller.
		// +optional
		ObservedGeneration int64 `json:"observedGeneration,omitempty"`

		// Conditions represent the latest available observations of the Site's
		// state.
		// +optional
		// +listType=map
		// +listMapKey=type
		Conditions []metav1.Condition `json:"conditions,omitempty"`
	}

	// +kubebuilder:object:root=true
	// +kubebuilder:resource:scope=Cluster
	// +kubebuilder:subresource:status
	// +kubebuilder:validation:XValidation:rule="self.metadata.name.size() <= 63 && self.metadata.name.matches('^[a-z0-9]([-a-z0-9]*[a-z0-9])?$')",message="metadata.name must be a DNS label: at most 63 lowercase letters, digits, and hyphens"
	// +kubebuilder:printcolumn:name="Account",type="string",JSONPath=".status.accountId"
	// +kubebuilder:printcolumn:name="Ready",type="string",JSONPath=".status.conditions[?(@.type==\"Ready\")].status"
	// +kubebuilder:printcolumn:name="Age",type="date",JSONPath=".metadata.creationTimestamp"

	// Site is the Schema for the sites API.
	//
	// A Site's name is its site ID (e.g. gcp-us-east1-001), the same ID as in
	// its certificate. Names are immutable, so the ID is set once at creation
	// and can't change afterward. The account comes from the certificate.
	Site struct {
		metav1.TypeMeta   `json:",inline"`
		metav1.ObjectMeta `json:"metadata,omitempty"`

		// Spec is the desired state of the Site.
		Spec SiteSpec `json:"spec,omitempty"`

		// Status is the observed state of the Site, written by the controller.
		Status SiteStatus `json:"status,omitempty"`
	}

	// +kubebuilder:object:root=true

	// SiteList contains a list of Site.
	SiteList struct {
		metav1.TypeMeta `json:",inline"`
		metav1.ListMeta `json:"metadata,omitempty"`

		// Items are the Sites in the list.
		Items []Site `json:"items"`
	}
)

// Monitored reports whether the site health monitor checks this Site:
// spec.monitoring is enabled and spec.temporal says how to reach its
// cluster. The monitor, the operator's credentials copy, and its heartbeat
// relay all go by it.
func (s *Site) Monitored() bool {
	return s.Spec.Monitoring != nil && s.Spec.Monitoring.Enabled && s.Spec.Temporal != nil
}
