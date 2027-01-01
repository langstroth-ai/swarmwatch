// Alerts (DESIGN.md §10): active, recently resolved, and the transition
// history.
import { alertsApi, uiApi, type Alert } from "./api";
import { useLoad } from "./hooks";
import { Badge, Load, Scroll, type Tone } from "./ui";
import { rel, when } from "./format";
import { displayAgent, useAliases } from "./aliases";

function tone(a: { state: string; severity: string }): Tone {
  if (a.state === "resolved") return "ok";
  if (a.state === "pending") return "warn";
  return a.severity === "critical" ? "bad" : "warn";
}

const enc = encodeURIComponent;

/**
 * subjectLink is where an alert label points: its run, agent, endpoint,
 * host or plan. Labels with no view of their own (runtime, signal) get none.
 */
export function subjectLink(key: string, value: string, all: Record<string, string>): string | null {
  if (!value) return null;
  switch (key) {
    case "run_id":
      return all.root_id && all.root_id !== value ? `#/runs/${enc(all.root_id)}/${enc(value)}` : `#/runs/${enc(value)}`;
    case "root_id":
      return `#/runs/${enc(value)}`;
    case "agent":
      return `#/agents?agent=${enc(value)}`;
    case "endpoint":
      return `#/health?endpoint=${enc(value)}`;
    case "host":
      return `#/hosts?host=${enc(value)}`;
    case "plan":
      return "#/cost";
  }
  return null;
}

/** Labels shows an alert's labels as chips, each linking to its subject. */
export function Labels({ labels }: { labels?: Record<string, string> }) {
  const entries = Object.entries(labels ?? {}).filter(([, v]) => v !== "");
  if (entries.length === 0) return <>–</>;
  return (
    <ul className="chips">
      {entries.map(([k, v]) => {
        const href = subjectLink(k, v, labels ?? {});
        const text = (
          <>
            <span className="chip-key">{k}</span> {k === "agent" ? displayAgent(v) : v}
          </>
        );
        return <li key={k}>{href ? <a className="chip" href={href}>{text}</a> : <span className="chip">{text}</span>}</li>;
      })}
    </ul>
  );
}

function AlertTable({ list, caption }: { list: Alert[]; caption: string }) {
  return (
    <Scroll label={caption}>
      <table className="grid-table">
        <caption className="sr-only">{caption}</caption>
        <thead>
          <tr>
            <th>State</th>
            <th>Rule</th>
            <th>Summary</th>
            <th>Labels</th>
            <th>Since</th>
            <th>Resolved</th>
          </tr>
        </thead>
        <tbody>
          {list.map((a) => (
            <tr key={a.id}>
              <td>
                <Badge tone={tone(a)} label={`${a.state}${a.state === "firing" ? ` · ${a.severity}` : ""}`} />
              </td>
              <td>{a.rule}</td>
              <td className="wrap">{a.summary}</td>
              <td className="wrap small">
                <Labels labels={a.labels} />
              </td>
              <td title={when(a.since)}>{rel(a.since)}</td>
              <td>{a.resolved ? rel(a.resolved) : "–"}</td>
            </tr>
          ))}
        </tbody>
      </table>
    </Scroll>
  );
}

export function Alerts() {
  useAliases(); // re-render when a local agent alias changes
  const all = useLoad(() => uiApi.alertsAll(), [], 15000);
  const hist = useLoad(() => alertsApi.history(200).then((h) => h ?? []), [], 30000);
  return (
    <section aria-labelledby="alerts-h">
      <div className="page-head">
        <h1 id="alerts-h">Alerts</h1>
        <p className="muted">Rules are evaluated on a ticker against the store; notifiers and Prometheus rule export are set in the alert config.</p>
      </div>
      <Load l={all} what="alerts">
        {(list) => {
          const active = list.filter((a) => a.state !== "resolved");
          const resolved = list.filter((a) => a.state === "resolved");
          return (
            <>
              <h2>Active ({active.length})</h2>
              {active.length === 0 ? <p><Badge tone="ok" label="quiet" /> No alerts firing or pending.</p> : <AlertTable list={active} caption="Active alerts" />}
              {resolved.length > 0 && (
                <>
                  <h2>Resolved</h2>
                  <AlertTable list={resolved} caption="Resolved alerts" />
                </>
              )}
            </>
          );
        }}
      </Load>
      <h2>History</h2>
      <Load l={hist} what="alert history">
        {(h) =>
          h.length === 0 ? (
            <p className="muted">No transitions yet.</p>
          ) : (
            <Scroll label="Alert history">
              <table className="grid-table">
                <thead>
                  <tr>
                    <th>When</th>
                    <th>Became</th>
                    <th>Rule</th>
                    <th>Summary</th>
                  </tr>
                </thead>
                <tbody>
                  {h.map((t, i) => (
                    <tr key={i}>
                      <td>{when(t.at)}</td>
                      <td>
                        <Badge tone={tone(t)} label={t.state} />
                      </td>
                      <td>{t.rule}</td>
                      <td className="wrap">{t.summary}</td>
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
