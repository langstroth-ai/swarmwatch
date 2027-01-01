# ADR 0001: Own OTLP receiver on collector pdata; no embedded Collector in the single binary

- Status: accepted (phase 0 spike, 2026-11-13)
- Deciders: maintainers, phase-0 spike
- Supersedes: DESIGN.md §6 "an OpenTelemetry Collector distribution … embedded in the swarmwatch binary" (for the local/hub binary only)

## Context

DESIGN.md §6 planned to embed an `ocb`-built Collector distribution in the
binary. Phase-1 acceptance 8 requires a single binary **under 80 MB** that
**starts in under 1 s** and ingests 1k spans/s. The spike measured both
options on an Apple M4 (darwin/arm64, Go 1.26, `-trimpath -ldflags "-s -w"`).

| Build | Components | Stripped size | Ready (warm) | RSS idle |
|---|---|---|---|---|
| Collector, minimal | otlpreceiver, batch, debug exporter, otelconftelemetry (v0.165 / pdata v1.71) | 35.1 MB | ~35 ms | ~27 MB |
| Collector + `prometheusreceiver` | above + contrib prometheusreceiver | **101.5 MB** | n/a | n/a |
| **swarmwatch (this ADR)** | own OTLP gRPC+HTTP receiver on pdata, expfmt scraper, SQLite store, API, embedded UI | **18.6 MB** | ~40 ms (240 ms cold) | ~16 MB |

The Prometheus receiver alone pushes the binary past the 80 MB budget, and
phase 1 needs scraping (llama.cpp, vLLM, power). `k8sattributes` (client-go)
would add more in phase 3. The collector also brings its own config
language, telemetry and lifecycle, which we would have to wrap for a
"zero-config `swarmwatch serve`".

## Decision

1. The local/hub binary implements its own OTLP receiver on
   `go.opentelemetry.io/collector/pdata` (`ptraceotlp` / `pmetricotlp` /
   `plogotlp`): gRPC on :4317, HTTP on :4318, protobuf and JSON, gzip, bearer
   token. Everything downstream consumes pdata through the `ingest.Sink`
   interface, which has the same shape as the collector's consumer
   interfaces (`ConsumeTraces/Metrics/Logs(ctx, pdata)`).
2. Prometheus scraping uses `prometheus/common/expfmt` directly with
   per-server profiles, not `prometheusreceiver`.
3. swarmwatch processors (`normalize`, `redact`, assembler) stay pure
   functions over pdata/model types with no collector dependency, so that in
   phase 3 they can be **wrapped as collector components** for an optional
   `swarmwatch-collector` gateway distro (k8s tier, where binary size does
   not matter and `k8sattributes`/`loadbalancingexporter` are wanted).
4. Users who already run a collector keep it: they add an `otlp` exporter
   pointing at swarmwatch. We document that path instead of embedding.

## Consequences

- + 18.6 MB binary, ~40 ms startup; well inside the budget with room for the
  UI, ClickHouse driver and k8s watchers later.
- + Fewer moving parts and one config surface for the laptop persona.
- − We own OTLP receiver correctness (partial-success responses, retries,
  `Retry-After`, size limits). Mitigation: it is small, uses the official
  pdata (de)serialisers, and has gRPC + HTTP JSON/protobuf tests; add
  partial-success and back-pressure handling in WS1.
- − Collector processors (tail sampling, transform) are not available in the
  single binary. Users who need them run a collector in front.
- Revisit if: the collector ships a slim "receiver-only" module set, or the
  k8s gateway distro proves the wrapped processors work well enough to make
  one code path for both tiers.
