package main

// Per-command manual pages (see help.go). Flags are not listed here: they
// are printed from each command's FlagSet, so they can never drift.

var (
	envDataDir = envVar{"SWARMWATCH_DATA_DIR", "default for -data-dir (default ~/.swarmwatch)"}
	envSalt    = envVar{"SWARMWATCH_SALT_FILE", "default for -salt-file: read the identity-hash salt from this file"}
	envURL     = envVar{"SWARMWATCH_URL", "default for -url, the API base URL (default http://127.0.0.1:7317)"}
	envAPITok  = envVar{"SWARMWATCH_API_TOKEN", "bearer token sent to the API: with -auth-mode token, the part after <role>: in a token file"}
)

func helpFor(name string) cmdHelp {
	switch name {
	case "serve":
		return cmdHelp{
			usage: []string{"swarmwatch serve [flags]"},
			description: `Runs everything in one process: the OTLP receivers (gRPC and HTTP), the
pipeline (normalise, redact, store, assemble run trees), the cost ledger,
alerting, scrapers, the JSON API, the web UI and /metrics. It runs until
SIGINT or SIGTERM, then drains and flushes (see -shutdown-delay and
-shutdown-timeout). Startup lines (addresses, database, auth mode) go to
stdout, logs to stderr.

Defaults are safe for one person on one machine: everything binds to
127.0.0.1, auth mode none, data in ~/.swarmwatch (database swarmwatch.db
and the salt). Binding a non-loopback address is refused unless it is
protected:
  -listen      needs -auth-mode token|oidc|proxy (or, only behind a
               port-forward/ClusterIP, -auth-allow-unauthenticated)
  -otlp-grpc/-otlp-http
               need -otlp-tls-cert and -otlp-tls-key (or -otlp-insecure
               behind TLS termination or inside a cluster network) AND an
               ingest token: -token, -token-file or -tokens-dir (or
               -otlp-no-auth behind an authenticating proxy)
DNS rebinding: a listener that answers without credentials answers only on
names it knows. A loopback -listen (and a loopback -otlp-http without an
ingest token) answers on loopback names plus -allowed-hosts and the proxy
mode's -auth-proxy-hosts; a non-loopback -listen in -auth-mode none also
answers on IP addresses. Any other Host gets 421: when a reverse proxy
(tailscale serve, a sidecar) or a Service name fronts such a listener, list
its name in -allowed-hosts.
One process owns a data directory (it is locked). Content (prompts,
responses, tool I/O) is dropped on ingest; identities are hashed with the
per-install salt, and serve refuses a database written under another salt.
Only attributes and metric labels on a built-in allowlist are stored
(names, ids, counts, codes); every other key is dropped, whatever it holds.
-keep-metric-labels adds metric labels (labels your power metrics, alert
rules and homeostasis bands match on are kept automatically). On the first
start after an upgrade that tightens the allowlist, serve re-applies it to
the rows already stored and, when the volume has room (about twice the
database size free), rebuilds the file with VACUUM (logged as "privacy
scrub"). See swarmwatch help scrub.

-scrape-config is JSON: {"interval": "15s", "targets": [{"name": "gpu0",
"url": "http://127.0.0.1:8080/metrics", "profile": "llamacpp"}]}. A target
may also set "host" (the machine it runs on, for the Hosts page; default:
the URL's host, this machine for a loopback URL) and "aliases" (other names
model calls use for it, e.g. the worker name a gateway reports as
server.address), so those calls join the endpoint.
-hosts-config is JSON: {"sources": {"<token name>": "<host>"}, "aliases":
{"<display name>": ["<other name>", ...]}}. "sources" names the machine a
per-source ingest token (-tokens-dir file name) sends from; it is used only
for records that name no machine. "aliases" folds a machine's other names
(an OS hostname such as MacBook-Air-3) into one display name, on new
records and on the Hosts page. Host names are display only; the Hosts page
says where each came from (the sender, the ingest token or an alias). See:
swarmwatch help agents.
-alerts takes the JSON that 'swarmwatch alerts defaults' prints.
Once ready it prints "Next:" lines (on an empty database: how to connect
an agent, or to try 'swarmwatch demo'); --open opens the UI in the default
browser. The UI's connect commands use the receivers' listen addresses
(https when OTLP serves TLS); a hub, container or pod that senders reach
by another name (a DNS name, a Service, a port-forward, a TLS proxy)
says so with -otlp-advertise-grpc and -otlp-advertise-http (base URLs,
e.g. https://hub.example.lan:4317; no credentials). A database written by 'replay' or 'demo' is kept whole (no
age-based pruning).
Guides: swarmwatch help deploy | auth | backup | troubleshooting.`,
			env: []envVar{
				envDataDir,
				{"SWARMWATCH_INGEST_TOKEN", "default for -token (OTLP bearer token)"},
				{"SWARMWATCH_INGEST_TOKEN_FILE", "default for -token-file"},
				{"SWARMWATCH_INGEST_TOKENS_DIR", "default for -tokens-dir (per-source ingest tokens)"},
				{"SWARMWATCH_API_TOKEN", "default for -api-token (API writes in auth mode none only; serve refuses it in other modes)"},
				{"SWARMWATCH_OTLP_TLS_CERT", "default for -otlp-tls-cert"},
				{"SWARMWATCH_OTLP_TLS_KEY", "default for -otlp-tls-key"},
				{"SWARMWATCH_OTLP_INSECURE", "1 = -otlp-insecure"},
				{"SWARMWATCH_OTLP_NO_AUTH", "1 = -otlp-no-auth"},
				{"SWARMWATCH_OTLP_ADVERTISE_GRPC", "default for -otlp-advertise-grpc"},
				{"SWARMWATCH_OTLP_ADVERTISE_HTTP", "default for -otlp-advertise-http"},
				envSalt,
				{"SWARMWATCH_BACKUP_DIR", "default for -backup-dir"},
				{"SWARMWATCH_COST_CONFIG", "default for -cost-config"},
				{"SWARMWATCH_COLONY_CONFIG", "default for -colony-config"},
				{"SWARMWATCH_HOSTS_CONFIG", "default for -hosts-config (token hosts and host aliases)"},
				{"SWARMWATCH_KEEP_METRIC_LABELS", "default for -keep-metric-labels"},
				{"SWARMWATCH_HOST_NAME", "this machine's name for loopback scrape targets on the Hosts page (as env and wrap use it)"},
				{"SWARMWATCH_AUTH_MODE", "default for -auth-mode (none, token, oidc, proxy)"},
				{"SWARMWATCH_AUTH_ALLOW_UNAUTHENTICATED", "1 = -auth-allow-unauthenticated"},
				{"SWARMWATCH_AUTH_TOKENS_DIR", "default for -auth-tokens-dir"},
				{"SWARMWATCH_AUTH_PROXY_HOSTS", "default for -auth-proxy-hosts"},
				{"SWARMWATCH_ALLOWED_HOSTS", "default for -allowed-hosts (names a port-forward, Service or proxy in front uses)"},
				{"SWARMWATCH_METRICS_TOKEN_FILE", "default for -metrics-token-file"},
			},
			examples: []string{
				"# one person, this machine (UI http://127.0.0.1:7317, OTLP 127.0.0.1:4317/4318)",
				"swarmwatch serve --open",
				"# throwaway instance on other ports",
				"swarmwatch serve -data-dir \"$(mktemp -d)\" -listen 127.0.0.1:17317 -otlp-grpc 127.0.0.1:14317 -otlp-http 127.0.0.1:14318",
				"# scrape a llama.cpp server too",
				"swarmwatch serve -scrape gpu0=http://127.0.0.1:8080/metrics,llamacpp",
				"# home-lab hub: TLS + ingest token for OTLP, token login for the API",
				"swarmwatch serve -listen 0.0.0.0:7317 -otlp-grpc 0.0.0.0:4317 -otlp-http 0.0.0.0:4318 \\",
				"  -otlp-tls-cert /etc/swarmwatch/tls/cert.pem -otlp-tls-key /etc/swarmwatch/tls/key.pem \\",
				"  -token-file /etc/swarmwatch/ingest-token -auth-mode token -auth-tokens-dir /etc/swarmwatch/api-tokens \\",
				"  -backup-dir /var/backups/swarmwatch",
			},
			exits: []exitCodeDoc{
				{"0", "stopped cleanly after SIGINT/SIGTERM (also -h/--help)"},
				{"1", "could not start or failed: port in use, data directory locked by another serve, salt mismatch, unprotected non-loopback address, newer database schema, ..."},
				{"2", "usage error: unknown flag or bad flag value"},
			},
		}
	case "status":
		return cmdHelp{
			usage: []string{"swarmwatch status [-url URL] [-wait D] [-ca-file PEM] [-timeout D] [--json]"},
			description: `Asks a running server how it is: GET /api/v1/healthz (with the version
when the caller may see it), /api/v1/readyz, the auth mode and the
caller's role (/api/v1/auth/whoami) and, when reads are allowed, the
number of root runs (/api/v1/runs, counted up to 1000). It changes nothing.

With --json it prints one object with a stable schema:
  {"ok": true, "checks": [{"name": "api.healthz", "ok": true, "detail": "...", "fix": ""}]}
Check names: api.healthz, api.readyz, auth, runs. ok is false when any
check failed; "fix" says what to do next. In token/oidc/proxy mode without
SWARMWATCH_API_TOKEN the auth check passes (login required) and runs is
left out.`,
			env: []envVar{envURL, envAPITok},
			examples: []string{
				"swarmwatch status",
				"swarmwatch status --json",
				"SWARMWATCH_API_TOKEN=... swarmwatch status -url https://swarmwatch.example.com --json",
			},
			exits: []exitCodeDoc{
				{"0", "every check passed (also -h/--help)"},
				{"1", "a check failed or the server is unreachable (see each check's fix)"},
				{"2", "usage error"},
			},
		}
	case "verify":
		return cmdHelp{
			usage: []string{"swarmwatch verify [-url URL] [-otlp-http URL] [-wait D] [-ca-file PEM] [-timeout D] [-skip-ingest] [--json]"},
			description: `End-to-end check of a running server, for install scripts and agents:
  api.healthz, api.readyz   the API answers and is ready
  auth, runs                auth mode, the caller's role, and reads work
  otlp.auth                 OTLP/HTTP without a token is refused (401) when a
                            token is in use (or with -skip-ingest); on a
                            token-free loopback receiver it is accepted
  otlp.ingest               one synthetic invoke_agent span (agent name
                            swarmwatch-verify) is accepted by OTLP/HTTP
  run.visible               that span shows up as a run in /api/v1/runs
The ingest token is read like serve reads it: SWARMWATCH_INGEST_TOKEN, else
the file in SWARMWATCH_INGEST_TOKEN_FILE. Reading the run back needs read
access: in token/oidc/proxy mode set SWARMWATCH_API_TOKEN to a viewer
token. Each run of verify leaves one small run named swarmwatch-verify.

-skip-ingest sends no span: use it when you have no ingest token at hand
(e.g. a Kubernetes install checked through kubectl port-forward after
'helm test', which already ingests a span in-cluster).

--json prints {"ok": bool, "checks": [{"name","ok","detail","fix"}]}, the
same schema as status.`,
			env: []envVar{envURL, envAPITok,
				{"SWARMWATCH_INGEST_TOKEN", "OTLP bearer token for the synthetic span"},
				{"SWARMWATCH_INGEST_TOKEN_FILE", "file holding the OTLP bearer token, when SWARMWATCH_INGEST_TOKEN is unset"},
			},
			examples: []string{
				"# default local instance",
				"swarmwatch verify --json",
				"# other ports",
				"swarmwatch verify -url http://127.0.0.1:17317 -otlp-http http://127.0.0.1:14318 --json",
				"# right after starting serve: wait until it is ready",
				"swarmwatch verify -wait 30s --json",
				"# a hub: OTLP over TLS with a private CA, ingest token from a file, token login",
				"SWARMWATCH_INGEST_TOKEN_FILE=/etc/swarmwatch/ingest-token SWARMWATCH_API_TOKEN=... \\",
				"  swarmwatch verify -url http://127.0.0.1:7317 -otlp-http https://hub.lan:4318 -ca-file ca.pem --json",
				"# Kubernetes through port-forwards, no token at hand",
				"swarmwatch verify -url http://127.0.0.1:17317 -otlp-http http://127.0.0.1:14318 -skip-ingest --json",
			},
			exits: []exitCodeDoc{
				{"0", "every check passed (also -h/--help)"},
				{"1", "a check failed or the server is unreachable (see each check's fix)"},
				{"2", "usage error"},
			},
		}
	case "backup":
		return cmdHelp{
			usage: []string{"swarmwatch backup -out DIR [-data-dir DIR] [-db PATH] [-salt-file FILE] [-keep N]"},
			description: `Writes one backup into DIR/swarmwatch-<UTC time>/: a consistent snapshot of
the database (VACUUM INTO), the salt and a manifest (version, schema,
size, SHA-256). Safe while serve runs. The salt is never created here: a
backup without the salt its hashes were made with is not restorable.
Prints: <backup dir> TAB <bytes> TAB schema <versions>.
serve -backup-dir does the same on a schedule. See: swarmwatch help backup.`,
			env:      []envVar{envDataDir, envSalt},
			examples: []string{"swarmwatch backup -out /var/backups/swarmwatch -keep 7", "swarmwatch backup -data-dir /var/lib/swarmwatch -out /mnt/nas/swarmwatch"},
		}
	case "scrub":
		return cmdHelp{
			usage: []string{"swarmwatch scrub [-data-dir DIR] [-db PATH] [-salt-file FILE] [-vacuum] [-force] [serve's -cost-config, -alerts, -colony-config, -keep-metric-labels]"},
			description: `Re-applies the privacy policy (the attribute and metric-label allowlist,
identity hashing, name bounds) to the rows already in a database: span
and event attributes and names, metric point and rollup labels, alert
labels and summaries. serve does this on its first start after an
upgrade (and VACUUMs when the volume has room); this command does it with
serve stopped, e.g. to VACUUM when serve had no room or to check the
result. Identity hashes already stored are kept, so they still join with
new data. serve must be stopped (the data-directory lock is checked).
-vacuum then rebuilds the file (VACUUM) so no free page keeps the old
bytes; it needs free disk space about the size of the database.
Backups, pre-migration copies (<db>.pre-migrate-*) and any other copy taken
before the scrub still hold the old values: replace them with a new backup
and delete the old ones.
Pass serve's -cost-config, -alerts, -colony-config and -keep-metric-labels
so the metric labels they match on are kept.
Prints how many rows changed per table.`,
			env: []envVar{envDataDir, envSalt,
				{"SWARMWATCH_COST_CONFIG", "default for -cost-config"},
				{"SWARMWATCH_COLONY_CONFIG", "default for -colony-config"},
				{"SWARMWATCH_KEEP_METRIC_LABELS", "default for -keep-metric-labels"}},
			examples: []string{
				"# after upgrading: stop serve, scrub and vacuum, take a fresh backup, start serve",
				"swarmwatch scrub -data-dir /var/lib/swarmwatch -vacuum",
				"swarmwatch backup -data-dir /var/lib/swarmwatch -out /var/backups/swarmwatch",
			},
			exits: []exitCodeDoc{
				{"0", "scrubbed (or nothing to do) (also -h/--help)"},
				{"1", "data directory in use by serve, salt missing or mismatched, database unreadable, VACUUM failed (disk full)"},
				{"2", "usage error"},
			},
		}
	case "restore":
		return cmdHelp{
			usage: []string{"swarmwatch restore -from DIR [-data-dir DIR] [-db PATH] [-force] [-verify] [-once ID]"},
			description: `Verifies a backup (manifest checksum, integrity, salt) and installs it into
the data directory: the database and <data-dir>/salt. serve must be
stopped (the data-directory lock is checked). An existing database is only
replaced with -force, and is moved aside (kept), never deleted. -from may
be one backup or a directory of backups (the newest is used). -verify only
checks. If serve reads its salt from SWARMWATCH_SALT_FILE (a mounted
Secret), that file must hold the backup's salt: serve refuses a mismatch.
See: swarmwatch help backup.`,
			env: []envVar{envDataDir, {"SWARMWATCH_SALT_FILE", "when set, restore reminds you that this file must hold the backup's salt"}},
			examples: []string{
				"swarmwatch restore -from /var/backups/swarmwatch -verify",
				"swarmwatch restore -from /var/backups/swarmwatch -data-dir /var/lib/swarmwatch -force",
				"# init container: restore once, never again on restart",
				"swarmwatch restore -from /backups -data-dir /data -once seed-1",
			},
			exits: []exitCodeDoc{
				{"0", "restored, verified, or already restored with this -once id (also -h/--help)"},
				{"1", "verification failed, database exists without -force, data directory in use by serve, ..."},
				{"2", "usage error (e.g. -from missing)"},
			},
		}
	case "env":
		return cmdHelp{
			usage: []string{"swarmwatch env [-grpc URL] [-http URL] <claude-code|copilot-cli|gemini-cli>",
				"swarmwatch env [-http URL] [-codex-config FILE [-write]] codex",
				"swarmwatch env [-http URL] agy"},
			description: `Prints shell exports that turn on a runtime's OpenTelemetry and point it at
swarmwatch, for eval "$(swarmwatch env <runtime>)". Content capture (prompts,
responses) is never turned on. Codex reads telemetry from
~/.codex/config.toml, not the environment: 'env codex' prints the [otel]
table, -codex-config merges it into a file, -write saves it (keeping a
.bak). Antigravity CLI (agy) has no OpenTelemetry: 'env agy' prints, as
comments, how to run it through 'swarmwatch wrap' instead. Point -grpc/-http
at a non-default or remote server; a server that requires an ingest token
also needs OTEL_EXPORTER_OTLP_HEADERS (see: swarmwatch help agents).

Host name: the exports include OTEL_RESOURCE_ATTRIBUTES (your current value
with everything in it kept) plus swarmwatch.host.name and host.name, so runs
show under a name you choose: -host-name or SWARMWATCH_HOST_NAME, else the
OS hostname lower-cased without .local. A host.name or swarmwatch.host.name
already in OTEL_RESOURCE_ATTRIBUTES wins and is never duplicated;
-host-name none adds nothing. For codex the export line is printed as a
comment (config.toml has no key for it).`,
			env: []envVar{
				{envHostName, "default for -host-name"},
				{"OTEL_RESOURCE_ATTRIBUTES", "read: merged into the printed value, every entry kept"},
			},
			subsTitle: "Runtimes",
			subs: []subcommand{
				{"claude-code", "swarmwatch env [-grpc URL] claude-code", "Claude Code: metrics, logs and traces over OTLP/gRPC",
					"Sets CLAUDE_CODE_ENABLE_TELEMETRY=1, CLAUDE_CODE_ENHANCED_TELEMETRY_BETA=1 (traces:\nexact subagent trees), OTEL_{METRICS,LOGS,TRACES}_EXPORTER=otlp,\nOTEL_EXPORTER_OTLP_PROTOCOL=grpc, OTEL_EXPORTER_OTLP_ENDPOINT=<-grpc>,\nOTEL_METRIC_EXPORT_INTERVAL=10000, OTEL_LOGS_EXPORT_INTERVAL=5000.\n\n  eval \"$(swarmwatch env claude-code)\"; claude -p \"...\"\n\nFor plan-window (rate limit) usage also install the status line:\nswarmwatch help statusline."},
				{"copilot-cli", "swarmwatch env [-http URL] copilot-cli", "GitHub Copilot CLI: OTLP/HTTP",
					"Sets COPILOT_OTEL_ENABLED=true, OTEL_EXPORTER_OTLP_ENDPOINT=<-http>,\nOTEL_EXPORTER_OTLP_PROTOCOL=http/protobuf.\n\n  eval \"$(swarmwatch env copilot-cli)\"; copilot"},
				{"gemini-cli", "swarmwatch env [-grpc URL] gemini-cli", "Gemini CLI: OTLP/gRPC, prompt logging off",
					"Sets GEMINI_TELEMETRY_ENABLED=true, GEMINI_TELEMETRY_TARGET=local,\nGEMINI_TELEMETRY_OTLP_ENDPOINT=<-grpc>, GEMINI_TELEMETRY_OTLP_PROTOCOL=grpc and\nGEMINI_TELEMETRY_LOG_PROMPTS=false (Gemini CLI logs prompts by default).\n\n  eval \"$(swarmwatch env gemini-cli)\"; gemini"},
				{"codex", "swarmwatch env [-http URL] [-codex-config FILE [-write]] codex", "OpenAI Codex CLI: [otel] table in ~/.codex/config.toml",
					"Prints (or merges into -codex-config) an [otel] table with exporter,\ntrace_exporter and metrics_exporter set to otlp-http at <-http>/v1/logs,\n/v1/traces and /v1/metrics, and log_user_prompt = false. Existing keys\nare replaced in place; everything else is kept byte for byte.\n\n  swarmwatch env -codex-config ~/.codex/config.toml -write codex"},
				{"agy", "swarmwatch env [-http URL] agy", "Google Antigravity CLI: no OpenTelemetry, use swarmwatch wrap",
					"agy sends its telemetry to Google and has no OTLP exporter, so there is\nnothing to export. Prints comments only (safe to eval) that say to run it\nthrough wrap, which runs agy --output-format stream-json in print mode\n(agy -p) and sends the run, turns, model calls (tokens) and tool steps to <-http>:\n\n  swarmwatch wrap -- agy -p \"...\"\n\nSee: swarmwatch help wrap."},
			},
			examples: []string{
				"eval \"$(swarmwatch env claude-code)\"",
				"eval \"$(swarmwatch env -grpc http://127.0.0.1:14317 claude-code)\"",
				"eval \"$(swarmwatch env -http http://127.0.0.1:4318 copilot-cli)\"",
				"eval \"$(swarmwatch env -host-name work-laptop claude-code)\"",
				"swarmwatch env -codex-config ~/.codex/config.toml -write codex",
				"swarmwatch env agy",
			},
		}
	case "wrap":
		return cmdHelp{
			usage: []string{"swarmwatch wrap [flags] -- <command> [args...]"},
			description: `Runs an agent CLI with its telemetry turned on (as 'swarmwatch env' would,
without overriding variables you already set) and stamps a fresh run id in
OTEL_RESOURCE_ATTRIBUTES (swarmwatch.run.id). A wrap started inside another
wrapped process also stamps swarmwatch.run.parent_id, so swarmwatch links
the child run to its launcher across processes and hosts. TRACEPARENT is
passed through untouched. -runtime auto recognises claude, copilot,
gh-copilot and agy; name gemini-cli or codex explicitly (codex takes its
telemetry settings from its config file: see 'swarmwatch help env codex');
-runtime none only stamps run ids. Signals are forwarded to the command.
Like env, wrap also adds swarmwatch.host.name and host.name (-host-name,
SWARMWATCH_HOST_NAME, else the normalised OS hostname) unless they are
already set; nested wraps keep the outer name.

Exit status: when the command exits, wrap sends one swarmwatch.run.exited
record (run id, exit status or signal, duration; nothing else) to -http.
swarmwatch closes the run that carries the same run id: still-open work
becomes error (non-zero status or a signal; its turns get error.type
exit_<N> or signal_<NAME>) or done (status 0). A runtime that dies without
reporting an error, such as Codex losing its websocket, then shows as
failed instead of stalled. If -http cannot be reached, wrap says so once on
stderr and still exits with the command's status.

Antigravity CLI has no OpenTelemetry. For print mode, agy -p "...", wrap
reads its stream-json output and sends, over OTLP/HTTP to -http, one
invoke_agent span per turn, a chat span per model call (input, output, thinking and
cache-read tokens) and an execute_tool span per tool step (tool name,
timing, outcome). Prompts, responses, tool arguments and results are never
sent. What you see depends on agy's own output format option:
  none given    wrap runs agy --output-format stream-json and prints the
                text agy would have printed (each response, a newline
                between them); lines that are not events pass through
  stream-json   passed through byte for byte
  json          passed through; the turn and its total usage only (no
                per-call or tool detail)
  text          runs unchanged; no run shows
An interactive session (agy without -p) also runs unchanged and shows no
run: agy reports nothing outside print mode (its hooks could, but carry no
token usage; not used). The model shows only when given as agy --model
<name> (the stream does not name it). agy's stderr is never touched.`,
			env: []envVar{
				{"SWARMWATCH_RUN_ID", "read: the launcher's run id (becomes the parent); set for the child"},
				{"OTEL_RESOURCE_ATTRIBUTES", "read and extended with the run ids and the host name"},
				{envHostName, "default for -host-name"},
				{"TRACEPARENT", "passed through unchanged (exact trace edges when the runtime honours it)"},
				{"SWARMWATCH_INGEST_TOKEN", "read: bearer token for wrap's own records (else SWARMWATCH_INGEST_TOKEN_FILE, else OTEL_EXPORTER_OTLP_HEADERS)"},
				{"OTEL_EXPORTER_OTLP_CERTIFICATE", "read: a private CA for an https -http endpoint"},
			},
			examples: []string{
				"swarmwatch wrap -- claude -p \"use two subagents to ...\"",
				"swarmwatch wrap -runtime gemini-cli -- gemini",
				"swarmwatch wrap -- agy -p \"fix the failing test\"",
				"swarmwatch wrap -http https://hub.example.lan:4318 -- agy -p \"...\" --model <model>",
				"swarmwatch wrap -print-env -- claude",
			},
			exits: []exitCodeDoc{
				{"N", "the wrapped command's own exit status (255 if it was killed by a signal)"},
				{"0", "-print-env or -h/--help"},
				{"1", "wrap itself failed (e.g. the command was not found)"},
				{"2", "usage error (e.g. no command after --)"},
			},
		}
	case "statusline":
		return cmdHelp{
			usage: []string{"swarmwatch statusline [flags]"},
			description: `Claude Code status-line forwarder. Claude Code runs the status-line command
with a JSON document on stdin; this command forwards only session_id and
rate_limits.* (5-hour, 7-day, spend-limit windows) to POST
/api/v1/plan-windows and prints a status line. Paths, transcript and other
fields are never sent. It never fails the status line: errors are silent
unless -v. Plan-window posts are admin-only: in token mode set
SWARMWATCH_API_TOKEN to an admin token.

~/.claude/settings.json:

  "statusLine": {"type": "command", "command": "swarmwatch statusline"}

To keep an existing status-line script, chain it (it gets the same stdin):

  "statusLine": {"type": "command", "command": "swarmwatch statusline -exec '~/.claude/statusline.sh'"}`,
			env: []envVar{envURL, {"SWARMWATCH_API_TOKEN", "bearer token for the post (admin role in token mode; -api-token in auth mode none)"}},
			examples: []string{
				"echo '{\"session_id\":\"s1\",\"rate_limits\":{\"five_hour\":{\"used_percentage\":42}}}' | swarmwatch statusline -v",
			},
			exits: []exitCodeDoc{
				{"0", "always, even when forwarding fails (also -h/--help)"},
				{"2", "usage error"},
			},
		}
	case "record":
		return cmdHelp{
			usage: []string{"swarmwatch record [-o FILE] [-grpc ADDR] [-http ADDR]"},
			description: `Developer tool: listens for OTLP like serve and appends every request,
unredacted, to a JSON Lines fixture file until Ctrl-C. Do not commit raw
captures: sanitise them first (go run ./tools/sanitize in a checkout). Stop
serve first or use other addresses: both default to 4317/4318.`,
			examples: []string{"swarmwatch record -o claude.jsonl", "swarmwatch record -o x.jsonl -grpc 127.0.0.1:14317 -http 127.0.0.1:14318"},
			exits: []exitCodeDoc{
				{"0", "stopped with Ctrl-C/SIGTERM (also -h/--help)"},
				{"1", "could not open the file or listen"},
				{"2", "usage error"},
			},
		}
	case "demo":
		return cmdHelp{
			usage: []string{"swarmwatch demo [-data-dir DIR] [-listen ADDR] [--open] [-load-only]"},
			description: `Serves built-in synthetic demo data, so you can look around without an
agent: a release swarm (an orchestrator fanning out to a planner, coder,
tester and reviewer; the planner to two researchers, one of them to a
fetcher), a tester that fails now and then, a workflow whose review gate is
waiting, Claude Code sessions on a plan whose five-hour window is at 81 %,
llama.cpp and vLLM endpoints with an hour of readings, two hosts with power
readings and a tariff, a resolved alert and offline calibration items.

The data is embedded in the binary (no checkout needed), generated by a
committed script from fixed seeds (no real identities or content), and
re-anchored to now on every start: the newest run ended a couple of
minutes ago. It lives in its own data directory (default ~/.swarmwatch-demo),
never in the real one; demo refuses your real data directory and any
database that is not demo data, and replaces its demo database on each
start. The demo opens no OTLP receivers and listens on 127.0.0.1:7327, so it
runs next to a real 'swarmwatch serve'. The UI shows a "Demo data" ribbon;
its Clear demo button stops the demo server and deletes the demo database.
-load-only loads the database and exits.`,
			env: []envVar{
				{"SWARMWATCH_DEMO_DIR", "default for -data-dir (default ~/.swarmwatch-demo)"},
			},
			examples: []string{
				"swarmwatch demo --open",
				"# somewhere else, on another port",
				"swarmwatch demo -data-dir \"$(mktemp -d)\" -listen 127.0.0.1:17327",
				"# done: remove it (or use Clear demo in the UI)",
				"rm -r ~/.swarmwatch-demo",
			},
			exits: []exitCodeDoc{
				{"0", "stopped cleanly (Ctrl-C, SIGTERM or Clear demo), or -load-only finished (also -h/--help)"},
				{"1", "could not load or serve: the data directory is the real one or holds non-demo data, the port is in use, ..."},
				{"2", "usage error"},
			},
		}
	case "replay":
		return cmdHelp{
			usage: []string{"swarmwatch replay [-db PATH] [-data-dir DIR | -fixture] [-shift-to-now] [-cost-config FILE] FIXTURE.jsonl..."},
			description: `Replays fixture files (from 'record') through the full pipeline into a
database, prints the newest root runs, then where each file went: the
database (-db, relative to the current directory) and the salt (in
-data-dir). Identities are hashed with the install salt (from -data-dir,
or SWARMWATCH_SALT_FILE), like serve, so a replayed database can be
served: swarmwatch serve -db demo.db. -fixture uses an empty salt instead
(reproducible hashes, for test goldens only).

Recorded fixtures keep their original timestamps, so views keyed to now
(the last 24 hours, the last 7 days) would show them as old or not at all.
-shift-to-now moves every timestamp so the newest record lands at the
present, keeping the spacing. A database that replay created is marked as
fixture data: serve keeps it whole instead of pruning it by age
(-retention). The fixtures in a checkout's testdata/otlp/ make a demo; so
does 'swarmwatch demo', with no checkout.`,
			env: []envVar{envDataDir, envSalt},
			examples: []string{
				"swarmwatch replay -shift-to-now -db demo.db testdata/otlp/*.jsonl",
				"swarmwatch serve -db demo.db --open",
			},
		}
	case "scrape":
		return cmdHelp{
			usage: []string{"swarmwatch scrape [-profile P] <metrics-url | ollama-base-url>"},
			description: `Scrapes one Prometheus endpoint once and prints the samples it would store:
a quick check before adding a target to serve -scrape or -scrape-config.
Profiles: generic; llamacpp (also polls /slots); vllm; ollama (give the
base URL, e.g. http://127.0.0.1:11434).`,
			examples: []string{"swarmwatch scrape -profile llamacpp http://127.0.0.1:8080/metrics", "swarmwatch scrape -profile ollama http://127.0.0.1:11434"},
		}
	case "ligus":
		return cmdHelp{
			usage: []string{"swarmwatch ligus [-ligus PATH | -facts FILE|DIR|-] [-data-dir DIR] [-db PATH] [-once]"},
			description: `Reads Ligus's content-free facts export (ligus.facts.v1) into the store.
By default it runs 'ligus facts export --jsonl --since <cursor>' every
-interval and keeps its cursor in the store; -facts reads a JSONL file, a
directory of *.jsonl exports, or stdin (-, implies -once) instead. It
never opens Ligus's database. Use a separate swarmwatch database file from
Ligus's. It uses the salt in <data-dir>/salt (created if missing). Without
-once it runs until SIGINT/SIGTERM.`,
			env:      []envVar{envDataDir, envSalt, {"LIGUS_DATA_DIR (and the rest)", "the environment is passed through to the Ligus CLI (swarmwatch's own SWARMWATCH_* settings are not)"}},
			examples: []string{"swarmwatch ligus -once", "ligus facts export --jsonl | swarmwatch ligus -facts -", "swarmwatch ligus -interval 10s"},
		}
	case "alerts":
		return cmdHelp{
			usage: []string{"swarmwatch alerts [-config FILE] defaults|rules"},
			description: `Prints alert configuration. serve evaluates the rules itself (-alerts,
-alert-interval) and sends to the webhooks/ntfy in its config; 'rules'
gives the same rules to an external Prometheus instead.`,
			subs: []subcommand{
				{"defaults", "swarmwatch alerts defaults", "print the built-in rules as a config file to start from",
					"Prints the built-in rules as JSON ({\"rules\": [...]}). Edit it, add\nwebhooks or ntfy, and pass it to serve -alerts FILE."},
				{"rules", "swarmwatch alerts [-config FILE] rules", "print the rules as a Prometheus rule file over swarmwatch's /metrics",
					"Prints a Prometheus rule file (groups: ...) for the rules in -config\n(default: built-in), including server health rules (stale backups, low\ndisk, refused ingest, assembly lag)."},
			},
			examples: []string{"swarmwatch alerts defaults > alerts.json", "swarmwatch serve -alerts alerts.json", "swarmwatch alerts -config alerts.json rules > swarmwatch-rules.yaml"},
		}
	case "calibrate":
		return cmdHelp{
			usage: []string{"swarmwatch calibrate [-data-dir DIR] [-db PATH] import FILE.jsonl..."},
			description: `Imports offline calibration data: a fixed task set run through a
judge-graded benchmark harness, one JSON object per line. It lands as
source=offline and never mixes with live outcomes.`,
			subs: []subcommand{
				{"import", "swarmwatch calibrate [-db PATH] import FILE.jsonl...", "import offline calibration JSONL files",
					"Each line is one JSON object: item_id, agent, model, task_type,\nconfidence (0..1), success (the judge's verdict), time (RFC 3339), and\noptionally estimate_seconds, actual_seconds, judge_model,\njudge_prompt_version. Prints how many items each file imported."},
			},
			env:      []envVar{envDataDir},
			examples: []string{"swarmwatch calibrate import offline.jsonl"},
		}
	case "version":
		return cmdHelp{
			usage:    []string{"swarmwatch version [--json]", "swarmwatch --version"},
			examples: []string{"swarmwatch version", "swarmwatch version --json"},
		}
	case "help":
		return cmdHelp{
			usage: []string{"swarmwatch help [<command> [<subcommand>] | <topic>]"},
			description: `Prints the command list and topics, a command's manual page (the same as
'swarmwatch <command> -h'), a subcommand's page, or a guide. 'help all'
prints everything in one page: a good first read for a coding agent.`,
			examples: []string{"swarmwatch help", "swarmwatch help serve", "swarmwatch help alerts rules", "swarmwatch help deploy", "swarmwatch help all"},
		}
	}
	return cmdHelp{}
}
