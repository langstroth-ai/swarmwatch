# shellcheck shell=bash
# Shared helpers for the hack/deploy scripts. Sourced, never run.
#
# Conventions every script follows (AGENTS.md relies on them):
#   exit 0   success
#   exit 1   a check or step failed; the message says what to do next
#   exit 2   finished with warnings that need a decision (preflight only)
#   exit 4   stopped: a human must decide (install: the single-user
#            scenario where NetworkPolicy enforcement is not proven)
#   exit 64  usage error (unknown flag, missing required flag)
# No script prompts, prints a secret value, or passes one on a command line.

SW_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
# shellcheck disable=SC2034  # used by the scripts that source this
SW_CHART="$SW_ROOT/deploy/helm/swarmwatch"
# shellcheck disable=SC2034
SW_SCENARIOS="$SW_ROOT/deploy/scenarios"
KUBECTL="${KUBECTL:-kubectl}"
HELM="${HELM:-helm}"
CONTEXT="${SW_KUBE_CONTEXT:-}"
NAMESPACE="${SW_NAMESPACE:-swarmwatch}"
RELEASE="${SW_RELEASE:-swarmwatch}"
# No login is never the default: single-user must be asked for by name.
SCENARIO="${SW_SCENARIO:-team-token}"
JSON=0

# Scenario -> what it needs. Keep in sync with deploy/scenarios/*.yaml.
SCENARIOS="single-user team-token team-oidc"

usage_error() { echo "error: $*" >&2; echo "run with --help for usage" >&2; exit 64; }
die() { # message, next step
  echo "error: $1" >&2
  [ -n "${2:-}" ] && echo "next: $2" >&2
  exit 1
}
log() { [ "$JSON" = 1 ] && echo "$*" >&2 || echo "$*"; }

k() { if [ -n "$CONTEXT" ]; then "$KUBECTL" --context "$CONTEXT" "$@"; else "$KUBECTL" "$@"; fi; }
h() { if [ -n "$CONTEXT" ]; then "$HELM" --kube-context "$CONTEXT" "$@"; else "$HELM" "$@"; fi; }

need_tool() { command -v "$1" >/dev/null 2>&1 || die "$1 not found on PATH" "${2:-install $1}"; }

valid_scenario() {
  case " $SCENARIOS " in *" $1 "*) return 0 ;; esac
  usage_error "unknown scenario '$1' (want one of: $SCENARIOS)"
}

# Install and teardown change a cluster: never guess which one.
require_context() {
  [ -n "$CONTEXT" ] || usage_error "--context is required (or SW_KUBE_CONTEXT); list them with: $KUBECTL config get-contexts -o name"
  "$KUBECTL" config get-contexts -o name 2>/dev/null | grep -qxF "$CONTEXT" \
    || die "kube context '$CONTEXT' not found in the kubeconfig" "pick one from: $KUBECTL config get-contexts -o name"
}

# JSON string escaping without jq.
json_str() {
  local s=${1//\\/\\\\}
  s=${s//\"/\\\"}
  s=${s//$'\n'/\\n}
  s=${s//$'\r'/}
  s=${s//$'\t'/\\t}
  printf '"%s"' "$s"
}

# Check results: name status detail fix. status is pass|warn|fail|skip.
CHECKS=()
N_FAIL=0
N_WARN=0
check() {
  local name=$1 status=$2 detail=$3 fix=${4:-}
  case $status in fail) N_FAIL=$((N_FAIL + 1)) ;; warn) N_WARN=$((N_WARN + 1)) ;; esac
  CHECKS+=("{\"name\":$(json_str "$name"),\"status\":$(json_str "$status"),\"detail\":$(json_str "$detail"),\"fix\":$(json_str "$fix")}")
  if [ "$JSON" != 1 ]; then
    printf '%-5s %-22s %s\n' "$(tr '[:lower:]' '[:upper:]' <<<"$status")" "$name" "$detail"
    [ -n "$fix" ] && [ "$status" != pass ] && printf '      %-22s fix: %s\n' "" "$fix"
  fi
  return 0
}

# Print the summary (JSON or text) and exit with the convention above.
# finish <tool> [allow_warn_exit]
finish() {
  local tool=$1 code=0 ok=true
  if [ "${HUMAN_DECISION:-0}" = 1 ]; then code=4; ok=false
  elif [ "$N_FAIL" -gt 0 ]; then code=1; ok=false
  elif [ "$N_WARN" -gt 0 ] && [ "${2:-1}" = 1 ]; then code=2; fi
  if [ "$JSON" = 1 ]; then
    local IFS=,
    printf '{"tool":%s,"schema":1,"context":%s,"namespace":%s,"release":%s,"scenario":%s,"ok":%s,"exit_code":%d,"failed":%d,"warnings":%d,"checks":[%s]}\n' \
      "$(json_str "$tool")" "$(json_str "${CONTEXT:-}")" "$(json_str "$NAMESPACE")" "$(json_str "$RELEASE")" \
      "$(json_str "$SCENARIO")" "$ok" "$code" "$N_FAIL" "$N_WARN" "${CHECKS[*]}"
  else
    echo "-- $tool: $N_FAIL failed, $N_WARN warnings (exit $code)"
  fi
  exit "$code"
}

# Secret names the scenarios expect (the values files reference these).
SECRET_INGEST=swarmwatch-ingest
SECRET_SALT=swarmwatch-salt
SECRET_API_TOKENS=swarmwatch-api-tokens
SECRET_OIDC=swarmwatch-oidc
secrets_for() { # scenario -> required secret names
  case $1 in
    single-user) echo "$SECRET_INGEST $SECRET_SALT" ;;
    team-token) echo "$SECRET_INGEST $SECRET_SALT $SECRET_API_TOKENS" ;;
    team-oidc) echo "$SECRET_INGEST $SECRET_SALT $SECRET_OIDC" ;;
  esac
}

# Namespaces these scripts create get Pod Security "restricted" and an owner
# label (teardown --delete-namespace deletes only those). An existing
# namespace is never relabelled: changing its Pod Security level or claiming
# it would affect, and later delete, whatever else lives there.
NS_OWNER_LABEL=swarmwatch.dev/created-by
NS_OWNER_VALUE=hack-deploy
ns_ours() { [ "$(k get namespace "$NAMESPACE" -o jsonpath="{.metadata.labels.swarmwatch\.dev/created-by}" 2>/dev/null)" = "$NS_OWNER_VALUE" ]; }
ensure_namespace() {
  if ! k get namespace "$NAMESPACE" >/dev/null 2>&1; then
    k create namespace "$NAMESPACE" >/dev/null || die "could not create namespace $NAMESPACE" "check RBAC: $KUBECTL auth can-i create namespaces"
    k label namespace "$NAMESPACE" pod-security.kubernetes.io/enforce=restricted \
      pod-security.kubernetes.io/warn=restricted app.kubernetes.io/part-of=swarmwatch \
      "$NS_OWNER_LABEL=$NS_OWNER_VALUE" --overwrite >/dev/null
    return
  fi
  local enforce
  enforce=$(k get namespace "$NAMESPACE" -o jsonpath='{.metadata.labels.pod-security\.kubernetes\.io/enforce}' 2>/dev/null)
  if [ "$enforce" != restricted ]; then
    if ns_ours; then
      k label namespace "$NAMESPACE" pod-security.kubernetes.io/enforce=restricted --overwrite >/dev/null
    else
      die "namespace $NAMESPACE exists with Pod Security enforce='${enforce:-unset}' and these scripts did not create it; it is left unchanged" \
        "ask the human: they label it (kubectl --context $CONTEXT label namespace $NAMESPACE pod-security.kubernetes.io/enforce=restricted) if nothing else in it needs more, or pick a new --namespace"
    fi
  fi
}

# check_rendered: the rendered manifest (stdin) must keep the fail-closed
# defaults a values overlay could switch off without the chart refusing.
check_rendered() {
  local m bad=""
  m=$(cat)
  grep -q '^kind: NetworkPolicy' <<<"$m" || bad="$bad no NetworkPolicy (networkPolicy.enabled);"
  grep -qE '^[[:space:]]*(privileged|hostNetwork|hostPID|hostIPC|allowPrivilegeEscalation): true' <<<"$m" \
    && bad="$bad a privileged or host-namespace pod;"
  if [ -n "$bad" ]; then
    check fail-closed fail "the values switch off fail-closed defaults:$bad" "stop and ask the human; never weaken these to make an install pass (AGENTS.md, hard rule 2)"
    return 1
  fi
  check fail-closed pass "NetworkPolicy present, no privileged pod"
}

# The chart's fullname (no fullnameOverride/nameOverride support here).
sw_fullname() { case $RELEASE in *swarmwatch*) echo "$RELEASE" ;; *) echo "$RELEASE-swarmwatch" ;; esac; }

# port_forward <svc> <remote-port>: starts kubectl port-forward on a free
# local port, sets PF_PORT, records the pid in PF_PIDS (kill_port_forwards).
PF_PIDS=()
PF_PORT=""
port_forward() {
  local log
  log=$(mktemp "${TMPDIR:-/tmp}/sw-pf.XXXXXX")
  # kubectl itself goes to the background, not the k function: $! of a
  # backgrounded function is its subshell, and killing that left kubectl
  # running (orphaned, holding the port) after every verify.
  if [ -n "$CONTEXT" ]; then
    "$KUBECTL" --context "$CONTEXT" -n "$NAMESPACE" port-forward "svc/$1" ":$2" >"$log" 2>&1 &
  else
    "$KUBECTL" -n "$NAMESPACE" port-forward "svc/$1" ":$2" >"$log" 2>&1 &
  fi
  PF_PIDS+=($!)
  PF_PORT=""
  for _ in $(seq 40); do
    PF_PORT=$(sed -n 's/^Forwarding from 127\.0\.0\.1:\([0-9]*\) .*/\1/p' "$log" | head -1)
    [ -n "$PF_PORT" ] && break
    sleep 0.25
  done
  rm -f "$log"
  [ -n "$PF_PORT" ]
}
kill_port_forwards() { local p; for p in ${PF_PIDS[@]+"${PF_PIDS[@]}"}; do kill "$p" 2>/dev/null; wait "$p" 2>/dev/null; done; PF_PIDS=(); }

# netpol_probe proves NetworkPolicy enforcement: it creates a temporary
# namespace with a server and a client pod, checks they can talk, applies a
# deny-all policy and checks they no longer can, then deletes the
# namespace. Sets NETPOL_RESULT to enforced, ignored (traffic passed the
# policy), nonet (no traffic even without a policy) or setup (the pods did
# not start: image pull, RBAC).
# shellcheck disable=SC2034  # read by preflight.sh and install.sh
NETPOL_RESULT=""
# shellcheck disable=SC2034
netpol_probe() {
  local probe_ns sec psec ip up blocked misses pause=${SW_PROBE_SLEEP:-2}
  probe_ns="sw-preflight-netpol-$RANDOM$RANDOM"
  sec='"securityContext":{"allowPrivilegeEscalation":false,"capabilities":{"drop":["ALL"]}}'
  psec='"securityContext":{"runAsNonRoot":true,"runAsUser":65532,"seccompProfile":{"type":"RuntimeDefault"}}'
  NETPOL_RESULT=setup
  # shellcheck disable=SC2329,SC2317  # invoked via trap
  netpol_cleanup() { k delete namespace "$probe_ns" --wait=false >/dev/null 2>&1; }
  trap netpol_cleanup EXIT
  if k create namespace "$probe_ns" >/dev/null 2>&1 &&
     k label namespace "$probe_ns" pod-security.kubernetes.io/enforce=restricted >/dev/null 2>&1 &&
     k -n "$probe_ns" run srv --image=busybox:1.37 --labels=app=srv --restart=Never \
       --overrides="{\"spec\":{$psec,\"containers\":[{\"name\":\"srv\",\"image\":\"busybox:1.37\",\"command\":[\"httpd\",\"-f\",\"-p\",\"8080\"],$sec}]}}" >/dev/null 2>&1 &&
     k -n "$probe_ns" run cli --image=busybox:1.37 --restart=Never \
       --overrides="{\"spec\":{$psec,\"containers\":[{\"name\":\"cli\",\"image\":\"busybox:1.37\",\"command\":[\"sleep\",\"300\"],$sec}]}}" >/dev/null 2>&1 &&
     k -n "$probe_ns" wait --for=condition=Ready pod/srv pod/cli --timeout=120s >/dev/null 2>&1; then
    ip=$(k -n "$probe_ns" get pod srv -o jsonpath='{.status.podIP}')
    # shellcheck disable=SC2329,SC2317
    reach() { k -n "$probe_ns" exec cli -- sh -c "wget -T 3 -q -O /dev/null http://$ip:8080/ 2>&1 | grep -q '404\|Not Found' || wget -T 3 -q -O /dev/null http://$ip:8080/" >/dev/null 2>&1; }
    # Pod networking can lag Ready (OrbStack times out the first connections).
    up=0
    for _ in 1 2 3 4 5 6 7 8 9 10 11 12 13 14 15; do reach && { up=1; break; }; sleep "$pause"; done
    if [ $up = 1 ]; then
      printf '%s\n' 'apiVersion: networking.k8s.io/v1' 'kind: NetworkPolicy' 'metadata: {name: deny}' \
        'spec: {podSelector: {matchLabels: {app: srv}}, policyTypes: [Ingress]}' | k -n "$probe_ns" apply -f - >/dev/null
      # Enforced means three refusals in a row: one flaky timeout proves nothing.
      blocked=0 misses=0
      for _ in 1 2 3 4 5 6 7 8 9 10 11 12; do
        sleep "$pause"
        if reach; then misses=0; else misses=$((misses + 1)); fi
        [ $misses -ge 3 ] && { blocked=1; break; }
      done
      [ $blocked = 1 ] && NETPOL_RESULT=enforced || NETPOL_RESULT=ignored
    else
      NETPOL_RESULT=nonet
    fi
  fi
  netpol_cleanup; trap - EXIT
}
