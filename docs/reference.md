# Reference

The binary documents itself: `swarmwatch help` lists every command and
topic, `swarmwatch <command> -h` gives its flags, environment variables,
examples and exit codes, and `swarmwatch help all` prints everything in
one page. Flags take one or two dashes (`-json` and `--json` are the
same) and go before positional arguments.

## Commands

| Command | Does |
|---|---|
| `serve` | receiver, store, assembler, cost ledger, alerting, scrapers, API and UI |
| `status [--json]` | asks a running server for health, readiness, auth mode, the caller's role and the run count (read-only; `-url`, `SWARMWATCH_API_TOKEN`) |
| `verify [--json]` | end-to-end check of a running server: health, fail-closed OTLP, one synthetic span sent and read back as a run |
| `backup -out DIR` | writes a consistent snapshot of the database plus the salt (safe while `serve` runs; `serve -backup-dir` does it on a schedule) |
| `restore -from DIR` | verifies and installs a backup (`serve` stopped; the current database is moved aside; `-verify` only checks) |
| `scrub` | re-applies the privacy allowlist to stored rows, then optionally `VACUUM` (`serve` stopped) |
| `env <runtime>` | prints the environment variables (`claude-code`, `copilot-cli`, `gemini-cli`) or the `[otel]` config (`codex`; `-codex-config f -write` merges it) that point a runtime at swarmwatch; content capture stays off. `env agy` says to use `wrap` |
| `wrap -- <cli> [args]` | runs an agent CLI with its telemetry on and a run id linking it to its launcher; reports the exit status; reads agy's stream-json output |
| `statusline` | Claude Code status-line forwarder: plan windows (5-hour and 7-day limits) to swarmwatch |
| `record -o f.jsonl` | captures raw OTLP into a fixture file (developer tool; sanitise with `go run ./tools/sanitize`) |
| `demo [--open]` | serves built-in synthetic data, re-anchored to now, from its own data directory (`~/.swarmwatch-demo`) on 127.0.0.1:7327; no receivers |
| `replay -db x.db f.jsonl...` | replays fixtures through the full pipeline (`-shift-to-now` re-anchors timestamps; `-fixture` uses an empty salt for reproducible goldens) |
| `scrape -profile P URL` | scrapes one Prometheus endpoint once and prints the samples (profiles: `generic`, `llamacpp` incl. `/slots`, `vllm`, `ollama`) |
| `ligus` | reads Ligus's content-free facts export (`ligus facts export --jsonl`) into the store |
| `alerts defaults\|rules` | prints the built-in alert rules as a config file, or as a Prometheus rule file |
| `calibrate` | imports offline calibration data |
| `version [--json]` | prints the version |
| `help [command \| topic]` | help for a command, or a guide: `quickstart`, `deploy`, `agents`, `connect`, `auth`, `backup`, `troubleshooting`, `environment`, `all` |

Exit codes for every command: `0` success, `1` error or a failed check,
`2` usage error. `wrap` exits with the wrapped command's status.

`status` and `verify` with `--json` print one object with a stable schema:

```json
{"ok": true, "checks": [{"name": "api.healthz", "ok": true, "detail": "...", "fix": ""}]}
```

## Environment variables

`swarmwatch help environment` lists every variable and the commands that
read it. A flag given on the command line wins over its variable. The
common ones:

| Variable | Flag | Read by |
|---|---|---|
| `SWARMWATCH_DATA_DIR` | `-data-dir` (default `~/.swarmwatch`) | serve, backup, restore, scrub, replay, ligus, calibrate |
| `SWARMWATCH_URL` | `-url` (default `http://127.0.0.1:7317`) | status, verify, statusline |
| `SWARMWATCH_API_TOKEN` | `-api-token`; the bearer token clients send | serve (mode `none` only), status, verify, statusline |
| `SWARMWATCH_INGEST_TOKEN`, `SWARMWATCH_INGEST_TOKEN_FILE`, `SWARMWATCH_INGEST_TOKENS_DIR` | `-token`, `-token-file`, `-tokens-dir` | serve (verify and wrap read the first two) |
| `SWARMWATCH_AUTH_MODE`, `SWARMWATCH_AUTH_TOKENS_DIR` | `-auth-mode`, `-auth-tokens-dir` | serve |
| `SWARMWATCH_OTLP_TLS_CERT`, `SWARMWATCH_OTLP_TLS_KEY` | `-otlp-tls-cert`, `-otlp-tls-key` | serve |
| `SWARMWATCH_BACKUP_DIR` | `-backup-dir` | serve |
| `SWARMWATCH_SALT_FILE` | `-salt-file` | serve, backup, restore, scrub, replay, ligus |
| `SWARMWATCH_HOST_NAME` | | serve, env, wrap: this machine's display name |

## OTLP receiver behaviour

- OTLP/gRPC on `-otlp-grpc` (default `127.0.0.1:4317`) and OTLP/HTTP on
  `-otlp-http` (default `127.0.0.1:4318`). An empty address disables one.
- Plaintext only on loopback. A non-loopback address needs
  `-otlp-tls-cert`/`-otlp-tls-key`, or `-otlp-insecure` behind a
  TLS-terminating proxy or inside a cluster network, and an ingest token
  (`-token`, `-token-file` or `-tokens-dir`), or `-otlp-no-auth` behind an
  authenticating proxy.
- Overload (`-otlp-max-inflight`), storage failures and a nearly full data
  volume (`-min-free-disk`, `-min-free-disk-percent`) get a retryable
  `503` + `Retry-After` / gRPC `UNAVAILABLE` + `RetryInfo`. Rejected records
  are reported as OTLP partial success.
- Requests over the shape limits (20k records, 256 attributes per map, 32
  levels of nested values, 8 KiB of resource attributes, 64 KiB per record)
  are rejected with `400` / `INVALID_ARGUMENT`. A body over
  `-otlp-max-body` gets `413`.
- Content (prompts, responses, tool I/O) is dropped on ingest, whatever
  the sender sends.

## HTTP endpoints

| Path | Access |
|---|---|
| `/` | the web UI |
| `/api/v1/...` | the JSON API (reads need `viewer`; writes need `editor` or `admin` as listed in [deploy/README.md](deploy/README.md#api-auth-modes)) |
| `/api/v1/healthz`, `/api/v1/readyz` | always open, for probes; the version in `healthz` is shown only to signed-in callers outside mode `none` |
| `/api/v1/auth/whoami` | the caller's auth mode and role |
| `/auth/login`, `/auth/logout` | browser sessions in `token` and `oidc` mode (`/auth/callback` for OIDC) |
| `/metrics` | Prometheus metrics; `viewer`, or the `-metrics-token-file` token |

## Repository layout

```
cmd/swarmwatch      the single binary (subcommands, help topics in help/)
internal/ingest     OTLP gRPC/HTTP receiver, fixture record/replay
internal/normalize  per-runtime mapping onto the GenAI conventions
internal/redact     content and identity policy, always on
internal/rungraph   run-graph assembler (runs, typed edges with evidence)
internal/store      storage interface; sqlite/ backend and migrations
internal/pipeline   ingest -> normalise -> redact -> store -> assemble
internal/cost       price table, energy model, ledger rows
internal/scrape     Prometheus scraping and inference-server profiles
internal/ligus      Ligus facts-export reader (never reads ligus.db)
internal/api        JSON API and embedded UI server
internal/backup     backup and restore
internal/retention  metric rollups and retention
internal/diskguard  free-space guard for ingest
ui/                 React + TypeScript (Vite) web UI
deploy/             Helm chart, scenarios, Grafana dashboards
hack/deploy/        scripted Kubernetes and local deploys
testdata/           sanitised golden fixtures from real runtimes
docs/               user docs, design, ADRs, spike findings, plan
```
