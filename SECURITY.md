# Security Policy

swarmwatch receives telemetry from AI agents, inference servers and the Ligus
facts export, stores it in SQLite and serves it through a JSON API, a web UI
and `/metrics`. That telemetry can describe what agents did on your machines,
so we take vulnerabilities seriously and appreciate coordinated disclosure.

## Reporting a vulnerability

**Please do not open a public issue for security problems.**

Report it privately through GitHub's private vulnerability reporting: open the
repository's **Security** tab and choose **Report a vulnerability**
([direct link](https://github.com/langstroth-ai/swarmwatch/security/advisories/new)).
The discussion stays attached to the fix.

If you can't use GitHub, email **support@langstroth.ai** instead.

Please include: affected component (ingest / redaction / API-UI / auth /
scrape / backup-restore / Ligus consumer / Helm chart), version or commit,
reproduction steps or a PoC, and impact. We aim to acknowledge within a few
days and will keep you updated on the fix and disclosure timeline.

## Scope

In scope:

- **OTLP ingest** (gRPC and HTTP): the loopback-only plaintext default, TLS
  and bearer-token enforcement off loopback, size and shape limits,
  decompression, malformed payloads.
- **Redaction and privacy**: content (prompts, responses, tool I/O) must never
  be stored, whatever a source sends; identity attributes are hashed with the
  per-install salt; secrets in attributes must not survive ingest.
- **The API, UI and `/metrics`**: every `-auth-mode` (`none`, `token`, `oidc`,
  `proxy`), roles, sessions, CSRF, DNS-rebinding protection, and rendering of
  agent-supplied strings in the UI.
- **Scrape targets**: request forgery through configured endpoints.
- **Backup and restore**: snapshot integrity and path handling.
- **The Ligus facts consumer** (`swarmwatch ligus`): input is untrusted and
  must stay content-free.
- **The Helm chart and container image** defaults.

Out of scope: vulnerabilities in the agent runtimes, inference servers or
identity providers you choose to run; issues that need an already-compromised
host or a malicious operator with shell access to the data directory;
social engineering.

## Supported versions

| Version | Supported |
|---|---|
| `main` | yes |
| the newest release | yes |
| older releases | no |

There is no release yet; until the first one (v0.1.0), please report
against the latest `main`. After that, test against the newest release or
`main` before reporting.

**Policy:** security fixes land on `main` and ship in the next release;
there are no patch releases of older versions. Releases are prereleases
until a maintainer promotes one ([docs/RELEASING.md](docs/RELEASING.md)).

## Handling

Valid reports are fixed in the next release, with a GitHub Security Advisory
and credit to the reporter (unless you prefer to remain anonymous). swarmwatch
is self-hosted, so please note in your report which deployment shape is
affected (local binary on loopback, LAN hub, or Kubernetes via the chart) so we
can advise operators.
