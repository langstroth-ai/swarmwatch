---
name: swarmwatch-run-local
description: Build, start, verify and stop swarmwatch as a single local binary (loopback only, data in a chosen data dir) with hack/deploy/local.sh, and point an agent CLI at it. Use when asked to run swarmwatch on this machine, try it out, or watch local agent runs.
---

# Run swarmwatch locally

AGENTS.md at the repository root is authoritative. `hack/deploy/local.sh`
never prompts, is idempotent, and with `--json` prints one report (exit 0
ok, 1 failed with a `fix`, 64 usage).

## 1. Decide the data dir (STOP if unclear)

- A real install for the human: `~/.swarmwatch` (the default) or a path they name.
- A test or demo: `D=$(mktemp -d)` and pass `--data-dir $D/data` to every call, plus non-default ports (`--api-port 27317 --otlp-grpc-port 24317 --otlp-http-port 24318`) so a running instance is not disturbed.

The data dir holds the database and the identity salt. Never delete or
replace them unless the human asks.

## 2. Build and start

```sh
hack/deploy/local.sh build            # UI included when npm exists; --no-ui for API only
hack/deploy/local.sh start --data-dir <dir> --json
```

A port in use fails with a fix; pick other ports rather than stopping
something you did not start.

## 3. Verify

```sh
hack/deploy/local.sh verify --data-dir <dir> --json
```

Checks health and readiness, sends one synthetic OTLP span and reads it back
as a run (it shows as `local-verify` in the UI).

## 4. Point an agent at it (optional)

`eval "$(bin/swarmwatch env claude-code)"` (or `copilot-cli`, `gemini-cli`;
`bin/swarmwatch env codex` prints `[otel]` config). Add `-grpc`/`-http` for
non-default ports. Content capture stays off.

## 5. Stop

```sh
hack/deploy/local.sh stop --data-dir <dir> --json
```

For a temp dir you created, remove it afterwards.

## STOP for the human

Binding beyond 127.0.0.1 (a home-lab hub) needs TLS (`-otlp-tls-cert/-key`),
an ingest `-token`, and an API auth mode (`-auth-mode token` with
`-auth-tokens-dir`); the human chooses the address, certificate and who gets
tokens. Restores (`bin/swarmwatch restore`) and `-allow-salt-change` are
human decisions.
