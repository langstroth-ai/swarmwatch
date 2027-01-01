// Local agent aliases (DESIGN.md §9, §11). swarmwatch never stores agent
// display names: Ligus agents arrive as pseudonymous ids and are labelled
// "agent-<6 hex>" (derived from the keyed hash), other sources by their own
// agent name. A viewer can give any label an alias; aliases live only in
// this browser's localStorage, are never sent to the server, and are not
// shared with other viewers. A label without an alias shows as is.
import { useState, useSyncExternalStore } from "react";

const storageKey = "swarmwatch.agent-aliases.v1";

/** isPseudonymLabel reports whether a label is a Ligus pseudonym label. */
export function isPseudonymLabel(label: string): boolean {
  return /^agent-[0-9a-f]{6}$/.test(label);
}

function read(): Record<string, string> {
  try {
    const raw = window.localStorage.getItem(storageKey);
    const v: unknown = raw ? JSON.parse(raw) : {};
    if (!v || typeof v !== "object" || Array.isArray(v)) return {};
    const out: Record<string, string> = {};
    for (const [k, a] of Object.entries(v as Record<string, unknown>)) {
      if (typeof a === "string" && a.trim()) out[k] = a.trim();
    }
    return out;
  } catch {
    return {};
  }
}

let current: Record<string, string> | null = null;
const listeners = new Set<() => void>();

function snapshot(): Record<string, string> {
  if (current === null) current = read();
  return current;
}

function subscribe(f: () => void): () => void {
  listeners.add(f);
  const onStorage = (e: StorageEvent) => {
    if (e.key === storageKey) {
      current = read();
      f();
    }
  };
  window.addEventListener("storage", onStorage);
  return () => {
    listeners.delete(f);
    window.removeEventListener("storage", onStorage);
  };
}

/** setAlias sets (or, with an empty alias, clears) a label's local alias. */
export function setAlias(label: string, alias: string): void {
  const next = { ...snapshot() };
  const a = alias.trim().slice(0, 64);
  if (a) next[label] = a;
  else delete next[label];
  current = next;
  try {
    window.localStorage.setItem(storageKey, JSON.stringify(next));
  } catch {
    // Storage unavailable (private window, blocked site data): the alias
    // lasts for this page only.
  }
  listeners.forEach((f) => f());
}

/** useAliases returns the current alias map and re-renders on change. */
export function useAliases(): Record<string, string> {
  return useSyncExternalStore(subscribe, snapshot, snapshot);
}

/** aliasOf renders a label as its alias, else the label itself. */
export function aliasOf(aliases: Record<string, string>, label?: string): string {
  if (!label) return "–";
  return aliases[label] ?? label;
}

/** displayAgent renders a label as its alias in plain-text contexts (SVG
 * titles, tooltips). Components using it call useAliases to re-render. */
export function displayAgent(label?: string): string {
  return aliasOf(snapshot(), label);
}

/** AgentName shows an agent label as its local alias (the label on hover). */
export function AgentName({ label }: { label?: string }) {
  const aliases = useAliases();
  if (!label) return <>–</>;
  const a = aliases[label];
  return a ? (
    <span title={`${label} (alias stored in this browser only)`}>{a}</span>
  ) : (
    <span>{label}</span>
  );
}

/** AliasEditor lets the viewer name pseudonymous agents locally. */
export function AliasEditor({ labels }: { labels: string[] }) {
  const aliases = useAliases();
  const [draft, setDraft] = useState<Record<string, string>>({});
  const shown = [...new Set(labels.filter(isPseudonymLabel))].sort();
  if (shown.length === 0) return null;
  return (
    <details className="aliases">
      <summary>Name agents in this browser</summary>
      <p className="muted small">
        Ligus agents are shown by a label derived from their hashed id; swarmwatch never stores their names. Aliases you set here
        are kept in this browser only and are never sent to the server.
      </p>
      <ul className="alias-list">
        {shown.map((l) => (
          <li key={l}>
            <label>
              <code>{l}</code>{" "}
              <input
                type="text"
                maxLength={64}
                placeholder="alias"
                value={draft[l] ?? aliases[l] ?? ""}
                onChange={(e) => setDraft({ ...draft, [l]: e.target.value })}
                onBlur={(e) => setAlias(l, e.target.value)}
              />
            </label>
          </li>
        ))}
      </ul>
    </details>
  );
}
