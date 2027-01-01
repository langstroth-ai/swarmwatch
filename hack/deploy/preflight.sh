#!/usr/bin/env bash
# Read-only checks before installing swarmwatch on Kubernetes. Changes
# nothing, except --probe-netpol, which creates and then deletes one
# temporary namespace to prove NetworkPolicy is enforced.
#
#   hack/deploy/preflight.sh [--context C] [--namespace N] [--scenario S (default team-token)]
#                            [--storage-class SC] [--probe-netpol] [--json]
#
# Exit: 0 all pass, 1 a check failed (do not install), 2 warnings that need
# a decision (read each check's "fix"), 64 usage. With --json, one JSON
# object on stdout: {tool, schema, context, ..., ok, exit_code, checks:[{name,
# status: pass|warn|fail|skip, detail, fix}]}.
set -uo pipefail
# shellcheck source=hack/deploy/lib.sh
. "$(dirname "$0")/lib.sh"

STORAGE_CLASS=""
PROBE=0
while [ $# -gt 0 ]; do
  case $1 in
    --context) CONTEXT=${2:?}; shift 2 ;;
    --namespace|-n) NAMESPACE=${2:?}; shift 2 ;;
    --release) RELEASE=${2:?}; shift 2 ;;
    --scenario) SCENARIO=${2:?}; shift 2 ;;
    --storage-class) STORAGE_CLASS=${2:?}; shift 2 ;;
    --probe-netpol) PROBE=1; shift ;;
    --json) JSON=1; shift ;;
    -h|--help) sed -n '2,15p' "$0"; exit 0 ;;
    *) usage_error "unknown flag $1" ;;
  esac
done
valid_scenario "$SCENARIO"

# --- tools ----------------------------------------------------------------
if command -v "$KUBECTL" >/dev/null 2>&1; then
  check tool.kubectl pass "$("$KUBECTL" version --client -o json 2>/dev/null | grep -m1 gitVersion | tr -d ' ",' | cut -d: -f2)"
else
  check tool.kubectl fail "kubectl not on PATH" "install kubectl (https://kubernetes.io/docs/tasks/tools/)"
  finish swarmwatch-preflight
fi
if command -v "$HELM" >/dev/null 2>&1; then
  hv=$("$HELM" version --template '{{.Version}}' 2>/dev/null)
  major=${hv#v}; major=${major%%.*}; minor=${hv#v*.}; minor=${minor%%.*}
  if [ "${major:-0}" -ge 4 ] || { [ "${major:-0}" = 3 ] && [ "${minor:-0}" -ge 8 ]; }; then
    check tool.helm pass "$hv"
  else
    check tool.helm fail "helm $hv is too old" "install helm 3.8 or newer (https://helm.sh/docs/intro/install/)"
  fi
else
  check tool.helm fail "helm not on PATH" "install helm 3.8 or newer (https://helm.sh/docs/intro/install/)"
fi

# --- context and cluster --------------------------------------------------
if [ -z "$CONTEXT" ]; then
  CONTEXT=$("$KUBECTL" config current-context 2>/dev/null || true)
  if [ -z "$CONTEXT" ]; then
    check kube.context fail "no current kube context" "pass --context; list them with: kubectl config get-contexts -o name"
    finish swarmwatch-preflight
  fi
  check kube.context warn "using the current context '$CONTEXT' (not passed explicitly)" "confirm with the human that '$CONTEXT' is the intended cluster, then pass --context $CONTEXT to install"
else
  if "$KUBECTL" config get-contexts -o name 2>/dev/null | grep -qxF "$CONTEXT"; then
    check kube.context pass "$CONTEXT"
  else
    check kube.context fail "context '$CONTEXT' not in the kubeconfig" "pick one from: kubectl config get-contexts -o name"
    finish swarmwatch-preflight
  fi
fi

if ! ver_json=$(k version -o json 2>/dev/null) || ! grep -q serverVersion <<<"$ver_json"; then
  check kube.reachable fail "API server of '$CONTEXT' is not reachable" "start the cluster or fix credentials (a human may need to log in to the cloud provider)"
  finish swarmwatch-preflight
fi
check kube.reachable pass "API server answers"
smajor=$(sed -n '/serverVersion/,$p' <<<"$ver_json" | grep -m1 '"major"' | tr -dc '0-9')
sminor=$(sed -n '/serverVersion/,$p' <<<"$ver_json" | grep -m1 '"minor"' | tr -dc '0-9')
sgit=$(sed -n '/serverVersion/,$p' <<<"$ver_json" | grep -m1 gitVersion | tr -d ' ",' | cut -d: -f2)
if [ "${smajor:-0}" -gt 1 ] || [ "${sminor:-0}" -ge 27 ]; then
  check kube.version pass "$sgit (chart needs >=1.27)"
else
  check kube.version fail "$sgit is older than the chart's kubeVersion >=1.27" "upgrade the cluster or use the local binary (hack/deploy/local.sh)"
fi

# Pod Security admission is built in from 1.25.
if [ "${sminor:-0}" -ge 25 ] || [ "${smajor:-0}" -gt 1 ]; then
  check psa.admission pass "Pod Security admission built in ($sgit)"
else
  check psa.admission fail "no built-in Pod Security admission" "upgrade the cluster to >=1.27"
fi

# --- RBAC -----------------------------------------------------------------
missing=""
for r in namespaces:create secrets:create statefulsets.apps:create services:create networkpolicies.networking.k8s.io:create persistentvolumeclaims:create pods:create; do
  res=${r%%:*}; verb=${r##*:}
  if [ "$res" = namespaces ]; then
    k auth can-i "$verb" "$res" >/dev/null 2>&1 || missing="$missing $verb/$res"
  else
    k auth can-i "$verb" "$res" -n "$NAMESPACE" >/dev/null 2>&1 || missing="$missing $verb/$res"
  fi
done
if [ -z "$missing" ]; then
  check rbac pass "may create the namespace and the chart's objects in $NAMESPACE"
elif [ "$missing" = " create/namespaces" ]; then
  check rbac warn "may not create namespaces" "ask the cluster admin to create namespace $NAMESPACE labelled pod-security.kubernetes.io/enforce=restricted"
else
  check rbac fail "missing:$missing in $NAMESPACE" "ask the cluster admin for these permissions (a human step)"
fi

# --- namespace and Pod Security ------------------------------------------
if k get namespace "$NAMESPACE" >/dev/null 2>&1; then
  enforce=$(k get namespace "$NAMESPACE" -o jsonpath='{.metadata.labels.pod-security\.kubernetes\.io/enforce}' 2>/dev/null)
  if [ "$enforce" = restricted ]; then
    # Server-side dry run: proves the admission controller refuses a privileged pod. Persists nothing.
    if k -n "$NAMESPACE" run sw-preflight-psa --image=busybox:1.37 --restart=Never --dry-run=server \
        --overrides='{"spec":{"containers":[{"name":"p","image":"busybox:1.37","securityContext":{"privileged":true}}]}}' >/dev/null 2>&1; then
      check psa.namespace fail "namespace $NAMESPACE is labelled restricted but admitted a privileged pod (dry run)" "Pod Security admission is disabled or exempts this namespace; ask the cluster admin"
    else
      check psa.namespace pass "namespace $NAMESPACE enforces restricted (privileged pod refused, dry run)"
    fi
  else
    check psa.namespace warn "namespace $NAMESPACE exists with enforce='${enforce:-unset}'" "the scripts never relabel a namespace they did not create: ask the human to label it restricted, or choose a dedicated namespace"
  fi
  present="" absent=""
  for s in $(secrets_for "$SCENARIO"); do
    if k -n "$NAMESPACE" get secret "$s" >/dev/null 2>&1; then present="$present $s"; else absent="$absent $s"; fi
  done
  if [ -z "$absent" ]; then
    check secrets pass "present:$present"
  elif [ "$SCENARIO" = team-oidc ] && [ "$absent" = " $SECRET_OIDC" ]; then
    check secrets warn "missing: $SECRET_OIDC (the OIDC client secret)" "a human creates it: kubectl -n $NAMESPACE create secret generic $SECRET_OIDC --from-file=client-secret=<file>"
  else
    check secrets warn "missing:$absent" "run: hack/deploy/secrets.sh --context $CONTEXT --namespace $NAMESPACE --scenario $SCENARIO"
  fi
  if h status "$RELEASE" -n "$NAMESPACE" >/dev/null 2>&1; then
    check release pass "release $RELEASE exists in $NAMESPACE (install.sh upgrades it)"
  else
    check release pass "no release $RELEASE in $NAMESPACE yet (install.sh installs it)"
  fi
else
  check psa.namespace pass "namespace $NAMESPACE absent; install.sh/secrets.sh create it with enforce=restricted"
  check secrets warn "namespace absent, so no Secrets yet" "run: hack/deploy/secrets.sh --context $CONTEXT --namespace $NAMESPACE --scenario $SCENARIO"
fi

# --- storage --------------------------------------------------------------
if [ -n "$STORAGE_CLASS" ]; then
  sc=$STORAGE_CLASS
  k get storageclass "$sc" >/dev/null 2>&1 || sc=""
  [ -z "$sc" ] && check storage fail "storage class $STORAGE_CLASS not found" "list them: kubectl get storageclass"
else
  sc=$(k get storageclass -o jsonpath='{range .items[?(@.metadata.annotations.storageclass\.kubernetes\.io/is-default-class=="true")]}{.metadata.name}{"\n"}{end}' 2>/dev/null | head -1)
  [ -z "$sc" ] && check storage fail "no default storage class" "pass --storage-class and the same name in a values overlay (storage.sqlite.persistence.storageClass), or ask the admin for a default"
fi
if [ -n "$sc" ]; then
  prov=$(k get storageclass "$sc" -o jsonpath='{.provisioner}' 2>/dev/null)
  check storage pass "class $sc ($prov); the chart needs ReadWriteOnce (one pod owns the SQLite file), not RWX or RWOP"
fi

# --- NetworkPolicy enforcement -------------------------------------------
# The chart's NetworkPolicy is the only thing keeping the no-login API
# (single-user) namespace-local. An API server accepts NetworkPolicy objects
# whether or not anything enforces them, so look for an enforcing CNI.
pods=$(k get pods -A -o jsonpath='{range .items[*]}{.metadata.namespace}/{.metadata.name}{"\n"}{end}' 2>/dev/null)
nodeinfo=$(k get nodes -o jsonpath='{range .items[*]}{.status.nodeInfo.osImage} {.status.nodeInfo.kubeletVersion}{"\n"}{end}' 2>/dev/null)
cni=""
for c in cilium calico canal antrea kube-router weave-net azure-npm anetd; do
  grep -q "/$c" <<<"$pods" && { cni=$c; break; }
done
netpol_detail="" netpol_status=warn
if [ -n "$cni" ]; then
  netpol_status=pass; netpol_detail="enforcing CNI found: $cni"
elif grep -qi 'k3s\|orbstack' <<<"$nodeinfo"; then
  netpol_detail="k3s-based node ($(head -1 <<<"$nodeinfo")): the embedded kube-router policy controller usually enforces, unless disabled"
elif grep -q '/kindnet' <<<"$pods"; then
  netpol_detail="kindnet: enforces NetworkPolicy only in kind >= 0.24"
else
  netpol_detail="no known enforcing CNI found"
fi
if [ "$PROBE" = 1 ]; then
  netpol_probe
  case $NETPOL_RESULT in
    enforced) check netpol pass "probed: a deny-all NetworkPolicy blocked pod traffic ($netpol_detail)" ;;
    ignored) check netpol fail "probed: NetworkPolicy is NOT enforced (traffic passed a deny-all policy)" "do not install the single-user scenario here; ask the human: install an enforcing CNI, or use team-token/team-oidc (login required) knowing the policy is decorative" ;;
    nonet) check netpol warn "probe pods could not reach each other even without a policy" "pod networking looks broken; ask the cluster admin" ;;
    *) check netpol warn "probe could not start (image pull of busybox:1.37 or RBAC); $netpol_detail" "ask the human whether this cluster's CNI enforces NetworkPolicy" ;;
  esac
else
  if [ "$netpol_status" = pass ]; then
    check netpol pass "$netpol_detail"
  else
    check netpol warn "$netpol_detail (not proven)" "rerun with --probe-netpol (creates and deletes a temporary namespace) or ask the cluster admin"
  fi
fi

# --- image ----------------------------------------------------------------
app=$(grep -m1 '^appVersion:' "$SW_CHART/Chart.yaml" | tr -d '" ' | cut -d: -f2)
img="ghcr.io/langstroth-ai/swarmwatch:$app"
if command -v docker >/dev/null 2>&1 && docker manifest inspect "$img" >/dev/null 2>&1; then
  check image pass "$img resolvable"
else
  ctx_hint=""
  case $CONTEXT in orbstack|docker-desktop|kind-*|minikube|rancher-desktop) ctx_hint=" On this local cluster, install.sh --local-image builds and uses swarmwatch:dev." ;; esac
  check image warn "$img not resolvable from here (unpublished, private, or no docker)" "push the image to a registry the cluster can pull (and set image.repository / imagePullSecrets in a values overlay).$ctx_hint"
fi

finish swarmwatch-preflight
