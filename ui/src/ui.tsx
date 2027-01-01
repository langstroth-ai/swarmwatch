// Shared view pieces: status badges (icon + label, never color alone),
// load states, sparkline, meter.
import type { ReactNode } from "react";
import type { Loaded } from "./hooks";

export type Tone = "ok" | "warn" | "bad" | "unknown" | "info";

const toneIcon: Record<Tone, string> = { ok: "✓", warn: "!", bad: "✕", unknown: "?", info: "•" };
const toneLabel: Record<Tone, string> = { ok: "OK", warn: "Watch", bad: "Act", unknown: "No data", info: "Info" };

/** Badge shows a tone with an icon and a text label. */
export function Badge({ tone, label }: { tone: Tone; label?: string }) {
  return (
    <span className={`badge tone-${tone}`}>
      <span aria-hidden="true" className="badge-icon">
        {toneIcon[tone]}
      </span>
      {label ?? toneLabel[tone]}
    </span>
  );
}

export function runTone(status: string): Tone {
  switch (status) {
    case "done":
    case "success":
    case "verified":
    case "resolved":
      return "ok";
    case "open":
    case "stalled":
    case "pending":
    case "empty":
    case "unverifiable":
    case "warning":
      return "warn";
    case "error":
    case "abandoned":
    case "timeout":
    case "refused":
    case "contradicted":
    case "firing":
    case "critical":
      return "bad";
  }
  return "unknown";
}

/** StatusBadge labels a raw status string with its tone. */
export function StatusBadge({ status }: { status: string }) {
  return <Badge tone={runTone(status)} label={status || "unknown"} />;
}

/** Load renders loading / error states around loaded data. */
export function Load<T>({ l, what, children }: { l: Loaded<T>; what: string; children: (d: T) => ReactNode }) {
  if (l.error && !l.data)
    return (
      <p className="error" role="alert">
        Could not load {what}: {l.error}{" "}
        <button type="button" onClick={l.reload}>
          Retry
        </button>
      </p>
    );
  if (!l.data)
    return (
      <p className="muted" aria-live="polite">
        Loading {what}…
      </p>
    );
  return (
    <>
      {l.error && (
        <p className="error small" role="status">
          Refresh failed ({l.error}); showing the last good data.
        </p>
      )}
      {children(l.data)}
    </>
  );
}

/** Sparkline is a bar sparkline with an accessible summary. */
export function Sparkline({ values, label }: { values: number[]; label: string }) {
  const maxV = Math.max(1, ...values);
  const w = 4;
  const gap = 2;
  const h = 32;
  return (
    <svg
      className="spark"
      role="img"
      aria-label={label}
      viewBox={`0 0 ${values.length * (w + gap)} ${h}`}
      preserveAspectRatio="none"
    >
      {values.map((v, i) => {
        const bh = v === 0 ? 1 : Math.max(2, (v / maxV) * (h - 2));
        return (
          <rect key={i} x={i * (w + gap)} y={h - bh} width={w} height={bh} rx={1} className={v === 0 ? "spark-zero" : "spark-bar"}>
            <title>{`${v} in hour ${i - values.length + 1 === 0 ? "now" : i - values.length + 1}`}</title>
          </rect>
        );
      })}
    </svg>
  );
}

/** Meter is a horizontal gauge for a 0..1 ratio with marks at 80 and 95 %. */
export function Meter({ ratio, label, tone }: { ratio: number; label: string; tone: Tone }) {
  const v = Math.max(0, Math.min(1, ratio));
  return (
    <div className="meter" role="meter" aria-valuemin={0} aria-valuemax={100} aria-valuenow={Math.round(ratio * 100)} aria-label={label}>
      <div className={`meter-fill fill-${tone}`} style={{ width: `${v * 100}%` }} />
      <div className="meter-mark" style={{ left: "80%" }} aria-hidden="true" />
      <div className="meter-mark" style={{ left: "95%" }} aria-hidden="true" />
    </div>
  );
}

/** Scroll wraps a wide table so the page never scrolls sideways. */
export function Scroll({ children, label }: { children: ReactNode; label: string }) {
  return (
    <div className="scroll" role="region" aria-label={label} tabIndex={0}>
      {children}
    </div>
  );
}

/** Seg is a segmented control (toggle buttons) for small option sets. */
export function Seg<T extends string>({
  value,
  options,
  onChange,
  label,
}: {
  value: T;
  options: { value: T; label: string }[];
  onChange: (v: T) => void;
  label: string;
}) {
  return (
    <div className="seg" role="group" aria-label={label}>
      {options.map((o) => (
        <button key={o.value} type="button" aria-pressed={o.value === value} onClick={() => onChange(o.value)}>
          {o.label}
        </button>
      ))}
    </div>
  );
}

/**
 * focusRef scrolls an element into view when it first renders; pages put
 * it on the row a link points at (e.g. #/agents?agent=x).
 */
export function focusRef(el: Element | null) {
  el?.scrollIntoView?.({ block: "center" });
}
