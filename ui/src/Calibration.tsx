// Calibration and claims (PLAN.md WS7): reliability curves per agent ×
// model × task type, with insufficient-data cells marked, and claim
// accuracy. Live and offline series are shown apart and never combined.
import { useState } from "react";
import { calibrationApi, uiApi, type CalibrationCell, type CalibrationScore, type CalibrationSeries, type Claim } from "./api";
import { useLoad, useParam, useTimeRange } from "./hooks";
import { labelOf, nearest } from "./range";
import { Badge, Load, Scroll, StatusBadge } from "./ui";
import { num, pct, when } from "./format";
import { displayAgent, useAliases } from "./aliases";

/** Reliability draws stated confidence vs observed success, with CIs. */
export function Reliability({ score, label }: { score: CalibrationScore; label: string }) {
  const S = 240;
  const pad = 40;
  const p = (v: number) => pad + v * (S - pad - 20);
  const yy = (v: number) => S - pad - v * (S - pad - 12);
  const bins = score.curve.filter((b) => b.n > 0);
  return (
    <svg
      className="reliability"
      viewBox={`0 0 ${S} ${S}`}
      role="img"
      aria-label={`${label}: reliability curve, ${bins.length} bins, Brier ${score.brier.toFixed(3)}. ${bins
        .map((b) => `stated ${pct(b.mean_confidence)} observed ${pct(b.observed_rate)} (n=${b.n})`)
        .join("; ")}`}
    >
      {[0, 0.5, 1].map((f) => (
        <g key={f}>
          <line x1={p(0)} x2={p(1)} y1={yy(f)} y2={yy(f)} className="grid" />
          <text x={pad - 4} y={yy(f) + 4} textAnchor="end" className="axis">
            {pct(f)}
          </text>
          <text x={p(f)} y={S - pad + 14} textAnchor="middle" className="axis">
            {pct(f)}
          </text>
        </g>
      ))}
      <line x1={p(0)} y1={yy(0)} x2={p(1)} y2={yy(1)} className="diag" />
      <text x={p(0.5)} y={S - 6} textAnchor="middle" className="axis">
        stated confidence
      </text>
      <text x={10} y={yy(0.5)} textAnchor="middle" className="axis" transform={`rotate(-90 10 ${yy(0.5)})`}>
        observed
      </text>
      <polyline className="line stroke-1" fill="none" points={bins.map((b) => `${p(b.mean_confidence)},${yy(b.observed_rate)}`).join(" ")} />
      {bins.map((b, i) => (
        <g key={i}>
          <line x1={p(b.mean_confidence)} x2={p(b.mean_confidence)} y1={yy(b.ci_lo)} y2={yy(b.ci_hi)} className="ci" />
          <circle cx={p(b.mean_confidence)} cy={yy(b.observed_rate)} r={4} className="dot series-1">
            <title>{`stated ${pct(b.mean_confidence)} → observed ${pct(b.observed_rate)} (95% CI ${pct(b.ci_lo)}–${pct(b.ci_hi)}, n=${b.n})`}</title>
          </circle>
        </g>
      ))}
    </svg>
  );
}

function cellName(c: CalibrationCell) {
  return `${displayAgent(c.agent)} · ${c.model || "any model"} · ${c.task_type || "any task"}`;
}

function SeriesView({ s, name, minN }: { s?: CalibrationSeries; name: "live" | "offline"; minN: number }) {
  const [open, setOpen] = useState<string | null>(null);
  if (!s || s.cells.length === 0)
    return (
      <p className="muted">
        No {name} outcomes yet{s ? ` (${s.reports} self-reports, ${s.resolved} resolved)` : ""}.
        {name === "offline" ? " Import a judge-graded benchmark with source=offline." : ""}
      </p>
    );
  return (
    <>
      <p className="small muted">
        {s.reports} self-reports, {s.resolved} with an outcome. Effort estimates: {s.effort.n ? `typically off by ${num(s.effort.typical_factor, 1)}× (n=${s.effort.n})` : "none"}.
        {s.judge_agreement.n ? ` Judge vs human agreement ${pct(s.judge_agreement.agreement)}, κ ${num(s.judge_agreement.kappa, 2)} (n=${s.judge_agreement.n}).` : ""}
      </p>
      <Scroll label={`${name} calibration cells`}>
        <table className="grid-table">
          <thead>
            <tr>
              <th>Agent · model · task</th>
              <th className="num">Outcomes</th>
              <th>Status</th>
              <th className="num">Brier (95% CI)</th>
              <th className="num">Mean stated</th>
              <th className="num">Observed</th>
              <th>Curve</th>
            </tr>
          </thead>
          <tbody>
            {s.cells.map((c) => {
              const key = cellName(c);
              const score = c.score ?? c.fallback?.score;
              return (
                <tr key={key} className={c.insufficient ? "insufficient" : ""}>
                  <th scope="row">{key}</th>
                  <td className="num">{c.n}</td>
                  <td>
                    {c.insufficient ? (
                      <>
                        <Badge tone="unknown" label="insufficient data" />
                        <div className="muted small">
                          n &lt; {minN}
                          {c.fallback ? `; showing ${c.fallback.level === "agent" ? "agent" : "agent × model"} (n=${c.fallback.n})` : "; no fallback"}
                        </div>
                      </>
                    ) : (
                      <Badge tone="ok" label="scored" />
                    )}
                  </td>
                  <td className="num">{score ? `${score.brier.toFixed(3)} (${score.brier_ci_lo.toFixed(3)}–${score.brier_ci_hi.toFixed(3)})` : "–"}</td>
                  <td className="num">{score ? pct(score.mean_confidence) : "–"}</td>
                  <td className="num">{score ? pct(score.base_rate) : "–"}</td>
                  <td>
                    {score ? (
                      <button type="button" className="link-btn" aria-expanded={open === key} onClick={() => setOpen(open === key ? null : key)}>
                        {open === key ? "Hide" : "Show"}
                      </button>
                    ) : (
                      "–"
                    )}
                  </td>
                </tr>
              );
            })}
          </tbody>
        </table>
      </Scroll>
      {open &&
        (() => {
          const c = s.cells.find((x) => cellName(x) === open);
          const score = c?.score ?? c?.fallback?.score;
          if (!c || !score) return null;
          return (
            <figure className="panel curve-panel">
              <Reliability score={score} label={`${name} ${open}`} />
              <figcaption className="small">
                <strong>{open}</strong>
                {c.insufficient && c.fallback ? ` (fallback: ${c.fallback.level}, n=${c.fallback.n})` : ""}
                <br />
                Points on the diagonal are well calibrated; below it, overconfident. Brier {score.brier.toFixed(3)} = reliability{" "}
                {score.reliability.toFixed(3)} − resolution {score.resolution.toFixed(3)} + uncertainty {score.uncertainty.toFixed(3)}. Bars are 95% intervals.
              </figcaption>
            </figure>
          );
        })()}
    </>
  );
}

function Claims() {
  const l = useLoad(() => calibrationApi.claims(), [], 30000);
  return (
    <section aria-labelledby="claims-h">
      <h2 id="claims-h">Claim accuracy</h2>
      <p className="muted small">Structured claims (e.g. "closed proposals 12, 14") checked against the event log. Accuracy = verified / (verified + contradicted).</p>
      <Load l={l} what="claims">
        {(d) => (
          <>
            {(d.accuracy ?? []).length === 0 ? (
              <p className="muted">No claims recorded.</p>
            ) : (
              <Scroll label="Claim accuracy by agent">
                <table className="grid-table">
                  <thead>
                    <tr>
                      <th>Agent</th>
                      <th className="num">Verified</th>
                      <th className="num">Contradicted</th>
                      <th className="num">Unverifiable</th>
                      <th className="num">Accuracy</th>
                    </tr>
                  </thead>
                  <tbody>
                    {d.accuracy.map((a) => (
                      <tr key={a.agent}>
                        <th scope="row">{displayAgent(a.agent)}</th>
                        <td className="num">{a.verified}</td>
                        <td className="num">{a.contradicted}</td>
                        <td className="num">{a.unverifiable}</td>
                        <td className="num">{a.accuracy < 0 ? "nothing checkable" : pct(a.accuracy)}</td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </Scroll>
            )}
            <ClaimList claims={d.claims ?? []} />
          </>
        )}
      </Load>
    </section>
  );
}

function ClaimList({ claims }: { claims: Claim[] }) {
  const recent = [...claims].sort((a, b) => b.time.localeCompare(a.time)).slice(0, 100);
  if (recent.length === 0) return null;
  return (
    <details>
      <summary>Recent claims ({recent.length})</summary>
      <Scroll label="Recent claims">
        <table className="grid-table">
          <thead>
            <tr>
              <th>When</th>
              <th>Agent</th>
              <th>Kind</th>
              <th>Targets</th>
              <th>Verdict</th>
              <th>Why</th>
            </tr>
          </thead>
          <tbody>
            {recent.map((c) => (
              <tr key={c.id}>
                <td>{when(c.time)}</td>
                <td>{displayAgent(c.agent)}</td>
                <td>{c.kind}</td>
                <td>{c.targets?.join(", ") || "–"}</td>
                <td>
                  <StatusBadge status={c.state} />
                </td>
                <td className="wrap small">{c.results?.map((r) => `${r.target}: ${r.state} (${r.reason})`).join("; ") || "–"}</td>
              </tr>
            ))}
          </tbody>
        </table>
      </Scroll>
    </details>
  );
}

export function Calibration() {
  useAliases(); // re-render when a local agent alias changes
  const [range] = useTimeRange();
  const [span, setSpan] = useParam("span");
  // Calibration is scored over 7 or 30 days (or all history), so the
  // global range maps to the nearest of those.
  const fit = nearest(range, ["7d", "30d"] as const);
  const win = span === "all" ? "all" : fit;
  const l = useLoad(() => uiApi.calibration(win), [win], 60000);
  return (
    <section aria-labelledby="cal-h">
      <div className="page-head">
        <p className="caption eyebrow">Behaviour · how the agents work together</p>
        <h1 id="cal-h">Calibration and claims</h1>
        <p className="muted">How well agents' stated confidence predicts outcomes. swarmwatch publishes these scores; it never routes on them.</p>
        <p className="small muted">
          {win === "all" ? "Scored over all history." : `Scored over the ${labelOf(fit).toLowerCase()}${fit !== range ? " (the nearest window calibration supports)" : ""}.`}{" "}
          <button type="button" className="link-btn" onClick={() => setSpan(win === "all" ? null : "all")}>
            {win === "all" ? "Use the time range" : "Use all history"}
          </button>
        </p>
      </div>
      <Load l={l} what="calibration">
        {(d) => (
          <>
            <p className="small muted">Cells need at least {d.min_n} outcomes; below that they fall back to agent × model, then agent.</p>
            <section aria-labelledby="live-h" className="series-block">
              <h2 id="live-h">
                Live <span className="muted small">outcomes measured here</span>
              </h2>
              <SeriesView s={d.series.live} name="live" minN={d.min_n} />
            </section>
            <section aria-labelledby="off-h" className="series-block">
              <h2 id="off-h">
                Offline <span className="muted small">benchmark priors, kept separate</span>
              </h2>
              <SeriesView s={d.series.offline} name="offline" minN={d.min_n} />
            </section>
          </>
        )}
      </Load>
      <Claims />
    </section>
  );
}
