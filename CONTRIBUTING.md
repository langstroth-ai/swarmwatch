# Contributing

Thanks for helping. This document covers how to set up a checkout, build
and run swarmwatch, run the tests CI runs, and get a change merged.

Before you start on anything larger than a small fix, open an issue (or
comment on an existing one) so we can agree on the approach. Questions go to
[GitHub Discussions](https://github.com/langstroth-ai/swarmwatch/discussions)
([SUPPORT.md](SUPPORT.md)). Security problems never go in a public issue:
see [SECURITY.md](SECURITY.md). Everyone taking part follows the
[Code of Conduct](CODE_OF_CONDUCT.md).

Running and deploying swarmwatch is covered in [docs/install.md](docs/install.md),
[docs/deploy/README.md](docs/deploy/README.md) and
[docs/operations.md](docs/operations.md). This file is about changing it.

## Prerequisites

| Tool | Version | Needed for |
|---|---|---|
| Go | the `toolchain` line in `go.mod` (go1.27.5; the `go` line, 1.27.0, is the minimum). With the default `GOTOOLCHAIN=auto`, any recent Go downloads it. | everything |
| Node.js and npm | 22.22+, 24.15+ or 26+ (the `engines` of the UI's dependencies). CI and the container image use Node 26. | `ui/` |
| golangci-lint | v2.15.0 (what CI pins). Optional: `make lint` falls back to `go run` at that version. | `make lint`, `make fmt` |
| Helm | v3 (CI uses v3.22.1) | `make chart-test`, and the chart tests in `go test` (they skip without helm) |
| shellcheck | any recent | `make deploy-test`, `make release-test` |
| actionlint | v1.7.12 (CI runs `go run github.com/rhysd/actionlint/cmd/actionlint@v1.7.12`) | `make release-test` |
| Ruby and Python 3 | any recent | `make release-test` |
| Docker and kind | any recent | the kind end-to-end test, if you run it locally (optional) |

You don't need a C compiler: the SQLite driver (`modernc.org/sqlite`) is
pure Go, and release builds use `CGO_ENABLED=0`.

## Repository layout

| Path | What's there |
|---|---|
| `cmd/swarmwatch/` | the CLI: every subcommand, its flags and its help text (`help/*.txt` are the embedded guides) |
| `internal/model/` | the shared vocabulary (spans, events, metric points, runs, cost rows); imports nothing internal |
| `internal/ingest/` | the OTLP gRPC and HTTP receivers, limits, auth, fixture replay |
| `internal/normalize/` | per-runtime mappers from OTLP to the model |
| `internal/redact/` | the attribute allowlist, hashing and scrubbing |
| `internal/rungraph/` | run-tree assembly from spans, links and exit records |
| `internal/scrape/` | Prometheus scraping and the inference-server profiles |
| `internal/cost/`, `internal/ledger/` | prices, plans, energy and the cost ledger |
| `internal/store/` | the `store.Store` interface and its SQLite implementation (`sqlite/migrations/`) |
| `internal/api/`, `internal/auth/` | the JSON API, the UI's endpoints and the auth modes |
| `ui/` | the React + Vite web UI; `ui/dist` is embedded into the binary (`ui/embed.go`) |
| `deploy/helm/swarmwatch/` | the Helm chart; `deploy/helm/*_test.go` are its render tests |
| `hack/deploy/` | the deploy scripts behind the `make k8s-*` and `make local-*` targets |
| `testdata/` | sanitized golden fixtures |
| `tools/` | the fixture sanitizer, synthetic fixtures and the demo data generator |
| `docs/adr/` | architecture decision records |

## Building

`make help` lists every target. The ones you will use most:

```sh
make all         # build the UI (npm ci + vite build), then bin/swarmwatch with the UI embedded
make build       # bin/swarmwatch only; without a built UI it serves a short placeholder page
make ui          # build the UI into ui/dist
make size        # print the release binary size (CI fails at 80 MB or more)
make clean       # remove bin/ and dist/
```

## Running locally

Use a throwaway data directory, so you never touch the default
`~/.swarmwatch` or its salt:

```sh
make all
D=$(mktemp -d)
bin/swarmwatch replay -shift-to-now -data-dir "$D" -db "$D/swarmwatch.db" testdata/otlp/*.jsonl
bin/swarmwatch serve -data-dir "$D" --open
```

`serve` listens on loopback only by default: the API and UI on
`127.0.0.1:7317`, OTLP/gRPC on `127.0.0.1:4317` and OTLP/HTTP on
`127.0.0.1:4318`. Point a real agent at it with
`eval "$(bin/swarmwatch env claude-code)"` (or `codex`, `copilot-cli`,
`gemini-cli`), or run the agent through `bin/swarmwatch wrap -- <cli> ...`.
`bin/swarmwatch demo` serves built-in synthetic data from its own data
directory on port 7327.

For UI work, run `serve` as above and, in another terminal:

```sh
cd ui && npm ci && npm run dev    # Vite dev server; /api is proxied to 127.0.0.1:7317
```

`make run` also works, but it keeps `swarmwatch-dev.db` in the checkout and
the salt in the default data directory.

## Tests

Every pull request runs `.github/workflows/ci.yml`. Its last job, `ci-ok`,
passes only when every other job passed; it is the one required check.

| CI job | What it runs | Locally |
|---|---|---|
| `go` | `go vet ./...`, `go test -race -count=1 ./...`, `make fixtures-check` and the binary size budget | `go vet ./... && make race && make fixtures-check && make size` |
| `vuln` | govulncheck v1.9.0 (blocking) | `go run golang.org/x/vuln/cmd/govulncheck@v1.9.0 ./...` |
| `lint` | golangci-lint v2.15.0 with `.golangci.yml` | `make lint` |
| `ui` | `npm ci`, `node scripts/audit.mjs` (npm audit, blocking), `npm run typecheck`, `npm test` (vitest), `npm run build` | `make ui-test && make ui`, and `cd ui && node scripts/audit.mjs` |
| `binary-with-ui` | `make all`, then replays the fixtures and smoke-tests `serve` | `make all` and the steps under "Running locally" |
| `targets` | cross-builds every release target (darwin and linux, amd64 and arm64) through `.github/actions/build-swarmwatch` | e.g. `GOOS=linux GOARCH=arm64 CGO_ENABLED=0 make build` |
| `release-tooling` | actionlint, shellcheck on `scripts/*.sh`, `ruby scripts/test-release-workflow.rb`, `bash scripts/test-tap-push.sh` | `make release-test` |
| `kind-e2e` | builds the image, `helm lint --strict`, the chart render tests (`deploy/helm/swarmwatch/ci/render-test.sh`), installs the chart on kind under Pod Security `restricted`, `helm test`, a `helm upgrade`, then replays the fixtures over OTLP/HTTP and checks the run tree | `make chart-test`; the full job needs Docker and kind |

Other local targets: `make test` (the Go tests without `-race`) and
`make deploy-test` (shellcheck and offline tests of `hack/deploy`).

Before you push, run at least `make race` and `make lint`, plus
`make ui-test` if you touched `ui/`, `make chart-test` if you touched the
chart, and `make release-test` if you touched `.github/workflows/` or
`scripts/`.

## Ground rules

1. **Tests with every change.** Behavior that depends on a runtime's
   telemetry is tested against a golden fixture under `testdata/`. When a
   runtime changes its telemetry, add a new fixture next to the old one
   (fixture names carry the runtime version) instead of editing the old one.
2. **Package boundaries.** `internal/model` is the shared vocabulary and
   imports nothing internal. Ingest-side packages never import `api`; the
   API only talks to `store.Store`. New storage backends implement
   `store.Store` and must pass the same tests.
3. **Store changes are an interface method, a migration and a test.**
   Migrations live in `internal/store/sqlite/migrations/` and only add
   tables, columns or indexes. Never edit a merged migration; add a new one
   with the next free number.
4. **Privacy is not optional.** Never set runtime content-capture flags,
   never store prompt or response text, and never commit real hosts, IPs,
   emails, usernames or paths. Stored attributes are an allowlist
   (`internal/redact/allowlist.go`): a new attribute is dropped until you
   add it there with the narrowest value class that fits.
5. **Decisions get an ADR** when they are hard to reverse (see below).
6. **Documentation ships with the change.** Every command documents itself
   in `--help` and in the guides under `cmd/swarmwatch/help/`. Update those,
   the README or `docs/` in the same pull request, and add a line to the
   unreleased section of `CHANGELOG.md` for anything a user would notice.

## Fixtures and sanitization

Fixtures follow [ADR 0002](docs/adr/0002-fixture-format-and-sanitization.md):
one JSON Lines file per capture, each line one OTLP export request tagged
with its signal, named `testdata/otlp/<runtime>-<version>-<scenario>.jsonl`.
Non-OTLP fixtures (Prometheus text, llama.cpp `/slots` and `/props`, Ligus
facts) live in `testdata/<source>/` with hosts, IPs and paths replaced by
generic values.

The policy:

- Record with content capture off, using one tiny, cheap prompt.
- Always run the capture through `tools/sanitize`. It drops identity
  attributes, replaces content with `<REDACTED>` and rewrites ids
  deterministically so joins survive.
- Sanitization is best-effort. **Read every new fixture before you commit
  it.**
- `make fixtures-check` (run in CI) fails on emails from common providers,
  home-directory paths and IPv4 addresses in `testdata/`,
  `internal/demo/data` and any `deploy/*/fixtures`, and on stale demo data.
  It is a backstop, not a substitute for reading the file.

### Recording a new fixture

```sh
go run ./cmd/swarmwatch record -o /tmp/raw.jsonl &        # listens on :4317/:4318
eval "$(go run ./cmd/swarmwatch env claude-code)"          # point the runtime at it
claude -p "..."                                            # one tiny, cheap prompt
kill %1
go run ./tools/sanitize /tmp/raw.jsonl > testdata/otlp/<runtime>-<version>-<scenario>.jsonl
make fixtures-check
```

Antigravity CLI (agy) has no OpenTelemetry; `swarmwatch wrap` reads its
`--output-format stream-json` output. Keep the agy transcript as well as
the OTLP it turns into, so a change in agy's stream shows up in tests:

```sh
agy -p "..." --output-format stream-json > /tmp/agy-raw.jsonl     # one tiny prompt
go run ./tools/sanitize -agy /tmp/agy-raw.jsonl > testdata/agy/agy-<version>-<scenario>.stream.jsonl
go run ./cmd/swarmwatch record -o /tmp/raw.jsonl -grpc '' -http 127.0.0.1:24318 &
# a stand-in "agy" that prints the sanitized transcript, run through wrap:
printf '#!/bin/sh\ncat %s\n' "$PWD/testdata/agy/agy-<version>-<scenario>.stream.jsonl" > /tmp/agy && chmod +x /tmp/agy
go run ./cmd/swarmwatch wrap -http http://127.0.0.1:24318 -- /tmp/agy -p x
kill %1
go run ./tools/sanitize /tmp/raw.jsonl > testdata/otlp/agy-<version>-<scenario>.jsonl
make fixtures-check
```

Scenarios you can't record (an error a runtime rarely produces, a server you
don't have) are written as synthetic fixtures by `tools/synthfixtures`;
their file names say `synthetic`.

### The built-in demo data

`swarmwatch demo` serves the files in `internal/demo/data/`, which
`tools/demodata` generates from fixed seeds (synthetic ids, no content, no
network addresses). Change the scenario in `tools/demodata/main.go`, then:

```sh
go run ./tools/demodata      # rewrite internal/demo/data
make fixtures-check          # also fails when the committed files are stale
```

## Adding a runtime

A runtime is an agent CLI or framework that sends OTLP. Most of the work is
in `internal/normalize`:

1. Capture a fixture (above) and commit it under `testdata/otlp/`.
2. Add a `Runtime*` constant in `internal/model/model.go` and recognize the
   runtime's `service.name` in `runtimeOf`
   (`internal/normalize/normalize.go`). A sender can also name itself with
   the resource attribute `swarmwatch.runtime.name`.
3. If the runtime departs from the OTel GenAI semantic conventions, add a
   mapper in its own file (see `claude.go`, `codex.go`, `copilot.go`,
   `gemini.go`) that implements `span` and `event`, and return it from
   `mapperFor`. Implement `spanEvent` if the runtime reports signals as
   span events, and `keepLog` to drop high-volume records swarmwatch
   doesn't use. A runtime that follows the conventions needs no mapper:
   `genaiMapper` handles it.
4. Allowlist any new attribute keys you need in
   `internal/redact/allowlist.go`.
5. Test against the fixture: normalization, the run tree it assembles
   (`internal/rungraph`), and no unmapped roots.
6. If `swarmwatch env` should configure the runtime, add it to `runtimeEnv`
   and `envRuntimes` in `cmd/swarmwatch/env.go`, with content capture off,
   and document it in `docs/connecting-agents.md` and
   `cmd/swarmwatch/help/connect.txt`.

## Adding a scrape profile

A scrape profile teaches swarmwatch how to read one kind of inference
server:

1. Add a `Profile*` constant and append it to `Profiles` in
   `internal/scrape/scrape.go`. Config validation and the `-scrape` flag's
   help pick it up from there.
2. Put the server-specific interpretation in its own file, following
   `llamacpp.go`, `vllm.go` or `ollama.go`: the metric names (the current
   name first, older names after it) and a `...HealthFrom` function for the
   inference view. Servers without a Prometheus endpoint (Ollama) are
   polled from the per-target scrape in `scrape.go`.
3. Add a fixture under `testdata/<server>/` (a real capture with hosts and
   IPs replaced, or a synthetic one whose name says so) and tests next to
   the existing `*_test.go` files.
4. Show it in the inference view (`internal/api/ui_inference.go`) and
   document the profile in `docs/connecting-agents.md`.

## Architecture decision records

Record a decision in `docs/adr/` when it is hard to reverse: the storage
schema, wire formats, the public API shape, auth, or a new dependency.

- Copy the format of an existing ADR: `# ADR NNNN: <decision>`, a `Status`
  line, then Context, Decision and Consequences.
- Use the next free number: `docs/adr/NNNN-short-title.md`.
- Open it as a pull request, on its own or with the change it describes,
  with status `proposed`. It becomes `accepted` when it is merged.
- An accepted ADR isn't rewritten. To change a decision, write a new ADR
  that supersedes it and add an "Amended" or "Superseded by" line to the
  old one.

`docs/DESIGN.md` is the overall design; update it when an ADR changes what
it describes.

## Commits and pull requests

- **One logical change per pull request**, small enough to review in one
  sitting. Keep refactors separate from behavior changes.
- **Commit subjects** are short and say what changed, optionally prefixed
  with the area: `serve: report ready before printing the banner`,
  `fix: create the salt file atomically`,
  `Codex: drop streamed sse delta events before storing them`. The body
  explains why, and what you checked.
- Fill in the pull request template: what and why, how you tested it, and
  anything the reviewer should look at closely. Link the issue it fixes.
- Keep the branch up to date with `main`. `ci-ok` must pass before merge.

### How review works

A maintainer reviews every pull request, maintainers' own included. Expect
questions about tests, privacy (what gets stored, what could leak) and the
fail-closed defaults: swarmwatch listens on loopback by default, refuses
plaintext or unauthenticated OTLP off loopback, and the chart refuses
unsafe combinations on purpose. A change that weakens one of those needs a
strong reason and usually an ADR. A maintainer merges once the review is
approved and `ci-ok` passed. A pull request that goes quiet for a few weeks
may be closed; you can reopen it at any time.

## License of contributions

swarmwatch is licensed under the [Apache License 2.0](LICENSE). By
submitting a contribution you agree that it is licensed under the same
license, as section 5 of the license describes ("inbound = outbound").
There is no contributor license agreement and no sign-off requirement. Only
submit work you have the right to contribute.
