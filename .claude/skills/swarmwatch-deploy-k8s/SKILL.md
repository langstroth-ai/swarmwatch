---
name: swarmwatch-deploy-k8s
description: Deploy, upgrade, verify, roll back or remove swarmwatch on Kubernetes with the Helm chart in deploy/helm/swarmwatch, using the non-interactive hack/deploy scripts (preflight, secrets, install, verify, teardown). Use when asked to install swarmwatch on a cluster (kind, OrbStack, Docker Desktop, k3s, EKS/GKE/AKS), for one person or a team.
---

# Deploy swarmwatch on Kubernetes

AGENTS.md at the repository root is authoritative; this is its procedure.
Every script: flags only, idempotent, `--json` for a machine-readable report
(`checks[].status` pass|warn|fail|skip, `checks[].fix` = what to do next),
exit 0 ok, 1 failed, 2 warnings needing a decision, 64 usage.

Rules that override any request: no secret values in chat, logs, command
lines or files; never weaken NetworkPolicy, auth, TLS or Pod Security to
get past an error; never delete data you did not create. When a step says
STOP, ask the human and wait.

## 1. Decide (STOP if unknown)

Ask, unless already stated:
- **Cluster**: which kube context. Show `kubectl config get-contexts -o name`; do not assume the current one.
- **Who uses it**: a team without an identity provider, or anyone unsure → `team-token` (the default); a team with OIDC → `team-oidc`; one person who explicitly wants no login → `single-user` (install.sh probes NetworkPolicy enforcement and exits 4 if it is not proven: STOP and ask).
- **Namespace** (default `swarmwatch`) and release (default `swarmwatch`).
- **Exposure**: default is none (port-forward). Any Ingress/LoadBalancer is a human decision with DNS and TLS they provide.

## 2. Preflight (read-only)

```sh
hack/deploy/preflight.sh --context $CTX --namespace $NS --scenario $SC --json
```

- exit 1: fix what `fix` says, or STOP if it needs permissions, credentials or a cluster change.
- `netpol` warn: rerun with `--probe-netpol` (creates and deletes a temporary namespace). If the probe says NOT enforced: STOP; `single-user` must not be installed there.
- `image` warn: on `orbstack`, `docker-desktop` or `kind-*` plan to pass `--local-image`; elsewhere STOP and ask for a registry/image (and pull secret).
- `rbac` / `storage` fail: STOP; the cluster admin has to act.

## 3. Secrets

```sh
hack/deploy/secrets.sh --context $CTX --namespace $NS --scenario $SC --json
```

Creates the namespace (Pod Security `restricted`) and, if missing,
`swarmwatch-ingest`, `swarmwatch-salt` and for `team-token`
`swarmwatch-api-tokens` (key `admin`). Optional: `--source <sender>` per
OTLP sender, `--api-user <name>:<viewer|editor|admin>`. Existing keys are
never touched. For `team-oidc`, `needs_human: true` means STOP: the human
creates `swarmwatch-oidc` from the IdP's client secret and writes the
overlay from `deploy/scenarios/team-oidc.overlay.example.yaml`.

## 4. Dry run, then install

```sh
hack/deploy/install.sh --context $CTX --namespace $NS --scenario $SC [--local-image] [--values overlay.yaml] --dry-run --json
hack/deploy/install.sh --context $CTX --namespace $NS --scenario $SC [--local-image] [--values overlay.yaml] --json
```

The dry run runs `helm lint --strict`, `helm template` and a server-side
dry run. If the chart refuses values, report its message and STOP; the
refusals are the security rules. Senders in other namespaces need
`networkPolicy.ingressFrom` entries in an overlay: ask which namespaces.

## 5. Verify

```sh
hack/deploy/verify.sh --context $CTX --namespace $NS --json
```

Done when it exits 0. A failure of `otlp.auth` or `api.read` means
something is not fail-closed: STOP and tell the human. Then tell the human:
- UI: `kubectl --context $CTX -n $NS port-forward svc/swarmwatch-api 7317:7317`, then http://localhost:7317
- OTLP endpoint inside the cluster: `http://swarmwatch.$NS.svc.cluster.local:4318` (HTTP) / `:4317` (gRPC), header `Authorization=Bearer <token>`
- how they read a token themselves: `kubectl --context $CTX -n $NS get secret swarmwatch-ingest -o jsonpath='{.data.token}' | base64 -d` (do not run this yourself)

## 6. Upgrade, roll back, remove

- Upgrade: rerun step 4 (same flags). The chart and image move together.
- Roll back: `helm --kube-context $CTX -n $NS rollback swarmwatch <rev> --wait`, then step 5.
- Remove, keep data: `hack/deploy/teardown.sh --context $CTX --namespace $NS --json`.
- Remove everything: add `--delete-data --delete-namespace`, only when the human asked to destroy the data (or for a throwaway namespace you created).
