{{- define "swarmwatch.name" -}}
{{- default .Chart.Name .Values.nameOverride | trunc 63 | trimSuffix "-" -}}
{{- end -}}
{{- define "swarmwatch.fullname" -}}
{{- if .Values.fullnameOverride -}}
{{- .Values.fullnameOverride | trunc 63 | trimSuffix "-" -}}
{{- else -}}
{{- $name := default .Chart.Name .Values.nameOverride -}}
{{- if contains $name .Release.Name -}}
{{- .Release.Name | trunc 63 | trimSuffix "-" -}}
{{- else -}}
{{- printf "%s-%s" .Release.Name $name | trunc 63 | trimSuffix "-" -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- define "swarmwatch.labels" -}}
helm.sh/chart: {{ printf "%s-%s" .Chart.Name .Chart.Version }}
{{ include "swarmwatch.selectorLabels" . }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- end -}}
{{- define "swarmwatch.selectorLabels" -}}
app.kubernetes.io/name: {{ include "swarmwatch.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end -}}
{{- define "swarmwatch.image" -}}
{{- if and .Values.image.requireDigest (not .Values.image.digest) -}}
{{- fail "image.requireDigest is true but image.digest is empty: pin the image, e.g. --set image.digest=sha256:<digest> (crane digest <repo>:<tag>)" -}}
{{- end -}}
{{- if and .Values.image.digest (not (hasPrefix "sha256:" .Values.image.digest)) -}}
{{- fail "image.digest must look like sha256:<hex>" -}}
{{- end -}}
{{- if .Values.image.digest -}}
{{- printf "%s@%s" .Values.image.repository .Values.image.digest -}}
{{- else -}}
{{- printf "%s:%s" .Values.image.repository (default .Chart.AppVersion .Values.image.tag) -}}
{{- end -}}
{{- end -}}
{{- define "swarmwatch.hasToken" -}}
{{- if or .Values.ingest.token.existingSecret .Values.ingest.tokens.existingSecret }}true{{ end -}}
{{- end -}}
{{- define "swarmwatch.secretsChecksum" -}}
{{- $data := dict -}}
{{- /* Ingest and API token files hot-reload; only startup-read secrets roll the pod. */ -}}
{{- $oidcSecret := "" -}}
{{- if kindIs "map" .Values.auth.oidc.clientSecret }}{{ $oidcSecret = .Values.auth.oidc.clientSecret.existingSecret }}{{ end -}}
{{- range $n := (list .Values.ingest.tls.existingSecret $oidcSecret .Values.auth.metrics.existingSecret | compact | uniq) -}}
{{- $s := lookup "v1" "Secret" $.Release.Namespace $n -}}
{{- $_ := set $data $n (dig "data" (dict) $s) -}}
{{- end -}}
{{- toJson $data | sha256sum -}}
{{- end -}}

{{- define "swarmwatch.backupDir" -}}
{{- if .Values.backup.persistence.enabled -}}/var/lib/swarmwatch-backups{{- else -}}/var/lib/swarmwatch/backups{{- end -}}
{{- end -}}
{{- define "swarmwatch.backupClaim" -}}
{{- default (printf "%s-backups" (include "swarmwatch.fullname" .)) .Values.backup.persistence.existingClaim -}}
{{- end -}}
{{- /* The API token Secret token mode mounts: the operator's, or the one
the chart generates (templates/api-tokens-secret.yaml). */ -}}
{{- define "swarmwatch.apiTokensSecret" -}}
{{- default (printf "%s-api-tokens" (include "swarmwatch.fullname" .)) .Values.auth.token.existingSecret -}}
{{- end -}}

{{/*
Host names config (-hosts-config) as JSON, or empty when hosts.sources and
hosts.aliases are both empty. Host and token names only; no secrets.
*/}}
{{- define "swarmwatch.hostsConfig" -}}
{{- $h := .Values.hosts | default dict -}}
{{- $c := dict -}}
{{- with $h.sources }}{{- $_ := set $c "sources" . -}}{{- end -}}
{{- with $h.aliases }}{{- $_ := set $c "aliases" . -}}{{- end -}}
{{- if $c }}{{ toJson $c }}{{ end -}}
{{- end -}}
