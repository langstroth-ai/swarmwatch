// Steps of a turn, derived from the run's spans (GET /runs/{id}/spans).
// Spans carry names, timings, counts and redacted attributes only: message
// content, tool input and tool output are dropped on ingest, so a step shows
// what ran and for how long, never what was said.
import type { InferenceCall, Span, Turn, Usage } from "./api";

export type StepKind = "llm" | "tool" | "mcp" | "wait";

export interface Step {
  span: Span;
  kind: StepKind;
  label: string; // model, tool name, or "blocked on user"
  detail?: string; // a content-free qualifier: MCP server, the user's decision
  offsetMs: number; // from the turn's start
  durationMs: number;
  depth: number; // nesting under another step (a wait inside a tool call)
  failed: boolean;
}

export interface TurnSteps {
  steps: Step[];
  other: number; // spans kept but not shown as steps (runtime internals)
  start: number; // epoch ms the offsets count from
}

const ATTR_TURN_ID = "swarmwatch.turn.id";

const key = (s: Pick<Span, "trace_id" | "span_id">) => `${s.trace_id}/${s.span_id}`;

/** turnIdOf mirrors the server's turn derivation for a run's spans. */
function turnIdOf(s: Span, byKey: Map<string, Span>, runId: string): string {
  for (let cur: Span | undefined = s, depth = 0; cur && depth < 256; depth++) {
    if (cur.kind === "invoke_agent") return cur.attributes?.[ATTR_TURN_ID] || cur.span_id;
    cur = cur.parent_span_id ? byKey.get(`${cur.trace_id}/${cur.parent_span_id}`) : undefined;
  }
  return s.attributes?.[ATTR_TURN_ID] || `run:${runId}`;
}

function isWait(s: Span): boolean {
  return s.name.endsWith("blocked_on_user") || s.attributes?.["span.type"] === "tool.blocked_on_user";
}

function toolName(s: Span): string {
  const a = s.attributes ?? {};
  return s.tool_name || a["gen_ai.tool.name"] || a["tool_name"] || "tool";
}

/** classify maps a span to a step, or null for spans that are not steps. */
export function classify(s: Span): Pick<Step, "kind" | "label" | "detail"> | null {
  if (isWait(s)) {
    const d = s.attributes?.decision;
    return { kind: "wait", label: "blocked on user", detail: d === "accept" || d === "reject" ? `${d}ed` : undefined };
  }
  if (s.kind === "chat") return { kind: "llm", label: s.model || "model call" };
  if (s.kind === "execute_tool") {
    const name = toolName(s);
    const a = s.attributes ?? {};
    const server = a["mcp.server.name"] || a["mcp_server_name"];
    if (name.startsWith("mcp__")) {
      const [, srv, ...rest] = name.split("__");
      return { kind: "mcp", label: rest.join("__") || name, detail: srv || server };
    }
    if (server || a["gen_ai.tool.type"] === "mcp") return { kind: "mcp", label: name, detail: server };
    return { kind: "tool", label: name };
  }
  return null;
}

const t = (iso?: string) => (iso ? Date.parse(iso) : NaN);

/**
 * stepsForTurn picks the spans of one turn from all spans of its run and
 * orders them by start. When nothing maps to the turn and the run has a
 * single turn, every span of the run is that turn's.
 */
export function stepsForTurn(spans: Span[], turn: Turn, runTurns = 1): TurnSteps {
  const byKey = new Map(spans.map((s) => [key(s), s]));
  let mine = spans.filter((s) => turnIdOf(s, byKey, turn.run_id) === turn.id);
  if (mine.length === 0 && runTurns === 1) mine = spans;
  const stepSpans = new Set<string>();
  const steps: Step[] = [];
  let other = 0;
  const startTimes = mine.map((s) => t(s.start)).filter(Number.isFinite);
  let start = t(turn.start);
  if (!Number.isFinite(start)) start = startTimes.length ? Math.min(...startTimes) : 0;
  const classified: { s: Span; c: NonNullable<ReturnType<typeof classify>> }[] = [];
  for (const s of mine) {
    if (s.kind === "invoke_agent") continue; // the turn itself
    const c = classify(s);
    if (c) {
      classified.push({ s, c });
      stepSpans.add(key(s));
    } else other++;
  }
  const parentOf = (s: Span) => (s.parent_span_id ? byKey.get(`${s.trace_id}/${s.parent_span_id}`) : undefined);
  for (const { s, c } of classified) {
    let depth = 0;
    for (let p = parentOf(s), hops = 0; p && hops < 256; p = parentOf(p), hops++) {
      if (stepSpans.has(key(p))) depth++;
    }
    const s0 = t(s.start);
    const s1 = t(s.end);
    steps.push({
      span: s,
      ...c,
      offsetMs: Number.isFinite(s0) ? Math.max(0, s0 - start) : 0,
      durationMs: Number.isFinite(s0) && Number.isFinite(s1) ? Math.max(0, s1 - s0) : 0,
      depth,
      failed: !!s.status_error || s.outcome === "error",
    });
  }
  // Start order; a step nested in another that starts at the same instant
  // comes after it.
  steps.sort((a, b) => a.offsetMs - b.offsetMs || a.depth - b.depth || a.span.span_id.localeCompare(b.span.span_id));
  return { steps, other, start };
}

/** tokenParts lists the token types a usage reports, in a fixed order. */
export function tokenParts(u: Usage): { label: string; n: number }[] {
  return [
    { label: "input", n: u.input_tokens ?? 0 },
    { label: "output", n: u.output_tokens ?? 0 },
    { label: "cache read", n: u.cache_read_tokens ?? 0 },
    { label: "cache write", n: u.cache_write_tokens ?? 0 },
    { label: "reasoning", n: u.reasoning_tokens ?? 0 },
  ].filter((p) => p.n > 0);
}

/**
 * servedBy says which worker answered a model call a gateway proxied, and
 * where: "served by gpu-desktop-worker on gpu-desktop via rdnagw". The
 * worker's machine is known when it maps to a scraped endpoint; otherwise
 * the gateway's machine is named.
 */
export function servedBy(c: InferenceCall): string {
  const worker = c.worker || c.endpoint || "an unnamed worker";
  const on = c.host ? ` on ${c.host}` : "";
  const via = c.gateway ? ` via ${c.gateway}${!c.host && c.gateway_host ? ` on ${c.gateway_host}` : ""}` : "";
  return `served by ${worker}${on}${via}`;
}

/** callFacts are a proxied call's content-free readings: route, TTFT, retries, outcome. */
export function callFacts(c: InferenceCall, fmtMs: (v?: number) => string): string[] {
  const out: string[] = [];
  if (c.route) out.push(`route ${c.route}`);
  if (c.ttft_ms != null) out.push(`TTFT ${fmtMs(c.ttft_ms)}`);
  if (c.retries) out.push(`${c.retries} ${c.retries === 1 ? "retry" : "retries"}`);
  if (c.outcome && c.outcome !== "ok" && c.outcome !== "success") out.push(c.outcome);
  return out;
}

/** callsBySpan groups a run's gateway calls by the model-call span they served. */
export function callsBySpan(calls: InferenceCall[]): Map<string, InferenceCall[]> {
  const m = new Map<string, InferenceCall[]>();
  for (const c of calls) {
    if (!c.for_span_id) continue;
    const k = `${c.trace_id}/${c.for_span_id}`;
    m.set(k, [...(m.get(k) ?? []), c]);
  }
  return m;
}
