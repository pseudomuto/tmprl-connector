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

{{/*
The control plane's config file (see controlplane/internal/config), with paths
matching the controlplane Deployment's volume mounts. Shared by its ConfigMap
and the Deployment's checksum/config annotation, so they always agree.
*/}}
{{- define "tmprl-connector-api.controlplaneConfig" -}}
{{- $cp := .Values.controlplane -}}
addr: {{ printf ":%v" $cp.service.port | quote }}
key: /etc/tmprl/server/tls.key
cert: /etc/tmprl/server/tls.crt
health:
  addr: {{ printf ":%v" $cp.healthPort | quote }}
auth:
  addr: {{ printf ":%v" $cp.auth.port | quote }}
  {{- if $cp.auth.tls.secretName }}
  key: /etc/tmprl/auth/tls.key
  cert: /etc/tmprl/auth/tls.crt
  {{- end }}
  publicUrl: {{ $cp.auth.publicUrl | quote }}
  grpcAddress: {{ $cp.auth.grpcAddress | quote }}
dex:
  issuer: {{ $cp.dex.issuer | quote }}
  webUrl: {{ $cp.dex.webUrl | quote }}
  grpcAddr: {{ $cp.dex.grpcAddr | quote }}
  caFile: /etc/tmprl/dex-api/ca.crt
  certFile: /etc/tmprl/dex-api/tls.crt
  keyFile: /etc/tmprl/dex-api/tls.key
  {{- with $cp.dex.ignoredConnectors }}
  ignoredConnectors:
    {{- toYaml . | nindent 2 }}
  {{- end }}
{{- if or $cp.oidc.ca.secretName $cp.oidc.allowedPrivateHosts }}
oidc:
  {{- if $cp.oidc.ca.secretName }}
  caFile: /etc/tmprl/oidc-ca/ca.pem
  {{- end }}
  {{- with $cp.oidc.allowedPrivateHosts }}
  allowedPrivateHosts:
    {{- toYaml . | nindent 2 }}
  {{- end }}
{{- end }}
denylistFile: /etc/tmprl/denylist/denied.txt
{{- if .Values.issuingCA.secretName }}
issuingCA:
  caCert: /etc/tmprl/issuing-ca/tls.crt
  caKey: /etc/tmprl/issuing-ca/tls.key
  certLifetime: {{ .Values.issuingCA.certLifetime }}
{{- end }}
trustReloadInterval: {{ .Values.trustReloadInterval }}
shutdownTimeout: {{ .Values.shutdownTimeout }}
{{- end }}
