# ADR 0006: Resilience of the single-writer tier

- Status: accepted (2026-11-17)
- Scope: `swarmwatch serve` on one machine and the Helm small tier
  (one StatefulSet pod, SQLite on a `ReadWriteOnce` PVC)

## Context

The local and small Kubernetes tiers run one process that owns one SQLite
file (ADR 0004). There is no second replica to fail over to, and we do not
want one in this tier: a second writer would need a different store. So
"resilient" cannot mean "highly available". It has to mean:

1. **Fast restart.** A crashed or rescheduled pod is serving again in
   seconds, with nothing to rebuild by hand.
2. **No data loss on crash.** Everything a sender got a 2xx/OK for is on
   disk, and everything derived from it (run graphs, ledger rows) is
   rebuilt after a crash, not silently skipped.
3. **Senders ride out outages.** Overload, a full disk and shutdown answer
   with retryable `503 + Retry-After` / `UNAVAILABLE + RetryInfo`, so OTLP
   exporters keep the data and retry, instead of the server failing writes
   or buffering without bound.
4. **Backups and a tested restore.** A consistent snapshot of the database
   and the salt, on a schedule, with a restore drill that is a test.
5. **Safe upgrades.** A migration never runs without a backup, a binary
   never opens a database written by a newer schema, and corruption is
   found at start, not at the first unlucky query.

Losing the identity salt is data loss of a quieter kind: every hashed
identity changes, and history before and after no longer joins. It is
treated like losing the database.

## Decisions

### Backups: in-process snapshots, plain files

`VACUUM INTO` on a separate read-only connection produces a consistent,
compacted copy of a live WAL database without blocking the writer (it is a
read transaction on the source). A backup is a directory
`swarmwatch-<UTC time>/` holding `swarmwatch.db`, the `salt`, and
`manifest.json` (time, binary version, schema versions, size, SHA-256 of
the database, salt check value). It is written under a temporary name and
renamed, so a half-written backup is never mistaken for a good one.

- `swarmwatch backup -data-dir D -out DIR` takes one (server running or
  not); `serve -backup-dir DIR -backup-interval 6h -backup-keep 7` takes
  them on a schedule and prunes old ones.
- `swarmwatch restore -from DIR/swarmwatch-… -data-dir D` verifies the
  checksum, `integrity_check` and the schema (opened read-only as untrusted,
  on the copy it installs; `-verify` runs the same checks; a symlinked salt
  path is refused), moves the current database aside
  (`*.pre-restore-<time>`), installs the snapshot and its salt. It refuses
  while a server holds the data directory (an advisory lock that `serve`
  takes; it also stops two servers sharing one directory).
- **Chart:** `backup.enabled` gives the pod a second PVC for snapshots
  (a separate volume, so losing or corrupting the data PVC leaves the
  backups) and `backup.restoreFrom` restores a named snapshot in an init
  container before the server starts. Off-cluster copies are an optional
  `backup.offsite` CronJob running stock `rclone copy --immutable` (add-only:
  a `sync` would mirror a lost backup PVC by deleting the off-site copies)
  over the backup PVC
  (pinned image, read-only mount, scheduled next to the server pod because
  the PVC is `ReadWriteOnce`); restic works the same way and is
  documented.

**Rejected: a CronJob that snapshots the database.** The database PVC is
`ReadWriteOnce` and the server is the only writer; a second pod opening the
file needs the same node and shared-memory WAL locking across containers.
The writer process takes the snapshot; jobs only copy finished files.

**Rejected for now: Litestream.** Continuous WAL shipping to S3 gives a
better RPO (seconds instead of the backup interval), but it is a second
long-running process that must own checkpointing (the app must stop its own
automatic checkpoints), it does not carry the salt, and restore needs the
Litestream binary. For a home-lab tier whose senders retry and whose data
is observability (not a system of record), a periodic snapshot plus file
copy is the better trade. It stays an option to revisit for the hub tier.

### Safe migrations

- Before applying pending migrations to a database that already has some,
  `Open` writes `VACUUM INTO <db>.pre-migrate-<from>-to-<to>.db` next to it
  (two kept) and refuses to migrate if that fails.
- The **downgrade guard** refuses to open a database that records a
  migration the binary does not have ("schema is newer than this binary"),
  naming the pre-migration backup to restore if a rollback is intended.
- `PRAGMA quick_check` runs on every start; a damaged database refuses to
  start with the restore steps in the message. Repair is restore from the
  newest good backup (or the pre-migration copy); `sqlite3 .recover` into a
  new file is documented as the last resort.
- The chart's startup probe allows ten minutes for this before liveness.

### Disk pressure

A guard polls free space on the data directory (statfs) every few
seconds. Below `-min-free-disk` (or `-min-free-disk-percent` of the
volume, whichever is larger) OTLP ingest is refused with the retryable
codes above and the scraper skips writes; the API, `/metrics`, retention
(which frees space) and backups' own space check keep running. It resumes
with 10% hysteresis. `swarmwatch_disk_low` and
`swarmwatch_disk_free_bytes` are exposed and a Prometheus rule fires on
them.

### Crash recovery

`WriteBatch` marks every session it touches in `assembly_pending` in the
same transaction as the records (a counter per session). Assembly reads
the counter, rebuilds the session, and clears the mark only if the counter
is unchanged. On start the pipeline queues every marked session, so a
crash between store and assemble (or during the debounce window) is
repaired by an idempotent reassembly.

### Graceful shutdown

On SIGTERM: readiness (`/api/v1/readyz`) turns 503, a short drain delay
lets the Service drop the pod, then OTLP and API listeners stop accepting
and in-flight requests finish within `-shutdown-timeout` (gRPC graceful
stop falls back to a hard stop at the deadline). Only then are the
assembler and ledger flushed, the WAL checkpointed (`TRUNCATE`) and the
database closed. The chart's `terminationGracePeriodSeconds` covers the
sum.

### Bounded memory under bursts

Ingest admission is a fixed number of in-flight slots. For gRPC the slot
is now taken in the transport tap, before the message is read (it was
taken after, so many connections could each buffer a full message), and
released when the RPC ends. Worst-case request memory is therefore
`-otlp-max-inflight × -otlp-max-body × 16`: a test measures decoded pdata
plus the normalised batch at about 12× the encoded size for an
attribute-dense request (typical payloads are far lower). The chart sets
8 × 8 MiB with a 1 GiB memory limit. The other per-process state that
grows with traffic (the debounce set, the ledger's dirty set) is one entry
per active session and is cleared as sessions are assembled. Alert notifications go through a bounded
queue with capped exponential backoff, dropping (and counting) when full,
so a dead webhook can't stall evaluation or grow memory. Scrapes have a
timeout and a body cap.

### Observability of itself

`/metrics` adds build info, ingest accepted and rejected by reason,
in-flight depth, assembly backlog and lag, database size, free disk,
backup age and failures, and notifier drops. `swarmwatch alerts rules`
(and the chart's optional PrometheusRule) include rules for a stale
backup, low disk, ingest refused for disk and assembly lag.

## Consequences

- + A crash loses nothing a sender was told was stored; a restart is a
  migration check, a `quick_check` and a reassembly of pending sessions.
- + Backups are plain files any tool can copy; restore is one command and
  is exercised by a test.
- − RPO is the backup interval for disk loss (not seconds). Telemetry that
  senders still hold is retried; older data since the last snapshot is
  lost.
- − No HA: a node failure means downtime until the pod is rescheduled and
  its volume reattached. Senders buffer and retry meanwhile (bounded by
  their own queues).
- − `quick_check` and the pre-migration copy cost start time and disk on
  large databases; both are visible in logs and bounded by the startup
  probe.
