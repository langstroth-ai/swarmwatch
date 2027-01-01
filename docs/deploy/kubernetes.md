# Kubernetes

The Helm chart `deploy/helm/swarmwatch` runs swarmwatch as a single binary: one
pod (a StatefulSet with one replica), SQLite on a PVC, a NetworkPolicy,
and Pod Security `restricted` settings. It needs Kubernetes 1.27+ and
Helm 3.8+.

There are two ways to install it:

| Way | Needs | Adds |
|---|---|---|
| [Scripted, from a checkout](#scripted-install-from-a-checkout) (recommended) | a checkout, `kubectl`, `helm`, `openssl` | preflight checks, scenarios, Secret generation, a server-side dry run, fail-closed verification |
| [Plain Helm](#plain-helm) | `kubectl`, `helm`, and the published chart (from v0.1.0) or a checkout | nothing; you create the Secrets yourself |

Both end in the same release. Every value is listed in the
[chart README](../../deploy/helm/swarmwatch/README.md) and in
`helm show values`.

## What the chart deploys

| Object | Name (release `swarmwatch`) | Notes |
|---|---|---|
| StatefulSet | `swarmwatch`, pod `swarmwatch-0` | one replica; one process owns the SQLite file |
| Service (OTLP) | `swarmwatch`, ports 4317, 4318 | `service.type`, ClusterIP by default |
| Service (UI/API) | `swarmwatch-api`, port 7317 | `api.service.type`, ClusterIP by default |
| PVC | `data-swarmwatch-0`, 2Gi | `storage.sqlite.persistence.*` |
| PVC (backups) | `swarmwatch-backups`, 4Gi | only with `backup.enabled`; kept on uninstall |
| Secret | `swarmwatch-api-tokens` | generated admin token in `auth.mode=token` unless `auth.token.existingSecret` is set; kept on uninstall |
| NetworkPolicy | | ingress from the release namespace only; egress to cluster DNS only |

A release whose name does not contain `swarmwatch` gets
`<release>-swarmwatch` and `<release>-swarmwatch-api` instead.

The chart refuses to render unsafe or incomplete combinations, for
example: no ingest token Secret, an Ingress or LoadBalancer for the API
with `auth.mode: none`, an Ingress without TLS, a LoadBalancer or NodePort
API Service without `api.service.tlsTerminated: true`, an OTLP
LoadBalancer or NodePort without `ingest.tls`, inline secret values, and
`extraArgs` or `extraEnv` that set auth flags. Fix the input it names; do
not work around it.

## Scenarios

`deploy/scenarios/` holds the values for three common setups. The scripts
pick one with `--scenario`.

| Scenario | Auth | Backups | Secrets created by `secrets.sh` | Notes |
|---|---|---|---|---|
| `team-token` (default) | `token`: one bearer token per person in `swarmwatch-api-tokens` | on | `swarmwatch-ingest`, `swarmwatch-salt`, `swarmwatch-api-tokens` (key `admin`) | ClusterIP and port-forward until you add an exposure |
| `team-oidc` | `oidc` | on | `swarmwatch-ingest`, `swarmwatch-salt`; a person creates `swarmwatch-oidc` (key `client-secret`) | not installable alone: needs an overlay with the issuer, client, group mapping, issuer egress and Ingress; start from `team-oidc.overlay.example.yaml` |
| `single-user` | `none` (no login) | off | `swarmwatch-ingest`, `swarmwatch-salt` | the NetworkPolicy is the only boundary; `install.sh` installs it only where a probe proves NetworkPolicy is enforced |

The scenarios keep the salt in the Secret `swarmwatch-salt`, so it
survives losing the data PVC.

## Scripted install from a checkout

The scripts in `hack/deploy/` take flags or environment variables, never
prompt, are idempotent and accept `--json` (one JSON object on stdout;
progress on stderr). Changing commands require `--context`; they never
use the current kube context implicitly.

| Script | Does | Changes the cluster |
|---|---|---|
| `preflight.sh` | tools, context, API version, RBAC, Pod Security, storage class, NetworkPolicy enforcement, Secrets, image | no (`--probe-netpol` creates and deletes one temporary namespace) |
| `secrets.sh` | creates the scenario's Secrets from fresh randomness; never changes an existing key; creates the namespace (labelled `restricted`) if missing | yes |
| `install.sh` | `helm lint`, `helm template`, a fail-closed check of the rendered manifest, a server-side dry run, then `helm upgrade --install --wait` | yes, unless `--dry-run` |
| `verify.sh` | helm status, pod, PVC, NetworkPolicy, health, fail-closed checks, `helm test` | only the test pod and one synthetic run |
| `teardown.sh` | `helm uninstall`; keeps PVCs and Secrets unless `--delete-data` | yes |

Exit codes: `0` ok, `1` a check failed (each has a `fix`), `2` preflight
warnings that need a decision, `4` stopped for a human decision
(`single-user` where NetworkPolicy enforcement is not proven), `64` usage
error.

### Steps

1. Set the target. Confirm the context is the cluster you mean.

   ```sh
   CTX=<kube context>; NS=swarmwatch; SC=team-token
   ```

2. Check the cluster:

   ```sh
   hack/deploy/preflight.sh --context $CTX --namespace $NS --scenario $SC --json
   ```

   On exit 2, read every `warn`. An unproven `netpol` can be measured with
   `--probe-netpol`. An unresolvable `image` before v0.1.0 means you need
   `--local-image` (local clusters) or your own registry.

3. Create the Secrets:

   ```sh
   hack/deploy/secrets.sh --context $CTX --namespace $NS --scenario $SC --json
   ```

   Add `--source NAME` (repeatable) for a per-sender OTLP token in
   `swarmwatch-sources`, and `--api-user NAME:ROLE` (repeatable;
   `viewer`, `editor` or `admin`) for more people in `team-token`. Values
   are never printed.

4. Render and dry-run, then install:

   ```sh
   hack/deploy/install.sh --context $CTX --namespace $NS --scenario $SC --dry-run --json
   hack/deploy/install.sh --context $CTX --namespace $NS --scenario $SC --json
   ```

   Options: `--release R` (default `swarmwatch`), `--values FILE`
   (repeatable overlay; no secret values), `--timeout` (default `5m`),
   and `--local-image` on OrbStack, Docker Desktop or `kind-*` contexts,
   which builds `swarmwatch:dev` from the checkout (and loads it into
   kind). Per-sender tokens created in step 3 are wired in automatically.

5. Verify:

   ```sh
   hack/deploy/verify.sh --context $CTX --namespace $NS --json
   ```

   Success means: the release is deployed, the pod is ready, the PVCs are
   bound, the NetworkPolicy exists, `/api/v1/healthz` and `/readyz` answer
   200, OTLP without a token is refused (401), reads without credentials
   are refused in `token` and `oidc` mode, and `helm test` passed. `helm
   test` leaves one run named `helm-test`. `--skip-helm-test` skips it.

The scripts also read `SW_KUBE_CONTEXT`, `SW_NAMESPACE`, `SW_RELEASE` and
`SW_SCENARIO` instead of the flags, and `KUBECTL` and `HELM` to use other
binaries.

### Make targets

The same scripts through make. Variables: `CONTEXT` (required for
changes), `NS` (default `swarmwatch`), `SCENARIO` (default `team-token`),
`ARGS` (extra flags).

```sh
make k8s-preflight CONTEXT=$CTX SCENARIO=team-token ARGS=--json
make k8s-secrets   CONTEXT=$CTX SCENARIO=team-token
make k8s-install   CONTEXT=$CTX SCENARIO=team-token ARGS=--dry-run
make k8s-install   CONTEXT=$CTX SCENARIO=team-token
make k8s-verify    CONTEXT=$CTX
make k8s-teardown  CONTEXT=$CTX                    # ARGS=--delete-data to destroy the data
```

Call the scripts directly when you need the exact exit code.
`make deploy-test` runs shellcheck and the offline tests of the scripts.

## Plain Helm

From v0.1.0 the chart is published at
`oci://ghcr.io/langstroth-ai/charts/swarmwatch`. Before that, use
`deploy/helm/swarmwatch` from a checkout with a locally built image (see
[Local clusters](#local-clusters)).

1. Create the namespace and the ingest token Secret. The token goes from
   `openssl` to `kubectl` on stdin, never on a command line or the screen.

   ```sh
   CTX=<kube context>; NS=swarmwatch; REL=swarmwatch; CHART=oci://ghcr.io/langstroth-ai/charts/swarmwatch
   kubectl --context $CTX create namespace $NS --dry-run=client -o yaml | kubectl --context $CTX apply -f -
   kubectl --context $CTX label namespace $NS pod-security.kubernetes.io/enforce=restricted --overwrite
   kubectl --context $CTX -n $NS get secret swarmwatch-ingest >/dev/null 2>&1 || \
     openssl rand -hex 24 | tr -d '\n' | kubectl --context $CTX -n $NS create secret generic swarmwatch-ingest --from-file=token=/dev/stdin
   ```

   Only label the namespace `restricted` if nothing else in it needs more.

2. Install and test:

   ```sh
   helm upgrade --install $REL $CHART --version 0.1.0 --kube-context $CTX -n $NS \
     --set ingest.token.existingSecret=swarmwatch-ingest --wait --timeout 5m
   helm get notes $REL --kube-context $CTX -n $NS     # names the Secrets and how to read the admin token
   helm test $REL --kube-context $CTX -n $NS --timeout 3m   # ingests a span with the token, in-cluster
   ```

3. Check it from your machine through port-forwards:

   ```sh
   kubectl --context $CTX -n $NS port-forward svc/swarmwatch-api 17317:7317 >/dev/null 2>&1 & PF1=$!
   kubectl --context $CTX -n $NS port-forward svc/swarmwatch 14318:4318 >/dev/null 2>&1 & PF2=$!
   swarmwatch verify -wait 30s -skip-ingest -url http://127.0.0.1:17317 -otlp-http http://127.0.0.1:14318 --json; rc=$?
   kill $PF1 $PF2; test $rc = 0
   ```

   `-skip-ingest` sends no span, because `helm test` already proved
   ingest with the token.

To keep the salt in a Secret (recommended), create `swarmwatch-salt` the
same way (`openssl rand -hex 16 | tr -d '\n' | kubectl ... create secret
generic swarmwatch-salt --from-file=salt=/dev/stdin`) and add `--set
salt.existingSecret=swarmwatch-salt` **before the first install**. Moving
an existing install to a salt Secret needs the current salt copied out of
the PVC first; see the chart README.

## Signing in

With the default `auth.mode=token`, the chart generates an admin token in
`swarmwatch-api-tokens` (key `admin`, value `admin:<token>`). Reading it
is a human step. Copy it to the clipboard without printing it, then
port-forward and sign in at http://localhost:7317/auth/login:

```sh
kubectl --context $CTX -n $NS get secret swarmwatch-api-tokens -o jsonpath='{.data.admin}' | base64 -d | cut -d: -f2- | pbcopy   # or xclip / wl-copy
kubectl --context $CTX -n $NS port-forward svc/swarmwatch-api 7317:7317
```

More people or automation: add a key per person to the Secret (value
`<role>:<token>`, 32+ characters), or with the scripts run `secrets.sh
--api-user NAME:ROLE`. Deleting a key revokes it and its sessions once the
kubelet has synced the Secret (usually within a minute), without a
restart.

With `helm template` or GitOps tools, `lookup` is not available and every
render would generate a new token. Create the tokens Secret yourself and
set `auth.token.existingSecret`.

For OIDC (`auth.mode=oidc`) and an authenticating proxy
(`auth.mode=proxy`), see the [chart README](../../deploy/helm/swarmwatch/README.md#uiapi-access-and-authentication)
and the `team-oidc` scenario.

## Exposure

Everything is ClusterIP by default. Exposing it is a decision for the
cluster's owner, and each choice has a guard:

| Goal | Values | Required |
|---|---|---|
| UI at a URL | `api.ingress.enabled`, `hosts`, `tls`; add the ingress controller's namespace to `networkPolicy.apiFrom` | `auth.mode` other than `none`, and TLS |
| UI on a load balancer | `api.service.type: LoadBalancer` and `api.service.tlsTerminated: true` | a TLS-terminating load balancer, and a login mode |
| Senders in other namespaces | `networkPolicy.ingressFrom` (one entry per namespace) | ingest tokens |
| Senders outside the cluster | `service.type: LoadBalancer` or `NodePort`, `ingest.tls.existingSecret` (a `kubernetes.io/tls` Secret) | TLS on OTLP |
| The UI's connect commands | `ingest.advertise.grpc`, `ingest.advertise.http` | base URLs the senders use |

Without `ingest.tls.existingSecret`, the chart sets
`SWARMWATCH_OTLP_INSECURE=1`: plaintext OTLP on the ClusterIP only.

## Sending from the cluster

In-cluster senders use the OTLP Service:

```sh
OTEL_EXPORTER_OTLP_ENDPOINT=http://swarmwatch.swarmwatch.svc.cluster.local:4317
OTEL_EXPORTER_OTLP_HEADERS="Authorization=Bearer <the sender's token>"
```

Give each sending workload its own token (`secrets.sh --source NAME`, or
`ingest.tokens.existingSecret` with one key per sender) and allow its
namespace in `networkPolicy.ingressFrom`. Details, including naming the
node a pod runs on: [connecting-agents.md](../connecting-agents.md#kubernetes-senders).

## Scraping inference servers and sending alerts

Egress is restricted to the cluster DNS resolver by default. To scrape an
inference server (`scrape.targets` or `scrape.configJson`) or send alert
notifications (webhooks, ntfy), list each peer in
`networkPolicy.extraEgress`. Otherwise scrapes and notifications time
out. Examples are in `values.yaml`.

## Local clusters

On OrbStack, Docker Desktop or kind, build the image from the checkout:

```sh
hack/deploy/install.sh --context kind-dev --namespace swarmwatch --scenario team-token --local-image --json
```

or by hand:

```sh
docker build -t swarmwatch:dev .
kind load docker-image swarmwatch:dev --name dev
helm upgrade --install swarmwatch deploy/helm/swarmwatch -n swarmwatch --kube-context kind-dev \
  --set image.repository=swarmwatch --set image.tag=dev --set image.pullPolicy=Never \
  --set ingest.token.existingSecret=swarmwatch-ingest
```

Clear `image.tag` again (`--set image.tag=`) before you move to a
published chart, or `--reuse-values` keeps the stale tag.

## Roll back and uninstall

```sh
helm --kube-context $CTX -n $NS history swarmwatch
helm --kube-context $CTX -n $NS rollback swarmwatch <revision> --wait
```

A chart rollback also rolls back the image. If the newer version migrated
the database schema, the older binary refuses to open it; see
[operations.md](../operations.md#rolling-back).

```sh
hack/deploy/teardown.sh --context $CTX --namespace $NS --json     # keeps PVCs and Secrets
helm uninstall swarmwatch --kube-context $CTX -n $NS --wait       # the same, without a checkout
```

Destroying the data is covered in
[operations.md](../operations.md#uninstalling).

## Next

- Backups, restore drills and off-site copies, upgrades, monitoring:
  [operations.md](../operations.md).
- Deploying with a coding agent: [AGENTS.md](../../AGENTS.md) and the
  skill in `.claude/skills/swarmwatch-deploy-k8s`.
