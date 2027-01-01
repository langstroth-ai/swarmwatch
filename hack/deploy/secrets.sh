#!/usr/bin/env bash
# Create the Kubernetes Secrets a scenario needs, from fresh randomness,
# idempotently. Existing Secrets and keys are never changed or regenerated
# (a new salt would orphan every identity hash; a new token would cut off
# senders). Values are generated in memory and sent to kubectl on stdin:
# never printed, logged, written to disk or passed on a command line.
#
#   hack/deploy/secrets.sh --context C [--namespace N] [--scenario S]
#                          [--source NAME]... [--api-user NAME:ROLE]... [--json]
#
#   --source NAME          add a per-sender OTLP token (key NAME) to
#                          swarmwatch-sources; revoke one by deleting its key
#   --api-user NAME:ROLE   team-token: add a person or automation token
#                          (role viewer|editor|admin) to swarmwatch-api-tokens;
#                          the first install always gets "admin:admin"
#
# The OIDC client secret (team-oidc) comes from the identity provider: a
# human creates swarmwatch-oidc; this script only reports whether it exists.
# Exit: 0 done, 1 failed (message says what next), 64 usage.
set -uo pipefail
# shellcheck source=hack/deploy/lib.sh
. "$(dirname "$0")/lib.sh"

SOURCES=()
API_USERS=()
while [ $# -gt 0 ]; do
  case $1 in
    --context) CONTEXT=${2:?}; shift 2 ;;
    --namespace|-n) NAMESPACE=${2:?}; shift 2 ;;
    --scenario) SCENARIO=${2:?}; shift 2 ;;
    --source) SOURCES+=("${2:?}"); shift 2 ;;
    --api-user) API_USERS+=("${2:?}"); shift 2 ;;
    --json) JSON=1; shift ;;
    -h|--help) sed -n '2,20p' "$0"; exit 0 ;;
    *) usage_error "unknown flag $1" ;;
  esac
done
valid_scenario "$SCENARIO"
require_context
need_tool openssl
for s in ${SOURCES[@]+"${SOURCES[@]}"}; do
  [[ $s =~ ^[a-zA-Z0-9][a-zA-Z0-9._-]{0,62}$ ]] || usage_error "--source '$s': use letters, digits, . _ - (a Secret key)"
done
if [ ${#API_USERS[@]} -gt 0 ] && [ "$SCENARIO" != team-token ]; then
  usage_error "--api-user only applies to --scenario team-token"
fi
for u in ${API_USERS[@]+"${API_USERS[@]}"}; do
  [[ $u =~ ^[a-zA-Z0-9][a-zA-Z0-9._-]{0,62}:(viewer|editor|admin)$ ]] || usage_error "--api-user '$u': want NAME:viewer|editor|admin"
done

ensure_namespace

b64() { printf '%s' "$1" | base64 | tr -d '\n'; }
rand_hex() { openssl rand -hex "$1"; }
# shellcheck disable=SC2016  # a go-template, not shell
keys_of() { k -n "$NAMESPACE" get secret "$1" -o go-template='{{range $k, $v := .data}}{{$k}}{{"\n"}}{{end}}' 2>/dev/null; }

RESULTS=()
record() { # secret action keys...
  local name=$1 action=$2; shift 2
  local ks="" key
  local names=""
  for key in "$@"; do key=${key%%=*}; names="$names $key"; ks="$ks${ks:+,}$(json_str "$key")"; done
  RESULTS+=("{\"secret\":$(json_str "$name"),\"action\":$(json_str "$action"),\"keys\":[$ks]}")
  log "$action secret/$name keys:$names"
}

# ensure_keys <secret> <key>=<generator>... ; generator is "hex:N" or "role:ROLE:N".
ensure_keys() {
  local name=$1; shift
  local existing missing=() data="" spec key gen val
  existing=$(keys_of "$name")
  local exists=0
  k -n "$NAMESPACE" get secret "$name" >/dev/null 2>&1 && exists=1
  for spec in "$@"; do
    key=${spec%%=*}; gen=${spec#*=}
    grep -qxF "$key" <<<"$existing" && continue
    case $gen in
      hex:*) val=$(rand_hex "${gen#hex:}") ;;
      role:*) val="$(cut -d: -f2 <<<"$gen"):$(rand_hex "$(cut -d: -f3 <<<"$gen")")" ;;
    esac
    [ -n "$val" ] || die "could not generate a value for $name/$key" "check that openssl works: openssl rand -hex 4 >/dev/null"
    data="$data${data:+,}$(json_str "$key"):$(json_str "$(b64 "$val")")"
    val=""
    missing+=("$key")
  done
  if [ ${#missing[@]} = 0 ]; then
    record "$name" exists "$@"; return
  fi
  if [ $exists = 0 ]; then
    printf '{"apiVersion":"v1","kind":"Secret","type":"Opaque","metadata":{"name":%s,"labels":{"app.kubernetes.io/part-of":"swarmwatch","app.kubernetes.io/created-by":"hack-deploy-secrets"}},"data":{%s}}' \
      "$(json_str "$name")" "$data" | k -n "$NAMESPACE" create -f - >/dev/null \
      || die "could not create secret/$name in $NAMESPACE" "check RBAC: kubectl auth can-i create secrets -n $NAMESPACE"
    record "$name" created "${missing[@]}"
  else
    printf '{"data":{%s}}' "$data" | k -n "$NAMESPACE" patch secret "$name" --type merge --patch-file /dev/stdin >/dev/null \
      || die "could not add keys to secret/$name" "check RBAC: kubectl auth can-i patch secrets -n $NAMESPACE"
    record "$name" added "${missing[@]}"
  fi
  data=""
}

ensure_keys "$SECRET_INGEST" token=hex:24
ensure_keys "$SECRET_SALT" salt=hex:16
if [ "$SCENARIO" = team-token ]; then
  specs=(admin=role:admin:32)
  for u in ${API_USERS[@]+"${API_USERS[@]}"}; do specs+=("${u%%:*}=role:${u##*:}:32"); done
  ensure_keys "$SECRET_API_TOKENS" "${specs[@]}"
fi
if [ ${#SOURCES[@]} -gt 0 ]; then
  specs=()
  for s in "${SOURCES[@]}"; do specs+=("$s=hex:24"); done
  ensure_keys swarmwatch-sources "${specs[@]}"
fi
oidc_missing=0
if [ "$SCENARIO" = team-oidc ]; then
  if k -n "$NAMESPACE" get secret "$SECRET_OIDC" >/dev/null 2>&1; then
    record "$SECRET_OIDC" exists client-secret
  else
    oidc_missing=1
    RESULTS+=("{\"secret\":$(json_str "$SECRET_OIDC"),\"action\":\"needs-human\",\"keys\":[\"client-secret\"]}")
    log "needs-human secret/$SECRET_OIDC: a human creates it from the identity provider's client secret:"
    log "  kubectl --context $CONTEXT -n $NAMESPACE create secret generic $SECRET_OIDC --from-file=client-secret=<file>"
  fi
fi

if [ "$JSON" = 1 ]; then
  IFS=,
  printf '{"tool":"swarmwatch-secrets","schema":1,"context":%s,"namespace":%s,"scenario":%s,"ok":true,"needs_human":%s,"secrets":[%s]}\n' \
    "$(json_str "$CONTEXT")" "$(json_str "$NAMESPACE")" "$(json_str "$SCENARIO")" \
    "$([ $oidc_missing = 1 ] && echo true || echo false)" "${RESULTS[*]}"
else
  echo "Values are not shown. A human reads one with:"
  echo "  kubectl --context $CONTEXT -n $NAMESPACE get secret <name> -o jsonpath='{.data.<key>}' | base64 -d"
fi
exit 0
