# Docker Compose: one container on one machine

The same single-user setup as the [laptop](laptop.md), in a container.
The image is available from v0.1.0 (see [install.md](../install.md#container-image));
before that, build it from a checkout with `docker build -t swarmwatch:dev .`
and use `swarmwatch:dev` as the image below.

## Why the extra settings

Inside the container `serve` binds `0.0.0.0`, which it treats as a
network address. It refuses to start there unless you choose protection
for each door, so the setup below sets:

| Setting | Why |
|---|---|
| `SWARMWATCH_INGEST_TOKEN` (from a 0600 env file) | OTLP on a network address needs an ingest token |
| `SWARMWATCH_OTLP_INSECURE=1` | allows plaintext OTLP inside the container |
| `SWARMWATCH_AUTH_MODE=none` and `SWARMWATCH_AUTH_ALLOW_UNAUTHENTICATED=1` | no login on the UI |

These are safe **only** because every port is published on 127.0.0.1, so
nothing off this machine reaches them. To expose it further, use the
[home-lab hub](home-lab-hub.md) setup (TLS and token login) instead; do
not publish these ports on another address.

## Set up

1. Create the ingest token once, from fresh randomness, without printing
   it:

   ```sh
   mkdir -p ~/.config/swarmwatch && chmod 700 ~/.config/swarmwatch
   test -s ~/.config/swarmwatch/docker.env || (umask 077; printf 'SWARMWATCH_INGEST_TOKEN=%s\n' "$(openssl rand -hex 24)" > ~/.config/swarmwatch/docker.env)
   ```

2. Write `compose.yaml`:

   ```yaml
   services:
     swarmwatch:
       image: ghcr.io/langstroth-ai/swarmwatch:0.1.0
       restart: unless-stopped
       env_file: ${HOME}/.config/swarmwatch/docker.env
       environment:
         SWARMWATCH_AUTH_MODE: none
         SWARMWATCH_AUTH_ALLOW_UNAUTHENTICATED: "1"
         SWARMWATCH_OTLP_INSECURE: "1"
       ports:
         - 127.0.0.1:7317:7317   # UI and API
         - 127.0.0.1:4317:4317   # OTLP/gRPC
         - 127.0.0.1:4318:4318   # OTLP/HTTP
       volumes:
         - swarmwatch-data:/var/lib/swarmwatch
   volumes:
     swarmwatch-data:
   ```

3. Start it and check it. The container's environment holds the ingest
   token, so `verify` runs inside it.

   ```sh
   docker compose up -d
   docker compose exec swarmwatch swarmwatch verify -wait 30s --json
   ```

4. Let agents on this machine send to it. They need the token:

   ```sh
   export OTEL_EXPORTER_OTLP_HEADERS="Authorization=Bearer $(sed -n 's/^SWARMWATCH_INGEST_TOKEN=//p' ~/.config/swarmwatch/docker.env)"
   eval "$(swarmwatch env claude-code)"
   ```

   The UI is on http://127.0.0.1:7317. Other runtimes:
   [connecting-agents.md](../connecting-agents.md).

## Day to day

| Task | Command |
|---|---|
| Logs | `docker compose logs -f swarmwatch` |
| Status | `docker compose exec swarmwatch swarmwatch status` |
| Stop (data kept in the volume) | `docker compose down` |
| Upgrade | change the image tag in `compose.yaml`, then `docker compose up -d` |
| Back up | `docker compose exec swarmwatch swarmwatch backup -out /var/lib/swarmwatch/backups -keep 7`, then copy it out with `docker compose cp` (see [operations.md](../operations.md#backup-and-restore)) |
| Remove the data | `docker compose down -v` (deletes the volume; only when you mean it) |

The image is distroless and has no shell, so use `swarmwatch`
subcommands through `exec`, not `sh`.

Extra `serve` flags go in a `command:` that repeats the default listen
addresses. For example, scheduled backups every 6 hours, newest 7 kept:

```yaml
    command: ["serve", "-listen", "0.0.0.0:7317", "-otlp-grpc", "0.0.0.0:4317", "-otlp-http", "0.0.0.0:4318",
              "-backup-dir", "/var/lib/swarmwatch/backups", "-backup-keep", "7"]
```

Those backups are on the same volume as the data, so they protect against
a bad upgrade or a damaged database, not against losing the volume. Copy
them off the machine:

```sh
docker compose cp swarmwatch:/var/lib/swarmwatch/backups ./swarmwatch-backups
```

A second named volume for backups does not work as is: a new volume
mounted where the image has no directory is owned by root, and the
container runs as UID 65532.

## Plain docker run

The same settings without Compose (from `swarmwatch help deploy`,
section C):

```sh
IMG=ghcr.io/langstroth-ai/swarmwatch:0.1.0       # or swarmwatch:dev from a checkout
docker volume create swarmwatch-data             # first mount copies the image's /var/lib/swarmwatch (owned by 65532)
docker inspect swarmwatch >/dev/null 2>&1 || docker run -d --name swarmwatch --restart unless-stopped \
  -v swarmwatch-data:/var/lib/swarmwatch \
  --env-file ~/.config/swarmwatch/docker.env \
  -e SWARMWATCH_AUTH_MODE=none -e SWARMWATCH_AUTH_ALLOW_UNAUTHENTICATED=1 -e SWARMWATCH_OTLP_INSECURE=1 \
  -p 127.0.0.1:7317:7317 -p 127.0.0.1:4317:4317 -p 127.0.0.1:4318:4318 \
  "$IMG"
docker exec swarmwatch swarmwatch verify -wait 30s --json
```

To move to a new image, `docker rm -f swarmwatch` and rerun the `docker
run` line; the volume keeps the data. `docker volume rm swarmwatch-data`
destroys it.

## Grafana next to it

`deploy/grafana` has three dashboards (agents, cost, inference) and
provisioning files for Grafana. They read swarmwatch's `/metrics` through
a Prometheus that scrapes it. See
[operations.md](../operations.md#grafana-dashboards).
