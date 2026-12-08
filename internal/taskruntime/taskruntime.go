// Package taskruntime is the contract between the operator and the task
// containers it runs: the environment variables a task container gets, the
// credential files in its Temporal mount, and the result Secret's key and
// owner. Both sides import it, so neither can rename its copy alone.
//
// The operator's reserved names (the TMPRL_ prefix, /var/run/tmprl, and the
// tmprl-temporal volume) are its refusal policy, not part of this contract,
// and live in operator/internal/tasks.
package taskruntime

const (
	// EnvTaskID holds the task's ID.
	EnvTaskID = "TMPRL_TASK_ID"
	// EnvTaskUID holds the UID of the Task, the result Secret's owner.
	EnvTaskUID = "TMPRL_TASK_UID"
	// EnvResultSecret holds the name of the Secret the task writes its
	// result to.
	EnvResultSecret = "TMPRL_RESULT_SECRET"

	// EnvTemporalHostPort holds the Temporal frontend's host:port.
	EnvTemporalHostPort = "TMPRL_TEMPORAL_HOST_PORT"
	// EnvTemporalServerName holds the TLS server name to verify, when set.
	EnvTemporalServerName = "TMPRL_TEMPORAL_SERVER_NAME"
	// EnvTemporalTLS holds "true" when the connection uses TLS.
	EnvTemporalTLS = "TMPRL_TEMPORAL_TLS"
	// EnvTemporalCredsDir holds the directory of the credential files,
	// when the task has a credentials copy.
	EnvTemporalCredsDir = "TMPRL_TEMPORAL_CREDENTIALS_DIR"
	// EnvPrometheusURL holds the Prometheus URL, when set.
	EnvPrometheusURL = "TMPRL_PROMETHEUS_URL"
	// EnvPrometheusSelector holds the Prometheus selector, when set.
	EnvPrometheusSelector = "TMPRL_PROMETHEUS_SELECTOR"

	// FileToken is the Temporal API token file.
	FileToken = "token"
	// FileTLSCert is the client certificate file.
	FileTLSCert = "tls.crt"
	// FileTLSKey is the client key file.
	FileTLSKey = "tls.key"
	// FileCA is the Temporal CA bundle file.
	FileCA = "ca.crt"
	// FilePromToken is the Prometheus token file.
	FilePromToken = "prometheus-token"
	// FilePromCA is the Prometheus CA bundle file.
	FilePromCA = "prometheus-ca.crt"

	// ResultKey is the key in the result Secret a task writes its result to.
	ResultKey = "result.json"

	// TaskAPIVersion is the apiVersion of the Task that owns the result
	// Secret.
	TaskAPIVersion = "tmprl.pseudomuto.com/v1alpha1"
	// TaskKind is the kind of the Task that owns the result Secret.
	TaskKind = "Task"
)

// CredentialFiles returns the only keys of a Site's Temporal Secret that are
// copied for a task, and so the files a gated container finds in its
// credentials mount. Each call returns a new slice, so a caller can't change
// what a later call sees.
func CredentialFiles() []string {
	return []string{
		FileTLSCert, FileTLSKey, FileCA,
		FileToken, FilePromToken, FilePromCA,
	}
}
