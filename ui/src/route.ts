// Hash routes: "#/<page>/<segment>...?<view state>". The path picks the
// page; the query after "?" carries view state such as the time range
// (t=7d) or a group-by (by=agent), so a link reproduces the view.

function decode(s: string): string {
  try {
    return decodeURIComponent(s);
  } catch {
    return s;
  }
}

/** route parses "#/runs/<root>/<sel>?t=1h" into decoded path segments. */
export function route(hash: string): string[] {
  return hash
    .replace(/^#\/?/, "")
    .split("?")[0]
    .split("/")
    .filter(Boolean)
    .map(decode);
}

/** params parses the view state after "?" in a hash route. */
export function params(hash: string): URLSearchParams {
  const i = hash.indexOf("?");
  return new URLSearchParams(i < 0 ? "" : hash.slice(i + 1));
}

/**
 * withParams returns the hash with the given view-state keys set (or,
 * with null or "", removed), keeping the path and the other keys.
 */
export function withParams(hash: string, set: Record<string, string | null | undefined>): string {
  const i = hash.indexOf("?");
  const path = (i < 0 ? hash : hash.slice(0, i)) || "#/";
  const q = params(hash);
  for (const [k, v] of Object.entries(set)) {
    if (v == null || v === "") q.delete(k);
    else q.set(k, v);
  }
  const s = q.toString();
  return s ? `${path}?${s}` : path;
}
