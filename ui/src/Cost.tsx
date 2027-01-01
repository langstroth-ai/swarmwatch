// Cost views (DESIGN.md §8–9): plan-window gauges with forecast, spend per
// day stacked by billing model, and the ledger grouped by account, agent,
// model, host or cost centre. API-equivalent value is shown apart and
// never added to spend.
import { useState } from "react";
import { costApi, type CostDimension, type CostGroup, type CostReport, type PlanWindowStatus } from "./api";
import { useLoad, useParam, useTimeRange } from "./hooks";
import { fromOf, type Range } from "./range";
import { Badge, Load, Meter, Scroll, Seg, type Tone } from "./ui";
import { money, pct, rel, usd, when } from "./format";
import { ConnectHint, EnableHint } from "./firstrun";

function windowTone(w: PlanWindowStatus): Tone {
  if (w.forecast.exhausts_before_reset || w.used_ratio >= 0.95) return "bad";
  if (w.used_ratio >= 0.8) return "warn";
  return "ok";
}

function PlanWindows() {
  const l = useLoad(() => costApi.planWindows(), [], 30000);
  return (
    <section aria-labelledby="pw-h">
      <h2 id="pw-h">Plan windows</h2>
      <Load l={l} what="plan windows">
        {(ws) =>
          ws.length === 0 ? (
            <>
              <p className="muted">No plan windows yet. Copilot credits need an allowance in the cost config.</p>
              <EnableHint
                e={{
                  text: "Forward Claude Code plan windows: add this status line to ~/.claude/settings.json",
                  command: `"statusLine": {"type": "command", "command": "swarmwatch statusline"}`,
                }}
              />
            </>
          ) : (
            <ul className="windows">
              {ws.map((w, i) => {
                const name = `${w.plan || w.account || "plan"} · ${w.window}`;
                const tone = windowTone(w);
                return (
                  <li key={i} className="window-card">
                    <div className="window-head">
                      <strong>{name}</strong>
                      <Badge tone={tone} label={pct(w.used_ratio)} />
                    </div>
                    <Meter ratio={w.used_ratio} label={`${name} used`} tone={tone} />
                    <p className="small">
                      {w.unit === "percent" ? pct(w.used_ratio) : `${w.used.toFixed(1)} of ${w.limit.toFixed(0)} ${w.unit}`}
                      {w.resets_at ? ` · resets ${rel(w.resets_at)} (${when(w.resets_at)})` : ""}
                    </p>
                    <p className="small muted">
                      {w.forecast.samples < 2
                        ? "Forecast: not enough samples yet."
                        : w.forecast.exhausts_before_reset
                          ? `Forecast: runs out ${rel(w.forecast.exhaust_at)}, before it resets.`
                          : w.forecast.burn_per_hour > 0
                            ? `Forecast: burning ${pct(w.forecast.burn_per_hour, 1)}/h; lasts until reset.`
                            : "Forecast: not burning."}{" "}
                      Source: {w.source}, observed {rel(w.observed)}.
                    </p>
                  </li>
                );
              })}
            </ul>
          )
        }
      </Load>
    </section>
  );
}

const billingModels = ["metered", "subscription", "compute"] as const;
const bmLabel: Record<string, string> = { metered: "Metered API", subscription: "Subscription (amortised)", compute: "Compute (energy)" };

function groupSpend(g: CostGroup, bm: string): number {
  if (bm === "metered") return g.metered_usd;
  if (bm === "compute") return g.compute_usd;
  return g.subscription_effective_usd;
}

/** DailyStack is spend per day stacked by billing model, with a table. */
function DailyStack({ rep }: { rep: CostReport }) {
  const [asTable, setAsTable] = useState(false);
  const days = new Map<string, Record<string, number>>();
  for (const g of rep.groups) {
    const d = g.key.day ?? "?";
    const row = days.get(d) ?? {};
    for (const bm of billingModels) row[bm] = (row[bm] ?? 0) + groupSpend(g, bm);
    days.set(d, row);
  }
  const list = [...days.entries()].sort((a, b) => a[0].localeCompare(b[0]));
  if (list.length === 0) return <p className="muted">No ledger rows in this window.</p>;
  const maxV = Math.max(0.0001, ...list.map(([, r]) => billingModels.reduce((a, bm) => a + r[bm], 0)));
  const W = 640;
  const H = 180;
  const left = 44;
  const bw = Math.max(4, Math.min(28, (W - left) / list.length - 4));
  const step = (W - left) / list.length;
  return (
    <figure className="chart">
      <div className="chart-head">
        <ul className="legend-list" aria-label="Billing models">
          {billingModels.map((bm, i) => (
            <li key={bm}>
              <span className={`key-swatch series-${i + 1}`} aria-hidden="true" /> {bmLabel[bm]}
            </li>
          ))}
        </ul>
        <button type="button" className="link-btn" aria-pressed={asTable} onClick={() => setAsTable(!asTable)}>
          {asTable ? "Show chart" : "Show table"}
        </button>
      </div>
      {asTable ? (
        <Scroll label="Spend per day">
          <table className="grid-table">
            <thead>
              <tr>
                <th>Day</th>
                {billingModels.map((bm) => (
                  <th key={bm} className="num">
                    {bmLabel[bm]}
                  </th>
                ))}
              </tr>
            </thead>
            <tbody>
              {list.map(([d, r]) => (
                <tr key={d}>
                  <td>{d}</td>
                  {billingModels.map((bm) => (
                    <td key={bm} className="num">
                      {money(r[bm])}
                    </td>
                  ))}
                </tr>
              ))}
            </tbody>
          </table>
        </Scroll>
      ) : (
        <svg viewBox={`0 0 ${W} ${H + 20}`} role="img" aria-label={`Spend per day for ${list.length} days, stacked by billing model`}>
          {[0, 0.5, 1].map((f) => (
            <g key={f}>
              <line x1={left} x2={W} y1={H - f * H} y2={H - f * H} className={f === 0 ? "baseline" : "grid"} />
              <text x={left - 4} y={H - f * H + 4} textAnchor="end" className="axis">
                {money(f * maxV)}
              </text>
            </g>
          ))}
          {list.map(([d, r], i) => {
            let y = H;
            const x = left + i * step + (step - bw) / 2;
            return (
              <g key={d}>
                {billingModels.map((bm, si) => {
                  const h = (r[bm] / maxV) * H;
                  if (h <= 0) return null;
                  y -= h;
                  return (
                    <rect key={bm} x={x} y={y} width={bw} height={Math.max(0, h - 1)} rx={2} className={`series-${si + 1}`}>
                      <title>{`${d} · ${bmLabel[bm]}: ${money(r[bm])}`}</title>
                    </rect>
                  );
                })}
                {(i === 0 || i === list.length - 1 || list.length <= 8) && (
                  <text x={x + bw / 2} y={H + 14} textAnchor="middle" className="axis">
                    {d.slice(5)}
                  </text>
                )}
              </g>
            );
          })}
        </svg>
      )}
    </figure>
  );
}

const dims: { value: CostDimension; label: string }[] = [
  { value: "billing_account", label: "Account" },
  { value: "agent", label: "Agent" },
  { value: "model", label: "Model" },
  { value: "cost_center", label: "Cost centre" },
  { value: "host", label: "Host" },
  { value: "runtime", label: "Runtime" },
];

function Breakdown({ win }: { win: Range }) {
  const [by, setBy] = useParam("by");
  const dim = dims.find((d) => d.value === by)?.value ?? "billing_account";
  const setDim = (d: CostDimension) => setBy(d === "billing_account" ? null : d);
  const l = useLoad(() => costApi.report([dim], fromOf(win)), [dim, win], 60000);
  return (
    <section aria-labelledby="bd-h">
      <h2 id="bd-h">Ledger breakdown</h2>
      <Seg label="Group by" value={dim} onChange={setDim} options={dims} />
      <Load l={l} what="the breakdown">
        {(rep) =>
          rep.groups.length === 0 ? (
            <div className="empty-state">
              <p className="muted">No ledger rows in this window: nothing has been priced yet. Rows appear as connected agents make model calls.</p>
              <ConnectHint />
            </div>
          ) : (
          <Scroll label="Ledger breakdown">
            <table className="grid-table">
              <thead>
                <tr>
                  <th>{dims.find((d) => d.value === dim)?.label}</th>
                  <th className="num">Spend</th>
                  <th className="num">Metered</th>
                  <th className="num">Subscription</th>
                  <th className="num">Compute</th>
                  <th className="num">kWh</th>
                  <th className="num">Calls</th>
                  <th className="num">API-equivalent (not spend)</th>
                  <th className="num">Runtime estimate Δ</th>
                </tr>
              </thead>
              <tbody>
                {[...rep.groups]
                  .sort((a, b) => b.spend_usd - a.spend_usd)
                  .map((g, i) => (
                    <tr key={i}>
                      <th scope="row">{g.key[dim] || "(unattributed)"}</th>
                      <td className="num">{money(g.spend_usd)}</td>
                      <td className="num">{money(g.metered_usd)}</td>
                      <td className="num">{money(g.subscription_effective_usd)}</td>
                      <td className="num">{money(g.compute_usd)}</td>
                      <td className="num">{g.kwh ? g.kwh.toFixed(3) : "–"}</td>
                      <td className="num">
                        {g.calls}
                        {g.unpriced_calls ? <span className="muted small"> ({g.unpriced_calls} unpriced)</span> : null}
                      </td>
                      <td className="num">{usd(g.api_equivalent_usd)}</td>
                      <td className="num">{g.estimate_delta_usd ? usd(Math.abs(g.estimate_delta_usd)) : "–"}</td>
                    </tr>
                  ))}
              </tbody>
            </table>
          </Scroll>
          )
        }
      </Load>
    </section>
  );
}

export function Cost() {
  const [win] = useTimeRange();
  const l = useLoad(() => costApi.report(["day", "billing_model"], fromOf(win)), [win], 60000);
  return (
    <section aria-labelledby="cost-h">
      <div className="page-head">
        <h1 id="cost-h">Cost</h1>
        <p className="muted">Spend is metered + compute + amortised subscription. API-equivalent value is what subscription usage would cost at list price; it is never added to spend.</p>
      </div>
      <PlanWindows />
      <Load l={l} what="cost">
        {(rep) => {
          const priced = rep.groups.length > 0 || rep.totals.calls > 0;
          const amount = (v: number) => (priced ? money(v) : "–");
          return (
          <>
            {/* "–": nothing priced in the window; "$0.00": priced, and zero. */}
            <dl className="stats">
              <div>
                <dt>Spend</dt>
                <dd>{amount(rep.totals.spend_usd)}</dd>
              </div>
              <div>
                <dt>Metered</dt>
                <dd>{amount(rep.totals.metered_usd)}</dd>
              </div>
              <div>
                <dt>Subscription</dt>
                <dd>{amount(rep.totals.subscription_effective_usd)}</dd>
              </div>
              <div>
                <dt>Compute</dt>
                <dd>
                  {amount(rep.totals.compute_usd)} <span className="muted small">{rep.totals.kwh ? `${rep.totals.kwh.toFixed(2)} kWh` : ""}</span>
                </dd>
              </div>
              <div>
                <dt>API-equivalent (not spend)</dt>
                <dd>{amount(rep.totals.api_equivalent_usd)}</dd>
              </div>
              <div>
                <dt>Unpriced calls</dt>
                <dd>{priced ? rep.totals.unpriced_calls : "–"}</dd>
              </div>
            </dl>
            <h2>Spend per day</h2>
            <DailyStack rep={rep} />
            {rep.subscriptions.length > 0 && (
              <>
                <h2>Is the subscription worth it?</h2>
                <Scroll label="Subscriptions">
                  <table className="grid-table">
                    <thead>
                      <tr>
                        <th>Account</th>
                        <th>Plan</th>
                        <th className="num">Amortised price</th>
                        <th className="num">Allocated to usage</th>
                        <th className="num">API-equivalent value</th>
                        <th className="num">Value ratio</th>
                      </tr>
                    </thead>
                    <tbody>
                      {rep.subscriptions.map((s) => (
                        <tr key={s.account_id}>
                          <th scope="row">{s.account}</th>
                          <td>{s.plan}</td>
                          <td className="num">{money(s.amortised_usd)}</td>
                          <td className="num">{money(s.allocated_usd)}</td>
                          <td className="num">{money(s.api_equivalent_usd)}</td>
                          <td className="num">{s.value_ratio ? `${s.value_ratio.toFixed(1)}×` : "–"}</td>
                        </tr>
                      ))}
                    </tbody>
                  </table>
                </Scroll>
              </>
            )}
            {rep.idle.length > 0 && (
              <p className="small muted">
                Idle energy (kept apart, not spread over turns):{" "}
                {rep.idle.map((b) => `${b.host} ${b.kwh.toFixed(2)} kWh ${money(b.usd)}`).join("; ")}
              </p>
            )}
          </>
          );
        }}
      </Load>
      <Breakdown win={win} />
    </section>
  );
}
