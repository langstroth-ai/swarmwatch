// The inspection home page (bee-inspired-design §16, §22 E3): eight tiles
// in a fixed order answering "is the colony OK?", each linking to its deep
// view. On an empty database a welcome panel takes their place until the
// first run arrives.
import { useEffect, useState } from "react";
import { uiApi, type InspectionTile, type OutcomeRow } from "./api";
import { EnableHint, useNewestRoot, Welcome } from "./firstrun";
import { useLoad, useTimeRange } from "./hooks";
import { Badge, Load, Sparkline, type Tone } from "./ui";
import { when } from "./format";
import { displayAgent, useAliases } from "./aliases";

const cellLabel: Record<string, string> = {
  success: "success",
  error: "error",
  empty: "empty",
  refused: "refused",
  abandoned: "abandoned",
  timeout: "timeout",
  open: "in flight",
  stale: "open, no recent activity (abandoned?)",
  unknown: "unclassified",
};

// Cell glyphs keep the grid readable without colour: every outcome,
// success included, has one.
const cellGlyph: Record<string, string> = {
  success: "·",
  error: "✕",
  empty: "∅",
  refused: "⊘",
  abandoned: "…",
  timeout: "⌛",
  open: "◦",
  stale: "◌",
  unknown: "?",
};

// Each tile is headed by a short plain noun phrase saying what it measures,
// with the question it answers as a one-line subtitle. The bee word is a
// small caption only where it adds meaning (the outcome grid reads like a
// brood frame; stores means budget and headroom).
const beeCaption: Record<string, string> = {
  brood: "brood pattern",
  stores: "stores",
};

function BroodGrid({ rows }: { rows: OutcomeRow[] }) {
  if (rows.length === 0) return null;
  const shown = rows.slice(0, 6);
  return (
    <div className="brood" aria-label="Recent outcomes per agent, oldest first">
      {shown.map((r) => (
        <div className="brood-row" key={r.agent}>
          <span className="brood-agent" title={r.agent}>
            {displayAgent(r.agent)}
          </span>
          <span className="brood-cells" role="img" aria-label={`${displayAgent(r.agent)}: ${r.failed} of ${r.total} finished turns failed`}>
            {r.cells.map((c, i) => (
              <span key={i} className={`cell cell-${c}`} title={cellLabel[c] ?? c}>
                {cellGlyph[c] ?? "?"}
              </span>
            ))}
          </span>
        </div>
      ))}
      {rows.length > shown.length && <p className="muted small">+{rows.length - shown.length} more agents</p>}
    </div>
  );
}

function TileCard({ t, index }: { t: InspectionTile; index: number }) {
  const tone = t.status as Tone;
  return (
    <li className={`tile tile-${tone}`}>
      <a className="tile-link" href={t.link} aria-describedby={`tile-${t.key}-reason`}>
        <div className="tile-head">
          <span className="tile-num" aria-hidden="true">
            {index + 1}
          </span>
          <h3>
            {t.title}
            {beeCaption[t.key] && <span className="caption">{beeCaption[t.key]}</span>}
          </h3>
          <Badge tone={tone} label={t.badge} />
        </div>
        <p className="tile-question muted small">{t.question}</p>
        <p className="tile-reason" id={`tile-${t.key}-reason`}>
          {t.reason}
        </p>
      </a>
      {t.enable && <EnableHint e={t.enable} />}
      {t.series && (
        <div className="tile-spark">
          <Sparkline values={t.series} label={`Turns per hour, last 24 hours: ${t.series.reduce((a, b) => a + b, 0)} total`} />
          <span className="muted small">turns/h, 24 h</span>
        </div>
      )}
      {t.grid && <BroodGrid rows={t.grid} />}
      {t.facts && t.facts.length > 0 && (
        <details className="tile-facts">
          <summary>Readings</summary>
          <dl>
            {t.facts.map((f) => (
              <div key={f.label}>
                <dt>{f.label}</dt>
                <dd>{f.value}</dd>
              </div>
            ))}
          </dl>
        </details>
      )}
    </li>
  );
}

const overall: Record<string, string> = {
  ok: "Everything looks healthy.",
  warn: "Something needs watching.",
  bad: "Something needs attention now.",
  unknown: "Not enough data to judge yet.",
};

export function Inspection() {
  useAliases(); // re-render when a local agent alias changes
  const first = useNewestRoot();
  const [hidden, setHidden] = useState(false);
  // An empty database shows the welcome panel instead of eight "No data"
  // tiles; once the first run arrives the panel links to it and the tiles
  // appear below.
  const welcome = first.loaded && !first.failed && !first.hadRuns && !hidden;
  const tiles = first.loaded && (first.failed || first.hadRuns || first.run != null);
  const [range] = useTimeRange();
  const l = useLoad(() => uiApi.inspection(range), [range], 15000);
  const arrived = !first.hadRuns ? first.run?.id : undefined;
  const { reload } = l;
  useEffect(() => {
    if (arrived) reload(); // the first run is in: judge it now, not on the next poll
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [arrived]);
  return (
    <section aria-labelledby="insp-h">
      <div className="page-head">
        <h1 id="insp-h">
          Overview <span className="caption">inspection</span>
        </h1>
        <p className="muted">Is everything OK? Eight checks in a fixed order, like a hive inspection. Each opens its view.</p>
      </div>
      {welcome && <Welcome first={first.run} onDismiss={() => setHidden(true)} />}
      {tiles && <Load l={l} what="the inspection">
        {(d) => (
          <>
            <p className="overall" aria-live="polite">
              <Badge tone={d.status as Tone} /> {overall[d.status]}{" "}
              <span className="muted small">
                as of {when(d.at)} · window {d.window}
              </span>
            </p>
            <ol className="tiles">
              {d.tiles.map((t, i) => (
                <TileCard key={t.key} t={t} index={i} />
              ))}
            </ol>
          </>
        )}
      </Load>}
    </section>
  );
}
