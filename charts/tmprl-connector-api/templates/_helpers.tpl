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
{{- with $cp.tasks.images }}
tasks:
  images:
    {{- toYaml . | nindent 4 }}
{{- end }}
trustReloadInterval: {{ .Values.trustReloadInterval }}
shutdownTimeout: {{ .Values.shutdownTimeout }}
{{ include "tmprl-connector-api.temporalConfig" (dict "ctx" . "plane" "controlplane") }}
{{- end }}

{{/*
The control plane worker's config file (see controlplane/internal/config's
Worker). It holds only the health listener and Temporal: the database URL
comes from $DATABASE_URL, and the worker refuses any other key, so it can't be
handed the server's secrets.
*/}}
{{- define "tmprl-connector-api.workerConfig" -}}
health:
  addr: {{ printf ":%v" .Values.controlplane.worker.healthPort | quote }}
{{ include "tmprl-connector-api.temporalConfig" (dict "ctx" . "plane" "controlplane") }}
{{- end }}

{{/*
The Temporal settings a plane uses, as YAML. Takes (dict "ctx" . "plane"
"controlplane") or "dataplane". A plane's own temporal block replaces the
top-level one wholesale when it's set, never field by field, so one plane's
credentials can't be paired with another's. Omitted tls and apiKey maps are
filled in so the templates can read them.
*/}}
{{- define "tmprl-connector-api.temporalSettings" -}}
{{- $own := (index .ctx.Values .plane).temporal -}}
{{- $t := deepCopy (ternary $own .ctx.Values.temporal (not (empty $own))) -}}
{{- $_ := set $t "tls" (default dict $t.tls) -}}
{{- $_ := set $t "apiKey" (default dict $t.apiKey) -}}
{{- $_ := set $t.apiKey "key" (default "api-key" $t.apiKey.key) -}}
{{- toYaml $t -}}
{{- end }}

{{/* Where a plane's Temporal settings come from, for error messages. */}}
{{- define "tmprl-connector-api.temporalPath" -}}
{{- if not (empty (index .ctx.Values .plane).temporal) -}}{{ .plane }}.temporal{{- else -}}temporal{{- end -}}
{{- end }}

{{/*
The temporal block of the control plane's and worker's config files (see
internal/temporal's Config), with paths matching the temporalVolumeMounts.
validate.yaml checks the values first.
*/}}
{{- define "tmprl-connector-api.temporalConfig" -}}
{{- $t := include "tmprl-connector-api.temporalSettings" . | fromYaml -}}
temporal:
  hostPort: {{ $t.hostPort | quote }}
  namespace: {{ $t.namespace | quote }}
  {{- if $t.tls.enabled }}
  tls:
    enabled: true
    {{- if $t.tls.caCert }}
    caFile: /etc/tmprl/temporal-tls/ca.crt
    {{- end }}
    {{- if $t.tls.clientCert }}
    certFile: /etc/tmprl/temporal-tls/tls.crt
    keyFile: /etc/tmprl/temporal-tls/tls.key
    {{- end }}
    {{- with $t.tls.serverName }}
    serverName: {{ . | quote }}
    {{- end }}
  {{- end }}
  {{- if $t.apiKey.secretName }}
  apiKeyFile: /etc/tmprl/temporal-api-key/api-key
  {{- end }}
{{- end }}

{{/*
The data plane's --temporal-* flags, matching temporalConfig. Takes
(dict "ctx" . "plane" "dataplane").
*/}}
{{- define "tmprl-connector-api.temporalArgs" -}}
{{- $t := include "tmprl-connector-api.temporalSettings" . | fromYaml -}}
- --temporal-host-port={{ $t.hostPort }}
- --temporal-namespace={{ $t.namespace }}
{{- if $t.tls.enabled }}
- --temporal-tls
{{- if $t.tls.caCert }}
- --temporal-ca-file=/etc/tmprl/temporal-tls/ca.crt
{{- end }}
{{- if $t.tls.clientCert }}
- --temporal-cert-file=/etc/tmprl/temporal-tls/tls.crt
- --temporal-key-file=/etc/tmprl/temporal-tls/tls.key
{{- end }}
{{- with $t.tls.serverName }}
- --temporal-server-name={{ . }}
{{- end }}
{{- end }}
{{- if $t.apiKey.secretName }}
- --temporal-api-key-file=/etc/tmprl/temporal-api-key/api-key
{{- end }}
{{- end }}

{{/*
The Temporal Secrets' volumeMounts, for any pod that talks to Temporal. Takes
(dict "ctx" . "plane" "controlplane") or "dataplane", so a pod mounts only its
own plane's Secrets.
*/}}
{{- define "tmprl-connector-api.temporalVolumeMounts" -}}
{{- $t := include "tmprl-connector-api.temporalSettings" . | fromYaml -}}
{{- if $t.tls.secretName }}
- name: temporal-tls
  mountPath: /etc/tmprl/temporal-tls
  readOnly: true
{{- end }}
{{- if $t.apiKey.secretName }}
- name: temporal-api-key
  mountPath: /etc/tmprl/temporal-api-key
  readOnly: true
{{- end }}
{{- end }}

{{/* The Temporal Secrets' volumes, matching temporalVolumeMounts. */}}
{{- define "tmprl-connector-api.temporalVolumes" -}}
{{- $t := include "tmprl-connector-api.temporalSettings" . | fromYaml -}}
{{- with $t.tls.secretName }}
- name: temporal-tls
  secret:
    secretName: {{ . }}
    items:
      {{- if $t.tls.caCert }}
      - {key: ca.crt, path: ca.crt}
      {{- end }}
      {{- if $t.tls.clientCert }}
      - {key: tls.crt, path: tls.crt}
      - {key: tls.key, path: tls.key}
      {{- end }}
{{- end }}
{{- with $t.apiKey.secretName }}
- name: temporal-api-key
  secret:
    secretName: {{ . }}
    items:
      - {key: {{ $t.apiKey.key }}, path: api-key}
{{- end }}
{{- end }}
