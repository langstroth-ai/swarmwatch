{{- /* API/UI authentication (docs/adr/0007-api-auth.md). Secrets are files
from Secrets, never values or env; non-secret settings are flags. The one
Secret the chart makes is the token-mode admin token when
auth.token.existingSecret is empty (templates/api-tokens-secret.yaml). */ -}}

{{- define "swarmwatch.authChecks" -}}
{{- $a := .Values.auth -}}
{{- $api := .Values.api -}}
{{- if not (has $a.mode (list "none" "token" "oidc" "proxy")) }}
{{- fail (printf "auth.mode %q: want none, token, oidc or proxy" $a.mode) }}
{{- end }}
{{- $svcType := default "ClusterIP" $api.service.type }}
{{- $exposed := or (ne $svcType "ClusterIP") $api.ingress.enabled }}
{{- if and $exposed (eq $a.mode "none") }}
{{- fail "the API/UI can only be exposed (api.service.type LoadBalancer/NodePort or api.ingress.enabled) with auth.mode token, oidc or proxy: mode none has no login. Use kubectl port-forward, or set auth.mode" }}
{{- end }}
{{- if and (ne $svcType "ClusterIP") (not $api.service.tlsTerminated) }}
{{- fail "api.service.type LoadBalancer/NodePort needs TLS: swarmwatch serves plain HTTP, so put a TLS-terminating load balancer in front and set api.service.tlsTerminated=true, or use api.ingress with tls" }}
{{- end }}
{{- if and $api.ingress.enabled (not $api.ingress.hosts) }}
{{- fail "api.ingress.enabled needs api.ingress.hosts" }}
{{- end }}
{{- if and $api.ingress.enabled (not $api.ingress.tls) }}
{{- fail "api.ingress.enabled needs api.ingress.tls: session cookies are Secure and tokens must not cross the network in clear" }}
{{- end }}
{{- if or (hasKey $a.token "tokens") (hasKey $a.token "value") (kindIs "string" $a.oidc.clientSecret) (hasKey $a.metrics "token") }}
{{- fail "auth secrets come from existing Secrets only (auth.token.existingSecret, auth.oidc.clientSecret.existingSecret, auth.metrics.existingSecret); never values" }}
{{- end }}
{{- if and .Values.serviceMonitor.enabled (ne $a.mode "none") (not $a.metrics.existingSecret) }}
{{- fail (printf "serviceMonitor.enabled with auth.mode %s needs auth.metrics.existingSecret: /metrics needs a principal, so Prometheus would get 401" $a.mode) }}
{{- end }}
{{- range .Values.extraArgs }}
{{- if regexMatch "^--?(auth-|api-token|metrics-token|(otlp-no-auth|otlp-insecure|listen)(=|$))" (toString .) }}
{{- fail (printf "extraArgs must not set %q: it would override the auth, ingest-auth or listen flags this chart renders and checks; use the auth.*, ingest.* and api.* values" (toString .)) }}
{{- end }}
{{- end }}
{{- range .Values.extraEnv }}
{{- if regexMatch "^SWARMWATCH_(AUTH_|API_TOKEN|METRICS_TOKEN|INGEST_TOKEN|OTLP_NO_AUTH|OTLP_INSECURE)" (toString .name) }}
{{- fail (printf "extraEnv must not set %s: auth and ingest-auth settings come from the auth.* and ingest.* values, and secrets from existing Secrets as files" .name) }}
{{- end }}
{{- end }}
{{- $mapped := or $a.roles.admin $a.roles.editor $a.roles.viewer $a.roles.default }}
{{- if eq $a.mode "oidc" }}
{{- if not (and $a.oidc.issuer $a.oidc.clientId $a.oidc.redirectUrl $a.oidc.clientSecret.existingSecret) }}
{{- fail "auth.mode oidc needs auth.oidc.issuer, clientId, redirectUrl and clientSecret.existingSecret" }}
{{- end }}
{{- if not (hasPrefix "https://" $a.oidc.issuer) }}
{{- fail "auth.oidc.issuer must be an https URL" }}
{{- end }}
{{- if not (and (hasPrefix "https://" $a.oidc.redirectUrl) (hasSuffix "/auth/callback" $a.oidc.redirectUrl)) }}
{{- fail "auth.oidc.redirectUrl must be https://<host>/auth/callback" }}
{{- end }}
{{- if not $mapped }}
{{- fail "auth.mode oidc needs auth.roles (admin, editor, viewer groups, or default)" }}
{{- end }}
{{- if and .Values.networkPolicy.enabled .Values.networkPolicy.restrictEgress (not .Values.networkPolicy.extraEgress) }}
{{- fail "auth.mode oidc with networkPolicy.restrictEgress needs networkPolicy.extraEgress: the server must reach the issuer (discovery, JWKS, token exchange), e.g. extraEgress: [{ports: [{port: 443, protocol: TCP}]}], or narrower with ipBlock" }}
{{- end }}
{{- end }}
{{- if eq $a.mode "proxy" }}
{{- if not $a.proxy.cidrs }}
{{- fail "auth.mode proxy needs auth.proxy.cidrs: the addresses of the authenticating proxy (identity headers from anyone else are ignored)" }}
{{- end }}
{{- if not $mapped }}
{{- fail "auth.mode proxy needs auth.roles (admin, editor, viewer groups, or default)" }}
{{- end }}
{{- range $a.proxy.cidrs }}
{{- if and (or (hasPrefix "127." (toString .)) (hasPrefix "::1" (toString .)) (hasPrefix "::ffff:127." (toString .))) (not $a.proxy.hosts) }}
{{- fail (printf "auth.proxy.cidrs %s is loopback (a kubectl port-forward, a sidecar or tailscale serve): set auth.proxy.hosts to the Host names the proxy forwards, or any local process and DNS-rebinding web pages could claim an identity" (toString .)) }}
{{- end }}
{{- end }}
{{- end }}
{{- end -}}

{{- define "swarmwatch.authArgs" -}}
{{- $a := .Values.auth }}
- {{ printf "-auth-mode=%s" ($a.mode) | quote }}
{{- if eq $a.mode "none" }}
# Reachable only through port-forward or the ClusterIP Service (enforced at render).
- -auth-allow-unauthenticated
# DNS rebinding: with no login, answer only on the API Service's names
# (plus loopback names and IP addresses, which cannot be rebound).
{{- $svc := printf "%s-api" (include "swarmwatch.fullname" .) }}
{{- $domain := default "cluster.local" .Values.clusterDomain }}
{{- $hosts := list $svc (printf "%s.%s" $svc .Release.Namespace) (printf "%s.%s.svc" $svc .Release.Namespace) (printf "%s.%s.svc.%s" $svc .Release.Namespace $domain) }}
- {{ printf "-allowed-hosts=%s" (join "," (concat $hosts ($a.allowedHosts | default list))) | quote }}
{{- end }}
{{- if or (eq $a.mode "token") (and (eq $a.mode "proxy") $a.token.existingSecret) }}
- -auth-tokens-dir=/etc/swarmwatch/api-tokens
{{- end }}
{{- if eq $a.mode "oidc" }}
- {{ printf "-auth-oidc-issuer=%s" ($a.oidc.issuer) | quote }}
- {{ printf "-auth-oidc-client-id=%s" ($a.oidc.clientId) | quote }}
- -auth-oidc-client-secret-file=/etc/swarmwatch/oidc/client-secret
- {{ printf "-auth-oidc-redirect-url=%s" ($a.oidc.redirectUrl) | quote }}
- {{ printf "-auth-oidc-scopes=%s" (join "," $a.oidc.scopes) | quote }}
- {{ printf "-auth-oidc-algs=%s" (join "," $a.oidc.algs) | quote }}
- {{ printf "-auth-roles-claim=%s" ($a.oidc.rolesClaim) | quote }}
{{- with $a.oidc.audiences }}
- {{ printf "-auth-oidc-audiences=%s" (join "," .) | quote }}
{{- end }}
{{- end }}
{{- if or (eq $a.mode "oidc") (eq $a.mode "proxy") }}
{{- with $a.roles.admin }}
- {{ printf "-auth-admin-groups=%s" (join "," .) | quote }}
{{- end }}
{{- with $a.roles.editor }}
- {{ printf "-auth-editor-groups=%s" (join "," .) | quote }}
{{- end }}
{{- with $a.roles.viewer }}
- {{ printf "-auth-viewer-groups=%s" (join "," .) | quote }}
{{- end }}
{{- with $a.roles.default }}
- {{ printf "-auth-default-role=%s" (.) | quote }}
{{- end }}
{{- end }}
{{- with $a.proxy.cidrs }}
- {{ printf "-auth-proxy-cidrs=%s" (join "," .) | quote }}
{{- end }}
{{- if eq $a.mode "proxy" }}
- {{ printf "-auth-proxy-user-header=%s" ($a.proxy.userHeader) | quote }}
- {{ printf "-auth-proxy-groups-header=%s" ($a.proxy.groupsHeader) | quote }}
{{- with $a.proxy.hosts }}
- {{ printf "-auth-proxy-hosts=%s" (join "," .) | quote }}
{{- end }}
{{- end }}
{{- with $a.sessionTTL }}
- {{ printf "-auth-session-ttl=%s" (.) | quote }}
{{- end }}
{{- if $a.metrics.existingSecret }}
- -metrics-token-file=/etc/swarmwatch/metrics/token
{{- end }}
{{- end -}}

{{- define "swarmwatch.authVolumeMounts" -}}
{{- $a := .Values.auth }}
{{- if or (eq $a.mode "token") (and (eq $a.mode "proxy") $a.token.existingSecret) }}
- name: api-tokens
  mountPath: /etc/swarmwatch/api-tokens
  readOnly: true
{{- end }}
{{- if eq $a.mode "oidc" }}
- name: oidc
  mountPath: /etc/swarmwatch/oidc
  readOnly: true
{{- end }}
{{- if $a.metrics.existingSecret }}
- name: metrics-token
  mountPath: /etc/swarmwatch/metrics
  readOnly: true
{{- end }}
{{- end -}}

{{- define "swarmwatch.authVolumes" -}}
{{- $a := .Values.auth }}
{{- if or (eq $a.mode "token") (and (eq $a.mode "proxy") $a.token.existingSecret) }}
# Re-read every 10s: deleting a key revokes that token and its sessions
# without a restart.
- name: api-tokens
  secret:
    secretName: {{ include "swarmwatch.apiTokensSecret" . }}
    defaultMode: 0400
{{- end }}
{{- if eq $a.mode "oidc" }}
- name: oidc
  secret:
    secretName: {{ $a.oidc.clientSecret.existingSecret }}
    defaultMode: 0400
    items:
      - { key: {{ $a.oidc.clientSecret.existingSecretKey }}, path: client-secret }
{{- end }}
{{- if $a.metrics.existingSecret }}
- name: metrics-token
  secret:
    secretName: {{ $a.metrics.existingSecret }}
    defaultMode: 0400
    items:
      - { key: {{ $a.metrics.existingSecretKey }}, path: token }
{{- end }}
{{- end -}}
