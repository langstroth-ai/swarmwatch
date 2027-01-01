// Theme: Auto (follow the system), Light or Dark, remembered per browser.
// Stored only in this browser's localStorage; when storage is blocked the
// UI still works and simply follows the system.
import { useSyncExternalStore } from "react";

export const themes = ["auto", "light", "dark"] as const;
export type Theme = (typeof themes)[number];

const storageKey = "swarmwatch.theme.v1";

export function readTheme(): Theme {
  try {
    const v = window.localStorage.getItem(storageKey);
    return v === "light" || v === "dark" ? v : "auto";
  } catch {
    return "auto";
  }
}

/** applyTheme sets data-theme on <html> (absent = follow the system). */
export function applyTheme(t: Theme) {
  const el = document.documentElement;
  if (t === "auto") el.removeAttribute("data-theme");
  else el.setAttribute("data-theme", t);
}

let current: Theme | null = null;
const listeners = new Set<() => void>();

export function setTheme(t: Theme) {
  current = t;
  applyTheme(t);
  try {
    if (t === "auto") window.localStorage.removeItem(storageKey);
    else window.localStorage.setItem(storageKey, t);
  } catch {
    // storage blocked: the choice lasts for this page only
  }
  for (const f of listeners) f();
}

export function useTheme(): Theme {
  return useSyncExternalStore(
    (f) => {
      listeners.add(f);
      return () => listeners.delete(f);
    },
    () => (current ??= readTheme()),
    () => "auto",
  );
}

/** nextTheme cycles Auto → Light → Dark → Auto. */
export function nextTheme(t: Theme): Theme {
  return themes[(themes.indexOf(t) + 1) % themes.length];
}
