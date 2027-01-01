# ADR 0007: Authentication and access control for the API, UI and /metrics

- Status: accepted (maintainer decision, 2026-11-17)
- Deciders: maintainers
- Amends: DESIGN.md §11 "Tenancy and RBAC" (viewer/editor/admin roles and
  four auth modes, including OIDC login; see "Scope")
- Code: `internal/auth`, `internal/api/api.go` (wiring), `cmd/swarmwatch/serve.go`
  (flags, startup refusals), `ui/src` (login redirect, sign-out),
  `deploy/helm/swarmwatch` (`auth.*` values, API exposure)

## Context

`swarmwatch serve` answers the JSON API, the embedded UI and `/metrics` on
one listener (`-listen`, default `127.0.0.1:7317`). Until now:

- every read was unauthenticated; whoever reached the port saw every run,
  agent, cost row and alert;
- writes needed `-api-token` (`SWARMWATCH_API_TOKEN`) off loopback, one
  shared token with no notion of who wrote;
- the Helm chart always kept the API Service `ClusterIP` and documented
  `kubectl port-forward` as the only way in.

Teams want to put the UI behind their identity provider and give people
different rights; a single user wants to keep the zero-config local path.
Both must hold at once, and the unsafe combination (no auth, reachable from
other hosts) must not be one typo away.

## Decision

### 1. One switch: `auth.mode`

`-auth-mode` (env `SWARMWATCH_AUTH_MODE`, chart `auth.mode`) selects exactly
one of:

| Mode | Who it is for | Identity comes from |
|---|---|---|
| `none` (default) | one user on their own machine, or a port-forward | nobody: reads are open, writes keep the `-api-token` rule |
| `token` | small teams, automation, the "one admin token" single user | static bearer tokens in a directory of files, one file per user or automation, each with a role |
| `oidc` | teams with an IdP (Pocket ID, Dex, Keycloak, Google, …) | authorization-code + PKCE login; bearer JWTs from the same issuer for automation |
| `proxy` | teams that already run oauth2-proxy or similar | identity headers, only from configured trusted proxy CIDRs |

`none` is single-user only. **Startup refuses `none` on a non-loopback
`-listen`** unless `-auth-allow-unauthenticated` (env
`SWARMWATCH_AUTH_ALLOW_UNAUTHENTICATED=1`) is set. The chart sets that flag
only when `auth.mode: none`, which it also only renders with a `ClusterIP`
API Service (§6), so the pod is reachable through port-forward and
in-namespace pods (bounded by the NetworkPolicy) and nothing else. In `none`,
writes still need `-api-token` off loopback, exactly as before.

`-api-token` is refused in every mode other than `none`: one shared,
role-less token next to per-user identities would be a silent admin
backdoor. The status-line forwarder uses an admin token (or JWT) instead.

### 2. Roles

| Role | May |
|---|---|
| `viewer` | every `GET`: runs, trees, turns, agents, costs, alerts, colony views, calibration, and `/metrics` |
| `editor` | viewer + operational notes and mutes: `POST /api/v1/colony/smoker`, `DELETE /api/v1/colony/smoker/{id}`, `POST /api/v1/colony/inspections` |
| `admin` | editor + billing accounts, plans, plan-usage samples and settings: `POST /api/v1/plan-windows`, `PATCH /api/v1/billing-accounts/{id}`, `POST /api/v1/billing-accounts/{id}/merge`, `PUT /api/v1/cost-centers`, and **every other state-changing route** |

Roles are ordered (admin ⊃ editor ⊃ viewer). The policy is a single
function from (method, path) to the required role, enforced by middleware in
front of the whole mux, so a route added later is covered by construction:
reads need viewer and an unlisted write needs admin (fail closed).

`POST /api/v1/plan-windows` (the status-line forwarder's usage sample: how
full the 5-hour window is) is admin-only by maintainer decision (2026-11-17). The
samples drive plan-window gauges, cost and alerts, so an editor must not be
able to forge them. It was editor-level before. Assigning a plan to an account
is the billing-account `PATCH`, also admin.

Only `GET /api/v1/healthz` (status only; the version is shown to
authenticated callers) and the `/auth/*` endpoints are unauthenticated.
The UI's static files need viewer too: an unauthenticated browser is sent to
the login page, an unauthenticated API call gets `401` with
`WWW-Authenticate: Bearer`, an authenticated caller without the role gets
`403`.

### 3. `/metrics`

`/metrics` needs viewer in every mode except `none`. A separate
`-metrics-token-file` holds a bearer token that grants `/metrics` and
nothing else, so Prometheus needs no user. With `none` and a metrics token
set, `/metrics` requires that token.

### 4. Credentials per mode

**token.** `-auth-tokens-dir` (env `SWARMWATCH_AUTH_TOKENS_DIR`): each
regular, non-hidden file is one principal; its name is the principal's name
and its content is `<role>:<token>`. A mounted Kubernetes Secret works as is:

    kubectl create secret generic swarmwatch-api-tokens \
      --from-literal=alice=admin:$(openssl rand -hex 32) \
      --from-literal=prometheus=viewer:$(openssl rand -hex 32)

- Tokens shorter than 32 characters, unknown roles and malformed files are
  rejected (logged and skipped; startup fails when no valid token is left).
- Only SHA-256 digests are kept in memory. A presented token is hashed and
  compared with `subtle.ConstantTimeCompare` against **every** entry, without
  early exit.
- **Hot reload.** The directory is re-read every `-auth-reload-interval`
  (default 10s; a Secret update lands via the kubelet's atomic symlink swap).
  A removed file revokes that token **and every session created from it** on
  the next request: sessions remember the digest they were created from and
  are re-checked against the live set. A read error of the whole directory
  keeps the previous set (logged); per-file errors drop that file only, so a
  bad file never blocks a revocation.

**oidc.** `coreos/go-oidc/v3` (issuer discovery, JWKS, ID-token
verification) and `golang.org/x/oauth2` (code exchange, PKCE). Both are
well-maintained, and the versions pinned in go.mod are older than 7 days at
the time of adding.

- Login: `GET /auth/login` → 302 to the provider with `state`, `nonce` and a
  PKCE S256 challenge (`code_challenge_method=S256`). `state`, `nonce`, the
  verifier and the post-login path live server-side for 10 minutes, keyed by
  `state`; `state` is also set in a `__Host-` cookie, and the callback
  requires the query `state` to equal the cookie (binds the flow to the
  browser that started it; defeats login CSRF / session injection). Entries
  are single-use.
- Callback: exchange the code with the verifier, then verify the ID token:
  signature against the discovered JWKS, `iss` = configured issuer, `aud`
  contains the client id, `exp` in the future, `alg` in an allow-list
  (default `RS256, ES256`; `none` and HMAC algorithms are never accepted),
  and `nonce` equal to the stored nonce.
- Role mapping: `-auth-roles-claim` (default `groups`; a dotted path such as
  `realm_access.roles` reaches nested claims; string or string-array
  values) is matched against `-auth-admin-groups`, `-auth-editor-groups`,
  `-auth-viewer-groups` (comma lists); the highest match wins. No match uses
  `-auth-default-role` (default empty = deny with 403 and no session).
- Bearer JWTs (automation): `Authorization: Bearer <jwt>` is verified
  against the same issuer and JWKS, with the same `alg` allow-list and
  `exp`, and **`aud` must contain one of `-auth-oidc-audiences`** (default:
  the client id). Roles map the same way.
- Logout: `POST /auth/logout` (CSRF-checked) deletes the server-side
  session, clears the cookie and, when discovery advertises an
  `end_session_endpoint`, redirects there with `id_token_hint` and
  `post_logout_redirect_uri`.
- The client secret is read from `-auth-oidc-client-secret-file`, never a
  flag or environment value. The issuer must be `https` (a loopback `http`
  issuer is allowed for local testing).
- Role changes at the IdP apply at the next login (at most the session TTL).

**proxy.** `-auth-proxy-cidrs` (required, non-empty) lists the proxies'
addresses. Identity headers (`-auth-proxy-user-header`, default
`X-Forwarded-User`; `-auth-proxy-groups-header`, default
`X-Forwarded-Groups`, comma-separated) are read **only** when the TCP peer
(`RemoteAddr`, never `X-Forwarded-For`) is inside one of those CIDRs.
From any other peer the headers are ignored and the request is `401`.
Groups map to roles with the same group lists as OIDC. No swarmwatch session
is created; the proxy owns the session. A request carrying more than one
copy of the user or groups header is refused: a proxy that appends instead
of replacing would otherwise let the client's copy win. The proxy must
still strip client-supplied copies of both headers (including the groups
header when the user has no groups).

### 5. Sessions, cookies, CSRF, rate limiting

- Browser logins (token and oidc) create a **server-side session**: a
  256-bit random id, stored only as its SHA-256 digest, with the principal,
  a per-session CSRF token, an absolute expiry (`-auth-session-ttl`, default
  8h) and an idle expiry (`-auth-session-idle`, default 1h). The raw
  credential is never in the cookie. Sessions are in memory (one replica,
  ADR 0004); a restart signs everyone out. At most 10,000 live sessions;
  the oldest is evicted first.
- Cookie: `__Host-swarmwatch-session`, `HttpOnly`, `Secure`,
  `SameSite=Strict`, `Path=/`, no `Domain`, whenever the browser is on a
  secure origin: TLS on the listener, `X-Forwarded-Proto: https` (believed
  from any peer, since it can only turn `Secure` on), or `http://localhost`
  reached directly (loopback peer and `Host`). Over plain HTTP to any other
  address a `Secure` cookie would be dropped and token login would loop, so
  the cookie is `swarmwatch-session` without `Secure` there; on a secure
  origin only the `__Host-` cookie is accepted, so a plain one planted over
  HTTP cannot fixate a session. Terminate TLS at the Ingress, or use a
  port-forward to localhost.
- CSRF: `http.CrossOriginProtection` stays in front of everything. In
  addition, a state-changing request authenticated **by the session cookie**
  must carry the session's CSRF token in `X-CSRF-Token` (or a `csrf` form
  field for the sign-out form); the UI reads it from
  `GET /api/v1/auth/whoami`. Requests authenticated with an
  `Authorization` header are not cookie-borne and skip this check; when a
  request carries both, only the header counts.
- Login attempts (`POST /auth/login`, `GET /auth/login` in oidc, and the
  oidc callback) are rate-limited per client (token bucket: burst 10, then 1
  per 6s; an IPv4 address, or an IPv6 /64 so rotating addresses inside one
  allocation does not dodge it); over the limit is `429` with `Retry-After`.
  The client address is the TCP peer, or the right-most untrusted
  `X-Forwarded-For` hop when the peer is in `-auth-proxy-cidrs`. There is no
  global bucket: it would let anyone spread over many addresses lock every
  other user out of signing in, and buys nothing against guessing 128-bit
  tokens (bearer requests are not rate limited either). Pending OIDC logins
  are capped at 10,000; at the cap the oldest is dropped, not new logins.
  Behind an Ingress, set `-auth-proxy-cidrs` to the controller's addresses,
  or every client shares the controller's bucket.
- Post-login redirects only go to local paths (`/…`, never `//…` or `/\…`).

### 6. Audit

Every state-changing request (any method other than GET, HEAD, OPTIONS),
every login success, failure and logout is logged as one structured
`audit` record: time, pseudonymous actor, role, auth method, HTTP method,
path, status. The actor is `act_` + 16 hex of HMAC-SHA256 over the auth
method and the raw subject (token name, `iss`+`sub`, proxy user), keyed from
the install salt, the same "keep only opaque keyed ids" rule as DESIGN.md
§11 and ADR 0005. Request bodies are never logged. In `none` the actor is
`anonymous`.

### 7. Chart

- `auth.mode` (`token` default; `none` only when set explicitly, with a
  WARNING in NOTES) and per-mode blocks. Secrets are mounted as **files
  from Secrets**: `auth.token.existingSecret` (the tokens dir),
  `auth.oidc.clientSecret.existingSecret`, `auth.metrics.existingSecret`.
  The one generated Secret: with `auth.mode: token` and no
  `auth.token.existingSecret`, the chart creates `<fullname>-api-tokens`
  with an `admin` key (`admin:<48 random characters>`), reused via
  `lookup` on upgrade and kept on uninstall (`helm.sh/resource-policy:
  keep`); `helm template`/GitOps users set `existingSecret` instead. No
  secret values in env. Non-secret settings are passed as flags.
- `api.service.type` (default `ClusterIP`) and `api.ingress.*`. The chart
  **refuses to render** a `LoadBalancer`/`NodePort` API Service or an API
  Ingress unless `auth.mode != none` and TLS is configured
  (`api.ingress.tls` for the Ingress; `api.service.tlsTerminated: true`,
  an explicit statement that a TLS-terminating load balancer fronts it, for
  a `LoadBalancer`/`NodePort` Service, since the binary itself serves
  plain HTTP).
- `auth.mode: none` sets `-auth-allow-unauthenticated`; it is only reachable
  with a `ClusterIP` Service and no Ingress (previous rule).
- The ServiceMonitor needs `auth.metrics.existingSecret` when `auth.mode`
  is not `none` (it would scrape `401` forever otherwise), and
  `extraArgs`/`extraEnv` may not set auth flags or their env equivalents
  (they would override the checked settings after the refusals ran).
  Auth flag values are quoted, so a group name with ` #` is not cut at a
  YAML comment.
- Render refusals are covered by `deploy/helm/swarmwatch/ci/render-test.sh`.

### 8. The single-user path

- Laptop: nothing changes. `swarmwatch serve` listens on loopback in mode
  `none`.
- Cluster, one person: the chart default (`auth.mode: token`, generated
  admin token) and `kubectl port-forward svc/<release>-api 7317`; or
  `auth.mode: none` set explicitly (scenario `single-user`).
- Cluster, one person, reachable without a port-forward: `auth.mode: token`
  with a single `admin` token in a Secret, an Ingress with TLS, sign in once
  in the browser.

## Scope

This ADR covers **OIDC login (SSO) with three fixed roles**: self-hosters
expect it, and three coarse roles are not fine-grained RBAC. Not covered,
and planned separately: SCIM provisioning, multi-tenancy, per-namespace
visibility (SubjectAccessReview), custom roles, and audit retention/export.

## Consequences

- Teams can expose the UI safely; single users keep the zero-config path.
- Sessions do not survive a restart, and there is one replica; a shared
  session store is needed before the API scales out (cluster tier).
- The audit trail is the process log (stderr); retention and signed export
  are planned separately.
- In-memory rate limits are per process; behind several replicas they would
  need sharing (same as sessions).

## Rejected alternatives

- **Raw token in the cookie** (signed or not): leaks the long-lived
  credential to anything that can read cookies or logs, and cannot be
  revoked per session.
- **JWT session cookies**: no server-side revocation without a deny list;
  a server-side map is simpler at one replica.
- **Trusting `X-Forwarded-User` from anywhere when `proxy` is set**: any pod
  that can reach the port could claim to be admin.
- **Implicit flow or no PKCE**: tokens in URLs; code interception.
- **Generating Secrets in the chart**: `lookup` regenerates under
  `helm template` and GitOps (the same reason the ingest token is not
  generated).
