import { useEffect, useState } from "react";
import { whoami, type WhoAmI } from "./auth";

/**
 * Account shows who is signed in (pseudonymous id and role) and a sign-out
 * button. It renders nothing in auth mode none. Sign-out is a plain form
 * POST carrying the CSRF token, so it works without script errors.
 */
export function Account({ who: given }: { who?: WhoAmI | null }) {
  const [who, setWho] = useState<WhoAmI | null>(given ?? null);
  useEffect(() => {
    if (given !== undefined) return;
    let live = true;
    whoami().then(
      (w) => live && setWho(w),
      () => undefined,
    );
    return () => {
      live = false;
    };
  }, [given]);
  if (!who || !who.authenticated) return null;
  return (
    <div className="account">
      <span className="account-who" title={`Signed in as ${who.actor ?? "unknown"} via ${who.auth ?? who.mode}`}>
        {who.role}
      </span>
      {who.logout && who.csrf ? (
        <form method="post" action="/auth/logout">
          <input type="hidden" name="csrf" value={who.csrf} />
          <button type="submit" className="account-out">
            Sign out
          </button>
        </form>
      ) : null}
    </div>
  );
}
