#!/usr/bin/env bash
# shellcheck disable=SC2015,SC2016  # "test && ok || bad" (ok/bad return 0); literal stub text
# Offline tests for the hack/deploy scripts: exit codes, the --json schema,
# and that secrets.sh never lets a generated value reach stdout, stderr or
# a command line. Uses stub kubectl/helm; needs jq.
#   hack/deploy/test.sh
#   SW_TEST_CONTEXT=orbstack hack/deploy/test.sh   # plus a read-only preflight against a real cluster
set -uo pipefail
here=$(cd "$(dirname "$0")" && pwd)
command -v jq >/dev/null || { echo "SKIP: jq not installed"; exit 0; }
tmp=$(mktemp -d "${TMPDIR:-/tmp}/sw-deploy-test.XXXXXX")
trap 'rm -rf "$tmp"' EXIT
fails=0
ok() { echo "ok   $*"; }
bad() { echo "FAIL $*"; fails=$((fails + 1)); }

# schema <json> <exit>: the common report shape every script emits.
schema() {
  local j=$1 code=$2 name=$3
  if ! jq -e --argjson code "$code" '
      (.tool | type == "string") and (.schema == 1) and (.ok | type == "boolean")
      and (.exit_code == $code) and (.ok == ($code == 0 or $code == 2))
      and (.checks | type == "array")
      and all(.checks[]; (.name|type=="string") and (.status|IN("pass","warn","fail","skip"))
                          and (.detail|type=="string") and (.fix|type=="string"))
      and (.failed == ([.checks[]|select(.status=="fail")]|length))
      and (.warnings == ([.checks[]|select(.status=="warn")]|length))
      and all(.checks[]; .status != "fail" or (.fix | length > 0))' <<<"$j" >/dev/null 2>&1; then
    bad "$name: report does not match the schema (exit $code): $j"
  else ok "$name: schema"; fi
}

# --- usage errors exit 64 -------------------------------------------------
for s in preflight secrets install verify teardown; do
  "$here/$s.sh" --bogus >/dev/null 2>&1; c=$?
  [ $c = 64 ] && ok "$s --bogus exits 64" || bad "$s --bogus exited $c"
done
for s in secrets install verify teardown; do
  SW_KUBE_CONTEXT='' "$here/$s.sh" >/dev/null 2>&1; c=$?
  [ $c = 64 ] && ok "$s without --context exits 64" || bad "$s without --context exited $c"
done
"$here/install.sh" --context x --scenario nope >/dev/null 2>&1; [ $? = 64 ] && ok "unknown scenario exits 64" || bad "unknown scenario"
"$here/teardown.sh" --context x --delete-namespace >/dev/null 2>&1; [ $? = 64 ] && ok "--delete-namespace without --delete-data exits 64" || bad "--delete-namespace alone"
"$here/local.sh" nope >/dev/null 2>&1; [ $? = 64 ] && ok "local.sh unknown command exits 64" || bad "local.sh unknown command"

# --- stubs ----------------------------------------------------------------
mkdir -p "$tmp/bin"
cat >"$tmp/bin/kubectl" <<'STUB'
#!/usr/bin/env bash
# Records argv; models a cluster with a "ctx" context and no Secrets.
echo "kubectl $*" >>"$STUB_LOG"
args=" $* "
case $args in
  *" config current-context "*) [ -n "${STUB_NO_CONTEXT:-}" ] && exit 1; echo ctx ;;
  *" config get-contexts "*) [ -n "${STUB_NO_CONTEXT:-}" ] || echo ctx ;;
  *" version --client "*) echo '{"clientVersion":{"gitVersion":"v1.34.0"}}' ;;
  *" version "*) exit 1 ;;   # API server unreachable
  *" get namespace "*"pod-security"*) echo "${STUB_NS_ENFORCE-restricted}" ;;
  *" get namespace "*"created-by"*) echo "${STUB_NS_OWNER-}" ;;
  *" get namespace "*) exit 0 ;;
  *" get secret "*) exit 1 ;;
  *" create -f - "*) cat >>"$STUB_STDIN" ;;
  *" patch "*) cat >>"$STUB_STDIN" ;;
  *) exit 0 ;;
esac
STUB
printf '#!/usr/bin/env bash\necho "helm $*" >>"$STUB_LOG"\necho v3.15.0\n' >"$tmp/bin/helm"
chmod +x "$tmp/bin/kubectl" "$tmp/bin/helm"
export STUB_LOG="$tmp/argv.log" STUB_STDIN="$tmp/stdin.log"
export PATH="$tmp/bin:$PATH"

# preflight: no context -> fail, exit 1, valid schema
out=$(STUB_NO_CONTEXT=1 "$here/preflight.sh" --json 2>/dev/null); c=$?
[ $c = 1 ] && ok "preflight with no context exits 1" || bad "preflight no context exited $c"
schema "$out" "$c" "preflight(no context)"
# preflight: context but unreachable API -> fail on kube.reachable
out=$("$here/preflight.sh" --context ctx --json 2>/dev/null); c=$?
schema "$out" "$c" "preflight(unreachable)"
jq -e '.checks[]|select(.name=="kube.reachable" and .status=="fail")' <<<"$out" >/dev/null \
  && ok "preflight reports an unreachable API server" || bad "preflight unreachable: $out"
# stdout is exactly one JSON document
[ "$(printf '%s\n' "$out" | wc -l | tr -d ' ')" = 1 ] && ok "preflight --json prints one line" || bad "preflight --json printed extra lines"

# --- secrets.sh never exposes a value -------------------------------------
: >"$STUB_LOG"; : >"$STUB_STDIN"
out=$("$here/secrets.sh" --context ctx -n t --scenario team-token --api-user bot:viewer --source ci --json 2>"$tmp/err"); c=$?
[ $c = 0 ] && ok "secrets.sh team-token exits 0" || bad "secrets.sh exited $c: $(cat "$tmp/err")"
jq -e '.tool=="swarmwatch-secrets" and .schema==1 and .ok==true and (.secrets|length)==4
       and all(.secrets[]; (.action|IN("created","added","exists","needs-human")) and (.keys|type=="array"))' <<<"$out" >/dev/null \
  && ok "secrets.sh --json schema" || bad "secrets.sh json: $out"
jq -e '[.secrets[]|select(.secret=="swarmwatch-api-tokens")|.keys[]] == ["admin","bot"]' <<<"$out" >/dev/null \
  && ok "api tokens: admin + requested user" || bad "api token keys: $out"
vals=$(grep -o '"data":{[^}]*}' "$STUB_STDIN" | grep -o ':"[A-Za-z0-9+/=]*"' | tr -d ':"' | while read -r b; do printf '%s' "$b" | base64 -d; echo; done)
n=$(grep -c . <<<"$vals")
[ "$n" -ge 5 ] && ok "secrets generated ($n values, sent on stdin)" || bad "expected >=5 generated values, got $n"
leak=0
while IFS= read -r v; do
  [ -z "$v" ] && continue
  core=${v#*:}   # role:token -> token
  if grep -qF -- "$core" "$STUB_LOG" || grep -qF -- "$core" "$tmp/err" || grep -qF -- "$core" <<<"$out"; then leak=1; fi
  [ ${#core} -ge 32 ] || { bad "value too short (${#core} chars)"; }
done <<<"$vals"
[ $leak = 0 ] && ok "no generated value in argv, stdout or stderr" || bad "a generated value leaked"
grep -q 'admin:' <<<"$vals" && grep -q 'viewer:' <<<"$vals" && ok "API tokens carry their role prefix" || bad "role prefixes missing"

# --- no login is never a default; single-user needs a proven policy -------
out=$(SW_SCENARIO='' "$here/install.sh" --context ctx --dry-run --json 2>/dev/null); c=$?
jq -e '.scenario=="team-token"' <<<"$out" >/dev/null && ok "install defaults to team-token" || bad "install default scenario: $out"
grep -q '^SCENARIO ?= team-token' "$here/../../Makefile" && ok "Makefile defaults to team-token" || bad "Makefile SCENARIO default"
: >"$STUB_LOG"
out=$("$here/install.sh" --context ctx --scenario single-user --dry-run --json 2>/dev/null); c=$?
jq -e '.checks[]|select(.name=="netpol" and .status=="warn")' <<<"$out" >/dev/null && ok "single-user dry run warns that the install probes" || bad "single-user dry run: $out"
grep -q 'sw-preflight-netpol' "$STUB_LOG" && bad "a dry run created the probe namespace" || ok "a dry run does not probe"
# The stub cluster lets traffic through a deny-all policy: not enforced.
: >"$STUB_LOG"
out=$(SW_PROBE_SLEEP=0 "$here/install.sh" --context ctx --scenario single-user --json 2>/dev/null); c=$?
[ $c = 4 ] && ok "single-user without an enforced NetworkPolicy exits 4 (human decision)" || bad "single-user unenforced exited $c: $out"
schema "$out" "$c" "install(single-user, policy ignored)"
jq -e '.checks[]|select(.name=="netpol" and .status=="fail" and (.fix|test("ask the human")))' <<<"$out" >/dev/null \
  && ok "the refusal says to ask the human" || bad "netpol refusal: $out"
grep -q 'delete namespace sw-preflight-netpol' "$STUB_LOG" && ok "the probe namespace is deleted" || bad "probe namespace left behind"
grep -q 'upgrade --install' "$STUB_LOG" && bad "installed anyway" || ok "nothing installed"

# --- an existing namespace is never relabelled or claimed ------------------
: >"$STUB_LOG"
STUB_NS_ENFORCE=privileged "$here/secrets.sh" --context ctx -n shared --json >/dev/null 2>"$tmp/err"; c=$?
[ $c = 1 ] && ok "secrets.sh stops on a foreign namespace without restricted" || bad "secrets.sh on a foreign namespace exited $c"
grep -q 'label namespace' "$STUB_LOG" && bad "a foreign namespace was relabelled: $(grep 'label namespace' "$STUB_LOG")" || ok "foreign namespace left unlabelled"
grep -q 'create -f -' "$STUB_LOG" && bad "secrets were written into a foreign namespace" || ok "no secrets written into it"

# --- the rendered manifest keeps the fail-closed defaults ------------------
good=$'kind: NetworkPolicy\n---\nkind: StatefulSet\n        securityContext:\n          allowPrivilegeEscalation: false'
bash -c '. "$1/lib.sh"; check_rendered <<<"$2"' _ "$here" "$good" >/dev/null 2>&1 && ok "check_rendered passes the defaults" || bad "check_rendered refused the defaults"
bash -c '. "$1/lib.sh"; check_rendered <<<"$2"' _ "$here" "${good/kind: NetworkPolicy/kind: ConfigMap}" >/dev/null 2>&1 \
  && bad "check_rendered passed a manifest without NetworkPolicy" || ok "check_rendered refuses networkPolicy.enabled=false"
bash -c '. "$1/lib.sh"; check_rendered <<<"$2"' _ "$here" "${good/Escalation: false/Escalation: true}" >/dev/null 2>&1 \
  && bad "check_rendered passed a privilege-escalating pod" || ok "check_rendered refuses privilege escalation"

# --- local.sh ports are numbers (local.env is sourced) ---------------------
"$here/local.sh" start --data-dir "$tmp/inj" --api-port '7317;touch x' >/dev/null 2>&1; c=$?
[ $c = 64 ] && [ ! -e "$tmp/inj" ] && ok "local.sh refuses a non-numeric port" || bad "local.sh port injection: exit $c"

# --- only the deploy skills under .claude/ can be committed ----------------
if command -v git >/dev/null && git -C "$here" rev-parse >/dev/null 2>&1; then
  gi=1
  for f in .claude/skills/swarmwatch-deploy-k8s/SKILL.md .claude/skills/swarmwatch-run-local/SKILL.md; do
    git -C "$here/../.." check-ignore -q --no-index "$f" && gi=0
  done
  for f in .claude/settings.json .claude/skills/private/SKILL.md .claude/skills/swarmwatch-run-local/notes.md .claude/worktrees/x; do
    git -C "$here/../.." check-ignore -q --no-index "$f" || gi=0
  done
  [ $gi = 1 ] && ok "gitignore keeps .claude/ private but the deploy skills" || bad "gitignore under .claude/"
fi

# --- local.sh status on an empty data dir --------------------------------
out=$("$here/local.sh" status --data-dir "$tmp/data" --json); c=$?
schema "$out" "$c" "local status(stopped)"
[ $c = 1 ] && ok "local status on a stopped instance exits 1" || bad "local status exited $c"

# --- verify's port-forwards do not outlive it -----------------------------
# A stand-in kubectl that forwards until killed; port_forward must record
# its pid (not a subshell's), so kill_port_forwards leaves nothing running.
cat >"$tmp/pf-kubectl" <<'STUB'
#!/usr/bin/env bash
echo "Forwarding from 127.0.0.1:45678 -> 7317"
echo $$ >"$PF_STUB_PID"
exec sleep 300
STUB
chmod +x "$tmp/pf-kubectl"
out=$(PF_STUB_PID="$tmp/pf.pid" KUBECTL="$tmp/pf-kubectl" CONTEXT=ctx NAMESPACE=ns bash -c '
  . "$1/lib.sh"; port_forward svc 7317 || exit 3; echo "port=$PF_PORT"; kill_port_forwards' sh "$here"); c=$?
sleep 0.2
pfpid=$(cat "$tmp/pf.pid" 2>/dev/null)
if [ $c = 0 ] && [ "$out" = "port=45678" ] && [ -n "$pfpid" ] && ! kill -0 "$pfpid" 2>/dev/null; then
  ok "kill_port_forwards stops kubectl port-forward itself"
else
  bad "port-forward left running or not parsed (exit $c, out $out, pid ${pfpid:-none})"; [ -n "$pfpid" ] && kill "$pfpid" 2>/dev/null
fi

# --- optional: read-only preflight against a real cluster ----------------
if [ -n "${SW_TEST_CONTEXT:-}" ]; then
  PATH=${PATH#"$tmp/bin:"}
  out=$("$here/preflight.sh" --context "$SW_TEST_CONTEXT" --namespace sw-deploy-test-absent --json); c=$?
  schema "$out" "$c" "preflight($SW_TEST_CONTEXT)"
  [ $c != 1 ] && ok "preflight($SW_TEST_CONTEXT) exit $c" || bad "preflight($SW_TEST_CONTEXT) failed: $out"
fi

echo
[ $fails = 0 ] && echo "all deploy script tests passed" || echo "$fails failed"
[ $fails = 0 ]
