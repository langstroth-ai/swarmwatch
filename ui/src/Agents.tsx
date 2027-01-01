// Agent leaderboard (DESIGN.md §9): outcomes, timings, cost per successful
// turn, claim accuracy and proposal friction per agent.
import { uiApi, type AgentRow, type Quantiles } from "./api";
import { useLoad, useParam, useTimeRange } from "./hooks";
import { Badge, focusRef, Load, Scroll, type Tone } from "./ui";
import { ms, num, pct, usd } from "./format";
import { AgentName, AliasEditor } from "./aliases";
import { ConnectHint, EnableHint } from "./firstrun";

const outcomes = ["success", "error", "empty", "refused", "abandoned", "timeout", "unknown"] as const;

function q(x: Quantiles) {
  return x.n === 0 ? "–" : `${ms(x.p50)} / ${ms(x.p95)}`;
}

function rateTone(r: AgentRow): Tone {
  if (r.failure_rate < 0) return "unknown";
  if (r.failure_rate >= 0.2) return "bad";
  if (r.failure_rate >= 0.05) return "warn";
  return "ok";
}

/** OutcomeBar is a stacked bar of an agent's finished turns. */
function OutcomeBar({ r }: { r: AgentRow }) {
  const total = outcomes.reduce((a, o) => a + (r.outcomes[o] ?? 0), 0);
  if (total === 0) return <span className="muted">–</span>;
  const label = outcomes
    .filter((o) => r.outcomes[o])
    .map((o) => `${r.outcomes[o]} ${o}`)
    .join(", ");
  return (
    <span className="obar" role="img" aria-label={label} title={label}>
      {outcomes.map((o) =>
        r.outcomes[o] ? <span key={o} className={`oseg cell-${o}`} style={{ flexGrow: r.outcomes[o] }} /> : null,
      )}
    </span>
  );
}

export function Agents() {
  const [win] = useTimeRange();
  const [focus] = useParam("agent");
  const l = useLoad(() => uiApi.agents(win), [win], 30000);
  return (
    <section aria-labelledby="agents-h">
      <div className="page-head">
        <h1 id="agents-h">Agents</h1>
        <p className="muted">Per agent: how turns end, how long they wait and take, what a successful turn costs, and how reviewers respond.</p>
      </div>
      <Load l={l} what="the leaderboard">
        {(lb) => (
          <>
            {lb.agents.length === 0 ? (
              <div className="empty-state">
                <p className="muted">No turns in this window. Try a longer window, or connect an agent.</p>
                <ConnectHint />
              </div>
            ) : (
              <Scroll label="Agent leaderboard">
                <table className="grid-table">
                  <caption className="sr-only">Agent leaderboard</caption>
                  <thead>
                    <tr>
                      <th>Agent</th>
                      <th className="num">Turns</th>
                      <th>Outcomes</th>
                      <th>Failure rate</th>
                      <th className="num">Queue p50/p95</th>
                      <th className="num">Start p50/p95</th>
                      <th className="num">TTFT p50/p95</th>
                      <th className="num">Duration p50/p95</th>
                      <th className="num">Tools/turn</th>
                      <th className="num">Cost / success</th>
                      <th className="num">Claim accuracy</th>
                      <th className="num">Approval rate</th>
                    </tr>
                  </thead>
                  <tbody>
                    {lb.agents.map((r) => (
                      <tr key={r.agent} className={r.agent === focus ? "row-focus" : undefined} ref={r.agent === focus ? focusRef : undefined}>
                        <th scope="row">
                          <AgentName label={r.agent} />
                          {r.runtimes.length > 1 && <div className="muted small">{r.runtimes.join(", ")}</div>}
                        </th>
                        <td className="num">
                          {r.turns}
                          {r.open ? <span className="muted small"> ({r.open} open)</span> : null}
                        </td>
                        <td>
                          <OutcomeBar r={r} />
                        </td>
                        <td>
                          <Badge tone={rateTone(r)} label={pct(r.failure_rate)} />
                        </td>
                        <td className="num">{q(r.queue_ms)}</td>
                        <td className="num">{q(r.start_ms)}</td>
                        <td className="num">{q(r.ttft_ms)}</td>
                        <td className="num">{q(r.duration_ms)}</td>
                        <td className="num">{num(r.tools_per_turn, 1)}</td>
                        <td className="num">{usd(r.cost_per_success_usd)}</td>
                        <td className="num">
                          {r.claim_accuracy && r.claim_accuracy.accuracy >= 0
                            ? `${pct(r.claim_accuracy.accuracy)} (${r.claim_accuracy.verified}/${r.claim_accuracy.verified + r.claim_accuracy.contradicted})`
                            : "–"}
                        </td>
                        <td className="num">
                          {r.proposals && r.proposals.approved + r.proposals.rejected > 0 ? pct(r.proposals.approval_rate) : "–"}
                        </td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </Scroll>
            )}
            <p className="muted small">
              Cost source: {lb.cost_source === "ledger" ? "cost ledger (spend)" : "runtime-reported estimate (cost engine off)"}. Outcome bar
              legend: <span className="key cell-success">success ·</span> <span className="key cell-error">error ✕</span>{" "}
              <span className="key cell-empty">empty ∅</span> <span className="key cell-refused">refused ⊘</span>{" "}
              <span className="key cell-abandoned">abandoned …</span>; exact counts on hover.
            </p>

            <AliasEditor labels={[...lb.agents.map((a) => a.agent), ...lb.proposals.map((p) => p.agent_name)]} />

            <h2>Proposals</h2>
            {lb.proposals.length === 0 ? (
              <div className="empty-state">
                <p className="muted">No proposals in this window.</p>
                <EnableHint e={{ text: "Read proposals and reviews from Ligus (content-free facts export)", command: "swarmwatch ligus" }} />
              </div>
            ) : (
              <Scroll label="Proposals by agent">
                <table className="grid-table">
                  <thead>
                    <tr>
                      <th>Producing agent</th>
                      <th className="num">Proposals</th>
                      <th className="num">Approved</th>
                      <th className="num">Rejected</th>
                      <th className="num">Open</th>
                      <th className="num">Change requests</th>
                      <th className="num">Revise loops</th>
                      <th className="num">Approval rate</th>
                      <th className="num">Mean time to decision</th>
                    </tr>
                  </thead>
                  <tbody>
                    {lb.proposals.map((p) => (
                      <tr key={p.agent_id} className={p.agent_id === "*" ? "total-row" : ""}>
                        <th scope="row">{p.agent_id === "*" ? p.agent_name : <AgentName label={p.agent_name} />}</th>
                        <td className="num">{p.proposals}</td>
                        <td className="num">{p.approved}</td>
                        <td className="num">{p.rejected}</td>
                        <td className="num">{p.open}</td>
                        <td className="num">{p.revises}</td>
                        <td className="num">{p.revise_loops}</td>
                        <td className="num">{p.approved + p.rejected > 0 ? pct(p.approval_rate) : "–"}</td>
                        <td className="num">{p.decided ? ms(p.mean_time_to_decision_s * 1000) : "–"}</td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </Scroll>
            )}
          </>
        )}
      </Load>
    </section>
  );
}
