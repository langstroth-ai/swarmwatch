// Header tools shared by every page: the time range, the Live/Pause chip,
// Connect, help and the theme. Menus use the browser's popover (light
// dismiss, Escape, focus return) rather than custom overlays.
import { useSyncExternalStore } from "react";
import { ago, clockState, setLive, watchClock } from "./clock";
import { useTimeRange } from "./hooks";
import { isRange, labelOf, ranges } from "./range";
import { nextTheme, setTheme, useTheme, type Theme } from "./theme";
import { Badge } from "./ui";
import { grpcFlag, httpFlag, ReachNote, useSetup } from "./firstrun";
import type { Setup } from "./api";
import { clock } from "./format";

export function RangePicker() {
  const [r, setR] = useTimeRange();
  return (
    <label className="range">
      <span className="sr-only">Time range</span>
      <select value={r} onChange={(e) => isRange(e.target.value) && setR(e.target.value)}>
        {ranges.map((x) => (
          <option key={x} value={x}>
            {labelOf(x)}
          </option>
        ))}
      </select>
    </label>
  );
}

function useClock() {
  return useSyncExternalStore(watchClock, clockState, clockState);
}

/** LiveChip says how fresh the data is and pauses or resumes every page. */
export function LiveChip() {
  const c = useClock();
  const when = c.freshAt ? clock(new Date(c.freshAt).toISOString()) : "";
  return (
    <button
      type="button"
      className={`live ${c.live ? "live-on" : "live-off"}`}
      aria-pressed={!c.live}
      title={c.live ? "Pause live updates on every page" : "Resume live updates"}
      onClick={() => setLive(!c.live)}
    >
      <span aria-hidden="true" className="live-mark">
        {c.live ? "●" : ""}
      </span>
      {c.live ? (
        <>
          Live <span className="live-age">· {ago(c.freshAt)}</span>
        </>
      ) : (
        <>Paused{when && <span className="live-age"> · data from {when}</span>}</>
      )}
      <span className="sr-only">{c.live ? ". Pause" : ". Resume"}</span>
    </button>
  );
}

const themeIcon: Record<Theme, string> = { auto: "◐", light: "☀︎", dark: "☾" };
const themeName: Record<Theme, string> = { auto: "Auto", light: "Light", dark: "Dark" };

/** ThemeButton cycles Auto → Light → Dark; the choice stays in this browser. */
export function ThemeButton() {
  const t = useTheme();
  const n = nextTheme(t);
  return (
    <button
      type="button"
      className="tool-btn"
      onClick={() => setTheme(n)}
      aria-label={`Theme: ${themeName[t]}. Switch to ${themeName[n]}`}
      title={`Theme: ${themeName[t]} (switch to ${themeName[n]})`}
    >
      <span aria-hidden="true">{themeIcon[t]}</span>
    </button>
  );
}

/** connectMenuCommands: the one command per runtime, pointed at this server's receivers. */
export function connectMenuCommands(s: Setup | null): { name: string; cmd: string }[] {
  const g = grpcFlag(s);
  const h = httpFlag(s);
  return [
    { name: "Claude Code", cmd: `eval "$(swarmwatch env${g} claude-code)"` },
    { name: "Copilot CLI", cmd: `eval "$(swarmwatch env${h} copilot-cli)"` },
    { name: "Gemini CLI", cmd: `eval "$(swarmwatch env${g} gemini-cli)"` },
    { name: "Codex", cmd: `swarmwatch env${h} -codex-config ~/.codex/config.toml -write codex` },
  ];
}

/** ConnectMenu shows the one command that points each runtime here. */
export function ConnectMenu() {
  const setup = useSetup();
  const runtimes = connectMenuCommands(setup);
  return (
    <>
      <button type="button" className="tool-btn" popoverTarget="connect-menu" aria-label="Connect an agent" title="Connect an agent">
        <span aria-hidden="true">＋</span>
        <span className="tool-label"> Connect</span>
      </button>
      <div id="connect-menu" popover="auto" className="pop" role="dialog" aria-labelledby="connect-menu-h">
        <h2 id="connect-menu-h">Connect an agent</h2>
        <p className="small">In the shell that starts the agent, turn on its telemetry and point it here, then run the agent as usual:</p>
        <dl className="cmds">
          {runtimes.map((r) => (
            <div key={r.name}>
              <dt>{r.name}</dt>
              <dd>
                <code>{r.cmd}</code>
              </dd>
            </div>
          ))}
        </dl>
        <ReachNote s={setup} />
        {setup?.ingest_token && (
          <p className="small">
            This server requires an ingest token: send it with <code>OTEL_EXPORTER_OTLP_HEADERS</code>.
          </p>
        )}
        <p className="small muted">
          Prompts, replies and tool input are never captured. <code>swarmwatch help agents</code> has the details.
        </p>
      </div>
    </>
  );
}

/** HelpMenu explains the status colours, the shared controls and where to read more. */
export function HelpMenu() {
  return (
    <>
      <button type="button" className="tool-btn" popoverTarget="help-menu" aria-label="Help" title="Help">
        <span aria-hidden="true">?</span>
      </button>
      <div id="help-menu" popover="auto" className="pop" role="dialog" aria-labelledby="help-menu-h">
        <h2 id="help-menu-h">Reading swarmwatch</h2>
        <ul className="plain legend-help">
          <li>
            <Badge tone="ok" /> working as expected
          </li>
          <li>
            <Badge tone="warn" /> worth a look soon
          </li>
          <li>
            <Badge tone="bad" /> needs attention now
          </li>
          <li>
            <Badge tone="unknown" /> nothing reported yet
          </li>
        </ul>
        <p className="small">Every status has a symbol as well as a colour. The time range and Live/Pause apply to every page, and the address keeps the view, so a copied link opens the same thing.</p>
        <p className="small muted">
          On the command line: <code>swarmwatch help quickstart</code>, <code>swarmwatch help agents</code>, <code>swarmwatch help troubleshooting</code>.
        </p>
      </div>
    </>
  );
}
