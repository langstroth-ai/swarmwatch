# ADR 0002: Golden fixtures are sanitised OTLP/JSON Lines captured from real runtimes

- Status: accepted (phase 0)

## Context

Every `gen_ai.*` convention is still Development and vendors change CLI
telemetry between minor versions (DESIGN.md §17). The normaliser and the
assembler must be tested against what runtimes actually emit, and those
captures contain personal data (emails, account and org ids, prompts).

## Decision

- **Format.** One fixture = one JSON Lines file. Each line is one OTLP export
  request in the standard OTLP/JSON encoding, tagged with its signal:
  `{"signal":"traces|metrics|logs","payload":{…}}`. `swarmwatch record`
  writes it; `ingest.Replay` / `swarmwatch replay` read it. Payloads can be
  POSTed to any OTLP/HTTP endpoint unchanged.
- **Naming.** `testdata/otlp/<runtime>-<version>-<scenario>.jsonl`. A new
  runtime version gets a new file; old ones stay so regressions show up.
- **Sanitisation** (`tools/sanitize`, rules in `internal/sanitize`):
  identity attributes removed (`user.email`, `user.account_*`,
  `organization.id`, `host.name`, …); content attributes set to
  `<REDACTED>`; every UUID / vendor id / long hex id rewritten to a
  deterministic fake **consistently across the file**, so span↔event↔metric
  joins survive. Trace and span ids are random and kept.
- **Non-OTLP fixtures** (Prometheus text, llama.cpp `/slots` and `/props`,
  Ligus envelopes) live in `testdata/<source>/` with hosts, IPs and local
  paths replaced by generic values.
- **Guard.** `make fixtures-check` (CI) fails on emails, home-directory
  paths and IPv4 addresses in `testdata/`.

## Consequences

- Fixtures double as documentation of the field inventory
  (docs/spike/telemetry-inventory.md).
- Sanitisation is best-effort: a human reads every new fixture before it is
  committed (CONTRIBUTING.md).
