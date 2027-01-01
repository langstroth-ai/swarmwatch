// The global time range (the "t" view-state key). One range applies to
// every page that has a window; pages that support only some windows
// (calibration: 7 or 30 days) show the nearest one they support and say so.

export const ranges = ["15m", "1h", "6h", "24h", "7d", "30d"] as const;
export type Range = (typeof ranges)[number];

export const defaultRange: Range = "24h";

const minute = 60_000;
const rangeMs: Record<Range, number> = {
  "15m": 15 * minute,
  "1h": 60 * minute,
  "6h": 6 * 60 * minute,
  "24h": 24 * 60 * minute,
  "7d": 7 * 24 * 60 * minute,
  "30d": 30 * 24 * 60 * minute,
};

const rangeLabel: Record<Range, string> = {
  "15m": "Last 15 min",
  "1h": "Last hour",
  "6h": "Last 6 hours",
  "24h": "Last 24 hours",
  "7d": "Last 7 days",
  "30d": "Last 30 days",
};

export function isRange(v: string | null | undefined): v is Range {
  return !!v && (ranges as readonly string[]).includes(v);
}

/** msOf is a range's length in milliseconds. */
export function msOf(r: Range): number {
  return rangeMs[r];
}

/** labelOf is a range's label, e.g. "Last 7 days". */
export function labelOf(r: Range): string {
  return rangeLabel[r];
}

/** fromOf is the ISO start of a range ending now. */
export function fromOf(r: Range, now = Date.now()): string {
  return new Date(now - rangeMs[r]).toISOString();
}

/**
 * nearest picks the supported range closest to r, preferring the longer
 * one on a tie, so a page never shows less than was asked for.
 */
export function nearest<T extends Range>(r: Range, supported: readonly T[]): T {
  let best = supported[0];
  for (const s of supported) {
    const d = Math.abs(Math.log(rangeMs[s] / rangeMs[r]));
    const bd = Math.abs(Math.log(rangeMs[best] / rangeMs[r]));
    if (d < bd || (d === bd && rangeMs[s] > rangeMs[best])) best = s;
  }
  return best;
}
