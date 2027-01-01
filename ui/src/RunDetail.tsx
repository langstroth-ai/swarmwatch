// Run detail (swarm view): the run tree, a Gantt timeline with the
// critical path, hand-off edges with their evidence, current stalls, and
// the turns and cost of the selected run.
import { useMemo, useState } from "react";
import { api, costApi, totalTokens, type Edge, type Run, type RunGraph, type RunMetrics, type Stall, type Turn } from "./api";
import { buildTree, flatten, prune, timeRange, type TreeNode } from "./tree";
import { clock, duration, ms, pct, shortId, tokens, usd, when } from "./format";
import { useLoad } from "./hooks";
import { Badge, Load, Scroll, StatusBadge } from "./ui";
import { displayAgent, useAliases } from "./aliases";
import { TurnDrawer } from "./TurnDrawer";

const reasonText: Record<string, string> = {
  awaiting_gate: "awaiting a review gate",
  host_offline: "host offline",
  queued_on_endpoint: "queued on a busy inference endpoint",
  unknown: "no progress, reason unknown",
};

function agentOf(r?: Run): string {
  return r ? displayAgent(r.agent_name || r.agent_id || r.runtime) : "?";
}

/** badOutcome is a turn outcome that counts as a failure ("empty" does not). */
function badOutcome(o?: string): boolean {
  return o === "error" || o === "timeout" || o === "refused" || o === "abandoned";
}

function runHref(root: string, id: string) {
  return `#/runs/${root}/${id}`;
}

function EdgeTag({ e }: { e: Edge }) {
  return (
    <span className={`edge edge-tag-${e.evidence}`} title={e.reason}>
      {e.kind} · {e.evidence === "inferred" ? "inferred (dashed)" : e.evidence}
      {e.confidence < 1 ? ` · ${Math.round(e.confidence * 100)}%` : ""}
    </span>
  );
}

function Node({
  n,
  root,
  sel,
  m,
  stalls,
}: {
  n: TreeNode;
  root: string;
  sel: string;
  m: Map<string, RunMetrics>;
  stalls: Map<string, Stall>;
}) {
  const r = n.run;
  const e = n.edge;
  const rm = m.get(r.id);
  const st = stalls.get(r.id);
  return (
    <li>
      <div className={`node ${e ? `edge-${e.evidence}` : "root"} ${sel === r.id ? "node-sel" : ""}`}>
        <div className="node-head">
          <a href={runHref(root, r.id)} aria-current={sel === r.id ? "true" : undefined}>
            <strong>{agentOf(r)}</strong>
          </a>
          <StatusBadge status={r.status} />
          {rm?.critical && (
            <span className="crit-tag" title="On the critical path">
              ◆ critical
            </span>
          )}
          {e && <EdgeTag e={e} />}
        </div>
        <div className="node-meta">
          {r.turns} turn{r.turns === 1 ? "" : "s"} · {r.tool_calls} tool call{r.tool_calls === 1 ? "" : "s"} · {duration(r)} ·{" "}
          {tokens(totalTokens(r.usage))} tok · {usd(r.usage.cost_usd)}
          {r.models?.length ? ` · ${r.models.join(", ")}` : ""}
        </div>
        {st && (
          <div className="node-stall" role="note">
            <Badge tone="warn" label={st.state} /> {reasonText[st.reason] ?? st.reason} since {clock(st.since)}
            {st.detail ? ` — ${st.detail}` : ""}
          </div>
        )}
      </div>
      {n.children.length > 0 && (
        <ul>
          {n.children.map((c) => (
            <Node key={c.run.id} n={c} root={root} sel={sel} m={m} stalls={stalls} />
          ))}
        </ul>
      )}
    </li>
  );
}

/** Gantt draws one bar per run, turns inside it, and the critical path. */
function Gantt({ g, nodes, sel }: { g: RunGraph; nodes: TreeNode[]; sel: string }) {
  const [t0, t1] = timeRange(g.runs);
  const span = t1 - t0;
  const W = 1000;
  const label = 150;
  const rowH = 22;
  const top = 22;
  const H = top + nodes.length * rowH + 6;
  const x = (iso: string) => label + ((Date.parse(iso) - t0) / span) * (W - label - 8);
  const row = new Map(nodes.map((n, i) => [n.run.id, i]));
  const turnsBy = new Map<string, Turn[]>();
  for (const t of g.turns) {
    const l = turnsBy.get(t.run_id) ?? [];
    l.push(t);
    turnsBy.set(t.run_id, l);
  }
  const ticks = [0, 0.25, 0.5, 0.75, 1];
  return (
    <figure className="gantt">
      <Scroll label="Timeline">
      <svg
        viewBox={`0 0 ${W} ${H}`}
        role="img"
        aria-label={`Timeline of ${nodes.length} runs over ${ms(span)}; the critical path is outlined. The run tree above lists the same runs.`}
      >
        {ticks.map((f) => {
          const px = label + f * (W - label - 8);
          return (
            <g key={f}>
              <line x1={px} x2={px} y1={top - 4} y2={H} className="grid" />
              <text x={px} y={12} className="axis" textAnchor={f === 0 ? "start" : f === 1 ? "end" : "middle"}>
                +{ms(f * span)}
              </text>
            </g>
          );
        })}
        {nodes.map((n, i) => {
          const r = n.run;
          const y = top + i * rowH;
          const x0 = x(r.start);
          const w = Math.max(2, x(r.end) - x0);
          return (
            <g key={r.id}>
              <text x={4 + n.depth * 8} y={y + 14} className={`gantt-label ${sel === r.id ? "sel" : ""}`}>
                {agentOf(r).slice(0, 18 - Math.min(8, n.depth))}
              </text>
              <a href={runHref(g.root_id, r.id)}>
                <rect x={x0} y={y + 4} width={w} height={rowH - 8} rx={3} className={`bar bar-${r.status}`}>
                  <title>{`${agentOf(r)} · ${r.status} · ${duration(r)}${n.edge ? ` · ${n.edge.kind} (${n.edge.evidence})` : ""}`}</title>
                </rect>
              </a>
              {(turnsBy.get(r.id) ?? []).map((t) =>
                t.start ? (
                  <rect
                    key={t.id}
                    x={x(t.start)}
                    y={y + 7}
                    width={Math.max(1.5, x(t.end || t.last_progress || t.start) - x(t.start))}
                    height={rowH - 14}
                    className={`turn-mark ${t.outcome && t.outcome !== "success" ? "turn-bad" : ""}`}
                  >
                    <title>{`turn ${t.seq} · ${t.outcome || (t.open ? "open" : "?")} · ${ms(t.duration_ms)}`}</title>
                  </rect>
                ) : null,
              )}
            </g>
          );
        })}
        {g.metrics.critical_path.map((s, i) => {
          const ri = row.get(s.run_id);
          if (ri == null) return null;
          const y = top + ri * rowH;
          return (
            <rect key={i} x={x(s.start)} y={y + 2} width={Math.max(2, x(s.end) - x(s.start))} height={rowH - 4} rx={4} className="crit">
              <title>{`critical path: ${agentOf(g.runs.find((r) => r.id === s.run_id))} ${clock(s.start)}–${clock(s.end)}`}</title>
            </rect>
          );
        })}
      </svg>
      </Scroll>
      <figcaption className="muted small">
        Bars are runs, inner marks are turns (red = not successful); the outlined stretches are the critical path that set when the
        tree finished.
      </figcaption>
    </figure>
  );
}

function Edges({ g }: { g: RunGraph }) {
  const byId = new Map(g.runs.map((r) => [r.id, r]));
  if (g.edges.length === 0) return <p className="muted">No edges: a single run.</p>;
  return (
    <Scroll label="Edges">
      <table className="grid-table">
        <thead>
          <tr>
            <th>From</th>
            <th>To</th>
            <th>Kind</th>
            <th>Evidence</th>
            <th className="num">Confidence</th>
            <th className="num">Hand-off wait</th>
            <th>Why</th>
          </tr>
        </thead>
        <tbody>
          {g.edges.map((e, i) => (
            <tr key={i}>
              <td>
                <a href={runHref(g.root_id, e.from)}>{agentOf(byId.get(e.from))}</a>
              </td>
              <td>
                <a href={runHref(g.root_id, e.to)}>{agentOf(byId.get(e.to))}</a>
              </td>
              <td>{e.kind}</td>
              <td>
                <span className={`evidence ev-${e.evidence}`}>{e.evidence}</span>
              </td>
              <td className="num">{pct(e.confidence)}</td>
              <td className="num">{e.ready_at && e.claimed_at ? ms(e.wait_ms ?? 0) : "–"}</td>
              <td className="wrap">{e.reason || "–"}</td>
            </tr>
          ))}
        </tbody>
      </table>
    </Scroll>
  );
}

function Turns({ turns, onOpen }: { turns: Turn[]; onOpen: (t: Turn) => void }) {
  if (turns.length === 0) return <p className="muted">No turns recorded for this run.</p>;
  return (
    <Scroll label="Turns">
      <table className="grid-table">
        <thead>
          <tr>
            <th className="num">#</th>
            <th>Trigger</th>
            <th>Outcome</th>
            <th className="num">Queue</th>
            <th className="num">Start</th>
            <th className="num">TTFT</th>
            <th className="num">Duration</th>
            <th className="num">Model calls</th>
            <th className="num">Tools</th>
            <th>Endpoint</th>
            <th>Host</th>
            <th className="num">Tokens</th>
            <th className="num">Cost (est.)</th>
          </tr>
        </thead>
        <tbody>
          {turns.map((t) => (
            <tr
              key={t.id}
              className="row-link"
              onClick={(e) => {
                if (!(e.target as HTMLElement).closest("a, button") && !getSelection()?.toString()) onOpen(t);
              }}
            >
              <td className="num">
                <button type="button" className="link-btn turn-open" onClick={() => onOpen(t)} aria-haspopup="dialog">
                  <span className="sr-only">Show steps of turn </span>
                  {t.seq}
                </button>
              </td>
              <td>{t.trigger_kind || "–"}</td>
              <td>
                <StatusBadge status={t.open && !t.outcome ? "open" : t.outcome || "unknown"} />
                {t.error_type ? <span className="muted small"> {t.error_type}</span> : null}
              </td>
              <td className="num" title={t.queue_evidence ? `${t.queue_evidence} evidence` : undefined}>
                {ms(t.queue_ms)}
                {t.queue_evidence === "inferred" ? "*" : ""}
              </td>
              <td className="num">{ms(t.start_ms)}</td>
              <td className="num">{ms(t.ttft_ms)}</td>
              <td className="num">{ms(t.duration_ms)}</td>
              <td className="num">{t.model_calls}</td>
              <td className="num">{t.tool_calls}</td>
              <td>{t.endpoint || "–"}</td>
              <td>{t.host || t.host_id ? <a href={`#/hosts?host=${encodeURIComponent(t.host || t.host_id || "")}`}>{t.host || t.host_id}</a> : "–"}</td>
              <td className="num">{tokens(totalTokens(t.usage))}</td>
              <td className="num">{usd(t.usage.cost_usd)}</td>
            </tr>
          ))}
        </tbody>
      </table>
    </Scroll>
  );
}

function Ledger({ runId }: { runId: string }) {
  const l = useLoad(() => costApi.runLedger(runId), [runId]);
  return (
    <Load l={l} what="cost ledger">
      {(rows) =>
        rows.length === 0 ? (
          <p className="muted">No ledger rows for this run (cost engine off, or not yet priced).</p>
        ) : (
          <Scroll label="Ledger rows">
            <table className="grid-table">
              <thead>
                <tr>
                  <th>Billing model</th>
                  <th>Model</th>
                  <th className="num">Quantity</th>
                  <th className="num">Amount</th>
                  <th className="num">API-equivalent</th>
                  <th>Source</th>
                </tr>
              </thead>
              <tbody>
                {rows.map((c) => (
                  <tr key={c.id}>
                    <td>{c.billing_model}</td>
                    <td>{c.model || "–"}</td>
                    <td className="num">
                      {c.quantity.toFixed(c.quantity < 10 ? 3 : 0)} {c.unit}
                    </td>
                    <td className="num">{usd(c.amount_usd)}</td>
                    <td className="num">{usd(c.api_equiv_usd)}</td>
                    <td>{c.source}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </Scroll>
        )
      }
    </Load>
  );
}

function Detail({ g, sel }: { g: RunGraph; sel: string }) {
  const root = useMemo(() => buildTree(g), [g]);
  const metrics = useMemo(() => new Map(g.metrics.per_run.map((m) => [m.run_id, m])), [g]);
  const stalls = useMemo(() => {
    const m = new Map<string, Stall>();
    for (const s of g.stalls) if (s.subject_kind === "run") m.set(s.run_id, s);
    return m;
  }, [g]);
  const [openTurn, setOpenTurn] = useState<string | null>(null);
  const [failuresOnly, setFailuresOnly] = useState(false);
  if (!root) return <p className="error">Run tree has no root.</p>;
  const nodes = flatten(root);
  const selId = sel && g.runs.some((r) => r.id === sel) ? sel : root.run.id;
  const selRun = g.runs.find((r) => r.id === selId)!;
  const rm = metrics.get(g.root_id);
  const turns = g.turns.filter((t) => t.run_id === selId).sort((a, b) => a.seq - b.seq);
  const turnStalls = g.stalls.filter((s) => s.subject_kind === "turn");
  const drawerTurn = openTurn ? turns.find((t) => t.id === openTurn) : undefined;
  const badTurnRuns = new Set(g.turns.filter((t) => badOutcome(t.outcome)).map((t) => t.run_id));
  const failing = (r: Run) => r.status === "error" || r.status === "abandoned" || badTurnRuns.has(r.id);
  const anyFailing = g.runs.some(failing);
  const shownRoot = failuresOnly && anyFailing ? prune(root, (n) => failing(n.run)) : root;

  return (
    <>
      <div className="page-head">
        <p>
          <a href="#/runs">← all runs</a>
        </p>
        <h1>
          {agentOf(root.run)} <span className="muted">· {root.run.runtime}</span>
        </h1>
        <p className="muted">
          session <code>{shortId(root.run.session_id)}</code> · started {when(root.run.start)}
          {root.run.host && (
            <>
              {" "}
              · on <a href={`#/hosts?host=${encodeURIComponent(root.run.host)}`}>{root.run.host}</a>
            </>
          )}
        </p>
      </div>
      <dl className="stats">
        <div>
          <dt>Runs</dt>
          <dd>{g.metrics.runs}</dd>
        </div>
        <div>
          <dt>Depth</dt>
          <dd>{g.metrics.depth}</dd>
        </div>
        <div>
          <dt>Max fan-out</dt>
          <dd>{g.metrics.max_fan_out}</dd>
        </div>
        <div>
          <dt>Wall time</dt>
          <dd>{ms(g.metrics.wall_ms)}</dd>
        </div>
        <div>
          <dt>Tokens</dt>
          <dd>{rm ? tokens(totalTokens(rm.total_usage)) : "–"}</dd>
        </div>
        <div>
          <dt>Cost (runtime est.)</dt>
          <dd>{rm ? usd(rm.total_usage.cost_usd) : "–"}</dd>
        </div>
        <div>
          <dt>Stalls</dt>
          <dd>{g.stalls.length}</dd>
        </div>
      </dl>

      {g.stalls.length > 0 && (
        <section aria-labelledby="stalls-h" className="panel panel-warn">
          <h2 id="stalls-h">Stalls</h2>
          <ul className="plain">
            {g.stalls.map((s) => (
              <li key={s.subject_kind + s.subject_id}>
                <Badge tone={s.state === "stalled" ? "warn" : "bad"} label={s.state} /> {s.subject_kind}{" "}
                <a href={runHref(g.root_id, s.run_id)}>{agentOf(g.runs.find((r) => r.id === s.run_id))}</a>:{" "}
                {reasonText[s.reason] ?? s.reason} since {when(s.since)}
                {s.detail ? ` — ${s.detail}` : ""}
                {s.endpoint ? ` (endpoint ${s.endpoint})` : ""}
                {s.host_id ? ` (host ${s.host_id})` : ""}
              </li>
            ))}
          </ul>
        </section>
      )}

      <section aria-labelledby="tl-h">
        <h2 id="tl-h">Timeline</h2>
        <Gantt g={g} nodes={nodes} sel={selId} />
      </section>

      <div className="two-col">
        <section aria-labelledby="tree-h">
          <h2 id="tree-h">Run tree</h2>
          {anyFailing && g.runs.length > 1 && (
            <label className="tree-filter small">
              <input type="checkbox" checked={failuresOnly} onChange={(e) => setFailuresOnly(e.target.checked)} /> Failures only
              <span className="muted"> (failed runs and the path to them)</span>
            </label>
          )}
          <ul className="tree">
            <Node n={shownRoot} root={g.root_id} sel={selId} m={metrics} stalls={stalls} />
          </ul>
          <p className="legend muted small">
            Edge evidence: <span className="swatch edge-trace">trace</span>
            <span className="swatch edge-explicit">explicit</span>
            <span className="swatch edge-inferred">inferred (dashed)</span>
          </p>
        </section>
        <section aria-labelledby="sel-h">
          <h2 id="sel-h">
            {agentOf(selRun)} <StatusBadge status={selRun.status} />
          </h2>
          <p className="muted small">
            {duration(selRun)} · {selRun.models?.join(", ") || "model unknown"} · self {usd(metrics.get(selId)?.self_usage.cost_usd)}, subtree{" "}
            {usd(metrics.get(selId)?.total_usage.cost_usd)}
            {metrics.get(selId)?.on_path_ms ? ` · ${ms(metrics.get(selId)?.on_path_ms)} on the critical path` : ""}
          </p>
          <h3>Turns</h3>
          <Turns turns={turns} onOpen={(t) => setOpenTurn(t.id)} />
          {turnStalls.some((s) => s.run_id === selId) && (
            <p className="small">
              {turnStalls
                .filter((s) => s.run_id === selId)
                .map((s) => `Turn ${shortId(s.subject_id)}: ${s.state}, ${reasonText[s.reason] ?? s.reason}`)
                .join("; ")}
            </p>
          )}
          <p className="muted small">* queue time inferred from endpoint load. Message content is never captured.</p>
          <h3>Cost ledger</h3>
          <Ledger runId={selId} />
        </section>
      </div>

      <section aria-labelledby="edges-h">
        <h2 id="edges-h">Edges</h2>
        <Edges g={g} />
      </section>
      {drawerTurn && (
        <TurnDrawer
          turn={drawerTurn}
          runId={selId}
          agent={agentOf(selRun)}
          runTurns={turns.length}
          onClose={() => setOpenTurn(null)}
        />
      )}
    </>
  );
}

export function RunDetail({ id, sel }: { id: string; sel: string }) {
  useAliases(); // re-render when a local agent alias changes
  const l = useLoad(() => api.graph(id), [id], 10000);
  return (
    <section>
      <Load l={l} what="the run">
        {(g) => <Detail g={g} sel={sel} />}
      </Load>
    </section>
  );
}
