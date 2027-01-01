#!/usr/bin/env bash
# shellcheck disable=SC2015  # "cmd && check || check": check() always returns 0
# Remove a swarmwatch release. By default only the release goes: the data
# PVC, the backup PVC and the Secrets (the salt above all) stay, so a
# reinstall finds the same data and identity hashes.
#
#   hack/deploy/teardown.sh --context C [--namespace N] [--release R]
#       [--delete-data] [--delete-namespace] [--json]
#
#   --delete-data        also delete the data and backup PVCs and the Secrets
#                        hack/deploy/secrets.sh created. IRREVERSIBLE: an
#                        agent passes it only when the human asked for the data
#                        to be destroyed.
#   --delete-namespace   delete the namespace too, only if secrets.sh or
#                        install.sh created it (label swarmwatch.dev/created-by) and
#                        no other Helm release lives in it. Implies nothing
#                        about data unless --delete-data is also given; a
#                        namespace deletion removes everything in it, so it
#                        requires --delete-data.
#
# Idempotent: missing objects are skipped. Exit: 0 done, 1 failed, 64 usage.
set -uo pipefail
# shellcheck source=hack/deploy/lib.sh
. "$(dirname "$0")/lib.sh"

DELETE_DATA=0
DELETE_NS=0
while [ $# -gt 0 ]; do
  case $1 in
    --context) CONTEXT=${2:?}; shift 2 ;;
    --namespace|-n) NAMESPACE=${2:?}; shift 2 ;;
    --release) RELEASE=${2:?}; shift 2 ;;
    --delete-data) DELETE_DATA=1; shift ;;
    --delete-namespace) DELETE_NS=1; shift ;;
    --json) JSON=1; shift ;;
    -h|--help) sed -n '3,22p' "$0"; exit 0 ;;
    *) usage_error "unknown flag $1" ;;
  esac
done
[ "$DELETE_NS" = 1 ] && [ "$DELETE_DATA" = 0 ] && usage_error "--delete-namespace deletes every PVC and Secret in it: pass --delete-data too (only if the human asked for the data to be destroyed)"
require_context
FULL=$(sw_fullname)
SCENARIO=""

if ! k get namespace "$NAMESPACE" >/dev/null 2>&1; then
  check namespace pass "namespace $NAMESPACE absent; nothing to do"
  finish swarmwatch-teardown 0
fi

if h status "$RELEASE" -n "$NAMESPACE" >/dev/null 2>&1; then
  if out=$(h uninstall "$RELEASE" -n "$NAMESPACE" --wait --timeout 3m 2>&1); then
    check helm.uninstall pass "release $RELEASE uninstalled"
  else
    check helm.uninstall fail "$(tail -3 <<<"$out")" "retry, or inspect: helm --kube-context $CONTEXT -n $NAMESPACE status $RELEASE"
    finish swarmwatch-teardown 0
  fi
else
  check helm.uninstall pass "no release $RELEASE in $NAMESPACE"
fi
# The helm test pod is a hook kept after a pass; it is not part of the release.
k -n "$NAMESPACE" delete pod "$FULL-test-ingest" --ignore-not-found >/dev/null 2>&1

pvcs="data-$FULL-0 $FULL-backups"
if [ "$DELETE_DATA" = 1 ]; then
  for p in $pvcs; do
    if k -n "$NAMESPACE" get pvc "$p" >/dev/null 2>&1; then
      k -n "$NAMESPACE" delete pvc "$p" --wait=true --timeout=2m >/dev/null 2>&1 \
        && check "pvc.$p" pass "deleted" || check "pvc.$p" fail "could not delete" "inspect: kubectl --context $CONTEXT -n $NAMESPACE describe pvc $p"
    fi
  done
  names=$(k -n "$NAMESPACE" get secret -l app.kubernetes.io/created-by=hack-deploy-secrets -o name 2>/dev/null | tr '\n' ' ')
  if [ -n "$names" ]; then
    # shellcheck disable=SC2086  # word splitting intended
    k -n "$NAMESPACE" delete $names >/dev/null && check secrets pass "deleted $names" \
      || check secrets fail "could not delete $names" "retry"
  fi
else
  kept=""
  for p in $pvcs; do k -n "$NAMESPACE" get pvc "$p" >/dev/null 2>&1 && kept="$kept pvc/$p"; done
  kept="$kept $(k -n "$NAMESPACE" get secret -l app.kubernetes.io/created-by=hack-deploy-secrets -o name 2>/dev/null | tr '\n' ' ')"
  check data.kept pass "kept:${kept:- nothing}" ""
fi

if [ "$DELETE_NS" = 1 ]; then
  others=$(h list -n "$NAMESPACE" -q -a 2>/dev/null | grep -vxF "$RELEASE" || true)
  if ! ns_ours; then
    check namespace fail "namespace $NAMESPACE was not created by these scripts (no $NS_OWNER_LABEL=$NS_OWNER_VALUE label); left in place" "a human deletes it if intended"
  elif [ -n "$others" ]; then
    check namespace fail "namespace $NAMESPACE still holds other releases: $others; left in place" "ask the human"
  elif k delete namespace "$NAMESPACE" --wait=true --timeout=3m >/dev/null 2>&1; then
    check namespace pass "namespace $NAMESPACE deleted"
  else
    check namespace fail "namespace $NAMESPACE did not finish deleting" "inspect: kubectl --context $CONTEXT get namespace $NAMESPACE -o yaml (finalizers)"
  fi
fi
finish swarmwatch-teardown 0
