#!/usr/bin/env bash
# Install or upgrade swarmwatch with a scenario's values. Always renders and
# validates first (helm lint, helm template, server-side dry run); with
# --dry-run it stops there. Otherwise helm upgrade --install --wait.
#
#   hack/deploy/install.sh --context C [--namespace N] [--release R]
#       [--scenario team-token|team-oidc|single-user] [--values FILE]...
#       [--local-image] [--dry-run] [--timeout 5m] [--json]
#
#   --values FILE   extra overlay (no secret values: the chart refuses them)
#   --local-image   local clusters only (orbstack, docker-desktop, kind-*):
#                   build swarmwatch:dev from this tree and use it
#                   (pullPolicy Never); kind clusters get it via kind load
#
# --scenario defaults to team-token (login required). single-user (no
# login) must be named, and is installed only where a NetworkPolicy probe
# (run here, as preflight --probe-netpol does: one temporary namespace)
# proves the policy is enforced: the policy is the only boundary around a
# login-free API. Otherwise install stops with exit 4 for the human.
#
# Needs the scenario's Secrets first (hack/deploy/secrets.sh).
# Exit: 0 installed (or dry run passed), 1 failed (message says what next),
# 4 a human must decide (single-user without proven NetworkPolicy), 64 usage.
set -uo pipefail
# shellcheck source=hack/deploy/lib.sh
. "$(dirname "$0")/lib.sh"

VALUES=()
LOCAL_IMAGE=0
DRY_RUN=0
TIMEOUT=5m
while [ $# -gt 0 ]; do
  case $1 in
    --context) CONTEXT=${2:?}; shift 2 ;;
    --namespace|-n) NAMESPACE=${2:?}; shift 2 ;;
    --release) RELEASE=${2:?}; shift 2 ;;
    --scenario) SCENARIO=${2:?}; shift 2 ;;
    --values|-f) VALUES+=("${2:?}"); shift 2 ;;
    --local-image) LOCAL_IMAGE=1; shift ;;
    --dry-run) DRY_RUN=1; shift ;;
    --timeout) TIMEOUT=${2:?}; shift 2 ;;
    --json) JSON=1; shift ;;
    -h|--help) sed -n '2,25p' "$0"; exit 0 ;;
    *) usage_error "unknown flag $1" ;;
  esac
done
valid_scenario "$SCENARIO"
require_context
need_tool "$HELM" "install helm 3.8+ (https://helm.sh/docs/intro/install/)"

fail_step() { check "$1" fail "$2" "$3"; finish swarmwatch-install 0; }

args=(-f "$SW_SCENARIOS/$SCENARIO.yaml")
for v in ${VALUES[@]+"${VALUES[@]}"}; do
  [ -f "$v" ] || usage_error "--values $v: no such file"
  args+=(-f "$v")
done
if [ "$SCENARIO" = team-oidc ] && [ ${#VALUES[@]} = 0 ]; then
  fail_step scenario "team-oidc needs a human-written overlay (issuer, client id, redirect URL, roles, Ingress host/TLS, issuer egress)" \
    "ask the human to fill deploy/scenarios/team-oidc.overlay.example.yaml into their own file, then pass it with --values"
fi
check scenario pass "$SCENARIO (${VALUES[*]:-no overlay})"

# --- single-user: the NetworkPolicy must be enforced -----------------------
if [ "$SCENARIO" = single-user ]; then
  if [ "$DRY_RUN" = 1 ]; then
    check netpol warn "single-user has no login; the real install first proves NetworkPolicy is enforced (a probe in a temporary namespace)" \
      "or run hack/deploy/preflight.sh --context $CONTEXT --scenario single-user --probe-netpol now"
  else
    log "single-user: probing NetworkPolicy enforcement (temporary namespace) ..."
    netpol_probe
    if [ "$NETPOL_RESULT" = enforced ]; then
      check netpol pass "probed: a deny-all NetworkPolicy blocked pod traffic"
    else
      case $NETPOL_RESULT in
        ignored) why="NetworkPolicy is NOT enforced on this cluster (traffic passed a deny-all policy)" ;;
        nonet) why="the probe pods could not reach each other even without a policy, so enforcement is unproven" ;;
        *) why="the probe could not start (busybox:1.37 image pull or RBAC), so enforcement is unproven" ;;
      esac
      check netpol fail "single-user refused: $why; with no login, the NetworkPolicy is the only boundary around the API" \
        "stop and ask the human: use --scenario team-token (login required), or make the cluster enforce NetworkPolicy (an enforcing CNI) and rerun; never install single-user without a proven policy"
      HUMAN_DECISION=1
      finish swarmwatch-install 0
    fi
  fi
fi

# --- Secrets --------------------------------------------------------------
ns_exists=0
k get namespace "$NAMESPACE" >/dev/null 2>&1 && ns_exists=1
missing=""
for s in $(secrets_for "$SCENARIO"); do
  [ $ns_exists = 1 ] && k -n "$NAMESPACE" get secret "$s" >/dev/null 2>&1 || missing="$missing $s"
done
if [ -n "$missing" ]; then
  if [ "$DRY_RUN" = 1 ]; then
    fix="before installing run: hack/deploy/secrets.sh --context $CONTEXT --namespace $NAMESPACE --scenario $SCENARIO"
    [ "$missing" = " $SECRET_OIDC" ] && fix="before installing, a human creates it: kubectl --context $CONTEXT -n $NAMESPACE create secret generic $SECRET_OIDC --from-file=client-secret=<file>"
    check secrets warn "missing:$missing (the dry run renders anyway)" "$fix"
  elif [ "$missing" = " $SECRET_OIDC" ]; then
    fail_step secrets "missing: $SECRET_OIDC" "a human creates it: kubectl --context $CONTEXT -n $NAMESPACE create secret generic $SECRET_OIDC --from-file=client-secret=<file>"
  else
    fail_step secrets "missing:$missing" "run: hack/deploy/secrets.sh --context $CONTEXT --namespace $NAMESPACE --scenario $SCENARIO"
  fi
else
  check secrets pass "present: $(secrets_for "$SCENARIO")"
fi
if [ $ns_exists = 1 ] && k -n "$NAMESPACE" get secret swarmwatch-sources >/dev/null 2>&1; then
  args+=(--set ingest.tokens.existingSecret=swarmwatch-sources)
fi

# --- image ----------------------------------------------------------------
if [ "$LOCAL_IMAGE" = 1 ]; then
  case $CONTEXT in
    orbstack|docker-desktop|rancher-desktop|kind-*) ;;
    *) fail_step image "--local-image is for local clusters only (got context $CONTEXT)" "push an image to a registry the cluster can pull and set image.repository/image.digest in a --values overlay" ;;
  esac
  need_tool docker "install Docker or OrbStack"
  if [ "$DRY_RUN" = 0 ] || ! docker image inspect swarmwatch:dev >/dev/null 2>&1; then
    log "building swarmwatch:dev from $SW_ROOT ..."
    docker build -q --build-arg VERSION="dev-$(git -C "$SW_ROOT" rev-parse --short HEAD 2>/dev/null || echo local)" \
      -t swarmwatch:dev "$SW_ROOT" >&2 || fail_step image "docker build failed" "fix the build error above, or build with: make all && docker build -t swarmwatch:dev ."
  fi
  if [[ $CONTEXT == kind-* ]]; then
    need_tool kind
    kind load docker-image --name "${CONTEXT#kind-}" swarmwatch:dev >&2 || fail_step image "kind load failed" "check: kind get clusters"
  fi
  # Same tag on every build: annotate the pod with the image id so a rebuilt
  # image rolls the pod on upgrade.
  iid=$(docker image inspect -f '{{.Id}}' swarmwatch:dev 2>/dev/null | cut -d: -f2 | cut -c1-12)
  args+=(--set image.repository=swarmwatch --set image.tag=dev --set image.pullPolicy=Never
    --set-string "podAnnotations.swarmwatch\.dev/local-image=${iid:-unknown}")
  check image pass "swarmwatch:dev (local build, pullPolicy Never)"
fi

# --- render and validate --------------------------------------------------
if ! out=$(h lint --strict "$SW_CHART" "${args[@]}" 2>&1); then
  fail_step helm.lint "$(tail -5 <<<"$out")" "fix the values overlay; the chart refuses insecure or incomplete combinations on purpose (do not weaken them, ask the human)"
fi
check helm.lint pass "helm lint --strict"
# helm template does not ask the cluster its version; pass it so the chart's
# kubeVersion constraint is checked against the real server.
kv=$(k version -o json 2>/dev/null | sed -n '/serverVersion/,$p' | grep -m1 gitVersion | tr -d ' ",' | cut -d: -f2 | sed 's/+.*//')
[ -n "$kv" ] || fail_step kube.reachable "API server of $CONTEXT not reachable" "start the cluster or fix credentials; run hack/deploy/preflight.sh --context $CONTEXT"
if ! manifest=$(h template "$RELEASE" "$SW_CHART" -n "$NAMESPACE" --kube-version "$kv" "${args[@]}" 2>&1); then
  fail_step helm.template "$(tail -5 <<<"$manifest")" "the chart refused these values; read the message, change the overlay, or ask the human"
fi
check helm.template pass "rendered $(grep -c '^kind:' <<<"$manifest") objects"
check_rendered <<<"$manifest" || finish swarmwatch-install 0
if [ $ns_exists = 1 ]; then
  # Without the helm test pod: helm creates it only on helm test and keeps a
  # passed one, and a finished pod's spec is immutable, so applying the new
  # test pod over the old one fails the dry run after any change to it (an
  # auth mode change, for one) although the upgrade itself would succeed.
  if ! server=$(h template "$RELEASE" "$SW_CHART" -n "$NAMESPACE" --kube-version "$kv" --skip-tests "${args[@]}" 2>&1) ||
    ! out=$(k apply --dry-run=server -n "$NAMESPACE" -f - <<<"$server" 2>&1); then
    fail_step dry-run.server "$(grep -m3 -iE 'error|invalid|forbidden|denied' <<<"${out:-$server}" | cut -c1-400)" "the API server refused the manifests (missing CRD, admission or quota); fix that, do not loosen the chart"
  fi
  check dry-run.server pass "API server accepted every object (dry run, nothing persisted)"
else
  check dry-run.server skip "namespace $NAMESPACE absent; server dry run happens on the real install" ""
fi

if [ "$DRY_RUN" = 1 ]; then
  finish swarmwatch-install 0
fi

# --- install --------------------------------------------------------------
ensure_namespace
log "helm upgrade --install $RELEASE (timeout $TIMEOUT) ..."
if ! out=$(h upgrade --install "$RELEASE" "$SW_CHART" -n "$NAMESPACE" "${args[@]}" --wait --timeout "$TIMEOUT" 2>&1); then
  fail_step helm.install "$(tail -5 <<<"$out")" "inspect: kubectl --context $CONTEXT -n $NAMESPACE get pods; kubectl --context $CONTEXT -n $NAMESPACE describe pod -l app.kubernetes.io/instance=$RELEASE. Roll back with: helm --kube-context $CONTEXT -n $NAMESPACE rollback $RELEASE (or hack/deploy/teardown.sh for a first install)"
fi
rev=$(h status "$RELEASE" -n "$NAMESPACE" -o json 2>/dev/null | grep -o '"version":[0-9]*' | head -1 | cut -d: -f2)
check helm.install pass "release $RELEASE revision ${rev:-?} deployed and ready"
log "next: hack/deploy/verify.sh --context $CONTEXT --namespace $NAMESPACE --release $RELEASE"
log "UI:   kubectl --context $CONTEXT -n $NAMESPACE port-forward svc/$(sw_fullname)-api 7317:7317  (then http://localhost:7317)"
finish swarmwatch-install 0
