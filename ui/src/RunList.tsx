import type { MouseEvent } from "react";
import { grpcFlag, useSetup } from "./firstrun";
import { api, totalTokens, uiApi, type RunStatus, type RunSummary } from "./api";
import { duration, since, tokens, usd, when } from "./format";
import { useLoad, useParam } from "./hooks";
import { Load, Scroll, StatusBadge } from "./ui";
import { AgentName, displayAgent, useAliases } from "./aliases";
import "./runs.css";

// Run statuses drawn with the existing outcome cell classes, so the cells
// follow the shared status palette. The glyph carries the meaning too.
const cellOf: Record<RunStatus, { cls: string; glyph: string }> = {
  done: { cls: "success", glyph: "" },
  error: { cls: "error", glyph: "✕" },
  abandoned: { cls: "abandoned", glyph: "…" },
  stalled: { cls: "empty", glyph: "!" },
  open: { cls: "open", glyph: "" },
};

/** Cells shown per row; the rest of a large tree is summarised as "+N". */
const SHOWN_CELLS = 12;

const statusOrder = ["error", "abandoned", "stalled", "open", "done"];
const rank = (s: string) => {
  const i = statusOrder.indexOf(s);
  return i < 0 ? 99 : i;
};

/** healthSummary describes a tree's run statuses in words, e.g. "3 runs: 1 error, 2 done". */
export function healthSummary(counts: Partial<Record<string, number>>): string {
  const parts = Object.entries(counts)
    .filter(([, n]) => (n ?? 0) > 0)
    .sort(([a], [b]) => rank(a) - rank(b))
    .map(([s, n]) => `${n} ${s}`);
  const total = Object.values(counts).reduce<number>((a, n) => a + (n ?? 0), 0);
  return `${total} run${total === 1 ? "" : "s"}: ${parts.join(", ")}`;
}

/** HealthStrip is one cell per run in the tree (root first) plus a failure count. */
export function HealthStrip({ r }: { r: RunSummary }) {
  const h = r.health ?? { counts: { [r.status]: 1 }, cells: [r.status] };
  const total = Object.values(h.counts).reduce<number>((a, n) => a + (n ?? 0), 0);
  const shown = h.cells.slice(0, SHOWN_CELLS);
  const bad = (h.counts.error ?? 0) + (h.counts.abandoned ?? 0);
  const summary = healthSummary(h.counts);
  return (
    <span className="health" role="img" aria-label={summary} title={summary}>
      <span className="health-cells">
        {shown.map((s, i) => {
          const c = cellOf[s] ?? { cls: "unknown", glyph: "?" };
          return (
            <span key={i} className={`cell cell-${c.cls}`}>
              {c.glyph}
            </span>
          );
        })}
      </span>
      {total > shown.length && <span className="muted small">+{total - shown.length}</span>}
      {bad > 0 && <span className="health-bad small">{bad} ✕</span>}
    </span>
  );
}

/** fingerprint tells one root row from another by what it spawned. */
export function fingerprint(r: Pick<RunSummary, "descendants" | "subagents">): string {
  if (!r.descendants) return "";
  const subs = r.subagents ?? [];
  const named = subs
    .slice(0, 2)
    .map((s) => `${displayAgent(s.name)}${s.count > 1 ? ` ×${s.count}` : ""}`)
    .join(", ");
  const more = subs.length > 2 ? ` +${subs.length - 2} more` : "";
  const n = `${r.descendants} subagent${r.descendants === 1 ? "" : "s"}`;
  return named ? `→ ${n}: ${named}${more}` : `→ ${n}`;
}

/** hostLabel is the root's machine, with "+N" when the tree also ran elsewhere. */
export function hostLabel(r: Pick<RunSummary, "host" | "hosts">): string {
  const hs = r.hosts?.length ? r.hosts : r.host ? [r.host] : [];
  if (hs.length === 0) return "";
  return hs.length > 1 ? `${hs[0]} +${hs.length - 1}` : hs[0];
}

/**
 * runMeta is the content-free line that tells rows apart where the columns
 * do not fit (a phone): runtime, model and machine.
 */
export function runMeta(r: Pick<RunSummary, "runtime" | "models" | "host" | "hosts">): string[] {
  return [r.runtime, r.models?.[0] ?? "", hostLabel(r)].filter(Boolean);
}

/** HostFilter picks one machine; it shows only once runs have named a host. */
function HostFilter({ hosts, value, onChange }: { hosts: string[]; value: string; onChange: (v: string | null) => void }) {
  const all = value && !hosts.includes(value) ? [value, ...hosts] : hosts;
  if (all.length === 0) return null;
  return (
    <label className="filter">
      <span className="muted small">Host</span>{" "}
      <select value={value} onChange={(e) => onChange(e.target.value || null)}>
        <option value="">All hosts</option>
        {all.map((h) => (
          <option key={h} value={h}>
            {h}
          </option>
        ))}
      </select>
    </label>
  );
}

/** RunList is the swarm view's index: one row per run tree. */
export function RunList() {
  useAliases(); // re-render when a local agent alias changes
  const [host, setHost] = useParam("host");
  const [tests, setTests] = useParam("tests");
  const showTests = tests === "1";
  const l = useLoad(() => api.roots({ host: host ?? "", tests: showTests }), [host, showTests], 5000);
  const hl = useLoad(() => uiApi.hosts(), [], 60000);
  const hostNames = (hl.data?.hosts ?? []).filter((h) => h.run_count > 0 || h.turns_24h > 0).map((h) => h.host);
  // The whole row opens the run. The link in the first cell stays the
  // keyboard and screen-reader target (and allows open in a new tab).
  const open = (e: MouseEvent<HTMLTableRowElement>, id: string) => {
    if ((e.target as HTMLElement).closest("a, button")) return;
    if (getSelection()?.toString()) return; // selecting text, not opening
    location.hash = `#/runs/${id}`;
  };
  return (
    <section aria-labelledby="runs-h">
      <div className="page-head">
        <h1 id="runs-h">Runs</h1>
        <p className="muted">Each row is a run tree: a root agent and every subagent, hand-off and stage it led to.</p>
      </div>
      <div className="filters">
        <HostFilter hosts={hostNames} value={host ?? ""} onChange={setHost} />
        <label className="filter quiet">
          <input type="checkbox" checked={showTests} onChange={(e) => setTests(e.target.checked ? "1" : null)} />{" "}
          <span className="muted small">Show test runs</span>
        </label>
      </div>
      <Load l={l} what="runs">
        {(runs) =>
          runs.length === 0 ? (
            host ? (
              <div className="empty">
                <p>No runs on {host}.</p>
                <p className="muted">
                  <button type="button" className="link-btn" onClick={() => setHost(null)}>
                    Show all hosts
                  </button>
                </p>
              </div>
            ) : (
              <div className="empty">
                <p>No runs yet.</p>
                <p className="muted">
                  Point an agent at swarmwatch, e.g. <ClaudeEnv />, then run it.
                </p>
              </div>
            )
          ) : (
            <Scroll label="Runs">
              <table className="grid-table runs">
                <thead>
                  <tr>
                    <th>Run</th>
                    <th className="col-wide">Started</th>
                    <th className="col-wide">Runtime</th>
                    <th className="col-host">Host</th>
                    <th className="col-wide">Status</th>
                    <th className="col-wide">Tree</th>
                    <th className="col-wide num">Turns</th>
                    <th className="col-wide num">Duration</th>
                    <th className="col-wide num">Tokens</th>
                    <th className="col-wide num">Cost (est.)</th>
                  </tr>
                </thead>
                <tbody>
                  {runs.map((r) => {
                    const fp = fingerprint(r);
                    const hostText = hostLabel(r);
                    return (
                      <tr key={r.id} className="row-link" onClick={(e) => open(e, r.id)}>
                        <td className="run-name">
                          <span className="run-line">
                            <span className="run-glyph">
                              <StatusBadge status={r.status} />
                            </span>
                            <a href={`#/runs/${r.id}`}>
                              <AgentName label={r.agent_name || r.runtime} />
                            </a>
                            {r.test && <span className="muted small"> test</span>}
                            <span className="run-when muted small">{since(r.start)}</span>
                          </span>
                          {fp && <span className="run-fp muted small">{fp}</span>}
                          {!fp && r.models?.[0] && <span className="run-fp run-model muted small">{r.models[0]}</span>}
                          <span className="run-meta muted small">{runMeta(r).join(" · ")}</span>
                        </td>
                        <td className="col-wide">{when(r.start)}</td>
                        <td className="col-wide">{r.runtime}</td>
                        <td className="col-host">{hostText || "–"}</td>
                        <td className="col-wide">
                          <StatusBadge status={r.status} />
                        </td>
                        <td className="col-wide">
                          <HealthStrip r={r} />
                        </td>
                        <td className="col-wide num">{r.turns}</td>
                        <td className="col-wide num">{duration(r)}</td>
                        <td className="col-wide num">{tokens(totalTokens(r.tree_usage))}</td>
                        <td className="col-wide num">{usd(r.tree_usage.cost_usd)}</td>
                      </tr>
                    );
                  })}
                </tbody>
              </table>
            </Scroll>
          )
        }
      </Load>
    </section>
  );
}

/** ClaudeEnv is the eval line for Claude Code, pointed at this server's receivers. */
function ClaudeEnv() {
  return <code>{`eval "$(swarmwatch env${grpcFlag(useSetup())} claude-code)"`}</code>;
}
