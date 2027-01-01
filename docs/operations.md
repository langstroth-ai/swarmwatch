# Operating swarmwatch

Day-two tasks for every deployment shape: upgrades, backups, retention,
credentials, certificates, monitoring, troubleshooting and removal. The
commands assume the paths from the [deploy guides](deploy/README.md):

| Shape | Data directory | How to stop and start |
|---|---|---|
| Laptop | `~/.swarmwatch` | Ctrl-C, `launchctl bootout` / `bootstrap`, or `systemctl --user stop` / `start swarmwatch` |
| Home-lab hub | `/var/lib/swarmwatch` | `sudo systemctl stop` / `start swarmwatch` |
| Docker Compose | volume `swarmwatch-data` at `/var/lib/swarmwatch` | `docker compose stop` / `start` |
| Kubernetes | PVC `data-<fullname>-0` (`data-swarmwatch-0` for release `swarmwatch`) at `/var/lib/swarmwatch` | `kubectl scale statefulset`, or `helm upgrade` |

One process owns one SQLite file; there is no high availability in this
setup. Resilience means a fast restart without losing data. Records and the
assembly queue are committed together, so a crash is repaired by
reassembly on the next start. On SIGTERM, `serve` reports not-ready for
`-shutdown-delay`, drains ingest, flushes within `-shutdown-timeout`
(default 20s) and checkpoints the WAL. The design is in
[ADR 0006](adr/0006-resilience.md).

## Upgrading

swarmwatch is pre-1.0: read the release's section in
[CHANGELOG.md](../CHANGELOG.md) before you upgrade, because flags, the
API and the schema can change between minor versions.

### What happens on the first start of a new version

1. `PRAGMA quick_check` runs on the database (`-no-integrity-check` skips
   it). A damaged database is refused; restore a backup.
2. A database whose schema is newer than the binary is refused
   ("database schema is newer than this binary"). There is no downgrade
   path except a restore.
3. Before applying pending migrations, `serve` writes
   `swarmwatch.db.pre-migrate-<from>-to-<to>-<time>.db` next to the
   database and keeps the newest two. It needs free space for one copy of
   the database, and refuses to migrate if it cannot write it.
   `-no-pre-migration-backup` turns this off.
4. If the new version tightens the privacy allowlist, the
   [privacy scrub](#privacy-scrub) runs over the stored rows.

On a large database this can take a while. The chart's startup probe
allows 10 minutes (`startupProbe.periodSeconds` x `failureThreshold`).

### Procedure

1. Take a backup: `swarmwatch backup -data-dir <data dir> -out <backup dir>`.
2. Upgrade with the method you installed with:

   | Installed with | Upgrade |
   |---|---|
   | Source | `git pull && make all`, then replace the binary on PATH |
   | Homebrew | `brew upgrade swarmwatch` |
   | Archive | download and check the new archive ([install.md](install.md#binary-download)), replace the binary |
   | Docker Compose | change the image tag in `compose.yaml`, then `docker compose up -d` |
   | `docker run` | `docker rm -f swarmwatch`, then rerun the `docker run` line with the new tag |
   | Helm | `helm upgrade <release> oci://ghcr.io/langstroth-ai/charts/swarmwatch --version <new> --reuse-values ...` |
   | `hack/deploy` | update the checkout, then rerun `install.sh` and `verify.sh` with the same flags |

3. Restart the service where it does not restart itself
   (`sudo systemctl restart swarmwatch`, `systemctl --user restart
   swarmwatch`, or `launchctl kickstart -k gui/$(id -u)/swarmwatch`).
4. Check it: `swarmwatch verify -wait 30s --json` (add the `-url`,
   `-otlp-http` and tokens your shape needs).

**Chart and image together.** Each chart version is built for the image of
the same version. Leave `image.tag` empty so upgrading the chart upgrades
the image. A tag you set is kept by `--reuse-values` and goes stale; clear
it with `--set image.tag=`. If you pin `image.digest`, change it in the
same `helm upgrade` as the chart.

### Rolling back

A binary refuses a database migrated by a newer version, so rolling back
across a migration needs the data from before it.

Binary, hub or container:

1. Stop `serve`.
2. Either restore a backup taken before the upgrade, using the old binary:

   ```sh
   swarmwatch restore -from <backup dir>/swarmwatch-<time> -data-dir <data dir> -force
   ```

   or put back the pre-migration copy: move `swarmwatch.db`,
   `swarmwatch.db-wal` and `swarmwatch.db-shm` aside, then copy
   `swarmwatch.db.pre-migrate-...db` to `swarmwatch.db`.
3. Start the old version.

Data ingested after the upgrade is lost either way.

Kubernetes: `helm rollback` rolls back the chart and the image, but the old
pod then refuses the migrated database. With `backup.enabled`, roll back
and restore a backup from before the upgrade in one step:

```sh
helm upgrade swarmwatch oci://ghcr.io/langstroth-ai/charts/swarmwatch --version <old> -n swarmwatch --reuse-values \
  --set backup.restoreFrom=swarmwatch-<time> --set backup.restoreId=rollback-1
```

Then clear `backup.restoreFrom` as in the [restore drill](#restore-on-kubernetes).

## Backup and restore

The data directory holds the database (`swarmwatch.db`, plus its WAL files
while `serve` runs) and the salt (`salt`). **The salt keys every identity
hash.** A database without its salt still opens, but new hashes no longer
join old ones, and `serve` refuses to start on it. Back up both together;
the backup command always does.

A backup is a directory `swarmwatch-<UTC time>/` with a consistent
snapshot of the database (`VACUUM INTO`), the salt and `manifest.json`
(time, version, schema, size, SHA-256). It is written under a temporary
name and renamed, so a directory with a manifest is complete. Backups
contain the salt and every hashed identity: protect them like the data
directory.

### One-off backup

Safe while `serve` runs:

```sh
swarmwatch backup -data-dir /var/lib/swarmwatch -out /var/backups/swarmwatch -keep 7
```

`-keep N` deletes all but the newest N backups in `-out`. Pass
`-salt-file` if `serve` uses one. On the hub, run it as the service user
(`sudo -u swarmwatch ...`) so the files keep the right owner.

### Scheduled backups

```sh
swarmwatch serve ... -backup-dir /var/lib/swarmwatch-backups -backup-interval 6h -backup-keep 7
```

| Flag | Default | Env |
|---|---|---|
| `-backup-dir` | empty (off) | `SWARMWATCH_BACKUP_DIR` |
| `-backup-interval` | `6h` | |
| `-backup-keep` | `7` | |

The interval counts from the newest backup already in the directory, so
restarts do not reset it. A backup is skipped, and logged, when the backup
volume lacks room. Put `-backup-dir` on a different disk from the data
directory, and copy it off the machine (rsync, rclone, restic) for
disasters.

### Verify a backup

Changes nothing:

```sh
swarmwatch restore -from /var/backups/swarmwatch -verify
```

It checks the manifest checksum, the database's integrity and that the
salt matches the database. `-from` takes one backup or a directory of
backups (the newest is used).

### Restore

1. Stop `serve`. `restore` refuses while `serve` holds the data directory.
2. Restore, as the user that owns the data directory:

   ```sh
   sudo -u swarmwatch swarmwatch restore -from /var/backups/swarmwatch -data-dir /var/lib/swarmwatch -force
   ```

   Without `-force` it refuses to replace an existing database. The old
   database and salt are moved aside (the paths are printed as
   `kept ...`), never deleted. The backup's salt is written to
   `<data-dir>/salt`.
3. Start `serve` and run `swarmwatch verify -wait 30s --json`.

If `serve` reads its salt from `-salt-file` (`SWARMWATCH_SALT_FILE`, for
example a mounted Secret), that file is never written by swarmwatch: it
must already hold the backup's salt.

Docker: the image has no shell, so run `restore` in a one-off container
on the same volume while the service is stopped:

```sh
docker compose stop swarmwatch
docker compose run --rm swarmwatch restore -from /var/lib/swarmwatch/backups -data-dir /var/lib/swarmwatch -force
docker compose start swarmwatch
```

### Backups on Kubernetes

| Value | Default | Does |
|---|---|---|
| `backup.enabled` | `false` (`true` in the `team-*` scenarios) | scheduled backups to their own PVC `<fullname>-backups`, kept on uninstall |
| `backup.interval`, `backup.keep` | `6h`, `7` | as `-backup-interval`, `-backup-keep` |
| `backup.persistence.size` | `4Gi` | `existingClaim` reuses a PVC; `enabled: false` writes to the data PVC instead |
| `backup.offsite.*` | off | a CronJob that runs `rclone copy` (add-only) to any rclone remote; `remote`, `rcloneConfigSecret` (key `rclone.conf`), `schedule` (default `30 */6 * * *`), `egress` |
| `backup.restoreFrom`, `backup.restoreId` | empty | restore `latest` or one backup's directory name in an init container, once per id |

The off-site job never deletes: expire old copies with the bucket's
lifecycle rules. Creating the rclone remote and its credentials Secret is
a human step.

### Restore on Kubernetes

Run a restore drill once after enabling backups, and after upgrades:

```sh
kubectl -n swarmwatch exec swarmwatch-0 -- swarmwatch restore -from /var/lib/swarmwatch-backups -verify
helm upgrade swarmwatch <chart> -n swarmwatch --reuse-values \
  --set backup.restoreFrom=latest --set backup.restoreId=drill-$(date +%Y%m%d)
kubectl -n swarmwatch logs swarmwatch-0 -c restore
helm test swarmwatch -n swarmwatch --logs
helm upgrade swarmwatch <chart> -n swarmwatch --reuse-values --set backup.restoreFrom=
```

`<chart>` is `deploy/helm/swarmwatch` or the OCI chart with `--version`.
The init container moves the current database aside
(`swarmwatch.db.pre-restore-<time>`) and restores only once per
`restoreId`, so a pod restart does not restore again. To recover from a
lost data PVC, reinstall with `backup.persistence.existingClaim` set to
the kept backup PVC and a `restoreFrom`.

## Retention and disk space

### Retention

A background pass runs every minute. It folds raw metric points into 1
minute and 1 hour rollups, then deletes data past its retention:

| Data | Kept | Setting |
|---|---|---|
| Raw spans, events, metric points, Ligus export rows | 30 days | `-retention` (`0` keeps forever); chart `retention` |
| 1-minute metric rollups | 90 days | fixed |
| 1-hour metric rollups | forever | fixed |

Raw metric points are deleted only after they are rolled up into hourly
buckets. Databases written by `replay` or `demo` are never pruned by age.

Deleting rows does not shrink the file: SQLite reuses the free pages. To
give the space back, stop `serve` and run `swarmwatch scrub -vacuum`
(see [Privacy scrub](#privacy-scrub)); it needs free space about the size
of the database.

### Disk guard

When the data volume's free space falls below `-min-free-disk` (default
`256MiB`) or `-min-free-disk-percent` (default off; the chart and the hub
unit set 5), whichever is larger, `serve`:

- refuses OTLP ingest with a retryable `503` + `Retry-After` (gRPC
  `UNAVAILABLE` + `RetryInfo`), so senders keep their data and retry;
- skips scrapes;
- keeps the API, `/metrics`, retention and alerting running;
- logs `disk space low: refusing ingest` and sets `swarmwatch_disk_low`
  to 1.

Ingest resumes when free space is 10% above the threshold. `0` disables
either threshold. Leave room for one pre-migration copy of the database
when you size the volume.

To recover: free space or grow the volume, shorten `-retention`, move
`-backup-dir` to another disk, or prune backups with
`swarmwatch backup -out DIR -keep N`.

### Other limits

| Flag | Default | Chart | Over the limit |
|---|---|---|---|
| `-otlp-max-inflight` | 64 | `ingest.maxInFlight: 8` | retryable `503` / `UNAVAILABLE` |
| `-otlp-max-body` | `32MiB` | `ingest.maxBody: 8MiB` | `413` / `RESOURCE_EXHAUSTED`, not retried by senders |

Worst-case ingest memory is about max-inflight x max-body x 16, so size
these with the memory limit. Requests over the shape limits (20k records,
256 attributes per map, 32 levels of nesting, 8 KiB of resource
attributes, 64 KiB per record) are rejected with `400` /
`INVALID_ARGUMENT`, and rejected records are reported as OTLP partial
success.

## Rotating credentials

Generate every new value from fresh randomness and write it straight to a
file (`openssl rand -hex 24 > FILE` under `umask 077`). Do not paste
tokens into chats, tickets or command lines.

| Credential | Where | Reloaded without restart | Rotate |
|---|---|---|---|
| Ingest token, `-token` or `SWARMWATCH_INGEST_TOKEN` | flag, env, systemd `EnvironmentFile` | no | change the value, restart, update every sender |
| Ingest token, `-token-file` | one file | yes, every `-token-reload-interval` (10s) | overwrite the file, update every sender |
| Per-sender ingest tokens, `-tokens-dir` | one file per sender | yes, every `-token-reload-interval` | write the new file, move the sender over, delete the old file |
| API tokens, `-auth-tokens-dir` | one file per person | yes, every `-auth-reload-interval` (10s); deleting a file also ends its sessions | replace the file's token, hand it to its owner |
| `-metrics-token-file` | one file | no | overwrite, restart, update Prometheus |
| `-api-token` (mode `none`) | flag or env | no | change, restart |
| OIDC client secret, `-auth-oidc-client-secret-file` | one file | no | rotate at the provider, overwrite, restart |
| Alert notifier token (`ntfy_token` in the `-alerts` file) | config file | no | edit, restart |

A blank or broken reload keeps the previous tokens; a reload never turns
authentication off. For a zero-downtime rotation of a shared ingest token,
switch to `-tokens-dir`: add a second file with the new token, move the
senders, then delete the old file.

On Kubernetes, tokens are Secret keys mounted as files, so the same
reload applies once the kubelet syncs the Secret (usually within a
minute). To rotate a per-sender or per-person token with the scripts,
delete the key and add it again:

```sh
kubectl --context $CTX -n $NS patch secret swarmwatch-api-tokens --type=json -p='[{"op":"remove","path":"/data/alice"}]'
hack/deploy/secrets.sh --context $CTX --namespace $NS --scenario team-token --api-user alice:viewer --json
```

`--source NAME` does the same for `swarmwatch-sources`. The metrics token
and the OIDC client secret need a pod restart
(`kubectl -n $NS rollout restart statefulset/swarmwatch`).

**Never rotate the salt.** It is not a credential: changing it breaks the
join between old and new identity hashes, and it cannot be recovered from
the database. `serve` refuses a changed salt unless `-allow-salt-change`
is given.

## TLS certificate renewal

`serve` reads `-otlp-tls-cert` and `-otlp-tls-key` once, at startup.
After you renew the certificate, restart it:

| Shape | After renewal |
|---|---|
| Hub | replace `/etc/swarmwatch/tls/cert.pem` and `key.pem` (keep `key.pem` mode 0640, group `swarmwatch`), then `sudo systemctl restart swarmwatch`. With an ACME client, do both in its deploy hook |
| Kubernetes, `ingest.tls.existingSecret` | after the Secret is updated (by cert-manager or by hand), `kubectl -n $NS rollout restart statefulset/swarmwatch` |
| UI behind a reverse proxy or Ingress | the proxy or the ingress controller handles it; swarmwatch is not involved |

Senders that trust a private CA through `OTEL_EXPORTER_OTLP_CERTIFICATE`
need the new CA file if the CA changes. Check the result with
`swarmwatch verify -otlp-http https://hub.example.com:4318 -ca-file ca.pem`.

## Monitoring swarmwatch

### /metrics

`GET /metrics` on the API port (7317) serves Prometheus metrics: agent,
run, cost and inference families, plus swarmwatch's own health:

| Metric | Meaning |
|---|---|
| `swarmwatch_ingest_requests_accepted_total{signal}` | OTLP requests accepted |
| `swarmwatch_ingest_requests_rejected_total{signal,reason}` | refused: `unauthorized`, `overloaded`, `disk_low`, `too_large`, `invalid`, `store_error`, `timeout` |
| `swarmwatch_ingest_inflight`, `swarmwatch_ingest_inflight_limit` | requests being processed, and the limit |
| `swarmwatch_assembly_pending_sessions`, `swarmwatch_assembly_lag_seconds` | run-graph assembly backlog |
| `swarmwatch_db_size_bytes` | database size including its WAL |
| `swarmwatch_disk_free_bytes`, `swarmwatch_disk_total_bytes`, `swarmwatch_disk_low` | data volume space, and 1 while ingest is refused |
| `swarmwatch_backup_last_success_timestamp_seconds`, `swarmwatch_backup_interval_seconds`, `swarmwatch_backup_failures_total` | scheduled backups |
| `swarmwatch_alert_notifications_total{result}` | notification deliveries: `sent`, `retried`, `failed`, `dropped` |

In mode `none` on loopback, `/metrics` is open. In the other modes it needs
a `viewer` token, or the `/metrics`-only token from `-metrics-token-file`.
A Prometheus scrape job:

```yaml
scrape_configs:
  - job_name: swarmwatch
    scrape_interval: 30s
    authorization:
      credentials_file: /etc/prometheus/swarmwatch-metrics-token   # omit in mode none
    static_configs:
      - targets: ["127.0.0.1:7317"]
```

On Kubernetes, `serviceMonitor.enabled` (Prometheus Operator) scrapes it;
with a login mode it needs `auth.metrics.existingSecret`, and Prometheus's
namespace must be in `networkPolicy.apiFrom`.

### Alerts

swarmwatch evaluates its alert rules itself, every `-alert-interval`
(default 30s; `0` disables). The built-in rules cover agents, runs, plan
windows, spend, inference endpoints and the colony views. To send
notifications, write a config and pass it to `serve -alerts`:

```sh
swarmwatch alerts defaults > alerts.json     # the built-in rules, to edit
```

Add `"webhooks": ["https://..."]` and/or `"ntfy": ["https://ntfy.example/alerts"]`
(and `"ntfy_token"` if the topic needs one; keep the file 0600). With a
restricted egress NetworkPolicy, list the notification endpoints in
`networkPolicy.extraEgress`.

**Self-health rules** watch swarmwatch itself. They are PromQL over the
metrics above, so they need an external Prometheus:

| Rule | Fires when |
|---|---|
| `SwarmwatchBackupStale` | no successful backup for over two backup intervals (15m) |
| `SwarmwatchBackupFailing` | a scheduled backup failed or was skipped in the last hour |
| `SwarmwatchDiskLow` | ingest is being refused for low disk (1m, critical) |
| `SwarmwatchDiskFilling` | under 15% free on the data volume (15m) |
| `SwarmwatchIngestRefused` | OTLP refused for `overloaded`, `disk_low` or `store_error` (10m) |
| `SwarmwatchAssemblyLagging` | run assembly over 5 minutes behind (10m) |

Print every rule as a Prometheus rule file with
`swarmwatch alerts rules > swarmwatch-rules.yaml` (add `-config alerts.json`
to use your edited rules). On Kubernetes, `prometheusRule.enabled` creates
a PrometheusRule with the self-health rules.

### Grafana dashboards

`deploy/grafana/dashboards/` has three dashboards: `swarmwatch-agents.json`,
`swarmwatch-cost.json` and `swarmwatch-inference.json`. They query a
Prometheus (or VictoriaMetrics) that scrapes swarmwatch's `/metrics`, and
ask for the data source when imported (`${datasource}`).

- **Import by hand:** Dashboards > New > Import, one file at a time.
- **Provision:** mount `deploy/grafana/dashboards` at
  `/var/lib/grafana/dashboards/swarmwatch` and
  `deploy/grafana/provisioning/dashboards/swarmwatch.yaml` into Grafana's
  `provisioning/dashboards/`. The dashboards load into a `swarmwatch`
  folder.
  `deploy/grafana/provisioning/datasources/swarmwatch.yaml` adds a
  Prometheus data source at `http://localhost:9090`; change its `url`, or
  skip it if Grafana already has one.

## Privacy scrub

Content (prompts, responses, tool I/O) is dropped on ingest. Emails and
account ids are hashed with the per-install salt, and file paths are
dropped. Only attributes and metric labels on a built-in allowlist are
stored. `-keep-metric-labels` adds metric labels; labels your power
metrics, alert rules and homeostasis bands match on are kept
automatically.

When an upgrade tightens the allowlist, `serve` re-applies it to the rows
already stored on its first start, and rebuilds the file with `VACUUM`
when the volume has about twice the database size free (logged as
"privacy scrub"). To do it yourself, with `serve` stopped:

```sh
swarmwatch scrub -data-dir /var/lib/swarmwatch -vacuum
swarmwatch backup -data-dir /var/lib/swarmwatch -out /var/backups/swarmwatch
```

Pass the same `-cost-config`, `-alerts`, `-colony-config` and
`-keep-metric-labels` as `serve`, so the labels they match on are kept.
`-force` scrubs a database already scrubbed to the current policy.
Identity hashes already stored are kept, so they still join new data.

Backups, pre-migration copies (`<db>.pre-migrate-*`) and any other copy
taken before the scrub still hold the old values. Replace them with a new
backup and delete the old ones.

## Troubleshooting

Start with the end-to-end check; each failed check carries a `fix`:

```sh
swarmwatch verify --json      # add -url / -otlp-http for other addresses
swarmwatch status --json      # read-only: health, auth mode, run count
```

Logs go to stderr: the terminal, `~/.swarmwatch/serve.log` (launchd),
`journalctl -u swarmwatch` (hub), `docker compose logs swarmwatch`, or
`kubectl -n $NS logs swarmwatch-0`.

| Symptom | Likely cause | Fix |
|---|---|---|
| `bind: address already in use` | another `serve` on 7317, 4317 or 4318 | stop it, or use other ports everywhere ([laptop.md](deploy/laptop.md#a-second-instance-or-ports-already-in-use)) |
| "the data directory is in use by another swarmwatch process" | one `serve` or `restore` already owns it | stop the other one, or give this one its own `-data-dir` |
| `serve` exits: "auth mode none on a non-loopback listener", "refusing plaintext OTLP", "refusing unauthenticated OTLP" | a network address without protection | see [Refusals at startup](deploy/README.md#refusals-at-startup) |
| Sender gets 401 | no ingest token, or the wrong one | `OTEL_EXPORTER_OTLP_HEADERS="Authorization=Bearer <token>"`; ingest and API tokens differ |
| API 403 "needs role ..." | the token's role is too low | `statusline` needs `admin` |
| API 421 "host not allowed" | a proxy forwarded its own `Host` to a loopback listener | forward `Host: 127.0.0.1:7317`, or list the name in `-allowed-hosts` |
| Browser sign-in works but the session is lost | TLS proxy does not send `X-Forwarded-Proto: https` | configure the proxy to send it |
| "the install salt differs ..." | lost or regenerated salt, or a database restored without its salt | put the original salt back from its backup |
| OTLP 503, log "disk space low" | the [disk guard](#disk-guard) | free space or grow the volume |
| "database schema is newer than this binary" | a newer version wrote this database | run that version, or [roll back](#rolling-back) with a restore |
| No runs appear | the agent's shell lacks the variables, wrong port or protocol, or exporters have not flushed yet | [connecting-agents.md](connecting-agents.md#troubleshooting) |
| Pod not ready after an upgrade | migrations still running | wait for the startup probe (10 min), or raise `startupProbe.failureThreshold` |

`swarmwatch help troubleshooting` has the full list with the commands to
check each case.

## Uninstalling

Stopping a service keeps its data. Removing the data deletes every run,
the cost ledger and the salt, and cannot be undone. Take a backup first if
you might want it.

**Laptop:**

```sh
launchctl bootout gui/$(id -u)/swarmwatch; rm -f ~/Library/LaunchAgents/swarmwatch.plist    # macOS
systemctl --user disable --now swarmwatch; rm -f ~/.config/systemd/user/swarmwatch.service  # Linux
rm -rf ~/.swarmwatch ~/.swarmwatch-demo     # the data, and the demo's data
```

**Hub:**

```sh
sudo systemctl disable --now swarmwatch
sudo rm -f /etc/systemd/system/swarmwatch.service && sudo systemctl daemon-reload
sudo rm -rf /var/lib/swarmwatch /var/lib/swarmwatch-backups /etc/swarmwatch   # data, backups, tokens, certificate
sudo userdel swarmwatch
```

**Docker:** `docker compose down -v`, or `docker rm -f swarmwatch` and
`docker volume rm swarmwatch-data`.

**Kubernetes:** `helm uninstall` keeps the data PVC, the backup PVC, the
generated API token Secret and the Secrets you created. To destroy them:

```sh
hack/deploy/teardown.sh --context $CTX --namespace $NS --delete-data --json
hack/deploy/teardown.sh --context $CTX --namespace $NS --delete-data --delete-namespace --json   # also the namespace, if the scripts created it
```

`--delete-data` deletes the PVCs `data-<fullname>-0` and `<fullname>-backups`
and the Secrets that `secrets.sh` created. It does not delete a tokens
Secret that the chart generated (plain Helm without `auth.token.existingSecret`);
delete that one by hand.

Without a checkout:

```sh
helm uninstall swarmwatch --kube-context $CTX -n $NS --wait
kubectl --context $CTX -n $NS delete pvc data-swarmwatch-0 swarmwatch-backups --ignore-not-found
kubectl --context $CTX -n $NS delete secret swarmwatch-api-tokens swarmwatch-ingest swarmwatch-salt --ignore-not-found
```

**The binary:** `brew uninstall swarmwatch`, or delete it from PATH.

**Agent-side settings.** swarmwatch installs nothing into the agents, but
you may have added settings that point at it: `eval "$(swarmwatch env
...)"` lines in shell rc files, the `statusLine` entry in
`~/.claude/settings.json`, and the `[otel]` section that
`swarmwatch env -codex-config ... -write codex` merged into
`~/.codex/config.toml` (a `.bak` copy of the previous file was kept).
Remove those too, or the agents keep trying to export.
