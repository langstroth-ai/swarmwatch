import { useCallback, useEffect, useRef, useState, useSyncExternalStore } from "react";
import { markFresh, onTick, tickMs } from "./clock";
import { defaultRange, isRange, type Range } from "./range";
import { params, withParams } from "./route";

// View-state changes replace the history entry (no back-button spam) and
// announce themselves with this event, since replaceState fires no
// hashchange.
const routeEvent = "swarmwatch:route";

function subscribeHash(f: () => void): () => void {
  addEventListener("hashchange", f);
  addEventListener(routeEvent, f);
  return () => {
    removeEventListener("hashchange", f);
    removeEventListener(routeEvent, f);
  };
}

export function useHash(): string {
  return useSyncExternalStore(
    subscribeHash,
    () => location.hash,
    () => "",
  );
}

/** setParams updates view-state keys in the current hash route. */
export function setParams(set: Record<string, string | null | undefined>) {
  const next = withParams(location.hash, set);
  if (next === location.hash) return;
  history.replaceState(history.state, "", next);
  dispatchEvent(new Event(routeEvent));
}

/** useParam reads one view-state key from the URL, with a setter. */
export function useParam(name: string): [string | null, (v: string | null) => void] {
  const hash = useHash();
  const v = params(hash).get(name);
  const set = useCallback((x: string | null) => setParams({ [name]: x }), [name]);
  return [v, set];
}

// The last range chosen in this tab. Links that carry no "t" (tile links,
// run links) keep the range the viewer picked instead of resetting it.
let lastRange: Range | null = null;

/** useTimeRange is the global time range: the URL's t, else the last one picked. */
export function useTimeRange(): [Range, (r: Range) => void] {
  const [t, setT] = useParam("t");
  if (isRange(t)) lastRange = t;
  const r = isRange(t) ? t : (lastRange ?? defaultRange);
  const set = useCallback(
    (x: Range) => {
      lastRange = x;
      setT(x);
    },
    [setT],
  );
  return [r, set];
}

export interface Loaded<T> {
  data: T | null;
  error: string | null;
  reload: () => void;
}

/**
 * useLoad fetches with load() whenever deps change, and again on the
 * shared clock once pollMs has passed (0 = once). Every page refreshes on
 * the same ticks, so their data comes from the same moments, and Pause
 * stops all of them. Stale responses from earlier deps are dropped.
 */
export function useLoad<T>(load: () => Promise<T>, deps: unknown[], pollMs = 0): Loaded<T> {
  const [data, setData] = useState<T | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [nonce, setNonce] = useState(0);
  const loadRef = useRef(load);
  loadRef.current = load;
  const seq = useRef(0);
  const last = useRef(0);

  const run = useCallback(() => {
    const my = ++seq.current;
    last.current = Date.now();
    loadRef.current().then(
      (d) => {
        if (my !== seq.current) return;
        setData(d);
        setError(null);
        markFresh();
      },
      (e: Error) => {
        if (my === seq.current) setError(e.message);
      },
    );
  }, []);

  useEffect(() => {
    run();
    return () => {
      seq.current++; // drop the in-flight response
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [...deps, nonce]);

  useEffect(() => {
    if (pollMs <= 0) return;
    // Due when at least pollMs (rounded to the clock) has passed.
    const due = Math.max(tickMs, pollMs) - tickMs / 2;
    return onTick((force) => {
      if (force || Date.now() - last.current >= due) run();
    });
  }, [pollMs, run]);

  return { data, error, reload: () => setNonce((n) => n + 1) };
}
