#!/usr/bin/env bash
# Render tests for the chart's API exposure and auth rules (ADR 0007).
# Usage: deploy/helm/swarmwatch/ci/render-test.sh   (needs helm)
set -euo pipefail
chart=$(cd "$(dirname "$0")/.." && pwd)
base=(--kube-version 1.31.0 --set ingest.token.existingSecret=swarmwatch-ingest)
fails=0

render() { helm template t "$chart" "${base[@]}" "$@" 2>&1; }

# NOTES.txt: helm template does not print it (helm 3) and install --dry-run
# needs a cluster, so render it through tpl from a scratch copy of the chart.
scratch=$(mktemp -d)
trap 'rm -rf "$scratch"' EXIT
cp -R "$chart" "$scratch/swarmwatch"
cp "$chart/templates/NOTES.txt" "$scratch/swarmwatch/files/notes.tpl"
cat >"$scratch/swarmwatch/templates/zz-notes-test.yaml" <<'TPL'
apiVersion: v1
kind: ConfigMap
metadata: { name: notes-test }
data:
  notes: {{ tpl (.Files.Get "files/notes.tpl") . | toJson }}
TPL
notes() { # helm args... -> the rendered NOTES.txt
  local out
  out=$(helm template t "$scratch/swarmwatch" "${base[@]}" --show-only templates/zz-notes-test.yaml "$@" 2>&1) || { echo "$out"; return 1; }
  sed -n 's/^  notes: //p' <<<"$out" | jq -r .
}

notes_has() { # want-regex (or !regex), helm args...
  local want=$1; shift
  local out
  if ! out=$(notes "$@"); then
    echo "FAIL NOTES did not render: $*"; echo "$out" | tail -3; fails=$((fails + 1)); return
  fi
  if [[ $want == '!'* ]]; then
    if grep -qE -- "${want:1}" <<<"$out"; then echo "FAIL NOTES has \"${want:1}\": $*"; fails=$((fails + 1)); return; fi
  elif ! grep -qE -- "$want" <<<"$out"; then
    echo "FAIL NOTES lacks \"$want\": $*"; fails=$((fails + 1)); return
  fi
  echo "ok   NOTES ${want}: $*"
}

refuse() { # want-substring, helm args...
  local want=$1; shift
  local out
  if out=$(render "$@"); then
    echo "FAIL rendered, want refusal ($want): $*"; fails=$((fails + 1)); return
  fi
  if ! grep -qF -- "$want" <<<"$out"; then
    echo "FAIL refusal lacks \"$want\": $*"; echo "$out" | tail -3; fails=$((fails + 1)); return
  fi
  echo "ok   refuses: $*"
}

accept() { # helm args... -- grep patterns that must appear
  local args=() pats=() seen=0
  for a in "$@"; do
    if [ "$a" = "--" ]; then seen=1; continue; fi
    if [ $seen = 0 ]; then args+=("$a"); else pats+=("$a"); fi
  done
  local out
  if ! out=$(render ${args[@]+"${args[@]}"}); then
    echo "FAIL refused, want render: ${args[*]-}"; echo "$out" | tail -3; fails=$((fails + 1)); return
  fi
  for p in "${pats[@]}"; do
    if [[ $p == '!'* ]]; then
      if grep -qE -- "${p:1}" <<<"$out"; then echo "FAIL found \"${p:1}\": ${args[*]-}"; fails=$((fails + 1)); return; fi
    elif ! grep -qE -- "$p" <<<"$out"; then
      echo "FAIL missing \"$p\": ${args[*]-}"; fails=$((fails + 1)); return
    fi
  done
  echo "ok   renders: ${args[*]-}"
}

ing=(--set api.ingress.enabled=true --set 'api.ingress.hosts[0].host=sw.example.com')
tls=(--set 'api.ingress.tls[0].secretName=sw-tls' --set 'api.ingress.tls[0].hosts[0]=sw.example.com')
tok=(--set auth.mode=token --set auth.token.existingSecret=swarmwatch-api-tokens)
oidc=(--set auth.mode=oidc --set auth.oidc.issuer=https://id.example.com --set auth.oidc.clientId=swarmwatch
  --set auth.oidc.redirectUrl=https://sw.example.com/auth/callback --set auth.oidc.clientSecret.existingSecret=sw-oidc
  --set 'auth.roles.admin[0]=sw-admins' --set 'auth.roles.viewer[0]=staff'
  --set 'networkPolicy.extraEgress[0].ports[0].port=443')

# Refusals: no login means no exposure; exposure needs TLS; secrets only by reference.
none=(--set auth.mode=none)
refuse "only be exposed" "${none[@]}" --set api.service.type=LoadBalancer --set api.service.tlsTerminated=true
refuse "only be exposed" "${none[@]}" --set api.service.type=NodePort --set api.service.tlsTerminated=true
refuse "only be exposed" "${none[@]}" "${ing[@]}" "${tls[@]}"
refuse "needs TLS" "${tok[@]}" --set api.service.type=LoadBalancer
refuse "needs api.ingress.tls" "${tok[@]}" "${ing[@]}"
refuse "needs api.ingress.hosts" "${tok[@]}" --set api.ingress.enabled=true "${tls[@]}"
refuse "auth.mode oidc needs auth.oidc.issuer" --set auth.mode=oidc
refuse "issuer must be an https URL" "${oidc[@]}" --set auth.oidc.issuer=http://id.example.com
refuse "redirectUrl must be" "${oidc[@]}" --set auth.oidc.redirectUrl=https://sw.example.com/cb
refuse "needs auth.roles" "${oidc[@]}" --set 'auth.roles.admin=null' --set 'auth.roles.viewer=null'
refuse "auth.proxy.cidrs" --set auth.mode=proxy --set 'auth.roles.viewer[0]=staff'
refuse "needs auth.roles" --set auth.mode=proxy --set 'auth.proxy.cidrs[0]=10.0.0.0/8'
refuse "want none, token, oidc or proxy" --set auth.mode=basic
refuse "existing Secrets only" "${oidc[@]}" --set auth.oidc.clientSecret=hunter2
refuse "existing Secrets only" "${tok[@]}" --set auth.token.tokens=x

# Restricted egress would cut the server off from the OIDC issuer.
refuse "needs networkPolicy.extraEgress" "${oidc[@]}" --set networkPolicy.extraEgress=null
accept "${oidc[@]}" --set networkPolicy.extraEgress=null --set networkPolicy.restrictEgress=false -- "-auth-mode=oidc"

# Prometheus would scrape 401 forever: auth on needs the metrics token.
refuse "needs auth.metrics.existingSecret" "${tok[@]}" --set serviceMonitor.enabled=true
# extraArgs/extraEnv must not override the auth flags after the checks ran.
refuse "extraArgs must not set" "${tok[@]}" "${ing[@]}" "${tls[@]}" --set 'extraArgs[0]=-auth-mode=none'
refuse "extraArgs must not set" --set 'extraArgs[0]=--auth-allow-unauthenticated'
refuse "extraArgs must not set" "${none[@]}" --set 'extraArgs[0]=-api-token=x'
refuse "extraEnv must not set" "${tok[@]}" --set 'extraEnv[0].name=SWARMWATCH_AUTH_MODE' --set 'extraEnv[0].value=none'
refuse "extraEnv must not set" "${none[@]}" --set 'extraEnv[0].name=SWARMWATCH_API_TOKEN' --set 'extraEnv[0].value=hunter2'
# Ingest auth, plaintext OTLP and the listen address are the chart's too.
for f in -otlp-no-auth --otlp-no-auth -otlp-no-auth=true -otlp-insecure --otlp-insecure=1 -listen=0.0.0.0:9000 --listen; do
  refuse "extraArgs must not set" "${tok[@]}" --set "extraArgs[0]=$f"
done
for e in SWARMWATCH_OTLP_NO_AUTH SWARMWATCH_OTLP_INSECURE SWARMWATCH_INGEST_TOKEN SWARMWATCH_INGEST_TOKEN_FILE; do
  refuse "extraEnv must not set" "${tok[@]}" --set "extraEnv[0].name=$e" --set 'extraEnv[0].value=1'
done
# Only the exact flags: a longer flag name that starts the same renders.
accept "${tok[@]}" --set 'extraArgs[0]=-listener-note' --set 'extraArgs[1]=-otlp-max-inflight=8' -- "-otlp-max-inflight=8"

# Accepted renders. The default is token mode with a chart-generated admin
# token Secret wired into -auth-tokens-dir.
gen='secretName: t-swarmwatch-api-tokens'
accept -- "-auth-mode=token" "-auth-tokens-dir=/etc/swarmwatch/api-tokens" "$gen" \
  "name: t-swarmwatch-api-tokens" "helm.sh/resource-policy: keep" '!-auth-allow-unauthenticated' \
  "type: ClusterIP" '!kind: Ingress' "API read without credentials" '!run visible in the API'
# The generated value is in the -auth-tokens-dir format, admin:<48 alnum>,
# and differs on every lookup-less render (nothing fixed in the chart).
tok_of() { render "$@" | awk '/^kind: Secret$/ {s=1} s && $1 == "\"admin\":" {gsub(/"/, "", $2); print $2; exit}' | base64 -d; }
t1=$(tok_of); t2=$(tok_of)
if [[ $t1 =~ ^admin:[A-Za-z0-9]{48}$ ]] && [ "$t1" != "$t2" ]; then
  echo "ok   generated admin token is admin:<48 random alnum>"
else
  echo "FAIL generated token not admin:<48 alnum>, or not random (len ${#t1})"; fails=$((fails + 1))
fi
# An existing Secret disables generation.
accept "${tok[@]}" -- "secretName: swarmwatch-api-tokens" '!kind: Secret' '!api-tokens-secret.yaml'
# none only when asked for: the old fail-closed rules stay.
# none answers only on its Service names (DNS rebinding), plus any listed.
accept --set auth.mode=none -- "-allowed-hosts=t-swarmwatch-api,t-swarmwatch-api.default,t-swarmwatch-api.default.svc,t-swarmwatch-api.default.svc.cluster.local\""
accept --set auth.mode=none --set clusterDomain=k8s.lan --set 'auth.allowedHosts[0]=sw.example.lan' -- "svc.k8s.lan,sw.example.lan\""
accept "${tok[@]}" -- '!-allowed-hosts'
accept --set auth.mode=none -- "-auth-mode=none" "-auth-allow-unauthenticated" "type: ClusterIP" '!kind: Ingress' \
  '!kind: Secret' '!-auth-tokens-dir' "api/v1/readyz" "run visible in the API" '!metrics without credentials'
accept --set auth.mode=oidc "${oidc[@]}" -- '!kind: Secret'
accept --set auth.mode=proxy --set 'auth.proxy.cidrs[0]=10.42.0.0/16' --set 'auth.roles.viewer[0]=staff' -- '!kind: Secret'

# NOTES: how to read the generated token (never the token itself), how to
# sign in, and a WARNING for none.
notes_has "get secret t-swarmwatch-api-tokens"
notes_has "base64 -d"
notes_has "/auth/login"
notes_has "Authorization: Bearer"
notes_has '!WARNING: auth.mode=none'
notes_has '!admin:[A-Za-z0-9]{48}'
notes_has "^  swarmwatch-api-tokens \\(one key" "${tok[@]}"
notes_has '!generated an admin token' "${tok[@]}"
notes_has "WARNING: auth.mode=none" --set auth.mode=none
notes_has "NO login" --set auth.mode=none
notes_has '!/auth/login' --set auth.mode=none
accept "${tok[@]}" "${ing[@]}" "${tls[@]}" -- "kind: Ingress" "secretName: sw-tls" "-auth-tokens-dir=/etc/swarmwatch/api-tokens" \
  "secretName: swarmwatch-api-tokens" '!-auth-allow-unauthenticated' "API read without credentials" \
  "metrics without credentials" "path: /api/v1/readyz"
accept "${tok[@]}" --set api.service.type=LoadBalancer --set api.service.tlsTerminated=true -- "type: LoadBalancer"
accept "${oidc[@]}" "${ing[@]}" "${tls[@]}" -- "-auth-oidc-issuer=https://id.example.com" \
  "-auth-oidc-client-secret-file=/etc/swarmwatch/oidc/client-secret" "-auth-admin-groups=sw-admins" \
  "key: client-secret, path: client-secret" '!-auth-allow-unauthenticated' '!hunter2'
accept --set auth.mode=proxy --set 'auth.proxy.cidrs[0]=10.42.0.0/16' --set 'auth.roles.viewer[0]=staff' \
  -- "-auth-proxy-cidrs=10.42.0.0/16" "-auth-viewer-groups=staff" "-auth-proxy-user-header=X-Forwarded-User"
accept --set auth.metrics.existingSecret=sw-metrics --set serviceMonitor.enabled=true -- \
  "-metrics-token-file=/etc/swarmwatch/metrics/token" "type: Bearer" "name: sw-metrics"

# A group name with " #" must not be cut at a YAML comment (sw-admins #prod
# would otherwise map the broader sw-admins group to admin).
accept "${oidc[@]}" --set 'auth.roles.admin[0]=sw-admins #prod' -- '"-auth-admin-groups=sw-admins #prod"'
accept "${tok[@]}" --set 'extraArgs[0]=-retention=72h' -- '-retention=72h'

# Chart and image upgrade together: a chart release is version-locked to its
# image (Chart version == appVersion) and, with image.tag and image.digest
# left empty, every container runs repository:appVersion.
chart_version=$(awk -F': *' '$1 == "version" {gsub(/"/, "", $2); print $2}' "$chart/Chart.yaml")
app_version=$(awk -F': *' '$1 == "appVersion" {gsub(/"/, "", $2); print $2}' "$chart/Chart.yaml")
if [ -z "$app_version" ] || [ "$chart_version" != "$app_version" ]; then
  echo "FAIL Chart.yaml version ($chart_version) != appVersion ($app_version): bump both together"; fails=$((fails + 1))
else
  echo "ok   chart version == appVersion ($app_version)"
fi
default_tag=$(awk '/^image:/ {i=1; next} i && /^[^ ]/ {i=0} i && $1 == "tag:" {print $2}' "$chart/values.yaml")
if [ "$default_tag" != '""' ]; then
  echo "FAIL values.yaml image.tag defaults to $default_tag, want \"\" (appVersion)"; fails=$((fails + 1))
else
  echo "ok   image.tag defaults to appVersion"
fi
images=$(render | sed -nE 's/^ +image: "?([^"]*)"?$/\1/p' | grep -F ghcr.io/langstroth-ai/swarmwatch | sort -u)
if [ "$images" != "ghcr.io/langstroth-ai/swarmwatch:$app_version" ]; then
  echo "FAIL default render does not pin ghcr.io/langstroth-ai/swarmwatch:$app_version: $images"; fails=$((fails + 1))
else
  echo "ok   default render pins ghcr.io/langstroth-ai/swarmwatch:$app_version"
fi

# No auth secret ever travels in env.
if render "${oidc[@]}" --set auth.metrics.existingSecret=m | grep -E -A1 'name: SWARMWATCH_(AUTH|METRICS|API_TOKEN)' | grep -q value; then
  echo "FAIL an auth secret is in env"; fails=$((fails + 1))
fi

if [ $fails -gt 0 ]; then echo "$fails render test(s) failed"; exit 1; fi
echo "all render tests passed"
