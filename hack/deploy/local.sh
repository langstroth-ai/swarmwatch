#!/usr/bin/env bash
# shellcheck disable=SC2015  # "test && check || check": check() always returns 0
# Run swarmwatch as a single local binary, non-interactively.
#
#   hack/deploy/local.sh build  [--no-ui]
#   hack/deploy/local.sh start  [--data-dir D] [--api-port P] [--otlp-grpc-port P] [--otlp-http-port P] [--json]
#   hack/deploy/local.sh status [--data-dir D] [--json]
#   hack/deploy/local.sh verify [--data-dir D] [--json]
#   hack/deploy/local.sh stop   [--data-dir D] [--json]
#
# Data dir: --data-dir, else $SWARMWATCH_DATA_DIR, else ~/.swarmwatch. It
# holds swarmwatch.db, the salt, swarmwatch.log, swarmwatch.pid and
# local.env (the ports this instance listens on). Everything binds to
# 127.0.0.1 only (no login, no token needed on loopback): exposing it
# beyond this machine is a human decision (see AGENTS.md).
# Exit: 0 ok, 1 failed (message says what next), 64 usage.
set -uo pipefail
# shellcheck source=hack/deploy/lib.sh
. "$(dirname "$0")/lib.sh"

cmd=${1:-}; [ $# -gt 0 ] && shift
DATA_DIR="${SWARMWATCH_DATA_DIR:-$HOME/.swarmwatch}"
API_PORT=7317 GRPC_PORT=4317 HTTP_PORT=4318
NO_UI=0
BIN="$SW_ROOT/bin/swarmwatch"
NAMESPACE="" RELEASE="" SCENARIO=local
while [ $# -gt 0 ]; do
  case $1 in
    --data-dir) DATA_DIR=${2:?}; shift 2 ;;
    --api-port) API_PORT=${2:?}; shift 2 ;;
    --otlp-grpc-port) GRPC_PORT=${2:?}; shift 2 ;;
    --otlp-http-port) HTTP_PORT=${2:?}; shift 2 ;;
    --no-ui) NO_UI=1; shift ;;
    --json) JSON=1; shift ;;
    -h|--help) sed -n '3,18p' "$0"; exit 0 ;;
    *) usage_error "unknown flag $1" ;;
  esac
done
# local.env is sourced by status and verify: ports must be plain numbers.
for p in "$API_PORT" "$GRPC_PORT" "$HTTP_PORT"; do
  case $p in ''|*[!0-9]*) usage_error "ports must be numbers (got '$p')" ;; esac
  [ "$p" -ge 1 ] && [ "$p" -le 65535 ] || usage_error "port $p is out of range"
done
PID_FILE="$DATA_DIR/swarmwatch.pid"
LOG_FILE="$DATA_DIR/swarmwatch.log"
ENV_FILE="$DATA_DIR/local.env"
CONTEXT="local:$DATA_DIR"

running_pid() {
  local pid
  [ -f "$PID_FILE" ] || return 1
  pid=$(cat "$PID_FILE")
  kill -0 "$pid" 2>/dev/null && ps -p "$pid" -o command= 2>/dev/null | grep -q 'swarmwatch serve' && echo "$pid"
}
load_ports() { # the ports a running instance was started with
  # shellcheck disable=SC1090
  [ -f "$ENV_FILE" ] && . "$ENV_FILE"
}

case $cmd in
  build)
    need_tool go "install Go (version in go.mod)"
    if [ "$NO_UI" = 0 ] && command -v npm >/dev/null 2>&1; then
      make -C "$SW_ROOT" all >&2 || die "make all failed" "fix the error above, or build without the UI: hack/deploy/local.sh build --no-ui"
      check build pass "$BIN (UI embedded)"
    else
      [ "$NO_UI" = 0 ] && log "npm not found: building without the web UI (API only)"
      make -C "$SW_ROOT" build >&2 || die "make build failed" "fix the error above (go version in go.mod)"
      check build pass "$BIN (no UI)"
    fi
    finish swarmwatch-local 0 ;;

  start)
    [ -x "$BIN" ] || die "$BIN not built" "run: hack/deploy/local.sh build"
    mkdir -p "$DATA_DIR" && chmod 700 "$DATA_DIR" || die "cannot create $DATA_DIR" "pass a writable --data-dir"
    if pid=$(running_pid); then
      load_ports
      check start pass "already running (pid $pid, API http://127.0.0.1:$API_PORT)"
      finish swarmwatch-local 0
    fi
    for p in "$API_PORT" "$GRPC_PORT" "$HTTP_PORT"; do
      (exec 3<>"/dev/tcp/127.0.0.1/$p") 2>/dev/null && die "port $p on 127.0.0.1 is in use" "stop what uses it, or pass --api-port/--otlp-grpc-port/--otlp-http-port"
    done
    printf 'API_PORT=%s\nGRPC_PORT=%s\nHTTP_PORT=%s\n' "$API_PORT" "$GRPC_PORT" "$HTTP_PORT" >"$ENV_FILE"
    nohup "$BIN" serve -data-dir "$DATA_DIR" -listen "127.0.0.1:$API_PORT" \
      -otlp-grpc "127.0.0.1:$GRPC_PORT" -otlp-http "127.0.0.1:$HTTP_PORT" >>"$LOG_FILE" 2>&1 </dev/null &
    echo $! >"$PID_FILE"
    for _ in $(seq 60); do
      [ "$(curl -s -m 2 -o /dev/null -w '%{http_code}' "http://127.0.0.1:$API_PORT/api/v1/readyz")" = 200 ] && break
      kill -0 "$(cat "$PID_FILE")" 2>/dev/null || break
      sleep 0.5
    done
    if [ "$(curl -s -m 2 -o /dev/null -w '%{http_code}' "http://127.0.0.1:$API_PORT/api/v1/readyz")" = 200 ]; then
      check start pass "pid $(cat "$PID_FILE"); UI/API http://127.0.0.1:$API_PORT, OTLP gRPC 127.0.0.1:$GRPC_PORT, HTTP 127.0.0.1:$HTTP_PORT; log $LOG_FILE"
    else
      check start fail "did not become ready; last log lines: $(tail -3 "$LOG_FILE" 2>/dev/null)" "read $LOG_FILE; a salt mismatch or a newer schema is reported there"
    fi
    finish swarmwatch-local 0 ;;

  status)
    if pid=$(running_pid); then
      load_ports; check running pass "pid $pid, API http://127.0.0.1:$API_PORT, data $DATA_DIR"
    else
      check running fail "not running (data $DATA_DIR)" "start it: hack/deploy/local.sh start --data-dir $DATA_DIR"
    fi
    finish swarmwatch-local 0 ;;

  verify)
    need_tool curl
    pid=$(running_pid) || { check running fail "not running (data $DATA_DIR)" "start it: hack/deploy/local.sh start --data-dir $DATA_DIR"; finish swarmwatch-local 0; }
    load_ports
    check running pass "pid $pid"
    api="http://127.0.0.1:$API_PORT"
    for p in healthz readyz; do
      c=$(curl -s -m 5 -o /dev/null -w '%{http_code}' "$api/api/v1/$p")
      [ "$c" = 200 ] && check "api.$p" pass "GET /api/v1/$p 200" || check "api.$p" fail "GET /api/v1/$p $c" "read $LOG_FILE"
    done
    # One synthetic agent span over OTLP/HTTP, then read it back as a run.
    tid=$(od -An -N16 -tx1 /dev/urandom | tr -d ' \n')
    now="$(date +%s)000000000"
    body='{"resourceSpans":[{"resource":{"attributes":[{"key":"service.name","value":{"stringValue":"local-verify"}}]},"scopeSpans":[{"scope":{"name":"local-verify"},"spans":[{"traceId":"'$tid'","spanId":"0102030405060708","name":"invoke_agent local-verify","kind":1,"startTimeUnixNano":"'$now'","endTimeUnixNano":"'$now'","attributes":[{"key":"gen_ai.conversation.id","value":{"stringValue":"local-verify-'$tid'"}},{"key":"gen_ai.operation.name","value":{"stringValue":"invoke_agent"}},{"key":"gen_ai.agent.name","value":{"stringValue":"local-verify"}}]}]}]}]}'
    c=$(curl -s -m 5 -o /dev/null -w '%{http_code}' -X POST -H 'Content-Type: application/json' --data "$body" "http://127.0.0.1:$HTTP_PORT/v1/traces")
    [ "$c" = 200 ] && check otlp.ingest pass "synthetic span accepted (200)" || check otlp.ingest fail "OTLP/HTTP POST got $c" "read $LOG_FILE"
    found=0
    for _ in 1 2 3 4 5 6 7 8 9 10; do
      curl -fsS -m 5 "$api/api/v1/runs" 2>/dev/null | grep -q "$tid\|local-verify" && { found=1; break; }
      sleep 1
    done
    [ $found = 1 ] && check run.visible pass "the span became a run (local-verify)" || check run.visible fail "no run for the synthetic span" "read $LOG_FILE"
    finish swarmwatch-local 0 ;;

  stop)
    if pid=$(running_pid); then
      kill -TERM "$pid"
      for _ in $(seq 60); do kill -0 "$pid" 2>/dev/null || break; sleep 0.5; done
      if kill -0 "$pid" 2>/dev/null; then
        check stop fail "pid $pid still running after 30s" "it may be flushing a large database; wait, then rerun stop"
      else
        rm -f "$PID_FILE"; check stop pass "stopped pid $pid (data kept in $DATA_DIR)"
      fi
    else
      rm -f "$PID_FILE"; check stop pass "not running"
    fi
    finish swarmwatch-local 0 ;;

  ""|-h|--help) sed -n '3,18p' "$0"; exit 0 ;;
  *) usage_error "unknown command '$cmd' (want build, start, status, verify, stop)" ;;
esac
