{{- define "tmprl-connector-api.fullname" -}}
{{- if contains .Chart.Name .Release.Name -}}
{{- .Release.Name | trunc 63 | trimSuffix "-" -}}
{{- else -}}
{{- printf "%s-%s" .Release.Name .Chart.Name | trunc 63 | trimSuffix "-" -}}
{{- end -}}
{{- end -}}

{{/* The name of one plane's resources, e.g. <fullname>-dataplane. Takes (dict "ctx" . "component" "dataplane"). */}}
{{- define "tmprl-connector-api.componentName" -}}
{{- printf "%s-%s" (include "tmprl-connector-api.fullname" .ctx) .component | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{- define "tmprl-connector-api.selectorLabels" -}}
app.kubernetes.io/name: {{ .ctx.Chart.Name }}
app.kubernetes.io/instance: {{ .ctx.Release.Name }}
app.kubernetes.io/component: {{ .component }}
{{- end -}}

{{- define "tmprl-connector-api.labels" -}}
{{ include "tmprl-connector-api.selectorLabels" . }}
app.kubernetes.io/part-of: tmprl-connector
app.kubernetes.io/version: {{ .ctx.Chart.AppVersion | quote }}
app.kubernetes.io/managed-by: {{ .ctx.Release.Service }}
helm.sh/chart: {{ printf "%s-%s" .ctx.Chart.Name .ctx.Chart.Version }}
{{- end -}}

{{/* A plane's image reference. Takes (dict "ctx" . "image" .Values.dataplane.image). */}}
{{- define "tmprl-connector-api.image" -}}
{{- printf "%s:%s" .image.repository (.image.tag | default .ctx.Chart.AppVersion) -}}
{{- end -}}

{{- define "tmprl-connector-api.denylistConfigMap" -}}
{{- .Values.denylist.existingConfigMap | default (printf "%s-denylist" (include "tmprl-connector-api.fullname" .)) -}}
{{- end -}}

{{- define "tmprl-connector-api.oidcConfigMap" -}}
{{- .Values.controlplane.oidc.existingConfigMap | default (printf "%s-oidc-issuers" (include "tmprl-connector-api.fullname" .)) -}}
{{- end -}}
