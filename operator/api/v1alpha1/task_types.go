package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// Task phases, in Task.status.phase.
const (
	// TaskPhaseAccepted means the operator created the Task from a delivery
	// and hasn't started its Job.
	TaskPhaseAccepted = "Accepted"

	// TaskPhaseRunning means the task's Job exists and hasn't finished.
	TaskPhaseRunning = "Running"

	// TaskPhaseSucceeded means the task's Job completed.
	TaskPhaseSucceeded = "Succeeded"

	// TaskPhaseFailed means the task was refused or its Job failed.
	TaskPhaseFailed = "Failed"

	// TaskPhaseCancelled means the task was cancelled before it finished.
	TaskPhaseCancelled = "Cancelled"

	// TaskPhaseEnded means the control plane answered a report with
	// FailedPrecondition or NotFound: it already finished the task, so the
	// operator stopped reporting it.
	TaskPhaseEnded = "Ended"
)

// Condition types and reasons on a Task's status. The Site reasons
// ReasonCredentialsInvalid and ReasonSiteMismatch apply to Tasks too.
const (
	// ConditionReported reports whether the operator could tell the data
	// plane the task's state. It's False while a report can't be sent or
	// wasn't acknowledged, and the operator keeps trying.
	ConditionReported = "Reported"

	// ReasonReported means the data plane acknowledged the last report.
	ReasonReported = "Reported"

	// ReasonReportFailed means the last report failed; the message has the
	// data plane's error.
	ReasonReportFailed = "ReportFailed"

	// ReasonSiteNotFound means the Task's Site doesn't exist, so there are
	// no credentials to report with.
	ReasonSiteNotFound = "SiteNotFound"

	// ReasonTaskEnded means the control plane already finished the task, so
	// the operator stopped reporting it.
	ReasonTaskEnded = "TaskEnded"
)

type (
	// TaskSpec defines a task delivered to a Site. The operator writes it once
	// from a delivery. Everything but cancel is immutable, and cancel can only
	// go from false to true. Every new spec field needs its own immutability
	// rule below, or it stays editable.
	// +kubebuilder:validation:XValidation:rule="self.cancel || !oldSelf.cancel",message="cancel can't go from true to false"
	// +kubebuilder:validation:XValidation:rule="has(self.permissions) == has(oldSelf.permissions) && (!has(self.permissions) || self.permissions == oldSelf.permissions)",message="permissions are immutable"
	// +kubebuilder:validation:XValidation:rule="has(self.retention) == has(oldSelf.retention) && (!has(self.retention) || self.retention == oldSelf.retention)",message="retention is immutable"
	// +kubebuilder:validation:XValidation:rule="self.temporalAccess == oldSelf.temporalAccess",message="temporalAccess is immutable"
	TaskSpec struct {
		// SiteName names the Site the task was delivered to.
		// +kubebuilder:validation:MinLength=1
		// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="siteName is immutable"
		SiteName string `json:"siteName"`

		// Kind is the task's kind, as the control plane delivered it.
		// +kubebuilder:validation:MinLength=1
		// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="kind is immutable"
		Kind string `json:"kind"`

		// Manifest is the task's manifest, a JSON string.
		// +kubebuilder:validation:MinLength=1
		// +kubebuilder:validation:MaxLength=262144
		// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="manifest is immutable"
		Manifest string `json:"manifest"`

		// Permissions are the Kubernetes permissions the task asked for. The
		// operator checks the Site's ServiceAccount holds each one.
		// +kubebuilder:validation:MaxItems=100
		// +listType=atomic
		// +optional
		Permissions []TaskPermission `json:"permissions,omitempty"`

		// Retention overrides the Site's retention for this task. At least 1m.
		// +kubebuilder:validation:XValidation:rule="duration(self) >= duration('1m')",message="must be at least 1m"
		// +optional
		Retention *metav1.Duration `json:"retention,omitempty"`

		// TemporalAccess says the task needs the Site's Temporal connection
		// details. The control plane only asks: the Site's
		// spec.temporal.allowedImages decides which containers get them.
		// +kubebuilder:default=false
		// +optional
		TemporalAccess bool `json:"temporalAccess,omitempty"`

		// Cancel asks the operator to stop the task. It can only be set, never
		// cleared.
		// +kubebuilder:default=false
		// +optional
		Cancel bool `json:"cancel,omitempty"`
	}

	// TaskPermission is one Kubernetes permission a task needs.
	TaskPermission struct {
		// Verb is the verb, such as get or list.
		// +kubebuilder:validation:MinLength=1
		Verb string `json:"verb"`

		// Group is the API group. Empty means the core group.
		// +optional
		Group string `json:"group,omitempty"`

		// Resource is the resource, such as configmaps.
		// +kubebuilder:validation:MinLength=1
		Resource string `json:"resource"`

		// Name limits the permission to one object. Empty means any.
		// +optional
		Name string `json:"name,omitempty"`
	}

	// TaskStatus is the observed state of a Task.
	TaskStatus struct {
		// Phase is where the task is in its life.
		// +kubebuilder:validation:Enum=Accepted;Running;Succeeded;Failed;Cancelled;Ended
		// +optional
		Phase string `json:"phase,omitempty"`

		// Reason says why the task is in its phase, for example why a manifest
		// was refused or how the Job failed.
		// +optional
		Reason string `json:"reason,omitempty"`

		// JobName names the task's Job in the Task's namespace.
		// +optional
		JobName string `json:"jobName,omitempty"`

		// FinishedAt is when the task reached a final phase.
		// +optional
		FinishedAt *metav1.Time `json:"finishedAt,omitempty"`

		// ReportedPhase is the last phase the data plane acknowledged.
		// +optional
		ReportedPhase string `json:"reportedPhase,omitempty"`

		// LastReportedAt is when the data plane last acknowledged a report.
		// +optional
		LastReportedAt *metav1.Time `json:"lastReportedAt,omitempty"`

		// Conditions represent the latest available observations of the
		// Task's state.
		// +optional
		// +listType=map
		// +listMapKey=type
		Conditions []metav1.Condition `json:"conditions,omitempty"`
	}

	// +kubebuilder:object:root=true
	// +kubebuilder:subresource:status
	// +kubebuilder:validation:XValidation:rule="self.metadata.name.matches('^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$')",message="metadata.name must be a lowercase UUID (the task ID)"
	// +kubebuilder:printcolumn:name="Site",type="string",JSONPath=".spec.siteName"
	// +kubebuilder:printcolumn:name="Kind",type="string",JSONPath=".spec.kind"
	// +kubebuilder:printcolumn:name="Phase",type="string",JSONPath=".status.phase"
	// +kubebuilder:printcolumn:name="Age",type="date",JSONPath=".metadata.creationTimestamp"

	// Task is the Schema for the tasks API.
	//
	// A Task's name is its task ID, a lowercase UUID. It lives in the
	// operator's task namespace and owns the task's Job and result Secret.
	Task struct {
		metav1.TypeMeta   `json:",inline"`
		metav1.ObjectMeta `json:"metadata,omitempty"`

		// Spec is the delivered task, written once by the Site reconciler.
		Spec TaskSpec `json:"spec"`

		// Status is the observed state of the Task.
		Status TaskStatus `json:"status,omitempty"`
	}

	// +kubebuilder:object:root=true

	// TaskList contains a list of Task.
	TaskList struct {
		metav1.TypeMeta `json:",inline"`
		metav1.ListMeta `json:"metadata,omitempty"`

		// Items are the Tasks in the list.
		Items []Task `json:"items"`
	}
)
