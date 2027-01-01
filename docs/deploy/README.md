# Deploying swarmwatch

swarmwatch runs as one process that owns one SQLite database. The same
binary serves every shape below; they differ in where it runs, who can
reach it and how they sign in.

Install the binary, image or chart first: [install.md](../install.md).

## Pick a shape

| Shape | Who | Agents send from | Sign-in | Guide |
|---|---|---|---|---|
| Laptop | one person | the same machine | none: everything binds 127.0.0.1 | [laptop.md](laptop.md) |
| Home-lab hub | one person or a household, several machines | other machines on the network | OTLP: ingest token over TLS. UI: token login | [home-lab-hub.md](home-lab-hub.md) |
| Docker Compose | one person, container instead of a binary | the same machine | none: ports published on 127.0.0.1 only | [docker.md](docker.md) |
| Kubernetes | a person or a team on any cluster | pods in allowed namespaces, or outside through an exposure you add | token login (default), OIDC or an authenticating proxy | [kubernetes.md](kubernetes.md) |

If you only want to look around, run the built-in demo. It needs no agent
and no configuration, and it uses its own data directory
(`~/.swarmwatch-demo`) on http://127.0.0.1:7327, so it never mixes with
real data:

```sh
swarmwatch demo --open
```

## What every shape has in common

- **Ports.** 7317 serves the UI, the JSON API and `/metrics`. 4317 is
  OTLP/gRPC and 4318 is OTLP/HTTP. Flags: `-listen`, `-otlp-grpc`,
  `-otlp-http`. An empty OTLP address disables that receiver.
- **Data.** The data directory (`-data-dir`, env `SWARMWATCH_DATA_DIR`,
  default `~/.swarmwatch`; `/var/lib/swarmwatch` in the image and chart)
  holds `swarmwatch.db` and the identity-hash salt `salt`. One process
  owns a data directory at a time; it is locked.
- **Privacy.** Prompts, responses and tool I/O are dropped on ingest,
  identities are hashed with the per-install salt, and only allowlisted
  attributes are stored. See [operations.md](../operations.md#privacy-scrub).
- **The success check.** `swarmwatch verify --json` checks health,
  readiness, the auth mode, that OTLP refuses requests without a token
  when one is required, and sends one synthetic span that it reads back as
  a run named `swarmwatch-verify`. It exits 0 only when every check
  passed; each failed check carries a `fix`.

## Exposure and authentication

swarmwatch has two doors, and each has its own credentials.

| Door | Port | Credential | Flags |
|---|---|---|---|
| OTLP ingest | 4317, 4318 | ingest token (write-only) | `-token`, `-token-file`, `-tokens-dir` |
| UI, API, `/metrics` | 7317 | depends on `-auth-mode` | `-auth-mode`, `-auth-tokens-dir`, `-api-token`, `-metrics-token-file` |

An ingest token never reads the API, and an API token never works for
ingest. Use different values.

### Refusals at startup

Defaults are safe for one machine. `serve` refuses to start when a
listener binds a non-loopback address without protection:

| Listener | Needs on a non-loopback address | Escape hatch (only when something else protects it) |
|---|---|---|
| `-listen` (UI/API) | `-auth-mode token`, `oidc` or `proxy` | `-auth-allow-unauthenticated`: only a port-forward or a ClusterIP Service reaches it |
| `-otlp-grpc`, `-otlp-http` | TLS: `-otlp-tls-cert` and `-otlp-tls-key` | `-otlp-insecure`: a TLS-terminating proxy in front, or a private cluster network |
| `-otlp-grpc`, `-otlp-http` | an ingest token: `-token`, `-token-file` or `-tokens-dir` | `-otlp-no-auth`: an authenticating proxy in front |

Do not add an escape hatch just to get past a refusal. Each guide says
when one is acceptable.

### API auth modes

| `-auth-mode` | Sign-in | Use |
|---|---|---|
| `none` (default) | no login; whoever reaches the port reads everything | one person on loopback, or behind `kubectl port-forward` |
| `token` | static bearer tokens with roles, in `-auth-tokens-dir` (one file per person or automation, content `<role>:<token>`, tokens of 32+ characters); browser sign-in at `/auth/login` | one person with a URL, or a small team (the chart default) |
| `oidc` | any OIDC provider, authorization code with PKCE; groups map to roles | a team with an identity provider |
| `proxy` | trusts `X-Forwarded-User` and `X-Forwarded-Groups` only from `-auth-proxy-cidrs` | oauth2-proxy, `tailscale serve` or a similar authenticating proxy in front |

Roles: `viewer` reads everything, including `/metrics`. `editor` can also
open smoker windows and record inspections. `admin` can also post
plan-usage samples (`swarmwatch statusline` needs this) and change billing
accounts, plans and cost centres.

In mode `none`, API writes need `-api-token` (env `SWARMWATCH_API_TOKEN`)
as a bearer token when they come from off loopback, and on a non-loopback
`-listen` writes are refused entirely without one. `-api-token` is
refused in the other modes.

`-metrics-token-file` adds a bearer token that reads `GET /metrics` only,
for Prometheus.

In every mode, `/api/v1/healthz` and `/api/v1/readyz` stay open for
probes, cross-site browser writes are refused, and writes and logins are
logged with a pseudonymous actor. `swarmwatch status` (or
`GET /api/v1/auth/whoami`) tells you the mode and your role.

The full reference, with every flag of each mode, the Tailscale recipe and
session settings, is `swarmwatch help auth`. The design is in
[ADR 0007](../adr/0007-api-auth.md).

### TLS and reverse proxies

- **OTLP.** swarmwatch terminates TLS itself with `-otlp-tls-cert` and
  `-otlp-tls-key` (PEM files; TLS 1.2+). It reads them at startup, so
  restart it after you renew the certificate.
- **UI/API.** swarmwatch serves plain HTTP on `-listen`. For a URL with
  TLS, put a reverse proxy (or a Kubernetes Ingress) in front and keep
  `-listen` on loopback or ClusterIP.
- **Session cookies.** Browser sessions use an `HttpOnly`,
  `SameSite=Strict` cookie. It is `Secure` (named
  `__Host-swarmwatch-session`) over TLS, behind a proxy that sends
  `X-Forwarded-Proto: https`, or on `http://localhost`. Over plain HTTP on
  a LAN address it is a non-Secure `swarmwatch-session` cookie. Make the
  proxy send `X-Forwarded-Proto: https`.
- **Host names.** A loopback `-listen` answers only loopback `Host` names
  plus those in `-allowed-hosts` (env `SWARMWATCH_ALLOWED_HOSTS`); other
  names get `421`. This stops DNS-rebinding pages. A proxy in front must
  either forward `Host: 127.0.0.1:7317` or have its public name listed in
  `-allowed-hosts`.
- **Connect commands.** The UI shows senders the receivers' listen
  addresses. When senders reach the hub by another name, set
  `-otlp-advertise-grpc` and `-otlp-advertise-http` to the URLs they use
  (base URLs, no credentials).

## Deploying with a coding agent

Every shape can be deployed by a coding agent (Claude Code, Codex,
Copilot CLI and others). The commands take flags or environment
variables, never prompt, are idempotent, and report with `--json`.
[AGENTS.md](../../AGENTS.md) has the decision table, the rules an agent
must follow (no secrets in the conversation, never weaken a fail-closed
default, destroy nothing it did not create) and the steps only a human can
do. `swarmwatch help deploy` prints the one-shot sequence for each shape
from the binary itself.

## Next

- Point agents at it: [connecting-agents.md](../connecting-agents.md).
- Keep it running: [operations.md](../operations.md).
