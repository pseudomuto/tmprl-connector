package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

type (
	// SiteHealthStatus is the latest result of the site health monitor's
	// checks on a Site's Temporal cluster. The overall state isn't stored:
	// it's always derived from the checks (internal/sitehealth).
	SiteHealthStatus struct {
		// ObservedTime is when the monitor last ran the checks. The operator
		// treats results older than a minute as stale.
		// +optional
		ObservedTime *metav1.Time `json:"observedTime,omitempty"`

		// Checks are the monitor's checks, each with its latest result.
		// +optional
		// +listType=map
		// +listMapKey=name
		// +kubebuilder:validation:MaxItems=32
		Checks []SiteHealthCheck `json:"checks,omitempty"`
	}

	// SiteHealthCheck is one check's latest result.
	SiteHealthCheck struct {
		// Name identifies the check, such as frontend or persistence.
		// +kubebuilder:validation:Pattern=`^[a-z][a-z0-9-]{0,62}$`
		Name string `json:"name"`

		// State is the check's result.
		// +kubebuilder:validation:Enum=UNKNOWN;HEALTHY;DEGRADED;UNHEALTHY
		State string `json:"state"`

		// Reason says why the check is in its state. It's a fixed string per
		// outcome, never an address, hostname, or raw error.
		// +kubebuilder:validation:MaxLength=256
		// +optional
		Reason string `json:"reason,omitempty"`

		// LastTransitionTime is when State last changed.
		LastTransitionTime metav1.Time `json:"lastTransitionTime"`
	}

	// SiteHealth is the site health monitor's view of one Site's Temporal
	// cluster. It has the same name as its Site, which owns it, and the
	// monitor is its only writer; the operator relays it to the control
	// plane on the Site's heartbeat.
	// +kubebuilder:object:root=true
	// +kubebuilder:resource:scope=Cluster
	// +kubebuilder:subresource:status
	// +kubebuilder:validation:XValidation:rule="self.metadata.name.size() <= 63 && self.metadata.name.matches('^[a-z0-9]([-a-z0-9]*[a-z0-9])?$')",message="metadata.name must be a DNS label: at most 63 lowercase letters, digits, and hyphens"
	// +kubebuilder:printcolumn:name="Observed",type=date,JSONPath=`.status.observedTime`
	// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`
	SiteHealth struct {
		metav1.TypeMeta   `json:",inline"`
		metav1.ObjectMeta `json:"metadata,omitempty"`

		Status SiteHealthStatus `json:"status,omitempty"`
	}

	// SiteHealthList contains a list of SiteHealth.
	// +kubebuilder:object:root=true
	SiteHealthList struct {
		metav1.TypeMeta `json:",inline"`
		metav1.ListMeta `json:"metadata,omitempty"`
		Items           []SiteHealth `json:"items"`
	}
)
