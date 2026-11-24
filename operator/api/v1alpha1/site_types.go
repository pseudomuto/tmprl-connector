package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// ConditionReady indicates whether the Site has been reconciled successfully.
const ConditionReady = "Ready"

type (
	// SiteSpec defines the desired state of a Site.
	SiteSpec struct {
		// AccountID is the Temporal Cloud account ID.
		// +kubebuilder:validation:MinLength=1
		AccountID string `json:"accountId"`

		// Description is a brief description of this site.
		// +optional
		Description string `json:"description,omitempty"`
	}

	// SiteStatus defines the observed state of a Site.
	SiteStatus struct {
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
	// +kubebuilder:printcolumn:name="Account",type="string",JSONPath=".spec.accountId"
	// +kubebuilder:printcolumn:name="Ready",type="string",JSONPath=".status.conditions[?(@.type==\"Ready\")].status"
	// +kubebuilder:printcolumn:name="Age",type="date",JSONPath=".metadata.creationTimestamp"

	// Site is the Schema for the sites API.
	//
	// A Site's name is its site ID (e.g. gcp-us-east1-001). Names are
	// immutable, so the ID is set once at creation and can't change afterward.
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
