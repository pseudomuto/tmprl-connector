package taskruntime_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/pseudomuto/tmprl-connector/internal/taskruntime"
)

func TestCredentialFiles(t *testing.T) {
	t.Parallel()

	want := []string{
		"tls.crt", "tls.key", "ca.crt",
		"token", "prometheus-token", "prometheus-ca.crt",
	}

	t.Run("lists the recognized credential files in order", func(t *testing.T) {
		t.Parallel()

		require.Equal(t, want, taskruntime.CredentialFiles())
	})

	t.Run("a caller's changes don't reach the next call", func(t *testing.T) {
		t.Parallel()

		first := taskruntime.CredentialFiles()
		_ = append(first, "extra")
		first[0] = "overwritten"

		require.Equal(t, want, taskruntime.CredentialFiles())
	})
}

func TestNames(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct{ got, want string }{
		"EnvTaskID":             {taskruntime.EnvTaskID, "TMPRL_TASK_ID"},
		"EnvTaskUID":            {taskruntime.EnvTaskUID, "TMPRL_TASK_UID"},
		"EnvResultSecret":       {taskruntime.EnvResultSecret, "TMPRL_RESULT_SECRET"},
		"EnvTemporalHostPort":   {taskruntime.EnvTemporalHostPort, "TMPRL_TEMPORAL_HOST_PORT"},
		"EnvTemporalServerName": {taskruntime.EnvTemporalServerName, "TMPRL_TEMPORAL_SERVER_NAME"},
		"EnvTemporalTLS":        {taskruntime.EnvTemporalTLS, "TMPRL_TEMPORAL_TLS"},
		"EnvTemporalCredsDir":   {taskruntime.EnvTemporalCredsDir, "TMPRL_TEMPORAL_CREDENTIALS_DIR"},
		"EnvPrometheusURL":      {taskruntime.EnvPrometheusURL, "TMPRL_PROMETHEUS_URL"},
		"EnvPrometheusSelector": {taskruntime.EnvPrometheusSelector, "TMPRL_PROMETHEUS_SELECTOR"},
		"FileToken":             {taskruntime.FileToken, "token"},
		"FileTLSCert":           {taskruntime.FileTLSCert, "tls.crt"},
		"FileTLSKey":            {taskruntime.FileTLSKey, "tls.key"},
		"FileCA":                {taskruntime.FileCA, "ca.crt"},
		"FilePromToken":         {taskruntime.FilePromToken, "prometheus-token"},
		"FilePromCA":            {taskruntime.FilePromCA, "prometheus-ca.crt"},
		"ResultKey":             {taskruntime.ResultKey, "result.json"},
		"TaskAPIVersion":        {taskruntime.TaskAPIVersion, "tmprl.pseudomuto.com/v1alpha1"},
		"TaskKind":              {taskruntime.TaskKind, "Task"},
	} {
		t.Run(name+" keeps its wire value", func(t *testing.T) {
			t.Parallel()

			require.Equal(t, tc.want, tc.got)
		})
	}
}
