{{- define "tmprl-connector.fullname" -}}
{{- if contains .Chart.Name .Release.Name -}}
{{- .Release.Name | trunc 63 | trimSuffix "-" -}}
{{- else -}}
{{- printf "%s-%s" .Release.Name .Chart.Name | trunc 63 | trimSuffix "-" -}}
{{- end -}}
{{- end -}}

{{- define "tmprl-connector.selectorLabels" -}}
app.kubernetes.io/name: {{ .Chart.Name }}
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end -}}

{{- define "tmprl-connector.labels" -}}
{{ include "tmprl-connector.selectorLabels" . }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
helm.sh/chart: {{ printf "%s-%s" .Chart.Name .Chart.Version }}
{{- end -}}

{{- /*
The site health monitor's namespace when monitoring is on, else empty. It
holds copies of Sites' Temporal credentials, so it must not be the release
namespace (the site credentials) or the task namespace (task
ServiceAccounts write Secrets there).
*/ -}}
{{- define "tmprl-connector.monitorNamespace" -}}
{{- if .Values.monitor.enabled -}}
{{- $ns := required "monitor.namespace is required when monitor.enabled is true" .Values.monitor.namespace -}}
{{- if eq $ns .Release.Namespace -}}
{{- fail "monitor.namespace must differ from the release namespace, which holds the site credentials" -}}
{{- end -}}
{{- if eq $ns (.Values.tasks.namespace | default "") -}}
{{- fail "monitor.namespace must differ from tasks.namespace" -}}
{{- end -}}
{{- $ns -}}
{{- end -}}
{{- end -}}

{{- /*
The namespace tasks run in, or empty when tasks are off. Never the release
namespace, which holds the site credentials.
*/ -}}
{{- define "tmprl-connector.taskNamespace" -}}
{{- with .Values.tasks.namespace -}}
{{- if eq . $.Release.Namespace -}}
{{- fail "tasks.namespace must differ from the release namespace, which holds the site credentials" -}}
{{- end -}}
{{- . -}}
{{- end -}}
{{- end -}}
