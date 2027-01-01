// Inference health per endpoint (DESIGN.md §6.2, §9) with the
// turn-latency overlay, and the hosts list.
import { uiApi, type CallStats, type EndpointView, type HostView } from "./api";
import { useLoad, useParam, useTimeRange } from "./hooks";
import { Badge, focusRef, Load, StatusBadge } from "./ui";
import { clock, ms, num, pct, rel, since, tokens } from "./format";
import { displayAgent, useAliases } from "./aliases";
import { EnableHint } from "./firstrun";

interface Series {
  name: string;
  slot: number; // categorical slot (fixed per series)
  points: { t: number; v: number; tip?: string }[];
  dots?: boolean;
}

/**
 * TimeChart plots series sharing one y unit on a shared time domain, so
 * stacked charts line up vertically (no dual axes).
 */
function TimeChart({ series, domain, unit, label, yMax }: { series: Series[]; domain: [number, number]; unit: (v: number) => string; label: string; yMax?: number }) {
  const W = 640;
  const H = 120;
  const left = 52;
  const [t0, t1] = domain;
  const vmax = yMax ?? Math.max(1e-9, ...series.flatMap((s) => s.points.map((p) => p.v)));
  const x = (t: number) => left + ((t - t0) / Math.max(1, t1 - t0)) * (W - left - 6);
  const y = (v: number) => H - (Math.max(0, v) / vmax) * (H - 8);
  const any = series.some((s) => s.points.length > 0);
  return (
    <figure className="chart">
      {series.length > 1 && (
        <ul className="legend-list" aria-hidden="true">
          {series.map((s) => (
            <li key={s.name}>
              <span className={`key-swatch series-${s.slot}`} /> {s.name}
            </li>
          ))}
        </ul>
      )}
      <svg viewBox={`0 0 ${W} ${H + 18}`} role="img" aria-label={label}>
        {[0, 0.5, 1].map((f) => (
          <g key={f}>
            <line x1={left} x2={W} y1={y(f * vmax)} y2={y(f * vmax)} className={f === 0 ? "baseline" : "grid"} />
            <text x={left - 4} y={y(f * vmax) + 4} textAnchor="end" className="axis">
              {unit(f * vmax)}
            </text>
          </g>
        ))}
        <text x={left} y={H + 14} className="axis">
          {clock(new Date(t0).toISOString())}
        </text>
        <text x={W - 6} y={H + 14} textAnchor="end" className="axis">
          {clock(new Date(t1).toISOString())}
        </text>
        {!any && (
          <text x={(W + left) / 2} y={H / 2} textAnchor="middle" className="axis">
            no samples in window
          </text>
        )}
        {series.map((s) =>
          s.dots ? (
            <g key={s.name}>
              {s.points.map((p, i) => (
                <circle key={i} cx={x(p.t)} cy={y(p.v)} r={4} className={`dot series-${s.slot}`}>
                  <title>{p.tip ?? `${s.name}: ${unit(p.v)}`}</title>
                </circle>
              ))}
            </g>
          ) : (
            <g key={s.name}>
              <polyline
                className={`line stroke-${s.slot}`}
                points={s.points.map((p) => `${x(p.t)},${y(p.v)}`).join(" ")}
                fill="none"
              />
              {s.points.length === 1 && <circle cx={x(s.points[0].t)} cy={y(s.points[0].v)} r={4} className={`dot series-${s.slot}`} />}
              {s.points.map((p, i) => (
                <circle key={i} cx={x(p.t)} cy={y(p.v)} r={8} className="hit">
                  <title>{`${clock(new Date(p.t).toISOString())} · ${s.name}: ${unit(p.v)}`}</title>
                </circle>
              ))}
            </g>
          ),
        )}
      </svg>
    </figure>
  );
}

function Readings({ e }: { e: EndpointView }) {
  const rows: [string, string][] = [];
  if (e.llamacpp) {
    const h = e.llamacpp;
    rows.push(
      ["Slots busy", h.total_slots ? `${h.busy_slots} / ${h.total_slots}` : "–"],
      ["Processing / deferred", `${num(h.requests_processing)} / ${num(h.requests_deferred)}`],
      ["Prompt tok/s", num(h.prompt_tokens_per_sec, 0)],
      ["Generation tok/s", num(h.gen_tokens_per_sec, 1)],
      ["Prefix-cache hit", pct(h.prefix_cache_hit_ratio)],
      ["Spec-decode acceptance", pct(h.spec_decode_acceptance)],
      ["Context pressure", pct(h.context_pressure)],
    );
  } else if (e.vllm) {
    const h = e.vllm;
    rows.push(
      ["Running / waiting", `${num(h.requests_running)} / ${num(h.requests_waiting)}`],
      ["KV cache", pct(h.kv_cache_usage)],
      ["Prompt tok/s", num(h.prompt_tokens_per_sec, 0)],
      ["Generation tok/s", num(h.gen_tokens_per_sec, 1)],
      ["Prefix-cache hit", pct(h.prefix_cache_hit_ratio)],
      ["Spec-decode acceptance", pct(h.spec_decode_acceptance)],
      ["Mean TTFT / queue", `${ms(h.mean_ttft_ms)} / ${ms(h.mean_queue_ms)}`],
      ["Preemptions", num(h.preemptions)],
    );
  }
  rows.push(
    ["Turns served", String(e.turns.length)],
    ["Turn queue p50/p95", e.turn_queue_ms.n ? `${ms(e.turn_queue_ms.p50)} / ${ms(e.turn_queue_ms.p95)}` : "–"],
    ["Turn duration p50/p95", e.turn_duration_ms.n ? `${ms(e.turn_duration_ms.p50)} / ${ms(e.turn_duration_ms.p95)}` : "–"],
  );
  return (
    <dl className="readings">
      {rows.map(([k, v]) => (
        <div key={k}>
          <dt>{k}</dt>
          <dd>{v}</dd>
        </div>
      ))}
    </dl>
  );
}

function top(xs: { name: string; count: number }[], n = 3): string {
  if (xs.length === 0) return "–";
  const shown = xs.slice(0, n).map((x) => `${x.name} ${x.count}`);
  return xs.length > n ? `${shown.join(", ")} +${xs.length - n}` : shown.join(", ");
}

/** GatewayCalls shows the requests a gateway or proxy reported for an endpoint. */
export function GatewayCalls({ c }: { c: CallStats }) {
  const rows: [string, string][] = [
    ["Calls", c.failed ? `${c.calls} (${c.failed} failed)` : String(c.calls)],
    ["Tokens in / out", `${tokens(c.input_tokens)} / ${tokens(c.output_tokens)}`],
    ["TTFT p50/p95", c.ttft_ms.n ? `${ms(c.ttft_ms.p50)} / ${ms(c.ttft_ms.p95)}` : "–"],
    ["Duration p50/p95", c.duration_ms.n ? `${ms(c.duration_ms.p50)} / ${ms(c.duration_ms.p95)}` : "–"],
    ["Routes", top(c.routes)],
    ["Outcomes", top(c.outcomes)],
  ];
  const via = `${c.gateways.join(", ")}${c.workers.length ? ` · worker ${c.workers.join(", ")}` : ""}`;
  return (
    <>
      <h3>
        Calls through a gateway <span className="caption">{via}</span>
      </h3>
      <dl className="readings">
        {rows.map(([k, v]) => (
          <div key={k}>
            <dt>{k}</dt>
            <dd>{v}</dd>
          </div>
        ))}
      </dl>
      <details className="calls">
        <summary className="small">Latest {c.recent.length} calls</summary>
        <ul className="plain small calls-list">
          {c.recent.map((x) => (
            <li key={x.trace_id + x.span_id}>
              {x.failed ? <Badge tone="bad" label={x.outcome || "failed"} /> : null} <span className="num">{clock(x.start)}</span> ·{" "}
              {[x.route || x.operation, x.model, x.ttft_ms != null ? `TTFT ${ms(x.ttft_ms)}` : "", ms(x.duration_ms),
                x.input_tokens || x.output_tokens ? `${tokens(x.input_tokens ?? 0)} in / ${tokens(x.output_tokens ?? 0)} out` : "",
                x.retries ? `${x.retries} ${x.retries === 1 ? "retry" : "retries"}` : ""]
                .filter(Boolean)
                .join(" · ")}
            </li>
          ))}
        </ul>
      </details>
    </>
  );
}

function EndpointCard({ e, domain, focus }: { e: EndpointView; domain: [number, number]; focus: boolean }) {
  const ts = (iso: string) => Date.parse(iso);
  const s = e.series;
  const load: Series[] = [
    { name: "running", slot: 1, points: s.filter((p) => p.running >= 0).map((p) => ({ t: ts(p.at), v: p.running })) },
    { name: "waiting", slot: 2, points: s.filter((p) => p.waiting >= 0).map((p) => ({ t: ts(p.at), v: p.waiting })) },
  ].filter((x) => x.points.length > 0);
  const pressure = s.filter((p) => p.pressure >= 0).map((p) => ({ t: ts(p.at), v: p.pressure }));
  const turns = e.turns
    .filter((t) => t.duration_ms != null)
    .map((t) => ({ t: ts(t.start), v: t.duration_ms!, tip: `${displayAgent(t.agent)} · ${clock(t.start)} · ${ms(t.duration_ms)}${t.queue_ms != null ? ` (queued ${ms(t.queue_ms)})` : ""}` }));
  const gatewayOnly = e.profile === "gateway";
  const up =
    e.up === 1 ? (
      <Badge tone="ok" label="up" />
    ) : e.up === 0 ? (
      <Badge tone="bad" label="down" />
    ) : gatewayOnly ? null : (
      <Badge tone="unknown" label="not scraped" />
    );
  return (
    <li className={focus ? "panel row-focus" : "panel"} ref={focus ? focusRef : undefined}>
      <div className="window-head">
        <h2>
          {e.endpoint} <span className="muted small">{e.profile}</span>
        </h2>
        {up}
      </div>
      {gatewayOnly ? (
        <p className="muted small">Known only from a gateway's reports; not scraped.</p>
      ) : (
        <p className="muted small">{e.at ? `Last scrape ${rel(e.at)}` : "No scrape in window"}</p>
      )}
      {!gatewayOnly && <Readings e={e} />}
      {e.calls && <GatewayCalls c={e.calls} />}
      {load.length > 0 && <h3>Requests</h3>}
      {load.length > 0 && <TimeChart series={load} domain={domain} yMax={Math.max(2, ...load.flatMap((x) => x.points.map((p) => p.v)))} unit={(v) => v.toFixed(0)} label={`${e.endpoint} running and waiting requests over time`} />}
      {pressure.length > 0 && <h3>{e.profile === "vllm" ? "KV-cache usage" : "Context pressure"}</h3>}
      {pressure.length > 0 && (
        <TimeChart
          series={[{ name: "pressure", slot: 1, points: pressure }]}
          domain={domain}
          unit={(v) => pct(v)}
          yMax={1}
          label={`${e.endpoint} cache or context pressure over time`}
        />
      )}
      {gatewayOnly && turns.length === 0 ? null : <h3>Turn latency on this endpoint</h3>}
      {gatewayOnly && turns.length === 0 ? null : turns.length === 0 ? (
        <p className="muted small">
          No turns attributed to this endpoint in the window. A turn is attributed when its model calls carry{" "}
          <code>swarmwatch.inference.endpoint</code> (the scrape target name) or <code>server.address</code> and port matching the scrape URL.
        </p>
      ) : (
        <TimeChart
          series={[{ name: "turn duration", slot: 3, points: turns, dots: true }]}
          domain={domain}
          unit={(v) => ms(v)}
          label={`${turns.length} turns on ${e.endpoint}, duration by start time; same time axis as the charts above`}
        />
      )}
    </li>
  );
}

export function Health() {
  useAliases(); // re-render when a local agent alias changes
  const [win] = useTimeRange();
  const [focus] = useParam("endpoint");
  const l = useLoad(() => uiApi.inference(win), [win], 15000);
  return (
    <section aria-labelledby="health-h">
      <div className="page-head">
        <h1 id="health-h">Inference health</h1>
        <p className="muted">
          Per endpoint: load, cache and decoding readings from scraping, the calls a gateway reported for it, and how long the turns it
          served took.
        </p>
      </div>
      <Load l={l} what="inference health">
        {(d) =>
          d.endpoints.length === 0 ? (
            <div className="empty-state">
              <p className="muted">No inference endpoints scraped, and no gateway calls, in this window.</p>
              <EnableHint
                e={{
                  text: "Scrape a local model server (llama.cpp, vLLM, Ollama; check a URL first with swarmwatch scrape)",
                  command: "swarmwatch serve -scrape gpu0=http://127.0.0.1:8080/metrics,llamacpp",
                }}
              />
            </div>
          ) : (
            <ul className="endpoints">
              {d.endpoints.map((e) => (
                <EndpointCard key={e.endpoint + e.profile} e={e} focus={e.endpoint === focus} domain={[Date.parse(d.from), Date.parse(d.at)]} />
              ))}
            </ul>
          )
        }
      </Load>
    </section>
  );
}

/** Plain label for how a host's name was decided (display only). */
export function hostSourceLabel(s: HostView["source"]): string {
  switch (s) {
    case "sender":
      return "name from the sender";
    case "token":
      return "name from the ingest token";
    case "alias":
      return "name from an alias";
  }
  return "";
}

/** hostMatches reports whether a ?host= value names this row: its name, liveness id or one of its other names. */
export function hostMatches(h: HostView, name: string | null | undefined): boolean {
  if (!name) return false;
  const k = name.toLowerCase();
  return [h.host, h.host_id, ...(h.aliases ?? [])].some((n) => n.toLowerCase() === k);
}

function HostCard({ h, focus }: { h: HostView; focus: boolean }) {
  const state = !h.known ? (
    <Badge tone="unknown" label="no heartbeat" />
  ) : h.online ? (
    <Badge tone="ok" label="online" />
  ) : (
    <Badge tone="bad" label="offline" />
  );
  const facts: [string, string][] = [
    ["Last heartbeat", h.last_seen ? rel(h.last_seen) : "–"],
    ["Last run", h.last_run ? since(h.last_run) : "–"],
    ["Turns (24 h)", String(h.turns_24h)],
    ["Open turns", String(h.open_turns)],
  ];
  if (h.stalled) facts.push(["Stranded", String(h.stalled)]);
  return (
    <li className={focus ? "panel host-card row-focus" : "panel host-card"} ref={focus ? focusRef : undefined}>
      <div className="window-head">
        <h2>
          {h.host}
          {h.kind ? <span className="caption">{h.kind}</span> : null}
          {h.host_id !== h.host ? <span className="caption">id {h.host_id}</span> : null}
        </h2>
        {state}
      </div>
      {(h.source || (h.aliases && h.aliases.length > 0)) && (
        <p className="muted small host-names">
          {hostSourceLabel(h.source)}
          {h.source && h.aliases && h.aliases.length > 0 ? " · " : ""}
          {h.aliases && h.aliases.length > 0 ? `also seen as ${h.aliases.join(", ")}` : ""}
        </p>
      )}
      <dl className="readings">
        {facts.map(([k, v]) => (
          <div key={k}>
            <dt>{k}</dt>
            <dd>{v}</dd>
          </div>
        ))}
      </dl>
      <h3>Recent runs</h3>
      {h.runs.length === 0 ? (
        <p className="muted small">No runs named this host in the last 7 days.</p>
      ) : (
        <ul className="plain host-runs">
          {h.runs.map((r) => (
            <li key={r.id}>
              <StatusBadge status={r.status} />{" "}
              <a href={r.root_id === r.id ? `#/runs/${r.id}` : `#/runs/${r.root_id}/${r.id}`}>{displayAgent(r.agent)}</a>{" "}
              <span className="muted small">{since(r.start)}</span>
            </li>
          ))}
          {h.run_count > h.runs.length && (
            <li>
              <a href={`#/runs?host=${encodeURIComponent(h.host)}`}>All {h.run_count} runs on this host</a>
            </li>
          )}
        </ul>
      )}
      <h3>Inference endpoints</h3>
      {h.endpoints.length === 0 ? (
        <p className="muted small">None known on this host.</p>
      ) : (
        <ul className="plain">
          {h.endpoints.map((e) => (
            <li key={e}>
              <a href={`#/health?endpoint=${encodeURIComponent(e)}`}>{e}</a>
            </li>
          ))}
        </ul>
      )}
      {h.gateways && h.gateways.length > 0 && (
        <p className="small">
          Gateway{h.gateways.length > 1 ? "s" : ""} on this host:{" "}
          {h.gateways.map((g, i) => (
            <span key={g}>
              {i > 0 && ", "}
              {g}
            </span>
          ))}
        </p>
      )}
      {h.agents.length > 0 && (
        <p className="muted small">Agents (24 h): {h.agents.map((a) => displayAgent(a)).join(", ")}</p>
      )}
    </li>
  );
}

export function Hosts() {
  useAliases(); // re-render when a local agent alias changes
  const [focus] = useParam("host");
  const l = useLoad(() => uiApi.hosts(), [], 15000);
  return (
    <section aria-labelledby="hosts-h">
      <div className="page-head">
        <h1 id="hosts-h">Hosts</h1>
        <p className="muted">
          The machines agents ran on (named by the records, the sender's ingest token or an alias) and heartbeats, with the work and inference endpoints on each.
          Offline hosts are listed first.
        </p>
      </div>
      <Load l={l} what="hosts">
        {(d) =>
          d.hosts.length === 0 ? (
            <div className="empty-state">
              <p className="muted">No hosts known yet: no heartbeats, and no runs or turns naming a host.</p>
              <EnableHint
                e={{
                  text: "swarmwatch env and wrap stamp this machine's name on every run (default: the hostname); choose a friendlier one with",
                  command: 'export SWARMWATCH_HOST_NAME=my-laptop',
                }}
              />
            </div>
          ) : (
            <ul className="hosts">
              {d.hosts.map((h) => (
                <HostCard key={h.host} h={h} focus={hostMatches(h, focus)} />
              ))}
            </ul>
          )
        }
      </Load>
    </section>
  );
}
