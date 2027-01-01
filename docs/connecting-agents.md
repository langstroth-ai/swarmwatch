# Connecting your agents

How swarmwatch picks up the agents, runtimes and harnesses you already
run, how it names the machine each run came from, and what to do when
nothing shows up. The same material is in the binary:
`swarmwatch help agents` covers each runtime and host names,
`swarmwatch help connect` covers setup, remote senders and troubleshooting.

swarmwatch never installs anything into a runtime. It receives the
OpenTelemetry (OTLP) that runtimes already emit, on gRPC
(`127.0.0.1:4317`) and HTTP (`127.0.0.1:4318`). It also reads two sources
that are not OTLP: Antigravity CLI's own output, and the Ligus facts
export. `swarmwatch env <runtime>` prints the settings that turn a runtime's
telemetry on. `swarmwatch wrap -- <cli>` applies them to one command, links
that run to whatever launched it, and reports how it exited.

**No content is ever captured.** swarmwatch never turns on a runtime's
prompt, response or tool-content logging. Gemini CLI logs prompts by
default, so `env` turns that off explicitly. Whatever a sender sends anyway
(prompts, replies, tool arguments and results, error text, file paths) is
dropped on ingest, before anything is stored. Identities (emails, account
and user ids, `host.id`) are replaced by salted hashes. What is kept:
names (agent, tool, model, host), counts, token usage, timings and outcomes,
and only under attribute keys on swarmwatch's allowlist: any other
attribute a sender adds is dropped, whatever it holds.

## Contents

- [Runtimes at a glance](#runtimes-at-a-glance)
- [One-shot setup (one command, one shell)](#one-shot-setup)
- [Persistent setup without secrets in rc files](#persistent-setup-without-secrets-in-rc-files)
- [Remote senders (a hub on a tailnet or LAN)](#remote-senders)
- [Kubernetes senders](#kubernetes-senders)
- [Local inference servers and gateways](#local-inference-servers-and-gateways)
- [Host names](#host-names)
- [Verifying a connection](#verifying-a-connection)
- [Troubleshooting](#troubleshooting)

## Runtimes at a glance

| Runtime | Emits | Protocol | Turn it on | Ingest token | What shows up | Known gaps |
|---|---|---|---|---|---|---|
| Claude Code | metrics, logs (events), traces | OTLP/gRPC (`env` default) or OTLP/HTTP | `eval "$(swarmwatch env claude-code)"` or `swarmwatch wrap -- claude ...` | `OTEL_EXPORTER_OTLP_HEADERS` | runs with exact subagent trees (traces), turns, model calls, tools, time blocked on you, tokens, cost | traces need `CLAUDE_CODE_ENHANCED_TELEMETRY_BETA=1` (env sets it); plan windows (5 h / 7 d) only through `swarmwatch statusline`; sends no `host.name` of its own |
| Codex CLI | logs, traces, metrics | OTLP/HTTP (protobuf) | `[otel]` in `~/.codex/config.toml`: `swarmwatch env -codex-config ~/.codex/config.toml -write codex`; or per run with `codex -c otel.<key>=...` | `OTEL_EXPORTER_OTLP_HEADERS` | runs, sub-agents, turns, model calls, tools, tokens | config file, not environment; sets `host.name` to the OS hostname itself (use an alias, or `wrap -runtime codex`); a lost websocket ends the process without an error record (`wrap` reports the exit) |
| GitHub Copilot CLI | traces, metrics | OTLP/HTTP: `http/json` (Copilot's default) or `http/protobuf` (`env` sets this) | `eval "$(swarmwatch env copilot-cli)"` or `swarmwatch wrap -- copilot` | `OTEL_EXPORTER_OTLP_HEADERS` | runs, task sub-agents, turns, model calls, tools, tokens | no logs; gRPC unsupported; a default model that is configured but not available fails before telemetry starts; `OTEL_EXPORTER_OTLP_CERTIFICATE` with an `http://` endpoint silently disables export |
| Gemini CLI | logs, metrics, traces | OTLP/gRPC | `eval "$(swarmwatch env gemini-cli)"` or `swarmwatch wrap -runtime gemini-cli -- gemini` | `OTEL_EXPORTER_OTLP_HEADERS` (standard OpenTelemetry JS exporters; not verified here, a local OpenTelemetry Collector that adds the header always works) | runs, turns, model calls, tools, tokens | logs prompts unless told not to (`env` sets `GEMINI_TELEMETRY_LOG_PROMPTS=false`); not detected by name in `wrap` |
| Antigravity CLI (`agy`) | nothing over OTLP | `wrap` converts its `stream-json` output and sends OTLP/HTTP | `swarmwatch wrap -- agy -p "..."` | wrap's own: `SWARMWATCH_INGEST_TOKEN(_FILE)`, else `OTEL_EXPORTER_OTLP_HEADERS` | one turn per prompt, model calls (input, output, thinking, cache-read tokens), tool steps | print mode (`-p`) only: interactive `agy` reports nothing; the model shows only with `agy --model <name>`; `--output-format json` gives totals only |
| OpenAI-compatible gateways and proxies | traces (GenAI spans, one per request served) | OTLP/gRPC or HTTP | the gateway's own OpenTelemetry settings | the gateway's exporter headers | inference calls per worker (calls, tokens, TTFT, routes, outcomes); joined to the agent's turn when the gateway continues the caller's W3C `traceparent` | session-less spans show as inference calls, not runs |
| Inference servers (llama.cpp, vLLM, Ollama, any Prometheus endpoint) | Prometheus metrics | swarmwatch scrapes them | `serve -scrape name=url,profile` or `-scrape-config` | none (swarmwatch pulls) | endpoint health: slots, queue, KV cache, prefix cache, speculative decoding, power; turns joined to the endpoint | a turn joins an endpoint only when the call's `server.address` matches the target's name, URL host or `aliases` |
| Ligus | content-free facts export | not OTLP: `ligus facts export` | `swarmwatch ligus` | none (local) | proposals, reviews, workflow stages, host heartbeats, with ids pseudonymised | hosts are pseudonymous ids; aliases apply on the Hosts page only |

Settings `env` prints, per runtime (verified against the code; flags come
from each runtime's own `--help` where installed):

- **Claude Code**: `CLAUDE_CODE_ENABLE_TELEMETRY=1`,
  `CLAUDE_CODE_ENHANCED_TELEMETRY_BETA=1`, `OTEL_METRICS_EXPORTER`,
  `OTEL_LOGS_EXPORTER` and `OTEL_TRACES_EXPORTER=otlp`,
  `OTEL_EXPORTER_OTLP_PROTOCOL=grpc`, `OTEL_EXPORTER_OTLP_ENDPOINT=<-grpc>`,
  `OTEL_METRIC_EXPORT_INTERVAL=10000`, `OTEL_LOGS_EXPORT_INTERVAL=5000`.
  Plan windows: add `"statusLine": {"type": "command", "command": "swarmwatch statusline"}`
  to `~/.claude/settings.json`.
- **Copilot CLI**: `COPILOT_OTEL_ENABLED=true`,
  `OTEL_EXPORTER_OTLP_ENDPOINT=<-http>`,
  `OTEL_EXPORTER_OTLP_PROTOCOL=http/protobuf` (`copilot help monitoring`
  lists every variable it reads).
- **Gemini CLI**: `GEMINI_TELEMETRY_ENABLED=true`,
  `GEMINI_TELEMETRY_TARGET=local`, `GEMINI_TELEMETRY_OTLP_ENDPOINT=<-grpc>`,
  `GEMINI_TELEMETRY_OTLP_PROTOCOL=grpc`, `GEMINI_TELEMETRY_LOG_PROMPTS=false`.
- **Codex**: an `[otel]` table: `exporter`, `trace_exporter` and
  `metrics_exporter` set to `{ otlp-http = { endpoint = "<-http>/v1/logs|traces|metrics", protocol = "binary" } }`,
  and `log_user_prompt = false`. Rerunning replaces those keys in place and
  keeps everything else byte for byte; a config that spells `otel` as
  dotted keys or `[otel.*]` sub-tables is refused with the table to paste.
- **Every runtime except Codex**: `OTEL_RESOURCE_ATTRIBUTES` with your
  current value kept, plus `swarmwatch.host.name` and `host.name` (see
  [Host names](#host-names)). For Codex the line is printed as a comment,
  because `config.toml` has no key for it.

`env` never sets a content flag (`OTEL_LOG_USER_PROMPTS`,
`OTEL_LOG_TOOL_*`, `*_CAPTURE_*CONTENT`), and a test keeps it that way.

## One-shot setup

On the machine that runs `swarmwatch serve`, with the default ports:

```sh
eval "$(swarmwatch env claude-code)"      # this shell only
claude -p "use two subagents to ..."

swarmwatch wrap -- claude -p "..."         # one command; also links the run to its launcher
swarmwatch wrap -- copilot -p "..."        # copilot and gh-copilot are detected by name
swarmwatch wrap -runtime gemini-cli -- gemini
swarmwatch wrap -runtime codex -- codex exec "..."   # run ids and host name for Codex (its [otel] table must be set)
swarmwatch wrap -- agy -p "..."
swarmwatch wrap -print-env -- claude       # preview what wrap would set
```

`wrap` never overrides a variable you already set. It exits with the
wrapped command's status and sends one `swarmwatch.run.exited` record (run
id, exit status or signal, duration), so a CLI that dies without an error
shows as failed rather than stalled.

Codex for one run, without touching `config.toml` (`-c` takes TOML values):

```sh
codex -c 'otel.exporter={ otlp-http = { endpoint = "http://127.0.0.1:4318/v1/logs", protocol = "binary" } }' \
      -c 'otel.trace_exporter={ otlp-http = { endpoint = "http://127.0.0.1:4318/v1/traces", protocol = "binary" } }' \
      -c 'otel.metrics_exporter={ otlp-http = { endpoint = "http://127.0.0.1:4318/v1/metrics", protocol = "binary" } }' \
      -c 'otel.log_user_prompt=false' exec "..."
```

Non-default ports: give `-grpc` and `-http` to `env` and `wrap` alike, for
example `eval "$(swarmwatch env -grpc http://127.0.0.1:14317 claude-code)"`.

## Persistent setup without secrets in rc files

Put only non-secret settings in `~/.zshrc` or `~/.bashrc`. Keep the
ingest token in a file only you can read, and read it at call time:

```sh
# once, by hand (the token comes from whoever runs the hub):
umask 077; mkdir -p ~/.config/swarmwatch
printf '%s\n' '<ingest token>' > ~/.config/swarmwatch/ingest-token   # or paste it with an editor
chmod 600 ~/.config/swarmwatch/ingest-token
```

```sh
# ~/.zshrc or ~/.bashrc: no secrets here
export SWARMWATCH_HOST_NAME=work-laptop      # how this machine shows in swarmwatch
SW_GRPC=https://hub.example.ts.net:4317 SW_HTTP=https://hub.example.ts.net:4318

# sw <runtime> <command...>: run one agent CLI with telemetry to the hub.
# The token is read from the file for this one process and its children.
sw() {
  local rt=$1; shift
  local tok; tok=$(cat ~/.config/swarmwatch/ingest-token) || return
  SWARMWATCH_INGEST_TOKEN_FILE=~/.config/swarmwatch/ingest-token \
  OTEL_EXPORTER_OTLP_HEADERS="Authorization=Bearer $tok" \
    swarmwatch wrap -runtime "$rt" -grpc "$SW_GRPC" -http "$SW_HTTP" -- "$@"
}
# sw claude-code claude -p "..."   sw copilot-cli copilot   sw codex codex exec "..."   sw agy agy -p "..."
```

The agent process necessarily sees the token in its environment
(`OTEL_EXPORTER_OTLP_HEADERS` is how its exporter reads it). It is never in
an rc file, shell history or `ps` arguments. If an SDK rejects the space in
the header value, write it percent-encoded: `Authorization=Bearer%20<token>`.

Codex keeps telemetry in its config file. Merge the table once (`-write`
keeps a `.bak` copy) and leave the token out of the file:

```sh
swarmwatch env -http "$SW_HTTP" -codex-config ~/.codex/config.toml codex          # print the merged file
swarmwatch env -http "$SW_HTTP" -codex-config ~/.codex/config.toml -write codex   # save it
```

Then run Codex through the `sw` function (`sw codex codex ...`), which
supplies the token and the host name from the environment.

## Remote senders

A hub is a `swarmwatch serve` that other machines send to. It refuses to
expose OTLP off loopback without TLS (`-otlp-tls-cert`/`-otlp-tls-key`) and
an ingest token (`-token`, `-token-file` or `-tokens-dir`). See
`swarmwatch help deploy` for the systemd recipe.

- **One token per sender.** With `-tokens-dir DIR` each file is one sender:
  its name is the sender's name, its contents its token. Delete a file to
  revoke that sender within `-token-reload-interval` (default 10s), without
  touching the others. On Kubernetes: `hack/deploy/secrets.sh ... --source <name>`.
- **TLS on a tailnet.** Keep the receivers on loopback and let Tailscale
  terminate TLS on the machine's tailnet name, for example
  `tailscale serve --bg --https=4318 http://127.0.0.1:4318`. Exposing a port
  on a tailnet or LAN is the operator's decision. Because the proxy
  connects from loopback, serve cannot tell remote senders from local ones,
  so set ingest tokens even though the listener is loopback. gRPC through
  an HTTPS proxy needs HTTP/2 end to end; the simplest choice is OTLP/HTTP
  for remote senders, including Claude Code:
  `OTEL_EXPORTER_OTLP_PROTOCOL=http/protobuf OTEL_EXPORTER_OTLP_ENDPOINT=https://hub.example.ts.net:4318`
  (set before `wrap`, which keeps what you set).
- **A private CA.** `OTEL_EXPORTER_OTLP_CERTIFICATE=/path/ca.pem` for the
  runtimes and for `wrap`'s own records.
- **Tell the UI.** `serve -otlp-advertise-grpc` and `-otlp-advertise-http`
  make the UI's connect commands show the URLs senders use, not the listen
  address.
- **Name each sender's machine on the hub.** See [Host names](#host-names):
  a per-sender token can declare its host, and aliases fold the names one
  machine reports.

## Kubernetes senders

In the cluster, senders use the OTLP Service:
`http://<fullname>.<namespace>.svc.cluster.local:4317` (gRPC) or `:4318`
(HTTP), where `<fullname>` is the release name when it contains
"swarmwatch", else `<release>-swarmwatch`; `https` when
`ingest.tls.existingSecret` is set.

- Give each sending workload its own token: `hack/deploy/secrets.sh ...
  --source <name>` adds a key to the `swarmwatch-sources` Secret. Mount
  that key into the sender and pass it as
  `OTEL_EXPORTER_OTLP_HEADERS=Authorization=Bearer $(TOKEN)` (Kubernetes
  expands `$(TOKEN)` from an earlier `env` entry with
  `valueFrom.secretKeyRef`).
- Allow the sending namespace in `networkPolicy.ingressFrom`; by default
  only pods in the release namespace may send.
- Name the machine. Either let the pod name itself with the downward API
  (`NODE_NAME` from `spec.nodeName`, then
  `OTEL_RESOURCE_ATTRIBUTES=swarmwatch.host.name=$(NODE_NAME)`), or
  declare the host for its token in the chart's values:
  `hosts.sources: { <source>: <host> }`.

## Local inference servers and gateways

**Inference servers** are scraped, not pushed. One-off check, then add it
to serve:

```sh
swarmwatch scrape -profile llamacpp http://127.0.0.1:8080/metrics
swarmwatch serve -scrape gpu0=http://127.0.0.1:8080/metrics,llamacpp
```

For several targets, a `-scrape-config` file names the machine each runs
on and the other names model calls use for it:

```json
{"interval": "15s", "targets": [
  {"name": "home-gptoss", "url": "http://10.0.0.5:8081/metrics", "profile": "llamacpp",
   "host": "home-server", "aliases": ["gpu-server"]}
]}
```

`host` places the endpoint on a Hosts row (default: the URL's host, this
machine for a loopback URL). `aliases` are the names a gateway or a model
call reports as `server.address` (a worker name, an IP), so those calls
join this endpoint. Profiles: `generic`, `llamacpp` (also polls `/slots`),
`vllm`, `ollama` (give the base URL, `http://127.0.0.1:11434`).

**Gateways and proxies** (an OpenAI-compatible router in front of several
workers) should export one span per request they served, with the GenAI
conventions: `gen_ai.operation.name`, `gen_ai.request.model`,
`gen_ai.usage.*`, `gen_ai.server.time_to_first_token`, and
`server.address` naming the worker that answered (optional
`<namespace>.route`, `.retries`, `.outcome`). These spans have no agent
session, so they show as inference calls on the inference view, per
worker, rather than as runs. When the caller sends a W3C `traceparent` and
the gateway continues it, the call shares the agent run's trace and the
turn shows "served by <worker> on <host>" under the model call. Set the
gateway's machine name the same way as an agent's (`host.name` or
`swarmwatch.host.name` in its resource attributes).

## Host names

Every run, turn and inference call is shown under the machine it came
from. Host names are for display only: nothing about security, auth or
cost ever depends on them. The Hosts page says where each name came from.

**Precedence, highest first:**

1. **The name the sender chose:** the resource attribute
   `swarmwatch.host.name`. `swarmwatch env` and `wrap` set it (see below).
   You can set it yourself in `OTEL_RESOURCE_ATTRIBUTES`. It exists because
   some runtimes overwrite `host.name` with the OS hostname, whatever you
   put in the environment: Codex sets its own, and SDK host detectors (in
   some Node runtimes) run after the environment is read. No SDK touches
   `swarmwatch.host.name`.
2. **The sender's own `host.name`**: often the OS hostname, such as
   `MacBook-Air-3`.
3. **The host the ingest token declares**, when the records name no
   machine at all: `serve -hosts-config` maps a per-sender token's name to
   a host (`"sources"`). The receiver knows which token authenticated the
   request; no header or attribute a sender sets can choose it.
4. **An alias**, applied on top of whichever won: `"aliases"` maps a
   display name to the other names one machine reports, so
   `MacBook-Air-3` and `work-laptop` become one row. Names match
   ignoring case, and a short name matches its fully qualified form
   (`box` matches `box.local` and `box.tailnet.ts.net`).

The receiver records the deciding rule as `swarmwatch.host.source`
(`sender`, `token` or `alias`). It removes any value a sender put there.
The Hosts page labels each row "name from the sender", "name from the
ingest token" or "name from an alias", and lists the other names it folded
in ("also seen as ...").

**What `env` and `wrap` add.** They merge into `OTEL_RESOURCE_ATTRIBUTES`
and keep every entry already there, in order, without duplicates:

- If `swarmwatch.host.name` is already set, nothing changes.
- Else, if `host.name` is already set (you chose it), it is copied into
  `swarmwatch.host.name`.
- Else both get the friendly name: `-host-name NAME`, else
  `SWARMWATCH_HOST_NAME`, else the OS hostname lower-cased with `.local`
  removed (`MacBook-Air-3.local` becomes `macbook-air-3`).
- `-host-name none` adds nothing.

A wrap inside a wrapped process keeps the outer name. Values are
percent-encoded as `OTEL_RESOURCE_ATTRIBUTES` requires. `host.id` is not
added: it would put a hardware identifier on every record and show
nothing more. Runtimes that send their own `host.id` (an SDK host detector
fills it with the machine id) have it replaced by a salted hash on
ingest.

**The hosts config** (`serve -hosts-config FILE`, or
`SWARMWATCH_HOSTS_CONFIG`; on Kubernetes the chart's `hosts.sources` and
`hosts.aliases` values):

```json
{
  "sources": {"macbook": "work-laptop", "sff": "home-server"},
  "aliases": {"work-laptop": ["MacBook-Air-3", "macbook-air-3.local"]}
}
```

`sources` keys are per-source token names (file names in `-tokens-dir`).
serve logs a warning for a name with no token yet. Aliases rename new
records as they arrive and fold older rows on the Hosts page. A host
filter (`#/runs?host=work-laptop` in the UI, `?host=` on the API) matches every name of the
machine. The file is read at start: restart serve after changing it (the
chart rolls the pod).

**Example.** A MacBook whose runtimes report the OS hostname `MacBook-Air-3`, sending to a hub with its own ingest token:

```sh
# on the Mac, in ~/.zshrc (not a secret):
export SWARMWATCH_HOST_NAME=work-laptop
# and run agents through swarmwatch env/wrap (the sw function above)
```

On the hub, in a file passed as `serve -hosts-config` (for example
`~/.swarmwatch/hosts.json`):

```json
{"aliases": {"work-laptop": ["MacBook-Air-3"]},
 "sources": {"<the Mac's token name>": "work-laptop"}}
```

The alias catches runs from before the change and from any runtime started
without `env`/`wrap`. The token's host catches records that name no
machine.

## Verifying a connection

```sh
swarmwatch verify --json                 # end to end: health, auth, fail-closed OTLP, one synthetic span read back as a run
swarmwatch status                        # health, auth mode and the run count; run it before and after an agent
swarmwatch status -wait 30s              # right after starting serve
```

Against a hub, add `-url` (and `-otlp-http` for `verify`), with
`SWARMWATCH_API_TOKEN` and `SWARMWATCH_INGEST_TOKEN_FILE` in the
environment when login and ingest tokens are on.

In the UI, an empty database shows the welcome panel: the receivers'
addresses, a copyable connect command per runtime and the line "Waiting for
the first run…". That line turns into a link to the run as soon as one
arrives. Then check the Hosts page: the run's machine should be listed
with the name you expect and its source.

## Troubleshooting

**Nothing arrives.**
- Is the runtime's telemetry on in *that* process? `swarmwatch wrap
  -print-env -- <cli>` shows what wrap sets. `eval` only affects the
  current shell.
- Right endpoint and protocol? Claude Code and Gemini CLI use gRPC
  (`:4317`) by default. Copilot CLI, Codex, agy and `wrap`'s own records
  use HTTP (`:4318`). Copilot ignores `grpc` and falls back to its default.
- Codex: is the `[otel]` table in the config Codex actually reads
  (`CODEX_HOME`, `-p` profiles)? Rerun `swarmwatch env -codex-config ... codex`
  to print the merged file.
- Copilot CLI: a default model that is configured but not available to
  your account makes Copilot exit before its telemetry starts. Nothing is
  sent, and there is nothing for swarmwatch to show. Pick an available
  model (`/model`, or `copilot --model <name>`) and retry.
- Copilot CLI: `OTEL_EXPORTER_OTLP_CERTIFICATE` (or a client certificate)
  with an `http://` endpoint disables export without a console message.
  Use `https://`, or unset the certificate for a loopback endpoint.
- agy: only print mode (`agy -p`) reports anything, and only through
  `wrap`.
- See exactly what a sender sends: stop serve (or use other ports) and run
  `swarmwatch record -o capture.jsonl` in its place; an empty file means
  nothing reached swarmwatch.
- Records arrive but no run appears: check `swarmwatch_ingest_requests_accepted_total`
  on `/metrics`, and the serve log for "not stored" or disk warnings.

**401 / Unauthenticated.** The hub requires an ingest token and the sender
sent none or a wrong one. Set `OTEL_EXPORTER_OTLP_HEADERS="Authorization=Bearer <token>"`
in the sender's environment (`wrap` also reads `SWARMWATCH_INGEST_TOKEN` or
`SWARMWATCH_INGEST_TOKEN_FILE`). Test the token itself:
`SWARMWATCH_INGEST_TOKEN_FILE=<file> swarmwatch verify -otlp-http <url> --json`.
Ingest tokens and API tokens are different things (`swarmwatch help auth`).

**Wrong or missing host.**
- The OS hostname shows (`MacBook-Air-3`): the runtime set `host.name`
  itself and nothing set `swarmwatch.host.name`. Run it through `env` or
  `wrap` with `SWARMWATCH_HOST_NAME`, or add an alias on the hub.
- No host at all: the runtime sends no `host.name` (Claude Code without
  `env`/`wrap`, many gateways). Use `env`/`wrap`, set `OTEL_RESOURCE_ATTRIBUTES=swarmwatch.host.name=<name>`,
  or declare the host for its token in `-hosts-config`.
- Two rows for one machine: add an alias. The Hosts page lists the names
  it has seen, so you can copy them into the config.
- The row says "name from the ingest token" but the records should name
  the machine: the sender's resource attributes did not reach the SDK.
  Check with `wrap -print-env`.

**Model unavailable.** A run that fails at once with a model-not-found or
unavailable error still shows when the runtime reported it: Codex reports
it as a failed turn with error type `model_not_found`. Copilot CLI with an unavailable default model reports
nothing; see "Nothing arrives".

More: `swarmwatch help troubleshooting` (ports in use, refused binds, salt
mismatch, full disk).
