# swarmwatch

**Observability for agent swarms, not single LLM calls.** swarmwatch
ingests the OpenTelemetry that agent CLIs, frameworks and inference
servers already emit, and builds:

- **run trees** across agents, processes and hosts: who spawned whom,
  where work was handed off, where it stalled;
- **one cost ledger** across API tokens, subscription plan windows and
  local GPU energy;
- **turns joined to hardware**: the endpoint, GPU, KV cache and power a
  turn ran on.

It is one Go binary with the web UI and SQLite built in. Run it on a
laptop, as a hub for a home lab, in Docker, or on Kubernetes with the Helm
chart.

## Quickstart

Build it (there is no release yet; see [Status](#status)):

```sh
git clone https://github.com/langstroth-ai/swarmwatch && cd swarmwatch
make all && install -m 0755 bin/swarmwatch ~/.local/bin/swarmwatch
```

Run it and point an agent at it:

```sh
swarmwatch serve --open                  # UI http://127.0.0.1:7317, OTLP 127.0.0.1:4317 (gRPC) and :4318 (HTTP)
swarmwatch verify                        # in another shell: end-to-end check
eval "$(swarmwatch env claude-code)"     # then use the agent as usual
claude -p "use two subagents to ..."
```

No agent at hand? `swarmwatch demo --open` serves synthetic data from its
own data directory on http://127.0.0.1:7327.

## Connect your agents

swarmwatch picks up the telemetry your agents already emit; nothing is
installed into them. **No content is ever captured:** content logging is
never turned on, and prompts, replies and tool I/O are dropped on ingest
even if a sender sends them.

| Runtime | Command |
|---|---|
| Claude Code | `eval "$(swarmwatch env claude-code)"` |
| GitHub Copilot CLI | `eval "$(swarmwatch env copilot-cli)"` |
| Gemini CLI | `eval "$(swarmwatch env gemini-cli)"` |
| Codex | `swarmwatch env -codex-config ~/.codex/config.toml -write codex` |
| Antigravity CLI (no OpenTelemetry) | `swarmwatch wrap -- agy -p "..."` |

`swarmwatch wrap -- <cli>` runs any of them with telemetry on and links
the run to whatever launched it. Set `SWARMWATCH_HOST_NAME` once per
machine for a friendly host name; a hub can fold a machine's names into
one with `-hosts-config`. Every runtime, remote and Kubernetes senders,
inference servers and troubleshooting:
[docs/connecting-agents.md](docs/connecting-agents.md), or
`swarmwatch help agents` and `swarmwatch help connect`.

## Documentation

| Guide | Covers |
|---|---|
| [Install](docs/install.md) | from source, Homebrew, binary download, container image, Helm chart |
| [Deploy](docs/deploy/README.md) | choosing a shape; auth modes, TLS and proxies |
| [Laptop](docs/deploy/laptop.md), [home-lab hub](docs/deploy/home-lab-hub.md), [Docker Compose](docs/deploy/docker.md), [Kubernetes](docs/deploy/kubernetes.md) | one guide per shape |
| [Connecting agents](docs/connecting-agents.md) | every runtime, remote senders, host names |
| [Operations](docs/operations.md) | upgrades, backup and restore, retention, rotating tokens, certificates, monitoring, troubleshooting, uninstalling |
| [Reference](docs/reference.md) | commands, environment variables, endpoints, repository layout |
| [Helm chart](deploy/helm/swarmwatch/README.md) | every chart value |
| [AGENTS.md](AGENTS.md) | deploying with a coding agent |
| [Design](docs/DESIGN.md), [ADRs](docs/adr/) | how it works and why |

The binary carries the same material: `swarmwatch help` lists every
command and guide, and `swarmwatch help deploy` prints an install, verify
and teardown sequence for each shape.

## Status

Pre-1.0 and not released yet. The first release will be v0.1.0, with
binaries, a container image, a Helm chart and a Homebrew formula; until
then, build from source. Expect breaking changes to flags, the API and the
SQLite schema between minor versions. The store refuses a schema newer
than the binary and snapshots the database before migrating, but the only
way back to an older version is a restore.

Works today:

- **Ingest:** OTLP/gRPC and OTLP/HTTP with mandatory redaction, tested
  against recorded Claude Code, Copilot CLI and Codex fixtures plus
  synthetic Gemini CLI and GenAI-convention fixtures. Antigravity CLI is
  read from its stream-json output by `swarmwatch wrap`.
- **Run trees:** turns, outcomes, subagent and hand-off edges with their
  evidence level (exact from traces, inferred from events), and stalls.
- **Cost:** API tokens (price table), subscription plan windows (the
  Claude Code status-line forwarder) and local GPU energy (tariffs with
  time-of-use, seasons and solar share).
- **Inference health:** scrape profiles for llama.cpp (incl. `/slots`),
  vLLM and Ollama, joined to the turns that ran on them.
- **Operations:** web UI, `/metrics`, Grafana dashboards, built-in alerts
  (webhook, ntfy), API auth (`none`, `token`, `oidc`, `proxy`), backups and
  restore, scripted deploys for people and coding agents.

Experimental or partial:

- the Ligus integration (`swarmwatch ligus`) and the colony views
  (inspection, smoker, calibration and claims) are new and may change;
- the energy ledger needs per-host configuration, and energy attribution
  to turns is an estimate split by token weight, not a measurement;
- Kubernetes agent objects (Agent Substrate, agent-sandbox and others) are
  not watched yet.

Not built yet: a hub/agent mode for several hosts, a cluster-scale
deployment (ClickHouse, `k8sattributes`, OpenCost) and an operator. The chart
reserves their values and refuses to render them. See
[docs/PLAN.md](docs/PLAN.md) and [docs/spike/findings.md](docs/spike/findings.md).

## Questions and contributing

Ask questions and share ideas in GitHub Discussions; report bugs in
GitHub Issues. To build, test and send changes, see
[CONTRIBUTING.md](CONTRIBUTING.md). For security issues, see
[SECURITY.md](SECURITY.md).

## License

[Apache-2.0](LICENSE). See [NOTICE](NOTICE).
