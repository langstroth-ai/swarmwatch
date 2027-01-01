# swarmwatch Helm chart (small tier)

One pod, one binary, SQLite on a PVC: OTLP/gRPC (4317) and OTLP/HTTP (4318)
ingest, the run-tree and ledger API and the embedded UI (7317). This is the
"hub for a home lab" tier from DESIGN.md; the cluster tier (ClickHouse,
`k8sattributes`, OpenCost) is reserved in values and refuses to render until
the backend exists.

Scripted path (recommended, and the one agents use): `hack/deploy/preflight.sh`,
`secrets.sh`, `install.sh --scenario team-token|team-oidc|single-user` (default team-token; single-user only where NetworkPolicy is proven enforced),
`verify.sh`, `teardown.sh`, with the scenario values in `deploy/scenarios/`.
See [AGENTS.md](../../../AGENTS.md). The manual steps below are equivalent.

```sh
docker build -t swarmwatch:dev .
kind load docker-image swarmwatch:dev --name <cluster>
kubectl create namespace swarmwatch
kubectl label namespace swarmwatch pod-security.kubernetes.io/enforce=restricted
# Ingest tokens first: the chart generates no ingest Secret (helm template / GitOps safe).
# The token is piped in, so it never appears on a command line or in shell history.
openssl rand -hex 24 | tr -d '\n' | kubectl -n swarmwatch create secret generic swarmwatch-ingest --from-file=token=/dev/stdin
helm install swarmwatch deploy/helm/swarmwatch -n swarmwatch \
  --set image.repository=swarmwatch --set image.tag=dev \
  --set ingest.token.existingSecret=swarmwatch-ingest
helm test swarmwatch -n swarmwatch --logs
```

Senders in the cluster:

```sh
OTEL_EXPORTER_OTLP_ENDPOINT=http://swarmwatch.swarmwatch.svc.cluster.local:4317
OTEL_EXPORTER_OTLP_HEADERS="Authorization=Bearer <token>"   # the sender's own token
```

Give each sender its own token (`ingest.tokens.existingSecret`: one key per
source, the value its token, mounted as `SWARMWATCH_INGEST_TOKENS_DIR`), so one
can be revoked by deleting its key without rotating the others. Both token
mounts are hot-reloaded (`ingest.tokenReloadInterval`, default 10s): a deleted
key stops being accepted and a new key starts being accepted without a pod
restart, once the kubelet has synced the Secret into the pod (typically
within a minute). A broken update (a blank value) is ignored and the previous
tokens stay in force; a reload never switches authentication off. Add each
sending namespace to `networkPolicy.ingressFrom`; by default only pods in the
release namespace may send. The UI/API is the separate Service
`swarmwatch-api`, never exposed by `service.type`; see "UI/API access" below.

Host names (display only). A sender's records are shown under the machine
they name (`swarmwatch.host.name`, which `swarmwatch env`/`wrap` set, else
`host.name`). For senders that name none, declare the host per token, and
fold a machine's other names into one with aliases:

```yaml
hosts:
  sources: { ws-acme: build-farm, ci: ci-runner }        # token key -> host
  aliases: { work-laptop: [MacBook-Air-3] }   # display name -> other names
```

The chart renders them as a ConfigMap passed with `-hosts-config` (names
only; the pod rolls when it changes). A pod that sends can name itself with
the downward API: `OTEL_RESOURCE_ATTRIBUTES=swarmwatch.host.name=$(NODE_NAME)`
after `NODE_NAME` from `spec.nodeName`. Guide: `swarmwatch help agents`.

## UI/API access and authentication

`auth.mode` picks how the UI, the JSON API and `/metrics` authenticate
(docs/adr/0007-api-auth.md). Roles: `viewer` reads, `editor` also opens
smoker windows (mutes) and records inspection notes, `admin` also changes
billing accounts, plans and cost centres and posts plan-usage samples
(`swarmwatch statusline` therefore needs an `admin` token).

| Mode | Use | Exposure |
|---|---|---|
| `token` (default) | one person or a small team; generated admin token unless `auth.token.existingSecret` | port-forward, Ingress with TLS, or LoadBalancer behind TLS |
| `none` (explicit only) | one person, `kubectl port-forward`, no login | ClusterIP only; the chart passes `-auth-allow-unauthenticated` and NOTES prints a WARNING |
| `oidc` | Pocket ID, Dex, Keycloak, Google… | same |
| `proxy` | oauth2-proxy, tailscale serve (or similar) in front | same; headers only from `auth.proxy.cidrs`, and only on `auth.proxy.hosts` (required when the proxy is on loopback, e.g. tailscale serve to a port-forward); `auth.token.existingSecret` adds bearer tokens for automation |

Rendering refuses an Ingress or a LoadBalancer/NodePort API Service with
`auth.mode: none`, an Ingress without `api.ingress.tls`, and a
LoadBalancer/NodePort without `api.service.tlsTerminated: true`, the
ServiceMonitor with auth on but no `auth.metrics.existingSecret` (Prometheus
would get 401), and `extraArgs`/`extraEnv` that set auth flags
(`-auth-*`, `-api-token`, `-metrics-token-file`, `SWARMWATCH_AUTH_*`,
`SWARMWATCH_API_TOKEN`, `SWARMWATCH_METRICS_TOKEN_FILE`), which would
override the checked settings. Secrets are referenced, never passed as
values or env; the one Secret the chart generates is the default admin token.

Default (`auth.mode: token`, no `auth.token.existingSecret`): the chart
creates `<release>-swarmwatch-api-tokens` (just `swarmwatch-api-tokens` when
the release is named `swarmwatch`) with one key, `admin`, holding
`admin:<48 random characters>` in the `-auth-tokens-dir` format. `lookup`
reuses the live Secret on every `helm upgrade` (keys you add stay, a key you
delete stays deleted), and `helm.sh/resource-policy: keep` leaves it in place
on uninstall, so a reinstall under the same release name keeps the token.
Read it without printing it, then sign in at `/auth/login` or send
`Authorization: Bearer <token>`:

```sh
kubectl -n swarmwatch port-forward svc/swarmwatch-api 7317:7317
kubectl -n swarmwatch get secret swarmwatch-api-tokens -o jsonpath='{.data.admin}' \
  | base64 -d | cut -d: -f2- | pbcopy   # or xclip / wl-copy; paste at http://localhost:7317/auth/login
```

`helm template` and GitOps tools (Argo CD, Flux with template rendering)
have no `lookup`, so every render would make a new token: there, create the
Secret yourself and set `auth.token.existingSecret`.

Single user, no login (explicit; NOTES prints a WARNING, the Service stays
ClusterIP and the NetworkPolicy is the only boundary):

```sh
helm upgrade swarmwatch deploy/helm/swarmwatch -n swarmwatch --reuse-values --set auth.mode=none
kubectl -n swarmwatch port-forward svc/swarmwatch-api 7317:7317
```

With no login the API answers only on loopback names (a port-forward), IP
addresses and the API Service's own names (`<release>-api`,
`<release>-api.<namespace>`, `.svc`, `.svc.<clusterDomain>`), so a web page
that rebinds a DNS name to the Service cannot read it. A proxy in front that
forwards another name needs it in `auth.allowedHosts`.

A URL (Ingress with TLS) in front of the token login, here with your own
tokens Secret (GitOps-safe; leave `auth.token.existingSecret` out to keep
the generated one):

```sh
printf 'admin:%s' "$(openssl rand -hex 32)" | kubectl -n swarmwatch create secret generic my-api-tokens \
  --from-file=me=/dev/stdin
helm upgrade swarmwatch deploy/helm/swarmwatch -n swarmwatch --reuse-values \
  --set auth.mode=token --set auth.token.existingSecret=my-api-tokens \
  --set api.ingress.enabled=true --set api.ingress.hosts[0].host=swarmwatch.example.com \
  --set api.ingress.tls[0].secretName=swarmwatch-tls --set api.ingress.tls[0].hosts[0]=swarmwatch.example.com
```

Add more keys for more people or automation (`ci=editor:<token>`,
`grafana=viewer:<token>`). The tokens Secret is re-read every 10 seconds:
deleting a key revokes it and every browser session made with it, without
a restart.

OIDC (Pocket ID shown; Dex and Keycloak are the same shape):

```sh
# Save the client secret from the IdP to a file first (umask 077), then:
kubectl -n swarmwatch create secret generic swarmwatch-oidc --from-file=client-secret=./oidc-client-secret
```

```yaml
auth:
  mode: oidc
  oidc:
    issuer: https://id.example.com
    clientId: swarmwatch
    redirectUrl: https://swarmwatch.example.com/auth/callback
    clientSecret: { existingSecret: swarmwatch-oidc }
    # Keycloak: rolesClaim: realm_access.roles
  roles:
    admin: [swarmwatch-admins]
    editor: [swarmwatch-editors]
    viewer: [staff]
networkPolicy:
  # restrictEgress (the default) blocks the issuer; allow it (narrow with
  # ipBlock where you can). The chart refuses oidc without this.
  extraEgress:
    - ports: [{ port: 443, protocol: TCP }]
```

Register `https://<host>/auth/callback` as the redirect URI and `https://<host>/`
as the post-logout URI. Automation can send `Authorization: Bearer <JWT>`
from the same issuer when its `aud` is the client id (or one of
`auth.oidc.audiences`).

Prometheus: `auth.metrics.existingSecret` holds a token that reads
`/metrics` only; the ServiceMonitor sends it. Add the ingress controller's and
Prometheus's namespaces to `networkPolicy.apiFrom`.

Render tests: `deploy/helm/swarmwatch/ci/render-test.sh`.

| Key | Default | Notes |
|---|---|---|
| `storage.backend` | `sqlite` | `clickhouse` reserved (fails) |
| `storage.sqlite.persistence.*` | 2Gi | One writer: replicas fixed at 1 |
| `salt.existingSecret` / `existingSecretKey` | empty / `salt` | Identity-hash salt from a Secret (`SWARMWATCH_SALT_FILE`), so it survives PVC loss |
| `ephemeralIdentity` | `false` | Required to render with persistence off and no salt Secret |
| `ingest.token.existingSecret` / `existingSecretKey` | required (or `tokens`) | Shared token as a file (`SWARMWATCH_INGEST_TOKEN_FILE`); 401 without it |
| `ingest.tokens.existingSecret` | empty | Per-source tokens, one key per sender (`SWARMWATCH_INGEST_TOKENS_DIR`) |
| `ingest.tokenReloadInterval` | `10s` | How often both token mounts are re-read; changes apply without a restart (`0s` disables) |
| `ingest.maxInFlight` / `maxBody` | 8 / 8MiB | Admission; worst-case request memory ≈ inFlight × body × 16, sized with `resources.limits.memory` (1Gi) |
| `ingest.grpc.enabled`, `ingest.http.enabled` | true | Empty listen address disables |
| `ingest.tls.existingSecret` | empty | TLS Secret for OTLP (`-otlp-tls-cert/-key`). Without it the chart sets `SWARMWATCH_OTLP_INSECURE=1` (plaintext on the ClusterIP only) |
| `ingest.advertise.grpc` / `http` | empty | OTLP URLs the UI's connect commands show (`-otlp-advertise-grpc/-http`). Empty = the Service DNS name, `http(s)://<fullname>.<namespace>.svc.cluster.local:<port>` (https with `ingest.tls`). Set them to what senders outside the cluster use, e.g. a port-forward (`http://127.0.0.1:14318`) or a TLS proxy (`https://box.tailnet.ts.net:4318`); base URLs only, no credentials |
| `hosts.sources` / `hosts.aliases` | `{}` | Host names (`-hosts-config`, display only): per-source token name to host, for records that name none; display name to the machine's other names |
| `retention` | empty | `-retention` (raw data; binary default 30 days), only rendered when set |
| `scrape.configJson` | empty | `-scrape-config` targets.json from a ConfigMap |
| `scrape.targets[]` | `[]` | `name`, `url`, `profile` (`generic`, `llamacpp`, `vllm`, `ollama`); add the targets to `networkPolicy.extraEgress` |
| `prometheus.url` | empty | Reserved for reading GPU/node metrics from Prometheus |
| `serviceMonitor.enabled` | false | Scrapes `/metrics` on the API port with the metrics token (needs the Prometheus Operator; allow Prometheus in `networkPolicy.apiFrom`); with auth on, set `auth.metrics.existingSecret` |
| `prometheusRule.enabled` | false | Self-health rules: stale backup, low disk, refused ingest, assembly lag (Prometheus Operator) |
| `networkPolicy.ingressFrom` | release namespace | Who may send OTLP; list each sending namespace |
| `networkPolicy.restrictEgress` | `true` | Egress limited to DNS (kube-dns only) plus `extraEgress` |
| `networkPolicy.extraEgress` | `[]` | Egress rules for scrape targets and alert webhooks / ntfy (examples in values.yaml) |
| `networkPolicy.dns` | kube-system `k8s-app=kube-dns` | The only DNS peer under `restrictEgress` |
| `image.tag` | empty (= `appVersion`) | Leave empty: chart and image upgrade together; set only for local builds |
| `image.digest` / `image.requireDigest` | empty / `false` | Pin by digest (of the `appVersion` tag); `requireDigest: true` fails the render without one |
| `diskGuard.minFree` / `minFreePercent` | 256MiB / 5 | Below this free space ingest is refused retryably (503 / UNAVAILABLE) until space returns |
| `backup.enabled` / `interval` / `keep` | false / 6h / 7 | Scheduled snapshots (database + salt) to `<release>-backups` |
| `backup.persistence.*` | separate 4Gi PVC | `existingClaim` to reuse one; `enabled: false` writes to the data PVC |
| `backup.restoreFrom` / `restoreId` | empty | Restore `latest` or a named backup in an init container, once per id |
| `backup.offsite.*` | disabled | rclone CronJob copying backups (add-only) to any rclone remote |
| `shutdown.delaySeconds` / `timeoutSeconds` | 5 / 20 | SIGTERM: not-ready delay, then drain and flush budget; sets `terminationGracePeriodSeconds` |
| `startupProbe.*` | 5s × 120 | Time allowed for migrations (and the pre-migration backup) before liveness starts |
| `service.type` | `ClusterIP` | The OTLP Service only; a LoadBalancer/NodePort needs `ingest.tls` |
| `networkPolicy.apiFrom` | release namespace | Who may reach the API/UI and `/metrics`; add the Prometheus namespace for the ServiceMonitor and the ingress controller's for `api.ingress` |
| `auth.mode` | `token` | `token`, `oidc`, `proxy`, or `none` (explicit only; see above) |
| `auth.token.existingSecret` | empty (generate) | token mode: one key per principal, value `<role>:<token>`; empty makes the chart generate `<fullname>-api-tokens` with an `admin` key |
| `auth.oidc.*` | empty | `issuer`, `clientId`, `redirectUrl`, `clientSecret.existingSecret`, `scopes`, `audiences`, `algs`, `rolesClaim` |
| `auth.roles.{admin,editor,viewer,default}` | empty | Group to role mapping (oidc, proxy) |
| `auth.proxy.{cidrs,userHeader,groupsHeader,hosts}` | empty / `X-Forwarded-User` / `X-Forwarded-Groups` / empty | proxy mode; `hosts` pins the Host names identity headers are believed on (required for loopback `cidrs`) |
| `auth.metrics.existingSecret` | empty | `/metrics`-only bearer token, also used by the ServiceMonitor |
| `api.service.type` / `tlsTerminated` | `ClusterIP` / false | Non-ClusterIP needs `auth.mode != none` and `tlsTerminated: true` |
| `api.ingress.*` | disabled | Needs `auth.mode != none`, `hosts` and `tls` |

### Egress

Egress is restricted by default: the pod may only reach the cluster DNS
resolver. swarmwatch needs nothing else unless it scrapes inference servers
(`scrape.*`) or sends alert notifications (webhooks, ntfy): add each of those
peers to `networkPolicy.extraEgress` (see the examples in values.yaml), or
scrapes and notifications time out. Set `restrictEgress: false` only when
your CNI does not enforce egress policy.

### Backups and restore

`backup.enabled=true` makes the server write a consistent snapshot of the
database plus the salt every `backup.interval` (default 6h) to its own PVC
(`<release>-backups`, kept on uninstall), keeping the newest `backup.keep`.
Each backup is a plain directory (`swarmwatch-<UTC time>/` with
`swarmwatch.db`, `salt`, `manifest.json`), so any file tool can copy it.
Backups hold the salt and every hashed identity: protect them like the data
volume. See docs/adr/0006-resilience.md for why the server (not a CronJob)
takes the snapshot.

Off-cluster copies: `backup.offsite.enabled` adds a CronJob that runs stock
`rclone copy --immutable` from the backup PVC to `backup.offsite.remote`
(config from `backup.offsite.rcloneConfigSecret`, key `rclone.conf`); it runs
on the server's node because the PVC is ReadWriteOnce. It only adds files: a
`sync` would delete every off-site backup after the backup PVC is lost and
recreated, which is exactly when they are needed. Expire old off-site
backups with the bucket's lifecycle rules. With `networkPolicy.enabled` its
pod gets its own NetworkPolicy: no ingress, egress to the cluster resolver
and `backup.offsite.egress` (default HTTPS anywhere; add port 22 for SFTP).
With `image.requireDigest`, `backup.offsite.image` must be pinned by digest
too. `backup.restoreFrom` takes `latest` or one backup's directory name. restic works too: run
`restic backup /var/lib/swarmwatch-backups` from a similar job.

Restore drill (do it once after enabling backups, and after upgrades):

```sh
kubectl -n swarmwatch exec swarmwatch-0 -- swarmwatch restore -from /var/lib/swarmwatch-backups -verify
helm upgrade swarmwatch deploy/helm/swarmwatch -n swarmwatch --reuse-values \
  --set backup.restoreFrom=latest --set backup.restoreId=drill-$(date +%Y%m%d)
kubectl -n swarmwatch logs swarmwatch-0 -c restore     # "restored ... kept ...pre-restore-..."
helm test swarmwatch -n swarmwatch --logs
helm upgrade swarmwatch deploy/helm/swarmwatch -n swarmwatch --reuse-values --set backup.restoreFrom=
```

The init container restores once per `restoreId` (a restart does not
restore again) and moves the current database aside
(`swarmwatch.db.pre-restore-<time>`), never deleting it. `restoreFrom` is
`latest` or one backup's directory name. When the salt comes from
`salt.existingSecret`, the Secret must hold the backup's salt (the server
refuses a mismatch). To recover from a lost data PVC, reinstall with
`backup.persistence.existingClaim` pointing at the kept backup PVC and a
`restoreFrom`.

Outside Kubernetes: `swarmwatch backup -out DIR` (works while serve runs)
and, with serve stopped, `swarmwatch restore -from DIR [-force]`.

### Upgrades

On start the server runs `PRAGMA quick_check` and refuses a damaged
database (restore a backup: see above; `sqlite3 swarmwatch.db .recover` into
a new file is the last resort). Before applying pending schema migrations it
writes `swarmwatch.db.pre-migrate-<from>-to-<to>-<time>.db` next to the
database (two kept; it needs free space for one copy) and refuses to migrate
if it can't. A binary refuses to open a database migrated by a newer one
(downgrade guard): to roll back an upgrade, stop the server and restore the
pre-migration copy with the old binary
(`cp swarmwatch.db.pre-migrate-... swarmwatch.db`, after moving the current
database and its `-wal`/`-shm` aside), or a backup taken before the
upgrade. The startup probe gives all of this up to ten minutes.

### Chart and image versions

**Upgrade the chart and the image together.** Each chart release is built
for exactly one image: `Chart.yaml` keeps `version` and `appVersion` equal,
and with `image.tag` left empty the chart runs
`ghcr.io/langstroth-ai/swarmwatch:<appVersion>`. So upgrading the chart upgrades
the image, and a chart rollback rolls the image back. The templates, flags
and schema migrations of one release assume that release's binary; an older
or newer image under a different chart is not supported.

- Don't set `image.tag` except for local builds (`dev` on kind). A tag you
  set is kept by `helm upgrade --reuse-values` and goes stale on the next
  chart upgrade; clear it with `--set image.tag=`.
- If you pin `image.digest`, pin the digest of the `<appVersion>` tag of the
  chart you are installing, and change it in the same `helm upgrade` as the
  chart (see below).
- `ci/render-test.sh` fails if `version` and `appVersion` differ or the
  default render runs any other swarmwatch image.

### Pinning the image

Tags can be moved; digests cannot. For production and GitOps pin the image
and make the chart enforce it:

```sh
DIGEST=$(crane digest ghcr.io/langstroth-ai/swarmwatch:<appVersion>)   # or: docker buildx imagetools inspect
helm upgrade --install swarmwatch deploy/helm/swarmwatch -n swarmwatch \
  --set image.digest=$DIGEST --set image.requireDigest=true ...
```

Privacy defaults are the binary's: content dropped on ingest, only
allowlisted attributes and metric labels stored, identities hashed with the
per-install salt. After upgrading from a build that stored more, the pod
cleans existing rows on its first start (and VACUUMs when the PVC has room
for about twice the database); backups taken before still hold the old
values.

### Salt durability

The salt is generated once on the data PVC, so it survives restarts but not
the loss of the PVC. Keep it in a Secret (`salt.existingSecret`, mounted as
`SWARMWATCH_SALT_FILE`) so it survives losing the volume and a restore onto
a fresh one keeps the same hashes. A different salt means different hashes:
history before and after no longer joins, and the server refuses to start
on a database written with another salt (pass `-allow-salt-change` in
`extraArgs` to accept that). Disabling persistence without a salt Secret is
refused unless `ephemeralIdentity: true` says you accept new hashes (and an
empty database) on every restart.

`helm test` posts a synthetic OTLP/JSON trace with and without the token and
reads the run back. The `kind-e2e` job in `.github/workflows/ci.yml` also replays the
committed fixtures and checks the run-tree API.

## Not supported

- The multi-tenant / cluster tier (ClickHouse, per-tenant isolation).
- A native Ligus → OTLP feed: Ligus does not export OpenTelemetry.
- A sidecar that mounts a Ligus serve or worker PVC to read its data: that
  would put `ligus.db` and the device keys in a second container. Never build
  it. swarmwatch reads Ligus only through `ligus facts export --jsonl`
  (`swarmwatch ligus`, DESIGN.md §6.3), never `ligus.db`.
- Running `swarmwatch ligus` in the chart. To feed Ligus data in, run the
  export where Ligus runs and hand swarmwatch the output: mount a directory
  of export files and run `swarmwatch ligus -facts <dir>`; the chart does
  not do this for you.
