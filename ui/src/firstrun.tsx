// First run and demo: the welcome panel shown on an empty database, the
// "Enable:" hints on views without data, copyable commands, and the demo
// ribbon. The commands are the existing CLI paths (env, wrap, statusline,
// scrape, ligus, demo); nothing here writes the user's config files.
import { useEffect, useRef, useState } from "react";
import { setupApi, type Enable, type RunSummary, type Setup } from "./api";
import { Seg } from "./ui";
import "./firstrun.css";

const defaultGRPC = "http://127.0.0.1:4317";
const defaultHTTP = "http://127.0.0.1:4318";

// A receiver URL goes into shell commands the user copies: only a plain
// http(s) URL whose host is a DNS name or an IP address and whose port is
// numeric is used. The server checks advertised URLs the same way; this
// guards against an older or misconfigured server.
const plainURL = /^https?:\/\/(\[[0-9A-Fa-f:.]+\]|[A-Za-z0-9](?:[A-Za-z0-9.-]{0,251}[A-Za-z0-9])?)(:[0-9]{1,5})?$/;

/** safeURL returns u when it is a plain receiver URL, else undefined. */
export function safeURL(u: string | undefined): string | undefined {
  return u && plainURL.test(u) ? u : undefined;
}

/** shellArg quotes a value for a POSIX shell unless it is plainly safe. */
export function shellArg(v: string): string {
  return /^[A-Za-z0-9_./:@\[\]=-]+$/.test(v) ? v : `'${v.replace(/'/g, `'\\''`)}'`;
}

/** grpcURL and httpURL are the endpoints senders use (older servers: http:// + listen address). */
export function grpcURL(s: Setup | null): string | undefined {
  return safeURL(s?.otlp_grpc_url) || safeURL(s?.otlp_grpc ? `http://${s.otlp_grpc}` : undefined);
}
export function httpURL(s: Setup | null): string | undefined {
  return safeURL(s?.otlp_http_url) || safeURL(s?.otlp_http ? `http://${s.otlp_http}` : undefined);
}

/** useSetup loads GET /api/v1/setup once; null until it arrives (or on error). */
export function useSetup(): Setup | null {
  const [s, setS] = useState<Setup | null>(null);
  useEffect(() => {
    let live = true;
    setupApi.get().then(
      (v) => live && setS(v),
      () => undefined,
    );
    return () => {
      live = false;
    };
  }, []);
  return s;
}

async function copyText(text: string): Promise<boolean> {
  try {
    await navigator.clipboard.writeText(text);
    return true;
  } catch {
    return false;
  }
}

/** CopyCommand shows one shell command with a Copy button. */
export function CopyCommand({ command, label }: { command: string; label?: string }) {
  const [state, setState] = useState<"" | "copied" | "select">("");
  const codeRef = useRef<HTMLElement>(null);
  const timer = useRef<ReturnType<typeof setTimeout> | undefined>(undefined);
  useEffect(() => () => clearTimeout(timer.current), []);
  const copy = async () => {
    const ok = await copyText(command);
    if (!ok && codeRef.current) {
      // No clipboard access (insecure origin, permissions): select the
      // text so a keyboard copy works.
      const range = document.createRange();
      range.selectNodeContents(codeRef.current);
      const sel = window.getSelection();
      sel?.removeAllRanges();
      sel?.addRange(range);
    }
    setState(ok ? "copied" : "select");
    clearTimeout(timer.current);
    timer.current = setTimeout(() => setState(""), 2000);
  };
  return (
    <div className="cmd">
      <code ref={codeRef} aria-label={label}>
        {command}
      </code>
      <button type="button" className="cmd-copy" onClick={copy} aria-label={`Copy: ${label ?? command}`}>
        {state === "copied" ? "Copied" : "Copy"}
      </button>
      <span className="sr-only" aria-live="polite">
        {state === "copied" ? "Copied to the clipboard" : state === "select" ? "Selected: press Ctrl+C or Cmd+C to copy" : ""}
      </span>
    </div>
  );
}

/** EnableHint is the "Enable:" line under a view or tile without data. */
export function EnableHint({ e }: { e: Enable }) {
  return (
    <div className="enable">
      <p className="small">
        <span className="enable-tag">Enable:</span> {e.text}
      </p>
      <CopyCommand command={e.command} />
    </div>
  );
}

/** grpcFlag and httpFlag add -grpc/-http only for non-default receivers. */
export function grpcFlag(s: Setup | null): string {
  const u = grpcURL(s);
  return u && u !== defaultGRPC ? ` -grpc ${shellArg(u)}` : "";
}
export function httpFlag(s: Setup | null): string {
  const u = httpURL(s);
  return u && u !== defaultHTTP ? ` -http ${shellArg(u)}` : "";
}

/** ReachNote says whom the connect commands work for, when not this machine. */
export function ReachNote({ s }: { s: Setup | null }) {
  if (s?.reach === "unspecified")
    return (
      <p className="small muted">
        This server listens on every interface, so the address above is its own host. Senders elsewhere use the name, port-forward or
        proxy that reaches it (the operator can show it here with <code>serve -otlp-advertise-grpc</code>/<code>-http</code>, or the chart's{" "}
        <code>ingest.advertise</code>).
      </p>
    );
  if (s?.reach === "advertised") return <p className="small muted">Addresses as advertised by this server's operator.</p>;
  return null;
}

/** connectHint is the "connect an agent" hint for this server's receivers. */
export function connectHint(s: Setup | null): Enable {
  return {
    text: "Connect an agent: run it through swarmwatch (also copilot, gemini; see swarmwatch help agents)",
    command: `swarmwatch wrap${grpcFlag(s)} -- claude`,
  };
}

/** ConnectHint is connectHint as a rendered hint. */
export function ConnectHint() {
  return <EnableHint e={connectHint(useSetup())} />;
}

type Runtime = "claude" | "codex" | "copilot" | "gemini" | "otel";

const runtimes: { value: Runtime; label: string }[] = [
  { value: "claude", label: "Claude Code" },
  { value: "codex", label: "Codex" },
  { value: "copilot", label: "Copilot CLI" },
  { value: "gemini", label: "Gemini CLI" },
  { value: "otel", label: "Any OTel app" },
];

/** connectCommands: the main command and an alternative, per runtime. */
export function connectCommands(rt: Runtime, s: Setup | null): { main: string; alt?: { label: string; command: string }; note?: string } {
  const g = grpcFlag(s);
  const h = httpFlag(s);
  switch (rt) {
    case "claude":
      return { main: `swarmwatch wrap${g} -- claude`, alt: { label: "or for this shell only", command: `eval "$(swarmwatch env${g} claude-code)"` } };
    case "codex":
      return {
        main: `swarmwatch env${h} codex`,
        note: "Codex reads its telemetry settings from ~/.codex/config.toml: add the [otel] table this prints, then run codex as usual.",
      };
    case "copilot":
      return { main: `swarmwatch wrap${h} -- copilot`, alt: { label: "or for this shell only", command: `eval "$(swarmwatch env${h} copilot-cli)"` } };
    case "gemini":
      return { main: `swarmwatch wrap${g} -runtime gemini-cli -- gemini`, alt: { label: "or for this shell only", command: `eval "$(swarmwatch env${g} gemini-cli)"` } };
    case "otel":
      return {
        main: `export OTEL_EXPORTER_OTLP_ENDPOINT=${shellArg(httpURL(s) || defaultHTTP)}`,
        alt: {
          label: "OTLP over HTTP; for gRPC instead",
          command: `export OTEL_EXPORTER_OTLP_ENDPOINT=${shellArg(grpcURL(s) || defaultGRPC)} OTEL_EXPORTER_OTLP_PROTOCOL=grpc`,
        },
      };
  }
}

/**
 * useNewestRoot polls for the newest root run every pollMs while there is
 * none, and stops once one arrives. hadRuns says whether runs existed at
 * the first look (then there is no first run to wait for).
 */
export function useNewestRoot(pollMs = 3000): NewestRoot {
  const [st, setSt] = useState<NewestRoot>({ loaded: false, hadRuns: false, failed: false, run: null });
  const found = st.run != null;
  useEffect(() => {
    if (found) return;
    let live = true;
    const check = () =>
      setupApi.newestRoot().then(
        (run) => live && setSt((p) => ({ loaded: true, failed: false, hadRuns: p.loaded && !p.failed ? p.hadRuns : run != null, run })),
        () => live && setSt((p) => (p.loaded ? p : { ...p, loaded: true, failed: true })),
      );
    check();
    const t = setInterval(check, pollMs);
    return () => {
      live = false;
      clearInterval(t);
    };
  }, [found, pollMs]);
  return st;
}

export interface NewestRoot {
  loaded: boolean; // the first answer (or failure) is in
  hadRuns: boolean; // runs existed at the first look
  failed: boolean; // the first look failed (show the normal page)
  run: RunSummary | null;
}

function runLabel(r: RunSummary): string {
  return [r.agent_name || "main", r.runtime].filter(Boolean).join(" · ");
}

/**
 * Welcome replaces the inspection tiles while the database has no runs:
 * where the receivers listen, how to connect an agent, a line that waits
 * for the first run and turns into a link to it, the privacy promise, and
 * the demo.
 */
export function Welcome({ first, onDismiss }: { first: RunSummary | null; onDismiss?: () => void }) {
  const setup = useSetup();
  const [rt, setRt] = useState<Runtime>("claude");
  const cmds = connectCommands(rt, setup);
  const grpc = grpcURL(setup);
  const http = httpURL(setup);
  const here = !setup?.reach || setup.reach === "loopback";
  return (
    <section className="welcome panel" aria-labelledby="welcome-h">
      <h2 id="welcome-h">Welcome to swarmwatch</h2>
      <p>
        Observability for agent swarms{here ? ", on this machine" : ""}.{" "}
        {grpc || http ? (
          <>
            {here ? "Receivers listen on " : setup?.reach === "unspecified" ? "Receivers listen on every interface: " : "Senders reach the receivers at "}
            {grpc && <code>{grpc}</code>}
            {grpc && " (OTLP/gRPC)"}
            {grpc && http && " and "}
            {http && <code>{http}</code>}
            {http && " (OTLP/HTTP)"}.
          </>
        ) : setup ? (
          "This server has no OTLP receivers open."
        ) : null}
      </p>
      <ReachNote s={setup} />
      <ol className="welcome-steps">
        <li>
          <h3>Connect an agent</h3>
          <Seg label="Runtime" value={rt} onChange={setRt} options={runtimes} />
          <CopyCommand command={cmds.main} />
          {cmds.alt && (
            <>
              <p className="small muted">{cmds.alt.label}:</p>
              <CopyCommand command={cmds.alt.command} />
            </>
          )}
          {cmds.note && <p className="small muted">{cmds.note}</p>}
          {setup?.ingest_token && (
            <p className="small">
              This server requires an ingest token: send it with <code>OTEL_EXPORTER_OTLP_HEADERS</code> (see <code>swarmwatch help agents</code>).
            </p>
          )}
          <p className="first-run" aria-live="polite">
            {first ? (
              <>
                <span className="first-ok" aria-hidden="true">
                  ✓
                </span>{" "}
                First run arrived: <a href={`#/runs/${encodeURIComponent(first.id)}`}>{runLabel(first)}</a>
                {first.descendants > 0 ? ` with ${first.descendants} subagent run${first.descendants === 1 ? "" : "s"}` : ""}.{" "}
                {onDismiss && (
                  <button type="button" className="link-btn" onClick={onDismiss}>
                    Hide this panel
                  </button>
                )}
              </>
            ) : (
              <>
                <span className="first-wait" aria-hidden="true" />
                Waiting for the first run…
              </>
            )}
          </p>
        </li>
        <li>
          <h3>Optional</h3>
          <details className="welcome-more">
            <summary>Scrape a local model server · forward Claude plan windows · connect Ligus</summary>
            <p className="small muted">Queue, cache and decoding readings from llama.cpp, vLLM or Ollama:</p>
            <CopyCommand command="swarmwatch serve -scrape gpu0=http://127.0.0.1:8080/metrics,llamacpp" />
            <p className="small muted">Claude Code plan windows (rate limits): add this status line to ~/.claude/settings.json:</p>
            <CopyCommand command={`"statusLine": {"type": "command", "command": "swarmwatch statusline"}`} />
            <p className="small muted">Ligus proposals, reviews and host heartbeats:</p>
            <CopyCommand command="swarmwatch ligus" />
          </details>
        </li>
      </ol>
      <div className="welcome-demo">
        <p>
          <strong>Just looking? Load demo data:</strong> a separate server with a synthetic swarm (a failing agent, a stalled gate, plan windows, two hosts and
          GPUs). Your data stays untouched.
        </p>
        <CopyCommand command="swarmwatch demo --open" />
      </div>
      <p className="small muted privacy">Content (prompts, replies, tool I/O) is dropped on ingest. Identities are hashed.</p>
    </section>
  );
}

/**
 * DemoRibbon is a persistent, quiet strip on a demo server: the data is
 * synthetic, how to connect a real agent, and Clear demo (which stops the
 * demo server and deletes its data).
 */
export function DemoRibbon() {
  const setup = useSetup();
  const [open, setOpen] = useState(false);
  const [confirm, setConfirm] = useState(false);
  const [state, setState] = useState<"" | "clearing" | "cleared">("");
  const [err, setErr] = useState("");
  if (!setup?.demo) return null;
  const clear = async () => {
    setState("clearing");
    setErr("");
    try {
      await setupApi.clearDemo();
      setState("cleared");
    } catch (e) {
      setErr((e as Error).message);
      setState("");
    }
  };
  if (state === "cleared")
    return (
      <aside className="demo-ribbon" aria-label="Demo data">
        <p role="status">
          Demo cleared: the demo server stopped and deleted its data. Start your own: <code>swarmwatch serve --open</code>
        </p>
      </aside>
    );
  return (
    <aside className="demo-ribbon" aria-label="Demo data">
      <div className="demo-row">
        <span className="demo-tag">Demo data</span>
        <span className="small">Synthetic, re-anchored to now. Nothing here is yours.</span>
        <span className="demo-actions">
          <button type="button" className="link-btn" aria-expanded={open} onClick={() => setOpen(!open)}>
            Connect a real agent
          </button>
          {confirm ? (
            <>
              <span className="small">Stop the demo and delete its data?</span>
              <button type="button" className="demo-btn" onClick={clear} disabled={state === "clearing"}>
                {state === "clearing" ? "Clearing…" : "Yes, clear"}
              </button>
              <button type="button" className="link-btn" onClick={() => setConfirm(false)}>
                Cancel
              </button>
            </>
          ) : (
            <button type="button" className="demo-btn" onClick={() => setConfirm(true)}>
              Clear demo
            </button>
          )}
        </span>
      </div>
      {err && (
        <p className="error small" role="alert">
          {err}
        </p>
      )}
      {open && (
        <div className="demo-connect">
          <p className="small">Your own data lives in its own server and data directory. Start it (other ports than this demo), then connect an agent:</p>
          <CopyCommand command="swarmwatch serve --open" />
          <CopyCommand command="swarmwatch wrap -- claude" />
        </div>
      )}
    </aside>
  );
}
