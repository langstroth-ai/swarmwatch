// The turn drawer: one turn of one run, opened from the run detail's turns
// table. It lists the turn's steps (model calls, tool and MCP calls, waits
// on the user) from GET /runs/{id}/spans with their timings and token
// counts, and the turn's cost ledger rows. Content is never captured, so
// there is nothing to show beyond names, timings and counts.
import { useEffect, useRef, type KeyboardEvent } from "react";
import { api, costApi, type CostRecord, type InferenceCall, type Turn } from "./api";
import { ms, tokens, usd } from "./format";
import { useLoad } from "./hooks";
import { Load, StatusBadge } from "./ui";
import { callFacts, callsBySpan, servedBy, stepsForTurn, tokenParts, type Step, type StepKind } from "./turnsteps";
import "./runs.css";

const kindLabel: Record<StepKind, string> = { llm: "LLM", tool: "tool", mcp: "MCP", wait: "wait" };

const FOCUSABLE = 'a[href], button:not([disabled]), input, select, textarea, [tabindex]:not([tabindex="-1"])';

function StepUsage({ s }: { s: Step }) {
  const parts = tokenParts(s.span.usage ?? {});
  if (parts.length === 0) return null;
  return <span className="muted"> · {parts.map((p) => `${p.label} ${tokens(p.n)}`).join(" · ")}</span>;
}

/** Served names the gateway worker that answered a model call, when a gateway reported it. */
function Served({ s, served }: { s: Step; served: Map<string, InferenceCall[]> }) {
  const calls = served.get(`${s.span.trace_id}/${s.span.span_id}`) ?? [];
  return (
    <>
      {calls.map((c) => {
        const facts = callFacts(c, ms);
        return (
          <span key={c.span_id} className="step-served muted small">
            {servedBy(c)}
            {facts.length > 0 && ` · ${facts.join(" · ")}`}
            {c.failed && <StatusBadge status="error" />}
          </span>
        );
      })}
    </>
  );
}

function Steps({ runId, turn, runTurns }: { runId: string; turn: Turn; runTurns: number }) {
  const l = useLoad(() => api.spans(runId), [runId]);
  // Gateway calls are extra detail: when they fail to load, steps still show.
  const cl = useLoad(() => api.runInference(runId).catch(() => [] as InferenceCall[]), [runId]);
  const served = callsBySpan(cl.data ?? []);
  return (
    <Load l={l} what="steps">
      {(spans) => {
        const { steps, other } = stepsForTurn(spans, turn, runTurns);
        if (steps.length === 0)
          return <p className="muted small">No steps recorded for this turn: the runtime sent no trace spans for it.</p>;
        const total = Math.max(turn.duration_ms ?? 0, ...steps.map((s) => s.offsetMs + s.durationMs), 1);
        return (
          <>
            <ol className="steps">
              {steps.map((s) => (
                <li key={s.span.trace_id + s.span.span_id} className={`step step-${s.kind}`} style={{ paddingLeft: `${s.depth * 16}px` }}>
                  <span className="step-at num">{ms(s.offsetMs)}</span>
                  <span className={`step-kind kind-${s.kind}`}>{kindLabel[s.kind]}</span>
                  <span className="step-what">
                    <strong>{s.label}</strong>
                    {s.detail && <span className="muted"> · {s.detail}</span>}
                    {s.failed && <StatusBadge status="error" />}
                    <StepUsage s={s} />
                    {s.kind === "llm" && <Served s={s} served={served} />}
                  </span>
                  <span className="step-dur num">{ms(s.durationMs)}</span>
                  <span className="step-track" aria-hidden="true">
                    <span
                      className={`step-bar bar-${s.kind}`}
                      style={{ left: `${(s.offsetMs / total) * 100}%`, width: `max(2px, ${(s.durationMs / total) * 100}%)` }}
                    />
                  </span>
                </li>
              ))}
            </ol>
            {other > 0 && (
              <p className="muted small">
                {other} more span{other === 1 ? "" : "s"} of runtime internals (for example tool execution inside a tool call) not
                listed.
              </p>
            )}
          </>
        );
      }}
    </Load>
  );
}

function CostRows({ runId, turnId }: { runId: string; turnId: string }) {
  const l = useLoad(() => costApi.runLedger(runId), [runId]);
  return (
    <Load l={l} what="cost rows">
      {(rows) => {
        const mine: CostRecord[] = rows.filter((c) => c.turn_id === turnId);
        if (mine.length === 0) return <p className="muted small">No ledger rows for this turn.</p>;
        return (
          <ul className="plain small">
            {mine.map((c) => (
              <li key={c.id}>
                {c.billing_model} · {c.model || "–"} · {c.quantity.toFixed(c.quantity < 10 ? 3 : 0)} {c.unit} ·{" "}
                <strong>{usd(c.amount_usd)}</strong>
                {c.api_equiv_usd && c.api_equiv_usd !== c.amount_usd ? ` (API-equivalent ${usd(c.api_equiv_usd)})` : ""}{" "}
                <span className="muted">· {c.source}</span>
              </li>
            ))}
          </ul>
        );
      }}
    </Load>
  );
}

/** TurnDrawer is a modal side panel: Esc or × closes it, focus stays inside. */
export function TurnDrawer({
  turn,
  runId,
  agent,
  runTurns,
  onClose,
}: {
  turn: Turn;
  runId: string;
  agent: string;
  runTurns: number;
  onClose: () => void;
}) {
  const panel = useRef<HTMLDivElement>(null);
  const closeBtn = useRef<HTMLButtonElement>(null);
  useEffect(() => {
    const opener = document.activeElement as HTMLElement | null;
    closeBtn.current?.focus();
    return () => opener?.focus?.();
  }, []);
  const onKey = (e: KeyboardEvent) => {
    if (e.key === "Escape") {
      e.stopPropagation();
      onClose();
      return;
    }
    if (e.key !== "Tab" || !panel.current) return;
    const f = [...panel.current.querySelectorAll<HTMLElement>(FOCUSABLE)];
    if (f.length === 0) return;
    const first = f[0];
    const last = f[f.length - 1];
    if (e.shiftKey && document.activeElement === first) {
      e.preventDefault();
      last.focus();
    } else if (!e.shiftKey && document.activeElement === last) {
      e.preventDefault();
      first.focus();
    }
  };
  const tparts = tokenParts(turn.usage);
  const outcome = turn.open && !turn.outcome ? "open" : turn.outcome || "unknown";
  const facts: [string, string][] = [
    ["Trigger", turn.trigger_kind || "–"],
    ["Queue", ms(turn.queue_ms) + (turn.queue_evidence === "inferred" ? " (inferred)" : "")],
    ["Start", ms(turn.start_ms)],
    ["TTFT", ms(turn.ttft_ms)],
    ["Duration", ms(turn.duration_ms)],
    ["Blocked on user", ms(turn.blocked_on_user_ms)],
    ["Model calls", String(turn.model_calls)],
    ["Tool calls", String(turn.tool_calls)],
    ["Host", turn.host || turn.host_id || "–"],
    ["Endpoint", turn.endpoint || "–"],
  ];
  return (
    <div className="drawer-backdrop" onMouseDown={(e) => e.target === e.currentTarget && onClose()}>
      <div
        ref={panel}
        className="drawer"
        role="dialog"
        aria-modal="true"
        aria-labelledby="turn-drawer-h"
        tabIndex={-1}
        onKeyDown={onKey}
      >
        <div className="drawer-head">
          <h2 id="turn-drawer-h">
            Turn {turn.seq} of {agent}
          </h2>
          <button ref={closeBtn} type="button" className="drawer-close" onClick={onClose} aria-label="Close turn details">
            ×
          </button>
        </div>
        <p>
          <StatusBadge status={outcome} />
          {turn.error_type && <span className="muted small"> {turn.error_type}</span>}
        </p>
        <dl className="readings">
          {facts.map(([k, v]) => (
            <div key={k}>
              <dt>{k}</dt>
              <dd>{v}</dd>
            </div>
          ))}
        </dl>
        <h3>Steps</h3>
        <p className="muted small">Content is never captured: steps show names, timings and counts only.</p>
        <Steps runId={runId} turn={turn} runTurns={runTurns} />
        <h3>Tokens</h3>
        {tparts.length === 0 ? (
          <p className="muted small">No token counts reported for this turn.</p>
        ) : (
          <dl className="readings">
            {tparts.map((p) => (
              <div key={p.label}>
                <dt>{p.label}</dt>
                <dd>{tokens(p.n)}</dd>
              </div>
            ))}
            <div>
              <dt>Cost (runtime est.)</dt>
              <dd>{usd(turn.usage.cost_usd)}</dd>
            </div>
          </dl>
        )}
        <h3>Cost ledger</h3>
        <CostRows runId={runId} turnId={turn.id} />
      </div>
    </div>
  );
}
