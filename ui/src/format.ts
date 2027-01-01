import type { Run } from "./api";

// Missing vs zero, everywhere: "–" means there is no value (not reported,
// not priced, nothing in the window); "$0.00" is a real, known zero.

/**
 * money formats a known amount: a real zero is "$0.00"; only a missing
 * (undefined, null, NaN or negative "not reported") value is "–". Use it
 * for ledger amounts, where a row with no metered part is a true zero.
 */
export function money(v?: number | null): string {
  if (v == null || !Number.isFinite(v) || v < 0) return "–";
  if (v === 0) return "$0.00";
  return v < 0.01 ? `$${v.toFixed(4)}` : `$${v.toFixed(2)}`;
}

/**
 * usd formats an amount where zero means "unknown": a runtime's own cost
 * estimate, or a run nobody priced. Zero and missing are "–"; use money
 * when zero is a real amount.
 */
export function usd(v?: number): string {
  if (!v) return "–";
  return money(v);
}

export function tokens(n: number): string {
  if (n >= 1e6) return `${(n / 1e6).toFixed(1)}M`;
  if (n >= 1e3) return `${(n / 1e3).toFixed(1)}k`;
  return String(n);
}

/** ms formats a millisecond count; undefined or negative is "–". */
export function ms(v?: number | null): string {
  if (v == null || !Number.isFinite(v) || v < 0) return "–";
  if (v < 1000) return `${Math.round(v)} ms`;
  if (v < 60_000) return `${(v / 1000).toFixed(1)} s`;
  if (v < 3_600_000) return `${Math.floor(v / 60_000)}m ${Math.round((v % 60_000) / 1000)}s`;
  return `${Math.floor(v / 3_600_000)}h ${Math.round((v % 3_600_000) / 60_000)}m`;
}

export function duration(r: Pick<Run, "start" | "end">): string {
  return ms(Date.parse(r.end) - Date.parse(r.start));
}

export function when(iso?: string): string {
  if (!iso) return "–";
  const d = new Date(iso);
  return Number.isNaN(d.getTime()) ? "–" : d.toLocaleString();
}

export function clock(iso?: string): string {
  if (!iso) return "–";
  const d = new Date(iso);
  return Number.isNaN(d.getTime()) ? "–" : d.toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" });
}

/** rel formats an instant relative to now: "in 3h 10m" / "5m 0s ago". */
export function rel(iso?: string, now = Date.now()): string {
  if (!iso) return "–";
  const t = Date.parse(iso);
  if (!Number.isFinite(t)) return "–";
  const d = t - now;
  return d >= 0 ? `in ${ms(d)}` : `${ms(-d)} ago`;
}

/** pct formats a 0..1 ratio; negative (no data) is "–". */
export function pct(v?: number | null, digits = 0): string {
  if (v == null || !Number.isFinite(v) || v < 0) return "–";
  return `${(v * 100).toFixed(digits)}%`;
}

export function num(v?: number | null, digits = 0): string {
  if (v == null || !Number.isFinite(v) || v < 0) return "–";
  return v.toFixed(digits);
}

export function shortId(id?: string): string {
  return id ? id.slice(0, 8) : "–";
}

/** since is a compact relative time for lists: "just now", "12m ago", "3h ago", "2d ago". */
export function since(iso?: string, now = Date.now()): string {
  if (!iso) return "–";
  const t = Date.parse(iso);
  if (!Number.isFinite(t)) return "–";
  const m = Math.floor(Math.max(0, now - t) / 60_000);
  if (m < 1) return "just now";
  if (m < 60) return `${m}m ago`;
  const h = Math.floor(m / 60);
  if (h < 48) return `${h}h ago`;
  return `${Math.floor(h / 24)}d ago`;
}
