// One polling clock for the whole UI. Pages do not run their own timers:
// they refresh on this clock's ticks, so every page's data comes from the
// same moments, and Pause stops all of them at once. The clock also stops
// while the tab is hidden and catches up when it is shown again.

/** tickMs is the clock period; page refresh intervals round up to it. */
export const tickMs = 5000;

type Listener = (force: boolean) => void;

interface State {
  live: boolean;
  /** freshAt is when a page last received data (ms since epoch, 0 = never). */
  freshAt: number;
  /** at is the last tick (ms since epoch); renders of the Live chip key on it. */
  at: number;
}

let state: State = { live: true, freshAt: 0, at: 0 };
const ticks = new Set<Listener>();
const watchers = new Set<() => void>();
let timer: ReturnType<typeof setInterval> | undefined;
let started = false;

function emit(next: Partial<State>) {
  state = { ...state, ...next };
  for (const w of watchers) w();
}

function tick(force: boolean) {
  if (typeof document !== "undefined" && document.hidden) return;
  for (const l of ticks) l(force);
  emit({ at: Date.now() });
}

function run() {
  if (timer) clearInterval(timer);
  timer = state.live ? setInterval(() => tick(false), tickMs) : undefined;
}

function onVisible() {
  if (!document.hidden && state.live) tick(true);
}

/** startClock starts ticking; the App calls it once. Tests never do. */
export function startClock(): () => void {
  if (started) return () => undefined;
  started = true;
  run();
  document.addEventListener("visibilitychange", onVisible);
  return () => {
    started = false;
    if (timer) clearInterval(timer);
    timer = undefined;
    document.removeEventListener("visibilitychange", onVisible);
  };
}

/** setLive pauses or resumes polling; resuming refreshes every page now. */
export function setLive(live: boolean) {
  if (live === state.live) return;
  emit({ live });
  if (started) {
    run();
    if (live) tick(true);
  }
}

/** onTick calls f on every tick (force = refresh even if not yet due). */
export function onTick(f: Listener): () => void {
  ticks.add(f);
  return () => ticks.delete(f);
}

/** markFresh records that a page just received data. */
export function markFresh(at = Date.now()) {
  emit({ freshAt: at });
}

export function clockState(): State {
  return state;
}

export function watchClock(f: () => void): () => void {
  watchers.add(f);
  return () => watchers.delete(f);
}

/** ago describes how long ago data arrived, coarsely, for the Live chip. */
export function ago(freshAt: number, now = Date.now()): string {
  if (!freshAt) return "waiting for data";
  const s = Math.max(0, Math.round((now - freshAt) / 1000));
  if (s < 10) return "updated just now";
  if (s < 60) return `updated ${Math.floor(s / 5) * 5} s ago`;
  const m = Math.floor(s / 60);
  if (m < 60) return `updated ${m} min ago`;
  return `updated ${Math.floor(m / 60)} h ago`;
}
