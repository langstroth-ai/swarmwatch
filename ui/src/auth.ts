// Authentication helpers (ADR 0007). The server owns the session: the
// browser only holds an HttpOnly cookie, and reads the CSRF token for
// state-changing requests from /api/v1/auth/whoami.

export type AuthMode = "none" | "token" | "oidc" | "proxy";

export interface WhoAmI {
  mode: AuthMode;
  authenticated: boolean;
  actor?: string;
  role?: "viewer" | "editor" | "admin";
  auth?: string;
  csrf?: string;
  logout?: boolean;
}

/** loginURL is the server's login page, returning to the current view. */
export function loginURL(loc: Pick<Location, "pathname" | "search" | "hash"> = location): string {
  return "/auth/login?next=" + encodeURIComponent(loc.pathname + loc.search + loc.hash);
}

let redirecting = false;

/**
 * onUnauthorized sends the browser to the login page once when the API
 * answers 401 (the session expired or was revoked). It returns true when
 * it did.
 */
export function onUnauthorized(status: number, go: (url: string) => void = (u) => location.assign(u)): boolean {
  if (status !== 401 || redirecting) return false;
  redirecting = true;
  go(loginURL());
  return true;
}

export async function whoami(): Promise<WhoAmI | null> {
  const res = await fetch("/api/v1/auth/whoami", { headers: { Accept: "application/json" } });
  if (!res.ok) return null;
  return (await res.json()) as WhoAmI;
}

/** csrfHeaders adds the session's CSRF token to a state-changing request. */
export function csrfHeaders(who: WhoAmI | null, h: Record<string, string> = {}): Record<string, string> {
  return who?.csrf ? { ...h, "X-CSRF-Token": who.csrf } : h;
}
