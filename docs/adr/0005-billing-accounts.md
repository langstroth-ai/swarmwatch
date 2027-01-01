# ADR 0005: Billing accounts — a provider-agnostic layer above provider identifiers

- Status: accepted (maintainer decision, 2026-11-13)
- Deciders: maintainers
- Resolves: the `organization.id` keep/hash/drop question (spike findings,
  PLAN.md WS1); amends DESIGN.md §11 "keep opaque ids" for provider
  account identifiers
- Amended 2026-11-13 (maintainer decision O4, security review): the same keyed
  scheme now covers Ligus device, host, agent, member/actor and coordinator
  holder ids, and DESIGN.md §11's rule is "hash everything identifying,
  keep only opaque keyed ids" (see "Amendment: Ligus identities" below)
- Code (minimal piece): `internal/redact/billing.go`,
  `internal/store/sqlite/billing.go`, migration `0301_billing_accounts.sql`

## Context

Runtimes stamp provider account identifiers on their telemetry. Claude Code
sends `organization.id` on every record (docs/spike/telemetry-inventory.md);
other providers have their own: OpenAI organisation and project ids, GitHub
organisation or enterprise for Copilot seats, Google Cloud project or
account for Gemini/Antigravity, Azure subscription/resource/deployment, AWS
account for Bedrock. These ids are the only reliable way to say *which
account paid* for a turn, so they matter for cost attribution.

But they are also sensitive. In a multi-tenant deployment a raw org id
reveals which company a tenant is, lets two tenants be correlated, and leaks
through logs, exports and screenshots. And teams use several providers at
once, so attributing cost to "the Anthropic org" is the wrong level: the
a user wants to see "Personal Pro", "Work Team API" and "Lab GPUs" side by
side.

Maintainer decision: provider identifiers are useful for cost attribution but
must never be visible in a multi-tenant setting. Hash them, and abstract a
layer above them because teams have multiple providers.

## Decision

### 1. The BillingAccount entity

| Field | Meaning |
|---|---|
| `id` | Internal id, `ba_` + a 16-hex prefix of the first identifier's hash. Stable within an install/tenant; meaningless outside it. |
| `tenant` | Owning tenant. Implicit (single tenant) today; an enforced column once multi-tenancy lands. |
| `provider` | `anthropic`, `openai`, `google` (Gemini, Antigravity, Vertex), `github-copilot`, `azure-openai`, `aws-bedrock`, `openrouter`, `local-energy`, … Open vocabulary, additive. |
| `kind` | `metered-api` \| `subscription-plan` \| `seat` \| `local-compute`, plus `unknown` for auto-discovered accounts until an admin sets it. |
| identifier set | One or more provider identifiers, **stored only as keyed hashes** with their type and key version (below). |
| `plan` | Optional plan-catalog id (DESIGN.md §8.2) for subscription windows. |
| `price_source` | Which price table, contract override or tariff prices this account's usage. |
| `label` | Owner-assigned name ("Personal Pro", "Work Team API"). Empty = unlabelled. |
| `merged_into` | Set when an admin merges two discovered accounts; readers follow it. |

Identifier types by provider (the hashed input is `provider ∖0 type ∖0
lower(trim(raw))`):

| Provider | Identifier types |
|---|---|
| anthropic | `anthropic.organization_id` (Claude Code `organization.id`), `anthropic.workspace_id` |
| openai | `openai.organization_id`, `openai.project_id` |
| github-copilot | `github.org`, `github.enterprise` (not in telemetry today; declared in config) |
| google | `google.project_id`, `google.account` |
| azure-openai | `azure.subscription_id`, `azure.resource`, `azure.deployment` |
| aws-bedrock | `aws.account_id` |
| openrouter | `openrouter.key_id` |
| local-energy | `local.host`, `local.power_meter` |

An account can hold several identifiers (an OpenAI org plus a project; an
Azure subscription plus a deployment). Only the identifiers observed in real
telemetry are mapped by the normaliser today (Claude Code
`organization.id`); the rest come from config or later fixtures.

Cloud model services (WS1): the semconv resource attribute
`cloud.account.id` is mapped, for any runtime, when `cloud.provider` and the
record's GenAI provider name the same cloud's model service — `aws` +
`aws.bedrock` → `aws.account_id`, `gcp` + `gcp.vertex_ai`/`gcp.gemini` →
`google.project_id`, `azure` + `azure.ai.openai`/`azure.ai.inference` →
`azure.subscription_id`. Next to any other model provider it is the host's
account and is dropped. Fixture: `genai-synthetic-bedrock-account.jsonl`.
Codex CLI 0.145.0 and Copilot CLI 1.0.111 captures carry no org, project or
account id, so OpenAI and GitHub accounts stay config-declared.

### 2. Keyed hashing, never plain hashing

- **HMAC-SHA256** under a secret **per tenant** (per install in a single-tenant install). The
  same raw id in two tenants yields unrelated hashes, so there is no
  cross-tenant correlation, and the key never leaves the tenant.
- The default key is derived from the per-install salt
  (`HMAC(salt, "swarmwatch/billing-account/v1")`) so a single-user install
  has one secret to back up, and billing hashes are domain-separated from
  the identity hashes made with the same salt. `redact.Policy.BillingKey`
  overrides it (a multi-tenant install sets one per tenant).
- The full 64-hex hash is stored in `billing_account_identifiers`; the
  account id and anything shown carries at most a 16-hex prefix.
- **Rotation.** Each identifier row records `key_version`. Rotating means:
  generate a new key, bump the version, and on the next sighting the new
  hash arrives as a new identifier. Because the raw id is gone, old and new
  hashes can't be linked by recomputation; instead, during a rotation
  window the receiver computes both hashes for every sighting (it still has
  the raw id in memory) and attaches the new identifier to the existing
  account. After the window the old key is destroyed and old rows keep
  their version as history. Not implemented in phase 1; the column exists.

### 3. Normaliser and redaction rules

- Raw provider identifiers are **hashed at ingest, before storage**, in the
  mandatory `redact` stage. They are replaced on the record by
  `swarmwatch.billing_account.id = ba_…`. A source can't assert that
  attribute itself; any incoming value is discarded.
- **Never logged.** Raw ids exist only in the receiver process's memory
  between decode and redaction; no log line, error or metric label carries
  them.
- Emails and user account ids keep today's identity hashing (`h:` prefix,
  salted). Ligus identities are pseudonymised by the exporter (below).
- **Unknown identifiers default to dropped.** Keys that look like an org,
  project, enterprise, subscription, tenant or account id
  (`*.organization.id`, `*_org_id`, `cloud.account.id`,
  `*.subscription_id`, …) and are not mapped for the record's runtime are
  deleted, not stored raw. Mapping a new one is a reviewed code change with
  a fixture (ADR 0002).
- **Auto-discovery.** A hash not seen before creates an **unlabelled billing
  account** (`kind=unknown`) for an admin to name, set kind/plan, or merge.
  Later sightings only advance `last_seen`; labels and settings are never
  overwritten by ingest.
- **API and UI** show labels, or the short `ba_` prefix when unlabelled.
  The full hash is excluded from JSON (`json:"-"`); raw ids never leave the
  receiver process.
- Cost-ledger rows carry `billing_account_id`, so roll-ups can group by
  account (and, above it, by cost centre).

### 4. Above accounts: cost centres

A **CostCenter** (or team) groups billing accounts and agents/hosts for
chargeback and showback. A mapping says "account `Work Team API` and agents
`reviewer`, `planner` → cost centre *Platform*"; when one account serves
several teams, agent/host mappings split it.

| Piece | Status |
|---|---|
| Hashing, auto-discovery, labels, kind/plan per account | Built |
| Single-tenant grouping: cost centres as labels, roll-ups and breakdowns by account and cost centre | Built |
| Per-tenant keys and tenant isolation of accounts and mappings, key rotation tooling | Planned |
| RBAC on who may view or change account labels and cost-centre mappings | Planned |
| Chargeback/showback exports, budgets per cost centre, finance integrations | Planned |

### 5. Single-user / local default

- On first run `swarmwatch serve` creates the per-install salt
  (`<data-dir>/salt`, mode 0600); the billing key derives from it.
- **Export/import.** Moving an install means copying the data dir (DB and
  salt). Merging two installs (laptop → home-lab hub) works best with the
  same key on both: `swarmwatch keys export|import` (passphrase-encrypted)
  copies it; deferred. If the keys differ, hashes can't be re-computed
  (the raw ids are gone), so the importer keeps the foreign identifiers
  under their own `key_version` and an admin merges accounts by label.
- Losing the salt means new sightings land on new accounts; labels must be
  re-applied (or merged).

## Threats

| Threat | Mitigation |
|---|---|
| **Dictionary attack on low-entropy ids.** GitHub org names, Google project ids, AWS 12-digit account ids and Azure GUIDs from leaked docs are guessable; a plain SHA-256 of them is reversed by hashing candidates. | Keyed HMAC: without the tenant key a hash can't be tested against a candidate list. This is why plain SHA is rejected. |
| **Cross-tenant correlation.** Two tenants from the same company share an org id; equal hashes would link them (or link a tenant to a public dataset). | Per-tenant keys: equal raw ids give unrelated hashes across tenants. |
| **Log leakage.** Raw ids in debug logs, panics, error strings or OTLP partial-success messages. | Hash in the redact stage before any storage; never log attributes; the DB-grep test covers raw org and cloud account ids. |
| **Key compromise.** A stolen key re-enables dictionary attacks for that tenant only. | Key file mode 0600, never in the DB or API; per-tenant blast radius; rotation via `key_version`. |
| **Source spoofing.** A client sends its own `swarmwatch.billing_account.id` to bill another account. | The attribute is stripped from incoming records; only redaction sets it. Ingest tokens bound to tenants (planned, with multi-tenancy). |
| **Prefix collisions.** The 16-hex `ba_` prefix (64 bits) could collide. | Negligible at per-tenant scale; identifiers are keyed by the full hash, and a collision would surface as an identifier mapped to an existing account. |
| **Empty key.** An empty salt makes hashes reproducible by anyone. | `serve` and `replay` always load the per-install salt; only `replay -fixture` (building sanitised fixtures and goldens) uses the empty salt. |

## Amendment: Ligus identities (O4)

The security review left one item open (O4): the Ligus exporter stored
device, host, agent and member ids raw, and agent display names, because
they were "opaque ids". Maintainer decision: they identify devices, agents and
the people behind them, so they are hashed like provider identifiers.

- **Scheme.** `PseudoID = UUIDv8(HMAC-SHA256(k, "ligus|id|" + raw))`, with
  `k = IdentKey(salt) = HMAC(salt, "swarmwatch/ligus-ident/v1")`, the key
  the exporter already used for opaque hashes of free text (SEC-06). Same
  per-install secret as billing hashes, separate domain label, so a
  Ligus pseudonym and a billing hash of the same string never match. UUIDs
  are lower-cased first (Ligus parses them case-insensitively).
- **Where.** At the decoder, before folding: the whole exporter (fold
  state, checkpoint, spans, events, run ids, edge hints, `ligus_*` rows)
  only ever sees pseudonyms, so every join keeps working and no code path
  can forget to hash. Covered fields: responder, origin device, claiming
  device, host ids, agent ids (roster, stages, proposal producers, set
  producers, scouts, flow agent keys, route choices, hand-off ends), vote
  and refinement actors, proposal authors, lease holders and successors,
  coordinator members, admitted devices, signer and actor-stamp ids, and
  device-id guard sources.
- **Names.** Agent display names are dropped. Agents carry a derived label
  (`agent-<6 hex>`, or `primary`); the UI shows viewer-local aliases.
- **Shape.** A full 128-bit pseudonym (122 bits of HMAC), not a prefix:
  it is a join key across tables. The label's 24 bits are display only.
- **Threats.** As for billing ids: no dictionary attack without the key
  (device and agent UUIDs leak through screenshots and support bundles),
  no cross-install correlation, and an empty key only in `replay -fixture`
  and unit tests (the unkeyed fallback, like `ident`).
- **Migration.** Rows written before the change are dropped
  (`0904_ligus_pseudonymous_ids.sql`), not rewritten: the store never
  holds the salt, and run, span and event ids derive from the raw ids. The
  exporter re-reads the Ligus log from the start and rebuilds them.
- **Tests.** The Ligus fixtures plant canary ids (`ca1a0000-…`) for every
  device, host, agent and member, and canary agent names; the DB-grep tests
  (unkeyed in `internal/ligus`, keyed through `swarmwatch ligus` in
  `cmd/swarmwatch`) assert none appears anywhere in the store, checkpoint
  included.

## Consequences

- + Cost can be grouped by "who paid" across providers without any raw
  provider id stored or shown.
- + Multi-tenant safe by construction; the single-tenant path is the same
  code with one tenant.
- − Admins must label discovered accounts; until then views show `ba_…`.
- − Hashes can't be recomputed after a key loss or rotation; merging and
  rotation need the procedures above.
- − Copilot telemetry carries no org/enterprise id, so its seat account is
  configured, not discovered.
- The `organization.id` question in the spike findings is closed: hash,
  never keep, never drop silently.
