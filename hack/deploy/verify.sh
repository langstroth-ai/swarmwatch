#!/usr/bin/env bash
# shellcheck disable=SC2015  # "test && check || check": check() always returns 0
# Verify a swarmwatch release: helm status, pod readiness, PVC, the
# NetworkPolicy, health and readiness through the Service, fail-closed
# checks (OTLP without a token is refused; with a login mode, reads without
# credentials are refused), then helm test (posts one synthetic span, which
# then shows up as a run named helm-test).
#
#   hack/deploy/verify.sh --context C [--namespace N] [--release R]
#                         [--skip-helm-test] [--json]
#
# Exit: 0 all pass, 1 a check failed (each check carries a "fix"), 64 usage.
set -uo pipefail
# shellcheck source=hack/deploy/lib.sh
. "$(dirname "$0")/lib.sh"

HELM_TEST=1
while [ $# -gt 0 ]; do
  case $1 in
    --context) CONTEXT=${2:?}; shift 2 ;;
    --namespace|-n) NAMESPACE=${2:?}; shift 2 ;;
    --release) RELEASE=${2:?}; shift 2 ;;
    --skip-helm-test) HELM_TEST=0; shift ;;
    --json) JSON=1; shift ;;
    -h|--help) sed -n '3,13p' "$0"; exit 0 ;;
    *) usage_error "unknown flag $1" ;;
  esac
done
require_context
need_tool curl
trap kill_port_forwards EXIT
FULL=$(sw_fullname)
SCENARIO=""
inspect="kubectl --context $CONTEXT -n $NAMESPACE"

status=$(h status "$RELEASE" -n "$NAMESPACE" -o json 2>/dev/null | grep -o '"status":"[a-z-]*"' | head -1 | cut -d'"' -f4)
if [ "$status" = deployed ]; then
  check helm.status pass "release $RELEASE is deployed"
else
  check helm.status fail "release $RELEASE status '${status:-not found}'" "install it: hack/deploy/install.sh --context $CONTEXT --namespace $NAMESPACE; or roll back: helm --kube-context $CONTEXT -n $NAMESPACE rollback $RELEASE"
  finish swarmwatch-verify 0
fi
mode=$(h get values "$RELEASE" -n "$NAMESPACE" --all -o json 2>/dev/null | grep -o '"mode":"[a-z]*"' | head -1 | cut -d'"' -f4)
# The chart default is token; never assume the login-free mode.
mode=${mode:-token}
case $mode in none) SCENARIO=single-user ;; token) SCENARIO=team-token ;; oidc) SCENARIO=team-oidc ;; *) SCENARIO=$mode ;; esac

ready=$(k -n "$NAMESPACE" get statefulset "$FULL" -o jsonpath='{.status.readyReplicas}/{.spec.replicas}' 2>/dev/null)
if [ "$ready" = 1/1 ]; then
  check pod.ready pass "statefulset $FULL ready 1/1"
else
  check pod.ready fail "statefulset $FULL ready '${ready:-missing}'" "inspect: $inspect describe pod $FULL-0; $inspect logs $FULL-0"
fi

pvc=$(k -n "$NAMESPACE" get pvc -l "app.kubernetes.io/instance=$RELEASE" -o jsonpath='{range .items[*]}{.metadata.name}={.status.phase} {end}' 2>/dev/null)
if [ -z "$pvc" ]; then
  check pvc warn "no PVC (persistence disabled: data is lost on restart)" "fine for demos only; the scenarios keep persistence on"
elif grep -qv '=Bound' <<<"$(tr ' ' '\n' <<<"$pvc" | grep .)"; then
  check pvc fail "not all bound: $pvc" "inspect: $inspect describe pvc; check the storage class (hack/deploy/preflight.sh)"
else
  check pvc pass "$pvc"
fi

if k -n "$NAMESPACE" get networkpolicy "$FULL" >/dev/null 2>&1; then
  check netpol.object pass "NetworkPolicy $FULL present (namespace-local API and OTLP, restricted egress)"
else
  check netpol.object fail "NetworkPolicy $FULL missing" "networkPolicy.enabled was turned off; that removes the API's only network boundary. Ask the human before keeping it off"
fi

if port_forward "$FULL-api" 7317; then
  api="http://127.0.0.1:$PF_PORT"
  for p in healthz readyz; do
    c=$(curl -s -m 5 -o /dev/null -w '%{http_code}' "$api/api/v1/$p")
    if [ "$c" = 200 ]; then check "api.$p" pass "GET /api/v1/$p 200"; else
      check "api.$p" fail "GET /api/v1/$p $c" "inspect: $inspect logs $FULL-0"; fi
  done
  c=$(curl -s -m 5 -o /dev/null -w '%{http_code}' "$api/api/v1/runs")
  if [ "$mode" = none ]; then
    [ "$c" = 200 ] && check api.read pass "auth.mode none: reads open on the port-forward ($c)" \
      || check api.read fail "GET /api/v1/runs $c" "inspect: $inspect logs $FULL-0"
  else
    [ "$c" = 401 ] && check api.read pass "auth.mode $mode: unauthenticated read refused (401)" \
      || check api.read fail "auth.mode $mode but an unauthenticated read got $c" "stop and tell the human: the API is not fail-closed"
    if [ "$mode" = token ]; then
      # Authenticated read with the admin token from the Secret (auth.token
      # sorts before ingest.token in the values JSON, hence head -1; empty
      # means the chart generated $FULL-api-tokens). The value stays in this
      # process: curl reads the header from stdin.
      tsec=$(h get values "$RELEASE" -n "$NAMESPACE" --all -o json 2>/dev/null | grep -o '"token":{"existingSecret":"[^"]*"' | head -1 | cut -d'"' -f6)
      tval=$(k -n "$NAMESPACE" get secret "${tsec:-$FULL-api-tokens}" -o jsonpath='{.data.admin}' 2>/dev/null | base64 -d 2>/dev/null)
      if [ -n "$tval" ]; then
        c=$(printf 'Authorization: Bearer %s\n' "${tval#*:}" | curl -s -m 5 -o /dev/null -w '%{http_code}' -H @- "$api/api/v1/runs")
        tval=""
        [ "$c" = 200 ] && check api.read.token pass "admin token from the Secret reads the API (200)" \
          || check api.read.token fail "admin token read got $c" "inspect: $inspect logs $FULL-0 (token file format is <role>:<token>)"
      else
        check api.read.token skip "no 'admin' key in the API token Secret" ""
      fi
    fi
  fi
else
  check api.port-forward fail "could not port-forward svc/$FULL-api" "inspect: $inspect get svc,endpoints"
fi

if port_forward "$FULL" 4318; then
  c=$(curl -s -m 5 -o /dev/null -w '%{http_code}' -X POST -H 'Content-Type: application/json' \
    --data '{"resourceSpans":[]}' "http://127.0.0.1:$PF_PORT/v1/traces")
  [ "$c" = 401 ] && check otlp.auth pass "OTLP/HTTP without a token refused (401)" \
    || check otlp.auth fail "OTLP/HTTP without a token got $c" "stop and tell the human: ingest is not fail-closed"
else
  check otlp.port-forward warn "could not port-forward svc/$FULL:4318 (ingest.http disabled?)" ""
fi
kill_port_forwards

if [ "$HELM_TEST" = 1 ]; then
  if out=$(h test "$RELEASE" -n "$NAMESPACE" --timeout 3m 2>&1); then
    check helm.test pass "helm test passed (synthetic span ingested with the token, refused without, read back)"
  else
    check helm.test fail "$(tail -3 <<<"$out")" "read the test log: helm --kube-context $CONTEXT -n $NAMESPACE test $RELEASE --logs"
  fi
else
  check helm.test skip "skipped (--skip-helm-test)" ""
fi

finish swarmwatch-verify 0
