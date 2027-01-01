# ADR 0008: wrap exit records, and agy read from its output

- Status: accepted (maintainer decision, 2026-11-22)
- Deciders: maintainers
- Code: `cmd/swarmwatch/wrap.go`, `cmd/swarmwatch/wrap_otlp.go`,
  `cmd/swarmwatch/wrap_agy.go`, `internal/rungraph/exit.go`,
  `internal/pipeline/pipeline.go` (`withExitTargets`, `applyExits`),
  `store.Store.SessionsProviding`

## Context

1. A runtime that dies without reporting an error leaves its run open, and
   the stall evaluator later calls it stalled. Seen with Codex when its
   websocket transport fails: no error event, the process exits 1.
   `swarmwatch wrap` sees the exit but, until now, told nobody.
2. Google Antigravity CLI (`agy`) has no OTLP exporter (its own telemetry
   goes to Google). In print mode it writes an NDJSON event stream
   (`--output-format stream-json`: `init`, `step_update`, `result`) with
   per-model-call token usage and per-tool-step timings. It also has hooks
   (PreToolUse, PostToolUse, Stop, SessionStart), which carry no token
   usage and need a settings file per user.

## Decision

### Exit records

`wrap` sends one OTLP log record per wrapped process when it exits, to its
`-http` endpoint, for every runtime:

- resource `service.name = swarmwatch-wrap` (model.RuntimeWrap);
- event name `swarmwatch.run.exited`; attributes `session.id` and
  `swarmwatch.run.id` = the wrap's run id, `swarmwatch.run.parent_id`,
  `process.exit.code` or `swarmwatch.run.exit_signal`,
  `swarmwatch.run.duration_ms`, `swarmwatch.wrap.runtime_name`. Nothing else.

The record cannot name the runtime's session (wrap never learns it), so it
is stored in a session of its own, which assembles into nothing. Assembly
of any session whose root run provides `run:<id>` loads the exit records of
that id and applies them (`rungraph.ApplyExit`): open runs become `error`
(non-zero status or signal; open turns get `error.type` `exit_<N>` or
`signal_<NAME>`) or `done` (status 0; open turns `abandoned`). Finished runs
keep their own verdict. When an exit arrives after the session was
assembled, the assembler re-assembles the sessions providing that key
(`SessionsProviding`, under the assembly lock, so either order converges).
A session with records later than the exit plus 5 s was resumed by another
process and is left alone.

### agy

`wrap` runs agy in print mode with `--output-format stream-json` (added
when the user chose no format; the text agy would have printed is rebuilt
from the stream) and writes GenAI spans with `service.name = agy`:
`invoke_agent` per turn, `chat` per model call (usage in the GenAI
conventions: input includes cache reads, output includes thinking) and
`execute_tool` per tool step. Text deltas, responses, tool parameters and
output and the working directory are never read into telemetry. Hooks are
not used: the stream has more (tokens) and needs no setup.

## Consequences

- Run status for wrapped CLIs no longer depends on the CLI reporting its
  own failure. Unwrapped CLIs are unchanged.
- The exit record and agy spans go over OTLP/HTTP only (`-http`); a setup
  that only exposes gRPC loses them (wrap warns once on stderr).
- agy's model name is known only from `--model` (the stream omits it), so
  agy cost needs it. Interactive agy sessions are not observable.
- agy's stream format is not documented as stable; `testdata/agy` keeps a
  sanitised transcript next to the OTLP fixture so a change shows in tests.
