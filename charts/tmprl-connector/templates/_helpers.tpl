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

{{- /*
The managed namespaces, comma-joined, or empty when there are none. Each must
be a DNS label, differ from the release namespace (the site credentials), the
task namespace, the monitor namespace, and the system namespaces (default and
kube-*), and appear once. The operator checks the same at
startup (operator/internal/clusters.ValidateNamespaces).
*/ -}}
{{- define "tmprl-connector.managedNamespaces" -}}
{{- $task := include "tmprl-connector.taskNamespace" . -}}
{{- $monitor := include "tmprl-connector.monitorNamespace" . -}}
{{- $seen := dict -}}
{{- $managed := include "tmprl-connector.managedNamespaceList" . | fromJsonArray -}}
{{- range $i, $ns := $managed -}}
{{- if not $ns -}}
{{- fail (printf "temporal.managedNamespaces: entry %d is empty" (add1 $i)) -}}
{{- end -}}
{{- if or (gt (len $ns) 63) (not (regexMatch "^[a-z0-9]([-a-z0-9]*[a-z0-9])?$" $ns)) -}}
{{- fail (printf "temporal.managedNamespaces: %q isn't a DNS label" $ns) -}}
{{- end -}}
{{- if or (eq $ns "default") (hasPrefix "kube-" $ns) -}}
{{- fail (printf "temporal.managedNamespaces: %q is a system namespace" $ns) -}}
{{- end -}}
{{- end -}}
{{- range $managed -}}
{{- if eq . $.Release.Namespace -}}
{{- fail (printf "temporal.managedNamespaces: %q is the release namespace, which holds the site credentials" .) -}}
{{- end -}}
{{- if and $task (eq . $task) -}}
{{- fail (printf "temporal.managedNamespaces: %q is tasks.namespace" .) -}}
{{- end -}}
{{- if and $monitor (eq . $monitor) -}}
{{- fail (printf "temporal.managedNamespaces: %q is monitor.namespace" .) -}}
{{- end -}}
{{- if hasKey $seen . -}}
{{- fail (printf "temporal.managedNamespaces: %q is listed twice" .) -}}
{{- end -}}
{{- $_ := set $seen . true -}}
{{- end -}}
{{- join "," $managed -}}
{{- end -}}

{{- /*
temporal.managedNamespaces as a JSON array, empty when unset. Values reused
from a chart that predates it (`helm upgrade --reuse-values`) have no
temporal key at all.
*/ -}}
{{- define "tmprl-connector.managedNamespaceList" -}}
{{- (.Values.temporal | default dict).managedNamespaces | default list | toJson -}}
{{- end -}}
