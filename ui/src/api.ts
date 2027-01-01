import { onUnauthorized } from "./auth";

// Types mirror internal/model and internal/store JSON. Keep in sync with
// the Go structs; the API is versioned under /api/v1.

export interface Usage {
  input_tokens?: number;
  output_tokens?: number;
  cache_read_tokens?: number;
  cache_write_tokens?: number;
  reasoning_tokens?: number;
  cost_usd?: number;
  reported?: boolean;
}

export type RunStatus = "open" | "done" | "error" | "abandoned" | "stalled";

export interface Run {
  id: string;
  root_id: string;
  parent_id?: string;
  runtime: string;
  session_id?: string;
  agent_id?: string;
  agent_name?: string;
  host?: string; // the machine: host.name, else the host id
  status: RunStatus;
  start: string;
  end: string;
  turns: number;
  tool_calls: number;
  models?: string[];
  usage: Usage;
}

export interface RunSummary extends Run {
  descendants: number;
  tree_usage: Usage;
  // Roots only: every run's status in the tree (cells in start order, root
  // first, capped) and the agent names below the root, most frequent first.
  health?: { counts: Partial<Record<RunStatus, number>>; cells: RunStatus[] };
  subagents?: { name: string; count: number }[];
  hosts?: string[]; // roots only: machines the tree ran on, the root's first
  test?: boolean; // a synthetic install-check run (helm test, swarmwatch verify)
}

export type SpanKind = "invoke_agent" | "invoke_workflow" | "chat" | "execute_tool" | "other";

/** Span mirrors model.Span: names, timings, counts and redacted attributes; never content. */
export interface Span {
  trace_id: string;
  span_id: string;
  parent_span_id?: string;
  name: string;
  kind: SpanKind;
  runtime: string;
  agent_name?: string;
  model?: string;
  tool_name?: string;
  start: string;
  end: string;
  status_error?: boolean;
  outcome?: Outcome;
  usage: Usage;
  attributes?: Record<string, string>;
}

export type Evidence = "trace" | "explicit" | "inferred";

export interface Edge {
  from: string;
  to: string;
  kind: "spawn" | "handoff" | "stage" | "gate" | "retry";
  evidence: Evidence;
  confidence: number;
  reason?: string;
  // Hand-off wait (cross-run edges): output ready → downstream claimed.
  ready_at?: string;
  claimed_at?: string;
  wait_ms?: number;
}

export interface Tree {
  root_id: string;
  runs: Run[];
  edges: Edge[];
}

// Run graph (PLAN.md WS2): mirrors internal/model/rungraph.go and
// internal/rungraph/analyze.go.

export type Outcome = "" | "success" | "error" | "empty" | "refused" | "abandoned" | "timeout";
export type TriggerKind = "" | "user" | "agent" | "spawn" | "workflow" | "notification";

export interface Turn {
  id: string;
  run_id: string;
  runtime: string;
  session_id?: string;
  agent_name?: string;
  seq: number;
  trigger_id?: string;
  trigger_kind?: TriggerKind;
  output_id?: string;
  open?: boolean;
  outcome?: Outcome; // for open turns: the stall evaluator's verdict
  error_type?: string;
  retry_of?: string;
  host_id?: string;
  host?: string; // the machine: host.name, else host_id
  endpoint?: string;
  triggered_at?: string;
  start?: string;
  end?: string;
  last_progress?: string;
  queue_ms?: number; // absent = unknown
  start_ms?: number;
  ttft_ms?: number;
  blocked_on_user_ms?: number;
  duration_ms?: number;
  queue_evidence?: Evidence;
  tool_calls: number;
  model_calls: number;
  usage: Usage;
}

export type StallReason = "awaiting_gate" | "host_offline" | "queued_on_endpoint" | "unknown";

export interface Stall {
  subject_kind: "run" | "turn";
  subject_id: string;
  run_id: string;
  root_id?: string;
  state: "stalled" | "abandoned" | "timeout";
  reason: StallReason;
  since: string;
  detail?: string;
  host_id?: string;
  endpoint?: string;
  gate_id?: string;
  evaluated_at: string;
}

export interface RunMetrics {
  run_id: string;
  depth: number;
  fan_out: number;
  subtree: number;
  critical: boolean;
  self_ms: number;
  total_ms: number;
  on_path_ms?: number;
  self_usage: Usage;
  total_usage: Usage;
}

export interface PathSegment {
  run_id: string;
  start: string;
  end: string;
}

export interface TreeMetrics {
  root_id: string;
  runs: number;
  depth: number;
  max_fan_out: number;
  wall_ms: number;
  critical_path: PathSegment[];
  per_run: RunMetrics[];
}

export interface RunGraph extends Tree {
  turns: Turn[];
  stalls: Stall[];
  metrics: TreeMetrics;
}

async function getJSON<T>(path: string): Promise<T> {
  const res = await fetch(path, { headers: { Accept: "application/json" } });
  if (onUnauthorized(res.status)) throw new Error("Signed out: redirecting to sign in");
  if (!res.ok) throw new Error(`${path}: HTTP ${res.status}`);
  return (await res.json()) as T;
}

// First run and demo (internal/api/setup.go).
export interface Setup {
  demo: boolean; // the database holds swarmwatch demo data
  otlp_grpc?: string; // host:port of the OTLP/gRPC receiver, absent when off
  otlp_http?: string; // host:port of the OTLP/HTTP receiver, absent when off
  otlp_grpc_url?: string; // URL senders use for OTLP/gRPC (scheme included; advertised or from the listen address)
  otlp_http_url?: string; // base URL senders use for OTLP/HTTP
  // what the URLs mean: loopback (this machine), advertised (set by the operator),
  // network (one bound address), unspecified (every interface: the server's own host)
  reach?: "loopback" | "advertised" | "network" | "unspecified";
  ingest_token: boolean; // OTLP ingest needs a bearer token
}

export const setupApi = {
  get: () => getJSON<Setup>("/api/v1/setup"),
  /** newestRoot is the newest root run, or null while there is none. */
  newestRoot: () => getJSON<{ runs: RunSummary[] }>("/api/v1/runs?roots=1&limit=1").then((r) => r.runs[0] ?? null),
  /** clearDemo stops a demo server, which then deletes its demo data. */
  clearDemo: async () => {
    const res = await fetch("/api/v1/demo/clear", { method: "POST", headers: { Accept: "application/json" } });
    if (onUnauthorized(res.status)) throw new Error("Signed out: redirecting to sign in");
    if (!res.ok) throw new Error(`clear demo: HTTP ${res.status}`);
  },
};

export const api = {
  /** roots lists run trees; host keeps trees with a run on that machine, tests=false hides install-check runs. */
  roots: (f: { host?: string; tests?: boolean } = {}) => {
    const q = new URLSearchParams({ roots: "1", limit: "200" });
    if (f.host) q.set("host", f.host);
    if (f.tests === false) q.set("tests", "0");
    return getJSON<{ runs: RunSummary[] }>(`/api/v1/runs?${q}`).then((r) => r.runs);
  },
  tree: (id: string) => getJSON<Tree>(`/api/v1/runs/${encodeURIComponent(id)}/tree`),
  graph: (id: string) => getJSON<RunGraph>(`/api/v1/runs/${encodeURIComponent(id)}/graph`),
  spans: (id: string) =>
    getJSON<{ spans: Span[] }>(`/api/v1/runs/${encodeURIComponent(id)}/spans`).then((r) => r.spans),
  /** runInference lists gateway calls that share a trace with the run, each tied to the model call it served. */
  runInference: (id: string) =>
    getJSON<{ calls: InferenceCall[] }>(`/api/v1/runs/${encodeURIComponent(id)}/inference`).then((r) => r.calls),
  runTurns: (id: string) =>
    getJSON<{ turns: Turn[] }>(`/api/v1/runs/${encodeURIComponent(id)}/turns`).then((r) => r.turns),
  turns: (q: Record<string, string> = {}) =>
    getJSON<{ turns: Turn[] }>(`/api/v1/turns?${new URLSearchParams(q)}`).then((r) => r.turns),
  stalls: (q: Record<string, string> = {}) =>
    getJSON<{ stalls: Stall[] }>(`/api/v1/stalls?${new URLSearchParams(q)}`).then((r) => r.stalls),
};

export function totalTokens(u: Usage): number {
  return (u.input_tokens ?? 0) + (u.output_tokens ?? 0) + (u.cache_read_tokens ?? 0) + (u.cache_write_tokens ?? 0);
}

// ---- Cost engine (WS3): /api/v1/cost, billing accounts, plan windows ----

export type BillingModel = "metered" | "subscription" | "compute";
export type BillingAccountKind = "unknown" | "metered-api" | "subscription-plan" | "seat" | "local-compute";

export interface CostRecord {
  id: string;
  subject_kind: string;
  subject_id: string;
  billing_model: BillingModel;
  quantity: number;
  unit: string;
  rate: number;
  amount_usd: number;
  confidence: number;
  source: string;
  start: string;
  end: string;
  corrects?: string;
  billing_account_id?: string;
  ledger_key?: string;
  runtime?: string;
  session_id?: string;
  run_id?: string;
  turn_id?: string;
  model?: string;
  agent_name?: string;
  host?: string;
  bucket?: "" | "idle";
  api_equiv_usd?: number;
  runtime_estimate_usd?: number;
  has_estimate?: boolean;
  plan_units?: number;
  plan_unit?: string;
  kwh?: number;
  tokens?: Usage;
}

export type CostDimension =
  | "turn" | "run" | "root" | "agent" | "model" | "runtime" | "session"
  | "billing_model" | "billing_account" | "cost_center" | "host" | "day";

export interface CostTotals {
  spend_usd: number;
  metered_usd: number;
  compute_usd: number;
  subscription_effective_usd: number;
  /** List value of subscription usage. Never add it to spend. */
  api_equivalent_usd: number;
  runtime_estimate_usd: number;
  priced_usd: number;
  estimate_delta_usd: number;
  kwh: number;
  calls: number;
  unpriced_calls: number;
  tokens: Usage;
  plan_units?: Record<string, number>;
}

export interface CostGroup extends CostTotals {
  key: Partial<Record<CostDimension, string>>;
}

export interface CostReport {
  from: string;
  to: string;
  group_by: CostDimension[] | null;
  groups: CostGroup[];
  totals: CostTotals;
  idle: { host: string; kwh: number; usd: number }[];
  subscriptions: {
    account_id: string;
    account: string;
    plan: string;
    amortised_usd: number;
    allocated_usd: number;
    unallocated_usd: number;
    api_equivalent_usd: number;
    value_ratio?: number;
    allocation_unit: string;
  }[];
}

export interface BillingAccount {
  id: string;
  display: string;
  provider: string;
  kind: BillingAccountKind;
  label?: string;
  plan?: string;
  price_source?: string;
  merged_into?: string;
  cost_center?: string;
  identifiers?: { type: string; key_version: number }[];
  first_seen: string;
  last_seen: string;
}

export interface PlanWindowStatus {
  account_id?: string;
  account?: string;
  plan?: string;
  window: string;
  unit: string;
  used: number;
  limit: number;
  used_ratio: number;
  resets_at?: string;
  observed: string;
  source: string;
  forecast: {
    burn_per_hour: number;
    exhaust_at?: string;
    resets_at?: string;
    exhausts_before_reset: boolean;
    samples: number;
  };
}

export const costApi = {
  report: (groupBy: CostDimension[], from?: string, to?: string) => {
    const q = new URLSearchParams({ group_by: groupBy.join(",") });
    if (from) q.set("from", from);
    if (to) q.set("to", to);
    return getJSON<CostReport>(`/api/v1/cost?${q}`);
  },
  accounts: () => getJSON<{ accounts: BillingAccount[] }>("/api/v1/billing-accounts").then((r) => r.accounts),
  planWindows: () => getJSON<{ windows: PlanWindowStatus[] }>("/api/v1/plan-windows").then((r) => r.windows),
  runLedger: (runId: string) =>
    getJSON<{ records: CostRecord[] }>(`/api/v1/cost/records?run_id=${encodeURIComponent(runId)}`).then((r) => r.records),
};

// Alerts (WS6): GET /api/v1/alerts?resolved=1 and /api/v1/alerts/history.
export type AlertState = "pending" | "firing" | "resolved";

export interface Alert {
  id: string;
  rule: string;
  severity: "warning" | "critical";
  labels?: Record<string, string>;
  state: AlertState;
  value: number;
  threshold: number;
  summary: string;
  since: string;
  fired_at?: string;
  resolved?: string;
  last_eval?: string;
}

export interface AlertTransition {
  alert_id: string;
  rule: string;
  severity: "warning" | "critical";
  labels?: Record<string, string>;
  state: AlertState;
  value: number;
  summary: string;
  at: string;
}

export const alertsApi = {
  alerts: (resolved = false) =>
    getJSON<{ alerts: Alert[] }>(`/api/v1/alerts${resolved ? "?resolved=1" : ""}`).then((r) => r.alerts),
  history: (limit = 100) =>
    getJSON<{ history: AlertTransition[] }>(`/api/v1/alerts/history?limit=${limit}`).then((r) => r.history),
};

// Calibration & claims (WS7): GET /api/v1/calibration and /api/v1/claims.
// Live and offline series are separate keys and are never combined.
export interface ReliabilityBin {
  lo: number;
  hi: number;
  n: number;
  mean_confidence: number;
  observed_rate: number;
  ci_lo: number;
  ci_hi: number;
}

export interface CalibrationScore {
  n: number;
  brier: number;
  brier_ci_lo: number;
  brier_ci_hi: number;
  reliability: number;
  resolution: number;
  uncertainty: number;
  base_rate: number;
  mean_confidence: number;
  curve: ReliabilityBin[];
}

export interface CalibrationCell {
  agent: string;
  model: string;
  task_type: string;
  n: number;
  insufficient: boolean;
  score?: CalibrationScore;
  fallback?: { level: "agent_model" | "agent"; n: number; score: CalibrationScore };
}

export interface CalibrationSeries {
  cells: CalibrationCell[];
  effort: { n: number; mean_log_ratio: number; mean_abs_log_ratio: number; typical_factor: number };
  judge_agreement: { n: number; agreement: number; kappa: number };
  reports: number;
  resolved: number;
}

export interface CalibrationResponse {
  window: "7d" | "30d" | "all";
  min_n: number;
  series: { live?: CalibrationSeries; offline?: CalibrationSeries };
}

export type ClaimState = "verified" | "contradicted" | "unverifiable";

export interface Claim {
  id: string;
  subject_kind: string;
  subject_id: string;
  agent: string;
  model?: string;
  task_type?: string;
  kind: string;
  targets?: string[];
  origin: string;
  time: string;
  state: ClaimState;
  results?: { target: string; state: ClaimState; reason: string }[];
  checked_at?: string;
}

export interface ClaimAccuracy {
  agent: string;
  verified: number;
  contradicted: number;
  unverifiable: number;
  accuracy: number; // -1 when nothing was checkable
}

export const calibrationApi = {
  calibration: (window: "7d" | "30d" | "all" = "30d") =>
    getJSON<CalibrationResponse>(`/api/v1/calibration?window=${window}`),
  claims: (agent?: string) =>
    getJSON<{ claims: Claim[]; accuracy: ClaimAccuracy[] }>(
      `/api/v1/claims${agent ? `?agent=${encodeURIComponent(agent)}` : ""}`,
    ),
};

// ---- UI read models (WS4): internal/api/ui_*.go ----

// Inspection home page (bee-inspired-design §16): GET /api/v1/inspection.
export type TileStatus = "ok" | "warn" | "bad" | "unknown";

export interface OutcomeRow {
  agent: string;
  cells: string[]; // oldest first: an Outcome, "open" or "unknown"
  failed: number;
  total: number;
}

export interface InspectionTile {
  key: "queenright" | "brood" | "stores" | "space" | "swarm" | "pests" | "temperament" | "entrance";
  title: string;
  check: string;
  question: string;
  status: TileStatus;
  reason: string;
  link: string; // "#/…" route of the deep view
  facts: { label: string; value: string }[] | null;
  series?: number[]; // entrance: turns per hour, oldest first
  grid?: OutcomeRow[]; // brood pattern
  badge?: string; // replaces the status label ("Idle": quiet open work, not a failure)
  enable?: Enable; // how to light up a tile without data
}

/** Enable is a "how to turn this on" hint: one line and a command to copy. */
export interface Enable {
  text: string;
  command: string;
}

export interface Inspection {
  at: string;
  window: string;
  status: TileStatus;
  tiles: InspectionTile[];
}

// Agent leaderboard: GET /api/v1/agents?window=7d.
export interface Quantiles {
  n: number;
  p50: number;
  p95: number;
}

export interface ProposalStatsRow {
  agent_id: string; // "*" = all agents
  agent_name: string;
  proposals: number;
  approved: number;
  rejected: number;
  open: number;
  revises: number;
  revise_loops: number;
  applied: number;
  superseded: number;
  dismissed: number;
  decided: number;
  mean_time_to_decision_s: number;
  approval_rate: number;
}

export interface AgentRow {
  agent: string;
  runtimes: string[];
  turns: number;
  open: number;
  outcomes: Record<string, number>;
  success_rate: number; // -1 = no finished turns
  failure_rate: number;
  queue_ms: Quantiles;
  start_ms: Quantiles;
  ttft_ms: Quantiles;
  duration_ms: Quantiles;
  tools_per_turn: number;
  cost_usd: number;
  cost_per_success_usd: number;
  claim_accuracy?: ClaimAccuracy;
  proposals?: ProposalStatsRow;
}

export interface Leaderboard {
  from: string;
  to: string;
  agents: AgentRow[];
  cost_source: "ledger" | "runtime_estimate";
  proposals: ProposalStatsRow[];
}

// Inference health: GET /api/v1/inference?window=1h. -1 = not reported.
export interface EndpointSample {
  at: string;
  running: number;
  waiting: number;
  slots_busy: number;
  slots_total: number;
  pressure: number;
}

export interface TurnPoint {
  turn_id: string;
  run_id: string;
  agent: string;
  start: string;
  duration_ms?: number;
  queue_ms?: number;
  outcome?: string;
}

export interface LlamaHealth {
  total_slots: number;
  busy_slots: number;
  requests_processing: number;
  requests_deferred: number;
  busy_slots_per_decode: number;
  prompt_tokens_per_sec: number;
  gen_tokens_per_sec: number;
  prefix_cache_hit_ratio: number;
  spec_decode_acceptance: number;
  context_pressure: number;
}

export interface VLLMHealth {
  requests_running: number;
  requests_waiting: number;
  kv_cache_usage: number;
  preemptions: number;
  prompt_tokens_per_sec: number;
  gen_tokens_per_sec: number;
  prefix_cache_hit_ratio: number;
  spec_decode_acceptance: number;
  mean_ttft_ms: number;
  mean_itl_ms: number;
  mean_queue_ms: number;
  mean_prefill_ms: number;
  mean_decode_ms: number;
}

export interface EndpointView {
  endpoint: string;
  profile: string; // llamacpp | vllm | ollama | prometheus | unscraped | gateway (a worker only a gateway reported)
  up: number; // 1 ok, 0 failed, -1 not scraped in window
  at?: string;
  llamacpp?: LlamaHealth;
  vllm?: VLLMHealth;
  series: EndpointSample[];
  latest: EndpointSample;
  turns: TurnPoint[];
  turn_queue_ms: Quantiles;
  turn_duration_ms: Quantiles;
  calls?: CallStats; // requests a gateway or proxy reported for this endpoint
}

/** InferenceCall is one request a gateway or proxy served: names, counts and timings only. */
export interface InferenceCall {
  trace_id: string;
  span_id: string;
  parent_span_id?: string;
  start: string;
  duration_ms: number;
  gateway: string; // the reporting service (service.name)
  gateway_host?: string; // the machine it runs on
  worker?: string; // server.address: the worker that answered
  endpoint?: string; // the scrape target the worker maps to
  host?: string; // that endpoint's machine
  operation?: string;
  model?: string;
  route?: string;
  outcome?: string;
  failed?: boolean;
  retries?: number;
  matched_blocks?: number;
  ttft_ms?: number;
  input_tokens?: number;
  output_tokens?: number;
  for_span_id?: string; // the run's model-call span it served (run lookups only)
}

export interface CallStats {
  calls: number;
  failed: number;
  input_tokens: number;
  output_tokens: number;
  ttft_ms: Quantiles;
  duration_ms: Quantiles;
  routes: { name: string; count: number }[];
  outcomes: { name: string; count: number }[];
  gateways: string[];
  workers: string[];
  recent: InferenceCall[]; // newest first
}

export interface HostRun {
  id: string;
  root_id: string;
  agent: string;
  runtime: string;
  status: RunStatus;
  start: string;
}

export interface HostView {
  host: string; // the machine's name (the row key)
  host_id: string; // liveness id heartbeats use
  kind?: string;
  online: boolean;
  known: boolean;
  last_seen?: string;
  offline_at?: string;
  last_run?: string;
  agents: string[];
  turns_24h: number;
  open_turns: number;
  stalled: number;
  runs: HostRun[];
  run_count: number;
  endpoints: string[];
  gateways?: string[]; // inference gateways on this machine that reported calls (24 h)
  source?: HostSource; // how the name was decided (display only); absent when only heartbeats or config name it
  aliases?: string[]; // other names of this machine: configured aliases and spellings records used
}

/** How a host's name was decided: the records named it, the sender's ingest token declares it, or a configured alias renamed it. */
export type HostSource = "sender" | "token" | "alias";

export const uiApi = {
  inspection: (window = "24h") => getJSON<Inspection>(`/api/v1/inspection?window=${encodeURIComponent(window)}`),
  agents: (window = "7d") => getJSON<Leaderboard>(`/api/v1/agents?window=${encodeURIComponent(window)}`),
  inference: (window = "1h") =>
    getJSON<{ at: string; from: string; endpoints: EndpointView[] }>(`/api/v1/inference?window=${encodeURIComponent(window)}`),
  hosts: () => getJSON<{ at: string; hosts: HostView[] }>("/api/v1/hosts"),
  alertsAll: () => getJSON<{ alerts: Alert[] | null }>("/api/v1/alerts?resolved=1").then((r) => r.alerts ?? []),
  costRecords: (q: Record<string, string>) =>
    getJSON<{ records: CostRecord[] }>(`/api/v1/cost/records?${new URLSearchParams(q)}`).then((r) => r.records),
  calibration: (window: "7d" | "30d" | "all", minN?: number) =>
    getJSON<CalibrationResponse>(`/api/v1/calibration?window=${window}${minN ? `&min_n=${minN}` : ""}`),
};
// Colony views (bee-inspired-design; internal/colony, internal/api/colony.go).
// Types only: the endpoints are GET /api/v1/colony/<view>.

/** GET /api/v1/colony/tremble?window= : hand-off wait per station (§3). */
export interface ColonyHandoffWait {
  from: string;
  to: string;
  kind: "handoff" | "stage" | "gate";
  station: string; // kind:name, e.g. "gate:review"
  ready_at: string;
  claimed_at?: string;
  wait_ms: number;
  queued?: boolean;
}

export interface ColonyStation {
  station: string;
  kind: "agent" | "stage" | "gate";
  name: string;
  handoffs: number;
  queued: number;
  median_wait_ms: number;
  p90_wait_ms: number;
  max_wait_ms: number;
  threshold_ms: number;
  tremble: number; // 0-1 share of hand-offs waiting over the threshold
  peak_queue: number;
  feeders?: { station: string; produced: number }[];
  produced: number;
}

export interface ColonyTremble {
  since: string;
  now: string;
  stations: ColonyStation[];
  handoffs: ColonyHandoffWait[];
  stale_abandoned_proposals: number;
}

/** GET /api/v1/colony/dance?window= : dance scores from measured outcomes (§2). */
export interface ColonyDanceCell {
  agent: string;
  task_class: string; // "any" when no source classifies the work
  score: number; // 0-1; 0.5 = no evidence
  weight: number;
  outcomes: number;
  successes: number;
  by_kind: Record<string, number>;
  acceptance_rate: number; // -1 when no proposal was decided
  cost_usd: number;
  cost_per_success_usd: number; // -1 when no success
  last_outcome: string;
  self_reports?: number;
  peril?: ColonyPeril[]; // set while a route the agent uses is in peril (§4)
  raw_score?: number; // the measured score while held at the peril floor
}

export interface ColonyDance {
  since: string;
  now: string;
  half_life: string;
  cells: ColonyDanceCell[];
  self_reports_used: boolean;
}

/** GET /api/v1/colony/handoffs?window= : hand-off matrix (§2). */
export interface ColonyHandoffCell {
  from: string;
  to: string;
  count: number;
  upstream_known: number;
  upstream_success_rate: number; // -1 when unknown
  downstream_known: number;
  downstream_success_rate: number;
  added_cost_usd: number;
  mean_added_cost_usd: number;
  median_wait_ms: number;
}

export interface ColonyHandoffs {
  since: string;
  now: string;
  cells: ColonyHandoffCell[];
}

/** GET /api/v1/colony/roles?window=&bucket= : role mix per agent (§6). */
export type ColonyRole = "proposer" | "reviewer" | "tool_runner" | "stage" | "conversation" | string;

export interface ColonyRoleBucket {
  start: string;
  end: string;
  agents: {
    agent: string;
    activities: number;
    colony_share: number;
    roles: { role: ColonyRole; activities: number; seconds: number; share: number }[];
  }[];
}

export interface ColonyRoles {
  since: string;
  now: string;
  buckets: ColonyRoleBucket[];
  total: ColonyRoleBucket;
  proposals_created: number;
  review_activities: number;
  agents_seen: number;
  top_agent?: string;
  top_agent_share: number;
  total_activities: number;
}

/** GET /api/v1/colony/stigmergy?window= : inferred stigmergic edges (§8). Render dashed. */
export interface ColonyStigmergyEdge {
  from: string;
  to: string;
  kind: "stigmergy";
  evidence: "inferred";
  confidence: number;
  reason?: string;
  ready_at?: string;
  claimed_at?: string;
  wait_ms?: number;
  from_agent: string;
  to_agent: string;
  files: number;
}

export interface ColonyStigmergy {
  since: string;
  now: string;
  within: string;
  touches: number;
  edges: ColonyStigmergyEdge[];
}

/** GET /api/v1/colony/queenright?window= : coordinator heartbeat and reach (§9). */
export interface ColonyCoordinator {
  scope: "workspace" | "workflow_run" | string;
  scope_id: string;
  status: "queenright" | "lapsed" | "active" | "quiet";
  evidence: "heartbeat" | "activity";
  holder?: string;
  last_seen?: string;
  age_ms: number;
  lease_ms?: number;
  holders?: string[];
  split_brain?: boolean;
  reach: number; // -1 when no member reports receipts
  members: number;
  reach_trend?: number[];
}

export interface ColonyQueenright {
  now: string;
  coordinators: ColonyCoordinator[];
}

/** GET/POST /api/v1/colony/smoker, DELETE /api/v1/colony/smoker/{id} : maintenance windows (§10). */
export interface ColonySmokerWindow {
  id: string;
  hosts?: string[];
  endpoints?: string[];
  rules?: string[]; // empty = every rule
  reason?: string;
  start: string;
  expires: string;
  ended?: string;
}

export interface ColonySmokerRequest {
  hosts?: string[];
  endpoints?: string[];
  rules?: string[];
  reason?: string;
  duration: string; // e.g. "90m"; required, capped by the config
}

export interface ColonySmoker {
  now: string;
  active: ColonySmokerWindow[];
  recent: ColonySmokerWindow[];
  audit: {
    window_id: string;
    action: "created" | "ended" | "expired" | "suppressed";
    alert_id?: string;
    rule?: string;
    detail?: string;
    at: string;
  }[];
  max_duration: string;
}

/** GET /api/v1/colony/guard?window=&bucket= : boundary decisions (§11). */
export interface ColonyGuardRow {
  gate: "device_join" | "sync_event" | "tool_call" | "mcp_tool" | "egress" | string;
  source: string;
  accepts: number;
  rejects: number;
  nestmate_rejects: number;
  nestmate_total: number;
  stranger_rejects: number;
  reasons?: Record<string, number>;
  false_reject_rate: number; // -1 when no nestmate decision
}

export interface ColonyGuard {
  since: string;
  now: string;
  rows: ColonyGuardRow[];
  buckets: { start: string; nestmate_total: number; nestmate_rejects: number; stranger_rejects: number; false_reject_rate: number }[];
  false_reject_rate: number;
  nestmate_total: number;
}

/** GET /api/v1/colony/drift?window= : drift findings (§11). */
export interface ColonyDriftItem {
  kind: "new_workspace" | "new_repo" | "unbound_host";
  agent?: string;
  host?: string;
  workspace?: string;
  repo?: string; // opaque repo key
  first_seen: string;
  count: number;
}

export interface ColonyDrift {
  since: string;
  now: string;
  items: ColonyDriftItem[];
}

/** GET /api/v1/colony/bands?window= : homeostasis bands (§13). */
export interface ColonyBandSeries {
  band: string;
  series: string; // label set or account; "" for colony-wide signals
  min?: number;
  max?: number;
  known_samples: number;
  time_in_band: number; // 0-1; -1 when nothing known
  current: number;
  status: "in" | "above" | "below" | "unknown";
  excursion_ms: number;
  excursions: number;
}

export interface ColonyBands {
  since: string;
  now: string;
  step: string;
  series: ColonyBandSeries[];
}

/** GET /api/v1/colony/efficiency?window= : useful work per binding constraint (§15, E5). */
export interface ColonyEfficiencyRow {
  billing_model: "metered" | "subscription" | "compute";
  binding_constraint: "usd" | "window_pct" | "kwh";
  arm?: string;
  accepted_proposals: number;
  successful_stages: number;
  merged_lines: number;
  trees: number;
  turns: number;
  cost_usd: number;
  api_equiv_usd?: number;
  kwh?: number;
  window_pct?: Record<string, number>;
  usd_per_accepted: number; // -1 when nothing accepted
  kwh_per_accepted?: number;
  window_pct_per_accepted?: Record<string, number>;
  turns_per_accepted: number;
}

export interface ColonyEfficiency {
  since: string;
  now: string;
  rows: ColonyEfficiencyRow[];
  idle: { kwh: number; cost_usd: number; share: number };
  work: { accepted_proposals: number; successful_stages: number; merged_lines: number };
}

/** GET /api/v1/colony/stores : winter stores forecast (§15). */
export interface ColonyStock {
  kind: "plan_window" | "monthly_budget";
  name: string; // "<account>/<window>" or "budget"
  used: number; // ratio for windows, USD for the budget
  limit: number;
  burn_per_hour: number;
  runs_out_at?: string;
  resets_at?: string;
  runs_out_before_reset: boolean;
  hours_left: number; // -1 = not at this burn
}

export interface ColonyStores {
  now: string;
  stores: ColonyStock[];
  engine_plan_windows?: { plan: string; window: string; used_ratio: number; resets_at?: string; exhausts_before_reset: boolean }[];
}

/** GET /api/v1/colony/nuc?window= : occupancy and the suggested tier (§18). */
export interface ColonyOccupancy {
  since: string;
  now: string;
  hosts: number;
  humans: number;
  turns_per_hour: number;
  sessions: number;
  suggest: "nuc" | "hub" | "helm";
  reasons?: string[];
}

/** GET /api/v1/colony/decisions?window= : proposal-set decision telemetry (§1, E1). */
export interface ColonyDecision {
  set_id: string;
  opened: string;
  quorum_k?: string;
  alternatives: {
    proposal_id: string;
    run_id?: string;
    created: string;
    order: number;
    quorum_at?: string;
    stopped_at?: string;
    stopped_by?: string;
  }[];
  decided?: string;
  winner?: string;
  front_runner?: string;
  time_to_quorum_ms: number; // -1 until it happens
  time_to_decision_ms: number;
  first_won: boolean;
  agreement?: boolean;
  reverted: boolean;
  edges: { from: string; to: string; kind: "alternative" | "stop"; evidence: string; confidence: number; reason?: string }[];
}

export interface ColonyDecisions {
  since: string;
  now: string;
  summary: {
    sets: number;
    decided: number;
    contested: number;
    mean_alternatives: number;
    herding_rate: number; // -1 when no contested set
    agreement_rate: number;
    revert_rate: number;
    median_time_to_quorum_ms: number;
    median_time_to_decision_ms: number;
  };
  decisions: ColonyDecision[];
}

/** GET /api/v1/colony/perils : routes in peril and the route_peril log (§4). */
export interface ColonyPeril {
  route_kind: "endpoint" | "provider" | "plan";
  route: string;
  rule: string;
  alert_id: string;
  since: string;
  summary?: string;
}

export interface ColonyPerils {
  now: string;
  active: ColonyPeril[];
  history: { route_kind: string; route: string; rule: string; state: "firing" | "resolved"; at: string }[];
}

/** GET /api/v1/colony/incidents : correlated alerts grouped (§10 fan-out cap). */
export interface ColonyIncident {
  id: string; // root alert id
  keys: string[]; // "host:<id>" | "endpoint:<name>"
  root: { id: string; rule: string; severity: string; labels?: Record<string, string>; state: string; summary: string; since: string };
  members: { id: string; rule: string; severity: string; labels?: Record<string, string>; state: string; summary: string; since: string }[];
}

export interface ColonyIncidents {
  now: string;
  incidents: ColonyIncident[];
}

/** GET /api/v1/colony/hygiene?window= : hygiene panel per workspace (§12). */
export interface ColonyHygiene {
  since: string;
  now: string;
  stale_after: string;
  rows: {
    workspace: string; // "-" when unknown
    // redaction, injection_detected, egress_blocked, secret_in_diff, envelope_tightened,
    // stale_worktrees, stale_proposals, abandoned_turns, ...
    counts: Record<string, number>;
  }[];
}

/** GET /api/v1/colony/marginal?window= : marginal value per long run (§15). */
export interface ColonyRunValue {
  run_id: string;
  agent: string;
  task_class: string;
  start: string;
  end: string;
  open: boolean;
  cost_usd: number;
  output: number;
  rate: number;
  tail_rate: number; // -1 when nothing was spent in the tail
  colony_rate: number;
  flagged: boolean;
  last_gain?: string;
  since_gain_ms: number;
  spent_since_gain_usd: number;
  curve: { t: string; cost_usd: number; output: number }[];
}

export interface ColonyMarginal {
  since: string;
  now: string;
  tail: string;
  colony_rates: Record<string, number>;
  runs: ColonyRunValue[];
}

/** GET /api/v1/colony/slack?window= : headroom gauges (§17). */
export interface ColonySlack {
  since: string;
  now: string;
  gauges: {
    kind: "endpoint" | "host" | "plan";
    name: string;
    headroom: number; // 0-1
    low: number;
    high: number;
    status: "tight" | "right" | "loose";
    idle_cost_usd?: number;
    samples?: number;
  }[];
}

/** GET /api/v1/colony/exploration?window= : exploration report and routing measurement (§5, E2). */
export interface ColonyExploration {
  since: string;
  now: string;
  decisions: number;
  classes: {
    task_class: string;
    decisions: number;
    explored: number;
    explore_share: number;
    incumbent: string;
    incumbent_success_rate: number; // -1 when none known
    challengers: { agent: string; turns: number; known: number; success_rate: number; beats_incumbent: boolean }[];
    challengers_beat: number;
  }[];
  shadow: { decisions: number; agreement: number; reroute_known: number; reroute_success: number };
  local_share: number; // -1 when no live decisions
}

/** GET /api/v1/colony/parcels?window= : hand-off efficiency with vs without a context parcel (§7). */
export interface ColonyParcels {
  since: string;
  now: string;
  groups: {
    parcel: boolean;
    handoffs: number;
    with_tokens: number;
    mean_tokens: number; // -1 when no receiving turn reported tokens
    mean_tool_calls: number;
    mean_duration_ms: number;
  }[];
}

/** GET /api/v1/colony/damage?window= : delayed damage of band excursions (§13). */
export interface ColonyDamageSide {
  turns: number;
  failure_rate: number; // -1 when none
  proposals: number;
  revise_rate: number;
}

export interface ColonyDamage {
  since: string;
  now: string;
  rows: {
    band: string;
    series: string;
    in_band: ColonyDamageSide;
    out_of_band: ColonyDamageSide;
    failure_ratio: number; // out / in; -1 when not comparable
    revise_ratio: number;
  }[];
}

/** GET /api/v1/colony/inspection : the eight inspection tiles (§16). */
export type ColonyTileStatus = "green" | "amber" | "red";

export interface ColonyTile {
  name: "queenright" | "brood" | "stores" | "space" | "swarm_cells" | "pests" | "temperament" | "entrance";
  status: ColonyTileStatus;
  reason: string;
  link: string; // the deep view's API path
  data?: unknown; // per tile: coordinators, brood cells, stores, stations+slack, occupancy, findings, counts, entrance
}

export interface ColonyInspectionRecord {
  id: string;
  at: string;
  note?: string;
  tiles: { name: string; status: ColonyTileStatus; reason: string }[];
}

export interface ColonyInspection {
  now: string;
  tiles: ColonyTile[];
  last_inspection?: ColonyInspectionRecord;
  changes?: { name: string; from: ColonyTileStatus; to: ColonyTileStatus }[];
}

/** GET /api/v1/colony/inspections ; POST {note} records one. */
export interface ColonyInspectionLog {
  inspections: ColonyInspectionRecord[];
}
