# Changelog

All notable changes to swarmwatch. Versions follow
[semver](https://semver.org); releases are on
[GitHub](https://github.com/langstroth-ai/swarmwatch/releases). A release's
notes are its section here: mark the section released (drop
"(unreleased)", or replace it with the date) in the commit you cut
(docs/RELEASING.md).

## v0.1.0 (unreleased)

The first release: observability for agent swarms, not single LLM calls.
One binary (UI embedded) for a laptop or a home-lab hub, a multi-arch image
and a Helm chart for Kubernetes.

### Security

- **Stored attributes are an allowlist.** Span and event attributes and
  metric labels are kept only when the store has a use for them and the
  value has the expected shape; every other key is dropped, so commands,
  tool output, parameters, diffs, titles, paths, URLs and other free text a
  runtime sends under a new or unlisted key are no longer stored. Scraped
  gateway labels that name a person or team (`end_user`, `user`,
  `team_alias`, `api_key_alias`) are hashed, as is any email-shaped value.
  A log body becomes an event name only when it is a namespaced event
  identifier. `serve -keep-metric-labels` keeps extra metric labels (labels
  your power metrics, alert rules and homeostasis bands match on are kept
  automatically).
- **Existing databases are cleaned.** On its first start `serve` re-applies
  the allowlist to rows already stored (attributes, names, metric and rollup
  labels, alerts) and rebuilds the file with VACUUM when the disk has room.
  The new `swarmwatch scrub [-vacuum]` does the same with serve stopped.
  Backups and pre-migration copies taken before the upgrade still hold the
  old values: take a new backup and delete the older ones.

### Added

- **OTLP ingest** over gRPC and HTTP from the telemetry agent CLIs,
  frameworks and inference servers already emit, tested against real Claude
  Code, Copilot CLI and llama.cpp fixtures. `swarmwatch env` points Claude
  Code, Copilot CLI, Gemini CLI and Codex at it with content capture off;
  `swarmwatch wrap` links a CLI's runs to the process that launched it and
  reports how the process exited, so a CLI that dies without reporting an
  error (Codex losing its websocket) shows as failed instead of stalled.
- **Antigravity CLI (agy)**, which has no OpenTelemetry: `swarmwatch wrap --
  agy -p "..."` reads its stream-json output and reports each turn, model
  call (input, output, thinking and cache-read tokens) and tool step (name,
  timing, outcome) as runtime `agy`, while printing the text agy would have
  printed. No prompt, response or tool text is sent.
- **Run trees** across agents, processes and hosts: who spawned whom, where
  work was handed off and where it stalled, assembled from a persisted queue
  that is recovered after a crash.
- **One cost ledger** across API tokens, subscription plan windows
  (`swarmwatch statusline` for Claude Code) and local GPU energy, with
  billing accounts, plans and cost centres.
- **Turns joined to hardware**: Prometheus scraping of inference servers
  (generic, llama.cpp incl. `/slots`, vLLM, Ollama) ties a turn to the
  endpoint, GPU, KV cache and power it ran on.
- **Ligus integration** through Ligus's content-free facts export only, with
  every device, host, agent and member id pseudonymised.
- **Web UI and JSON API** for runs, trees, costs and the colony view, and
  `/metrics` with the server's own health and built-in alert rules
  (`swarmwatch alerts`). Run list rows show what each root spawned and a
  health strip with one cell per run in the tree; a turn opens into a
  content-free list of its steps (model calls, tool and MCP calls, waits on
  the user) with timings, token counts and ledger rows; the run tree can
  show failures only.
- **A calm UI shell**: seven sections grouped by the question they answer
  (Home, Runs, Agents, Cost, Infrastructure, Behaviour, Alerts); one time
  range and one Live/Pause control shared by every page, which refresh on
  the same clock and pause when the tab is hidden; the time range and
  group-by kept in the address (`#/cost?t=7d&by=agent`) so a link opens the
  same view; an Auto/Light/Dark theme remembered per browser; status in
  blue (OK), amber (watch) and vermilion (act), each with a symbol, safe for
  red-green colour blindness; alert labels that link to their run, agent,
  endpoint or host.
- **Which machine ran what**: runs and turns carry the machine they came
  from (the OTel `host.name`, else the host id) in the API and UI: a Host
  column and a host filter on Runs (`#/runs?host=...`), the host in the
  turn details and run header, and a Hosts page built from heartbeats and
  from the hosts runs and turns name, with each host's recent runs and the
  inference endpoints on it. Scrape targets take optional `host` and
  `aliases`. Existing sessions are reassembled once after the upgrade so
  older runs gain their host.
- **Friendly host names, with their source**: `swarmwatch env` and `wrap`
  add `swarmwatch.host.name` and `host.name` to `OTEL_RESOURCE_ATTRIBUTES`
  (merged with what is there, never duplicated; an explicit `host.name`
  wins) from `-host-name` / `SWARMWATCH_HOST_NAME`, else the OS hostname
  lower-cased without `.local`; Codex gets the export line as a comment.
  `serve -hosts-config` (chart: `hosts.sources`, `hosts.aliases`) names the
  machine behind each per-sender ingest token, for records that name none,
  and folds a machine's other names into one display name. The receiver
  labels each name with where it came from (sender, token or alias; a
  sender cannot set the label), the Hosts page shows that and the other
  names it folded, and a host filter matches every name of the machine.
  Host names are display only. `host.id` from SDK host detectors is now
  hashed on ingest like other identities.
- **Connecting your agents guide**: `docs/connecting-agents.md`,
  `swarmwatch help agents` and the new `swarmwatch help connect`: what each
  runtime sends and how its token is passed, one-shot and persistent setup
  without secrets in rc files, remote and Kubernetes senders, inference
  servers and gateways, verifying, and troubleshooting.
- **Inference calls from gateways and proxies**: model-call spans that
  arrive without an agent session (a gateway exporting one span per
  proxied request) show on the inference endpoints view per worker: calls,
  failures, tokens, TTFT, duration, routes, outcomes and the latest calls.
  Workers join a scrape target by name, URL host or the target's
  `aliases`; others are listed under their own name. When the gateway
  forwards the caller's traceparent, the turn's model call shows "served
  by <worker> on <host>" (`GET /api/v1/runs/{id}/inference`), and the Hosts
  page lists the gateways on each machine.
- **Runs at phone width**: each row shows its status, agent, runtime,
  model, host and how long ago it started, with no sideways scroll. The
  synthetic runs that install checks leave (`helm test`, `swarmwatch
  verify`) are hidden by default behind "Show test runs" (`tests=0` on
  `/api/v1/runs`; they stay queryable).
- **Overview tiles** are headed by what they measure (Work finishing,
  Failures, Spend and plan limits, Queues and waits, Run tree shape, Alerts
  and anomalies, Review pushback, Hosts and traffic), with the question
  each answers as a subtitle.
- **Authentication** for the API, UI and `/metrics`: `token`, `oidc` and
  `proxy` modes with viewer, editor and admin roles, server-side sessions,
  CSRF protection, a login rate limit and an audit log (ADR 0007).
- **Privacy by default**: prompts, responses and tool I/O are dropped on
  ingest even when a source sends them; emails and account ids are hashed
  with a per-install salt; paths and credential-shaped values are dropped.
- **Hardened ingest**: token-gated and TLS-or-loopback by default, bounded
  request sizes and memory, retryable refusals under overload or a nearly
  full disk, OTLP partial success.
- **Resilience** for the single-writer SQLite tier: backups with the salt,
  verified restore, scheduled backups, migrations with a pre-migration
  snapshot and downgrade guard, graceful shutdown (ADR 0006).
- **Deployment**: a distroless, non-root image; a Helm chart (Pod Security
  "restricted", NetworkPolicy, restricted egress, digest pinning, chart and
  image versioned together); agent-operable deploy scripts and skills
  (AGENTS.md).
- **First run and demo**: `swarmwatch demo` serves embedded, synthetic
  demo data (a swarm with a failing agent and a stalled review gate, plan
  windows, two hosts with GPUs and power, inference endpoints, alerts and
  calibration), re-anchored to now, from its own data directory, with a
  "Demo data" ribbon and Clear demo in the UI. On an empty database the
  home page is a welcome panel that shows where the receivers listen, the
  connect commands, and waits for the first run. `serve` prints "Next:"
  steps and takes `--open`. Views without data say how to enable them,
  with a command to copy. `replay -shift-to-now` re-anchors recorded
  fixtures to now, replayed and demo databases are never pruned by age,
  and `replay` prints where the database and salt went. Open turns with
  no recent activity show as idle ("abandoned?") on the home page instead
  of as failures, and amounts use one convention: "–" when there is no
  value, "$0.00" for a real zero.
  The connect commands (welcome, Connect menu, empty Runs page, "Next:")
  name what senders should use: `https` when OTLP serves TLS, and on a
  hub, container or pod the URLs given with `serve -otlp-advertise-grpc`
  / `-otlp-advertise-http` (Helm: `ingest.advertise.*`, by default the
  OTLP Service's cluster DNS name). A server listening on every interface
  without them no longer claims its receivers are "on this machine".
- **Releases**: signed and notarized macOS binaries, static Linux
  binaries, `ghcr.io/langstroth-ai/swarmwatch` for linux/amd64 and
  linux/arm64, and the chart at `oci://ghcr.io/langstroth-ai/charts/swarmwatch`.
- **Proxy auth behind a loopback proxy** (kubectl port-forward, a sidecar,
  tailscale serve): `-auth-proxy-hosts` / `auth.proxy.hosts` pins the Host
  names identity headers are believed on, and is required when
  `-auth-proxy-cidrs` covers loopback, so DNS-rebinding pages and requests
  that skip the proxy are refused. Proxy mode also accepts bearer tokens
  from `-auth-tokens-dir` (chart: `auth.token.existingSecret`) for
  automation.

### Ingest and network hardening

- **No DNS rebinding without credentials.** A non-loopback `-listen` in
  `-auth-mode none` (the chart's single-user install) now answers only on
  loopback names, IP addresses and `-allowed-hosts` (the chart passes its
  API Service's names; extra ones in `auth.allowedHosts`). A loopback
  OTLP/HTTP listener without an ingest token answers only on loopback names
  and `-allowed-hosts`: if tailscale serve or another proxy forwards its
  own name to it, add that name. Other names get 421.
- **Bounded memory per OTLP request.** Resource attributes are copied onto
  every span and log record; the copies of one request now share a 32 MiB
  budget, so a small request with a fat resource and many records is
  refused (400) instead of growing to hundreds of MB.
- **gRPC exports that never send their message no longer hold a slot.**
  A stream whose request message has not arrived within the read timeout
  (30 s) is cancelled and its in-flight slot freed (reject reason
  `timeout`).
- **`swarmwatch wrap` keeps swarmwatch's secrets from the agent.** The
  wrapped command no longer inherits `SWARMWATCH_API_TOKEN`,
  `SWARMWATCH_INGEST_TOKEN`, token files or other server settings; only
  `SWARMWATCH_RUN_ID`, `SWARMWATCH_HOST_NAME` and `SWARMWATCH_URL` pass
  through. A nested wrap authenticates with `OTEL_EXPORTER_OTLP_HEADERS`.

### Smaller hardening

- **Tokens.** Ingest tokens (`-token`, `-token-file`, `-tokens-dir`) and
  the auth-mode-none `-api-token` must be 32+ characters (`openssl rand
  -hex 24`). In `-tokens-dir` an empty or short file is skipped and that
  source refused, instead of freezing the previous token set. Wrong bearer
  tokens on ingest (HTTP and gRPC) and on the API cost the client: after 20
  it gets 429 / RESOURCE_EXHAUSTED until its budget refills (one per 3 s).
- **Host heartbeats are bound to their token.** The receiver stamps the
  per-source token's name on every resource (`swarmwatch.ingest.source`,
  never taken from the sender), and a host first reported under a source
  can only be kept alive or marked offline by that source.
- **Files.** The database, its WAL and shared memory are created 0600 and
  tightened on open; serve makes its data directory 0700 when it owns it.
- **Restore** compares each table's and index's CREATE statement (comments
  and layout aside) and `pragma_table_xinfo`, so a backup whose tables
  gained a CHECK constraint, a COLLATE clause or a generated column is
  refused.
- **No payload echo.** A malformed OTLP body gets a generic 400 message; the
  decoder's own error (which quotes the bytes around the fault) is neither
  returned nor logged. Scrape errors name the target URL without userinfo
  or query.
- **CLI clients** (verify, status, wrap's exporter, statusline) no longer
  follow redirects with a bearer token.
- `-otlp-advertise-grpc/-http` must name a DNS name or IP address with a
  numeric port, and the UI and serve quote the URLs in the commands they
  print.
- `swarmwatch ligus` reads `-salt-file` / `SWARMWATCH_SALT_FILE` like serve
  and refuses a database written under another salt; a new salt file is
  created exclusively, so two processes starting together share one salt.
- `swarmwatch demo` checks its directory read-only (no migration before
  the lock), and serve refuses receivers or scrapers on a database marked
  as demo data.

### Deploy defaults

- **No login is never a default.** `hack/deploy` and `make k8s-*` default
  to `--scenario team-token`; the login-free `single-user` scenario must be
  named. `install.sh --scenario single-user` first proves the cluster
  enforces NetworkPolicy (the same probe as `preflight.sh --probe-netpol`,
  in a temporary namespace) and otherwise stops with exit 4 for a human
  decision, since the NetworkPolicy is the only boundary around a
  login-free API.
- **Chart guards cover ingest auth and the listen address.** `extraArgs`
  can no longer set `-otlp-no-auth`, `-otlp-insecure` or `-listen`, and
  `extraEnv` can no longer set `SWARMWATCH_OTLP_NO_AUTH`,
  `SWARMWATCH_OTLP_INSECURE` or `SWARMWATCH_INGEST_TOKEN*`; the render
  fails with the value to use instead.
