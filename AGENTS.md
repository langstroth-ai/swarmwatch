# AGENTS.md: deploying swarmwatch

Authoritative instructions for coding agents (Claude Code, Codex, Copilot
CLI, ...) and for humans who want the same commands. Development
conventions are in [CONTRIBUTING.md](CONTRIBUTING.md); this file is about
running and deploying. Step-by-step skills:
[.claude/skills/swarmwatch-deploy-k8s](.claude/skills/swarmwatch-deploy-k8s/SKILL.md)
and [.claude/skills/swarmwatch-run-local](.claude/skills/swarmwatch-run-local/SKILL.md).

## Pick a deployment

| Goal | Deploy | Commands |
|---|---|---|
| One person, own laptop | local binary, loopback only | `hack/deploy/local.sh build && hack/deploy/local.sh start` |
| Try it with no agent | local binary, built-in demo (own data dir, port 7327) | `bin/swarmwatch demo` (or with a checkout: `bin/swarmwatch replay -shift-to-now -db demo.db testdata/otlp/*.jsonl` then `serve -db demo.db`) |
| One person, any Kubernetes | scenario `single-user` (no login; only where NetworkPolicy is enforced, which install.sh probes) or `team-token` | k8s flow below |
| A team on Kubernetes, no identity provider | scenario `team-token` (per-person bearer tokens, backups on) | k8s flow below |
| A team with an OIDC provider | scenario `team-oidc` (needs a human-written overlay) | k8s flow below, with `--values` |
| Home-lab hub reachable from other machines | local binary with TLS + token | human decision: see "Steps only a human can do" |

If the goal is unclear, ask the human which row applies. Do not pick a
scenario with less authentication to make an install pass.

## Tools and conventions

All scripts live in `hack/deploy/`, take flags or env only (never prompt),
are idempotent, and accept `--json` (one JSON object on stdout; progress on
stderr). Exit codes: `0` ok, `1` failed (each failed check has a `fix`
saying what to do next), `2` preflight warnings that need a decision, `4`
stopped for a human decision (install: `single-user` where NetworkPolicy
enforcement is not proven), `64` usage error. `--scenario` defaults to
`team-token`; the login-free `single-user` is never a default.

| Script | Does | Changes the cluster |
|---|---|---|
| `preflight.sh` | tools, context, API version, RBAC, Pod Security, storage class, NetworkPolicy enforcement, Secrets, image | no (`--probe-netpol` creates and deletes one temporary namespace) |
| `secrets.sh` | creates the scenario's Secrets from fresh randomness; never changes an existing key; creates the namespace (restricted) but never relabels one it did not create | yes (namespace + Secrets) |
| `install.sh` | `helm lint`, `helm template`, a fail-closed check of the rendered manifest (NetworkPolicy present, no privileged pod), server dry run, then `helm upgrade --install --wait` | yes (not with `--dry-run`) |
| `verify.sh` | helm status, pod, PVC, NetworkPolicy, health, fail-closed checks, `helm test` | only the helm test pod and one synthetic test run |
| `teardown.sh` | `helm uninstall`; keeps PVCs and Secrets unless `--delete-data` | yes |
| `local.sh` | `build`, `start`, `status`, `verify`, `stop` for the single binary | no cluster |
| `test.sh` | offline tests of these scripts (`make deploy-test`) | no |

Make targets wrap them (`make k8s-preflight CONTEXT=... NS=... SCENARIO=...`),
but call the scripts directly when you need the exact exit code.

## Kubernetes flow

Preconditions: `kubectl`, `helm` 3.8+, a kube context the human named, an
image the cluster can pull (the default `ghcr.io/langstroth-ai/swarmwatch:<appVersion>`
is published to ghcr on each release; on OrbStack, Docker Desktop or kind
you can use `--local-image` instead, which builds `swarmwatch:dev` from this
tree).

```sh
CTX=<context the human chose>; NS=swarmwatch; SC=team-token   # or team-oidc / single-user (the human asked for no login)
hack/deploy/preflight.sh --context $CTX --namespace $NS --scenario $SC --json
hack/deploy/secrets.sh   --context $CTX --namespace $NS --scenario $SC --json
hack/deploy/install.sh   --context $CTX --namespace $NS --scenario $SC --dry-run --json
hack/deploy/install.sh   --context $CTX --namespace $NS --scenario $SC --json
hack/deploy/verify.sh    --context $CTX --namespace $NS --json
```

- Preflight exit 2: read every `warn`. `netpol` unproven: rerun with
  `--probe-netpol` (allowed; it cleans up) or ask. `image` unresolvable:
  `--local-image` on a local cluster, otherwise ask the human for a
  registry. `kube.context` not explicit: confirm the cluster with the human.
- Preflight `netpol` **fail** (policy not enforced): do not install
  `single-user`; stop and ask. The NetworkPolicy is the only boundary
  around the login-free API in that scenario.
- `install.sh --scenario single-user` probes NetworkPolicy enforcement
  itself (a temporary namespace, deleted afterwards) and exits `4` unless
  the policy is proven enforced: stop, quote the `fix`, and let the human
  choose `team-token` or an enforcing CNI. Never retry with another
  scenario on your own.
- Extra settings go in an overlay file passed with `--values FILE`
  (repeatable). Overlays hold no secret values; the chart refuses inline
  secrets anyway.
- Per-sender OTLP tokens: `secrets.sh ... --source <name>` (one key per
  sender in `swarmwatch-sources`; install.sh wires it automatically).
  More API users for `team-token`: `--api-user <name>:<viewer|editor|admin>`.
- Other namespaces that send OTLP need `networkPolicy.ingressFrom` in an
  overlay (one entry per namespace); ask which namespaces.

Success means `verify.sh` exits 0: release deployed, pod 1/1, PVCs bound,
NetworkPolicy present, `/api/v1/healthz` and `/readyz` 200, OTLP without a
token refused (401), reads refused without credentials in `token`/`oidc`
mode, and `helm test` passed (it leaves one run named `helm-test`).

The human opens the UI with
`kubectl --context $CTX -n $NS port-forward svc/swarmwatch-api 7317:7317`
and `http://localhost:7317` (release names without "swarmwatch" get
`<release>-swarmwatch-api`).

### Roll back and uninstall

```sh
helm --kube-context $CTX -n $NS history swarmwatch
helm --kube-context $CTX -n $NS rollback swarmwatch <revision> --wait
hack/deploy/teardown.sh --context $CTX --namespace $NS --json          # keeps data + Secrets
hack/deploy/teardown.sh --context $CTX --namespace $NS --delete-data --delete-namespace --json   # destroys everything
```

`--delete-data` deletes the data and backup PVCs and the Secrets (including
the salt: after that, identity hashes from old backups no longer join). Use
it only when the human asked for the data to be destroyed, or for a
throwaway namespace you created yourself. `--delete-namespace` refuses
namespaces these scripts did not create.

## Local flow

```sh
export SWARMWATCH_DATA_DIR=$HOME/.swarmwatch    # or --data-dir; tests: a mktemp -d directory
hack/deploy/local.sh build                      # make all (UI) if npm exists, else --no-ui
hack/deploy/local.sh start --json               # background; pid, log, ports in the data dir
hack/deploy/local.sh verify --json              # health + a synthetic span read back as a run
eval "$(bin/swarmwatch env claude-code)"        # point an agent CLI at it (also copilot-cli, gemini-cli;
                                                # codex prints [otel] config instead); add -grpc/-http for non-default ports
bin/swarmwatch wrap -- agy -p "..."             # Antigravity CLI has no OpenTelemetry: wrap reads its
                                                # stream-json output (print mode) and sends it to -http
hack/deploy/local.sh stop --json                # SIGTERM, drains, data kept
```

Connecting agents (every runtime, remote and Kubernetes senders, host
names, troubleshooting): [docs/connecting-agents.md](docs/connecting-agents.md)
or `bin/swarmwatch help connect`. Host names are display only; the human
picks a machine's friendly name (`SWARMWATCH_HOST_NAME`).

`--api-port`, `--otlp-grpc-port`, `--otlp-http-port` avoid clashes with a
running instance. Everything binds to 127.0.0.1. The data dir holds the
database and the salt: back it up with `bin/swarmwatch backup -out DIR`;
never delete it unless the human asks.

## Hard rules for agents

1. **No secrets in the conversation, logs, command lines or files.** That
   covers ingest and API tokens, the salt, OIDC client secrets, rclone
   configs and DSNs. Create them only with `hack/deploy/secrets.sh` (values
   go to kubectl on stdin). Never run `kubectl get secret -o yaml`,
   `... | base64 -d`, or `--from-literal=...=<value>`. When a person needs a
   token, give them the command to read it themselves:
   `kubectl --context $CTX -n $NS get secret swarmwatch-api-tokens -o jsonpath='{.data.<name>}' | base64 -d`.
2. **Never weaken fail-closed defaults to make an install pass.** Do not
   set `networkPolicy.enabled=false`, `restrictEgress=false`,
   `auth.mode=none` on an exposed Service, `ingest` without a token,
   `SWARMWATCH_OTLP_INSECURE` / `-otlp-no-auth` / `-auth-allow-unauthenticated`
   by hand, a LoadBalancer/NodePort without TLS, or relax Pod Security. If
   the chart or a script refuses, report the message and ask the human.
3. **Never regenerate or change the salt** (`swarmwatch-salt`,
   `<data-dir>/salt`) and never pass `-allow-salt-change` without the human.
4. **Name the cluster explicitly.** Changing scripts require `--context`;
   confirm it with the human when they have not named it.
5. **Destroy nothing you did not create.** `--delete-data`, PVC deletion,
   `restore`, and deleting a data dir need the human's explicit request.

## Steps only a human can do

- Choose the cluster/context and the scenario; approve a namespace shared
  with other workloads.
- Exposure: an Ingress host, DNS records, TLS certificates
  (`api.ingress.tls`, `ingest.tls.existingSecret`), LoadBalancers, or a
  non-loopback `-listen` for the local binary.
- OIDC: register the client at the identity provider, create the
  `swarmwatch-oidc` Secret from its client secret, decide the group to role
  mapping, fill `deploy/scenarios/team-oidc.overlay.example.yaml` into their
  own overlay (issuer egress included).
- Image registry access: publish the image, or create `imagePullSecrets`.
- Cloud credentials and logins (`gcloud`, `aws`, `az`, SSO).
- Off-site backups: the rclone remote and its credentials Secret.
- Reading tokens out of Secrets and handing them to people or senders.
- Accepting a cluster where NetworkPolicy is not enforced.
- Destroying data, restoring backups, changing the salt.

## One-shot sequences per target

Each sequence below is non-interactive, idempotent (rerun it to repair or
upgrade) and ends in a check that exits `0` only when swarmwatch works end
to end. The released binary carries the same sequences and every command's
reference, so none of this needs a checkout: `swarmwatch help deploy`
(authoritative for the binary you have), `swarmwatch help all` (every
command, flag, environment variable, exit code and guide in one page).

The binary's own checks:

- `swarmwatch status [--json]`: health, readiness, auth mode and the
  caller's role, run count. Read-only.
- `swarmwatch verify [--json]`: health, readiness, auth, OTLP without a
  token refused when a token is in use, one synthetic span sent over
  OTLP/HTTP (agent name `swarmwatch-verify`) and read back as a run.
  `-skip-ingest` sends no span (no ingest token at hand), `-wait 30s`
  waits for a server that was just started, `-ca-file` trusts a private CA.
  The ingest token comes from `SWARMWATCH_INGEST_TOKEN` or the file in
  `SWARMWATCH_INGEST_TOKEN_FILE`; API reads in token mode need
  `SWARMWATCH_API_TOKEN` (a viewer token).
- `--json` prints one object, stable schema:
  `{"ok": bool, "checks": [{"name": str, "ok": bool, "detail": str, "fix": str}]}`.
  Exit `0` all passed, `1` a check failed (read its `fix`), `2` usage error.
  Every command exits `2` on a usage error and prints the usage line.

### Laptop (one person, loopback only)

With a checkout:

```sh
hack/deploy/local.sh build && hack/deploy/local.sh start --json && hack/deploy/local.sh verify --json
hack/deploy/local.sh stop --json          # teardown; data kept
```

With a released binary on PATH, macOS (launchd user agent):

```sh
SW=$(command -v swarmwatch)
mkdir -p ~/Library/LaunchAgents ~/.swarmwatch && chmod 700 ~/.swarmwatch
cat > ~/Library/LaunchAgents/swarmwatch.plist <<EOF
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
  <key>Label</key><string>swarmwatch</string>
  <key>ProgramArguments</key><array>
    <string>$SW</string><string>serve</string><string>-data-dir</string><string>$HOME/.swarmwatch</string>
  </array>
  <key>RunAtLoad</key><true/>
  <key>KeepAlive</key><true/>
  <key>StandardOutPath</key><string>$HOME/.swarmwatch/serve.log</string>
  <key>StandardErrorPath</key><string>$HOME/.swarmwatch/serve.log</string>
</dict></plist>
EOF
launchctl bootout gui/$(id -u)/swarmwatch 2>/dev/null || true
launchctl bootstrap gui/$(id -u) ~/Library/LaunchAgents/swarmwatch.plist
swarmwatch verify -wait 30s --json
# teardown (data kept): launchctl bootout gui/$(id -u)/swarmwatch; rm -f ~/Library/LaunchAgents/swarmwatch.plist
```

Linux (systemd user unit):

```sh
SW=$(command -v swarmwatch)
mkdir -p ~/.config/systemd/user ~/.swarmwatch && chmod 700 ~/.swarmwatch
printf '[Unit]\nDescription=swarmwatch (loopback only)\n\n[Service]\nExecStart=%s serve -data-dir %%h/.swarmwatch\nRestart=on-failure\nTimeoutStopSec=30\n\n[Install]\nWantedBy=default.target\n' "$SW" \
  > ~/.config/systemd/user/swarmwatch.service
systemctl --user daemon-reload && systemctl --user enable --now swarmwatch && systemctl --user restart swarmwatch
swarmwatch verify -wait 30s --json
# teardown (data kept): systemctl --user disable --now swarmwatch; rm -f ~/.config/systemd/user/swarmwatch.service
```

Then point agents at it: `swarmwatch help agents`.

### Home-lab hub (systemd, reachable from other machines)

A human decision (see "Steps only a human can do"): the human picks the
host and its DNS name and puts a TLS certificate and key for that name in
`/etc/swarmwatch/tls/cert.pem` and `key.pem`. OTLP listens on the network
with TLS and an ingest token; the API/UI stays on 127.0.0.1 with token
login (reach it with `ssh -L 7317:127.0.0.1:7317 <hub>` or a TLS reverse
proxy). The hardened unit (dedicated user, `ProtectSystem=strict`,
`NoNewPrivileges`, empty capability set, syscall filter, `EnvironmentFile`
for the ingest token) is printed by `swarmwatch help deploy` (section B);
write it to `/etc/systemd/system/swarmwatch.service` exactly as printed.

```sh
sudo install -m 0755 "$(command -v swarmwatch)" /usr/local/bin/swarmwatch
id swarmwatch >/dev/null 2>&1 || sudo useradd --system --home-dir /var/lib/swarmwatch --shell /usr/sbin/nologin swarmwatch
sudo install -d -m 0750 -o root -g swarmwatch /etc/swarmwatch /etc/swarmwatch/api-tokens /etc/swarmwatch/tls
sudo sh -c 'test -s /etc/swarmwatch/swarmwatch.env || (umask 077; printf "SWARMWATCH_INGEST_TOKEN=%s\n" "$(openssl rand -hex 24)" > /etc/swarmwatch/swarmwatch.env)'
sudo sh -c 'test -s /etc/swarmwatch/api-tokens/admin || (umask 027; printf "admin:%s\n" "$(openssl rand -hex 32)" > /etc/swarmwatch/api-tokens/admin)'
sudo chgrp -R swarmwatch /etc/swarmwatch/api-tokens /etc/swarmwatch/tls && sudo chmod 0640 /etc/swarmwatch/tls/key.pem
# unit: the [Unit]...[Install] block of `swarmwatch help deploy` section B
sudo systemctl daemon-reload && sudo systemctl enable --now swarmwatch && sudo systemctl restart swarmwatch
HUB=<the certificate's DNS name>
sudo sh -c 'set -a; . /etc/swarmwatch/swarmwatch.env; SWARMWATCH_API_TOKEN=$(cut -d: -f2 /etc/swarmwatch/api-tokens/admin); exec swarmwatch verify -wait 30s -url http://127.0.0.1:7317 -otlp-http "https://$1:4318" --json' sh "$HUB"
# teardown (data and backups kept): sudo systemctl disable --now swarmwatch; sudo rm -f /etc/systemd/system/swarmwatch.service
```

The tokens stay inside root shells; never print them. A human hands the
ingest token to senders and API tokens to people.

### Docker (one container, ports on 127.0.0.1 only)

```sh
IMG=ghcr.io/langstroth-ai/swarmwatch:<version>      # or: docker build -t swarmwatch:dev .
docker volume create swarmwatch-data      # first mount copies the image's /var/lib/swarmwatch (owned by 65532)
mkdir -p ~/.config/swarmwatch && chmod 700 ~/.config/swarmwatch
test -s ~/.config/swarmwatch/docker.env || (umask 077; printf 'SWARMWATCH_INGEST_TOKEN=%s\n' "$(openssl rand -hex 24)" > ~/.config/swarmwatch/docker.env)
docker inspect swarmwatch >/dev/null 2>&1 || docker run -d --name swarmwatch --restart unless-stopped \
  -v swarmwatch-data:/var/lib/swarmwatch --env-file ~/.config/swarmwatch/docker.env \
  -e SWARMWATCH_AUTH_MODE=none -e SWARMWATCH_AUTH_ALLOW_UNAUTHENTICATED=1 -e SWARMWATCH_OTLP_INSECURE=1 \
  -p 127.0.0.1:7317:7317 -p 127.0.0.1:4317:4317 -p 127.0.0.1:4318:4318 "$IMG"
docker exec swarmwatch swarmwatch verify -wait 30s --json
# teardown (data kept in the volume): docker rm -f swarmwatch
```

The three `-e` settings are acceptable only because every port is
published on 127.0.0.1; publishing on another address is a human decision
(use the hub recipe's TLS and token login instead). This does not relax
hard rule 2.

### Kubernetes with a checkout (hack/deploy)

The "Kubernetes flow" above: `preflight.sh`, `secrets.sh`, `install.sh`,
`verify.sh` (all `--json`), teardown with `teardown.sh`.

### Kubernetes without a checkout (Helm chart from the OCI registry)

```sh
CTX=<context the human chose>; NS=swarmwatch; REL=swarmwatch; CHART=oci://ghcr.io/langstroth-ai/charts/swarmwatch
kubectl --context $CTX create namespace $NS --dry-run=client -o yaml | kubectl --context $CTX apply -f -
kubectl --context $CTX -n $NS get secret swarmwatch-ingest >/dev/null 2>&1 || \
  openssl rand -hex 24 | tr -d '\n' | kubectl --context $CTX -n $NS create secret generic swarmwatch-ingest --from-file=token=/dev/stdin
helm upgrade --install $REL $CHART --kube-context $CTX -n $NS \
  --set ingest.token.existingSecret=swarmwatch-ingest --wait --timeout 5m
helm get notes $REL --kube-context $CTX -n $NS          # names the Secrets and how a human reads the admin token
helm test $REL --kube-context $CTX -n $NS --timeout 3m  # ingests a span with the token, in-cluster
kubectl --context $CTX -n $NS port-forward svc/swarmwatch-api 17317:7317 >/dev/null 2>&1 & PF1=$!
kubectl --context $CTX -n $NS port-forward svc/swarmwatch 14318:4318 >/dev/null 2>&1 & PF2=$!
swarmwatch verify -wait 30s -skip-ingest -url http://127.0.0.1:17317 -otlp-http http://127.0.0.1:14318 --json; rc=$?
kill $PF1 $PF2; test $rc = 0
# teardown (PVCs and Secrets kept): helm uninstall $REL --kube-context $CTX -n $NS --wait
```

Without a checkout there is no `secrets.sh`: the `openssl rand | kubectl
create secret --from-file=token=/dev/stdin` pipe above is its equivalent
(fresh randomness, the value never on a command line or the screen).
`verify -skip-ingest` proves health, readiness, the auth mode and that
OTLP without a token is refused; `helm test` has already proven ingest
with the token. The chart defaults to API login (`auth.mode=token`) and
generates `<release>-swarmwatch-api-tokens` (`swarmwatch-api-tokens` here)
with an `admin` key; `verify` reports the login as required without a
token, and reading the token out of the Secret is a human step (hard rule 1).
