# Home-lab hub: several machines send to one host

Agents on other machines send OTLP to one always-on host, the hub, over
the network. The hub runs `swarmwatch serve` as a systemd service under
its own user.

| | |
|---|---|
| OTLP/gRPC, OTLP/HTTP | `0.0.0.0:4317`, `0.0.0.0:4318`, with TLS and an ingest token |
| UI and API | `127.0.0.1:7317`, token login |
| Data | `/var/lib/swarmwatch` |
| Backups | `/var/lib/swarmwatch-backups`, every 6 hours, newest 14 kept |
| Config and secrets | `/etc/swarmwatch` |

`serve` refuses to listen for OTLP on a network address without both TLS
and an ingest token, so you need both before it starts.

## Before you start

A person decides these; an agent should not:

- **The host and its DNS name**, for example `hub.example.com`.
- **A TLS certificate and key for that name.** Any source works: a
  private CA, an ACME client, or `tailscale cert` on a tailnet. Put them at
  `/etc/swarmwatch/tls/cert.pem` and `/etc/swarmwatch/tls/key.pem`.
- **Who may reach ports 4317 and 4318.** Opening them on a LAN or a tailnet
  is an exposure decision.

## Install

1. Install the binary, create the user, directories and secrets. The
   token values come from fresh randomness and are never printed.

   ```sh
   sudo install -m 0755 "$(command -v swarmwatch)" /usr/local/bin/swarmwatch
   id swarmwatch >/dev/null 2>&1 || sudo useradd --system --home-dir /var/lib/swarmwatch --shell /usr/sbin/nologin swarmwatch
   sudo install -d -m 0750 -o root -g swarmwatch /etc/swarmwatch /etc/swarmwatch/api-tokens /etc/swarmwatch/tls
   sudo sh -c 'test -s /etc/swarmwatch/swarmwatch.env || (umask 077; printf "SWARMWATCH_INGEST_TOKEN=%s\n" "$(openssl rand -hex 24)" > /etc/swarmwatch/swarmwatch.env)'
   sudo sh -c 'test -s /etc/swarmwatch/api-tokens/admin || (umask 027; printf "admin:%s\n" "$(openssl rand -hex 32)" > /etc/swarmwatch/api-tokens/admin)'
   ```

2. Put `cert.pem` and `key.pem` in `/etc/swarmwatch/tls/`, then let the
   service user read them:

   ```sh
   sudo chgrp -R swarmwatch /etc/swarmwatch/api-tokens /etc/swarmwatch/tls
   sudo chmod 0640 /etc/swarmwatch/tls/key.pem
   ```

3. Write the unit to `/etc/systemd/system/swarmwatch.service`. This is the
   same hardened unit that `swarmwatch help deploy` prints in section B.
   `StateDirectory` creates `/var/lib/swarmwatch` and
   `/var/lib/swarmwatch-backups`, owned by the service user.

   ```ini
   [Unit]
   Description=swarmwatch hub
   Wants=network-online.target
   After=network-online.target

   [Service]
   User=swarmwatch
   Group=swarmwatch
   # SWARMWATCH_INGEST_TOKEN=<token> (0600 root; systemd reads it, serve gets it as env)
   EnvironmentFile=/etc/swarmwatch/swarmwatch.env
   ExecStart=/usr/local/bin/swarmwatch serve \
     -data-dir /var/lib/swarmwatch \
     -listen 127.0.0.1:7317 \
     -otlp-grpc 0.0.0.0:4317 -otlp-http 0.0.0.0:4318 \
     -otlp-tls-cert /etc/swarmwatch/tls/cert.pem -otlp-tls-key /etc/swarmwatch/tls/key.pem \
     -auth-mode token -auth-tokens-dir /etc/swarmwatch/api-tokens \
     -backup-dir /var/lib/swarmwatch-backups -backup-keep 14 \
     -min-free-disk-percent 5 -shutdown-delay 2s
   StateDirectory=swarmwatch swarmwatch-backups
   StateDirectoryMode=0700
   UMask=0077
   Restart=on-failure
   RestartSec=5
   TimeoutStopSec=40
   LimitNOFILE=65536
   NoNewPrivileges=yes
   CapabilityBoundingSet=
   AmbientCapabilities=
   ProtectSystem=strict
   ProtectHome=yes
   PrivateTmp=yes
   PrivateDevices=yes
   ProtectKernelTunables=yes
   ProtectKernelModules=yes
   ProtectKernelLogs=yes
   ProtectControlGroups=yes
   ProtectClock=yes
   ProtectHostname=yes
   ProtectProc=invisible
   RestrictAddressFamilies=AF_INET AF_INET6 AF_UNIX
   RestrictNamespaces=yes
   RestrictRealtime=yes
   RestrictSUIDSGID=yes
   LockPersonality=yes
   MemoryDenyWriteExecute=yes
   SystemCallArchitectures=native
   SystemCallFilter=@system-service
   SystemCallFilter=~@privileged
   SystemCallErrorNumber=EPERM

   [Install]
   WantedBy=multi-user.target
   ```

4. Start it:

   ```sh
   sudo systemctl daemon-reload
   sudo systemctl enable --now swarmwatch
   sudo systemctl restart swarmwatch   # picks up a changed unit, binary or token
   ```

5. Verify on the hub. The tokens stay inside the root shell. `HUB` is the
   certificate's name; add `-ca-file /etc/swarmwatch/tls/ca.pem` when the
   certificate comes from a private CA.

   ```sh
   HUB=hub.example.com
   sudo sh -c 'set -a; . /etc/swarmwatch/swarmwatch.env; SWARMWATCH_API_TOKEN=$(cut -d: -f2 /etc/swarmwatch/api-tokens/admin); exec swarmwatch verify -wait 30s -url http://127.0.0.1:7317 -otlp-http "https://$1:4318" --json' sh "$HUB"
   ```

   It exits 0 when every check passed. Logs: `journalctl -u swarmwatch`.

## Open the UI

The UI stays on 127.0.0.1 behind token login. Sign in at `/auth/login`
with the part of `/etc/swarmwatch/api-tokens/admin` after `admin:`.

| Option | How |
|---|---|
| SSH tunnel | `ssh -L 7317:127.0.0.1:7317 home-server`, then http://localhost:7317 |
| TLS reverse proxy on the hub | proxy `https://hub.example.com` to `127.0.0.1:7317`; see below |
| Serve it on the LAN directly | change `-listen` to `0.0.0.0:7317` (token login is already on). The session cookie is then not `Secure` over plain HTTP, so prefer a proxy with TLS |

A reverse proxy in front of the loopback listener must do two things:

- **Send `X-Forwarded-Proto: https`**, so the session cookie stays
  `Secure`. Without it a browser on https loses its session.
- **Pass the Host check.** A loopback listener answers only loopback
  `Host` names (`421` otherwise). Either forward `Host: 127.0.0.1:7317`
  (Caddy: `reverse_proxy 127.0.0.1:7317 { header_up Host {upstream_hostport} }`)
  or add the public name to the unit: `-allowed-hosts hub.example.com`.

To sign in through the proxy with an identity instead of a token, use
`-auth-mode proxy` (for example oauth2-proxy, or `tailscale serve` with
`Tailscale-User-Login`). `swarmwatch help auth` has the flags and the
Tailscale recipe.

## People and automation

One file per person or automation in `/etc/swarmwatch/api-tokens`, named
after them, content `<role>:<token>` (`viewer`, `editor` or `admin`; the
token is 32+ characters on one line):

```sh
sudo sh -c 'umask 027; printf "viewer:%s\n" "$(openssl rand -hex 32)" > /etc/swarmwatch/api-tokens/alice'
sudo chgrp swarmwatch /etc/swarmwatch/api-tokens/alice
```

The directory is re-read every 10 seconds (`-auth-reload-interval`).
Deleting a file revokes that token and its browser sessions, with no
restart. Hand each token to its owner yourself; do not paste it into a
chat or a ticket.

`swarmwatch statusline` (Claude Code plan windows) posts plan-usage
samples, which needs an `admin` token in `SWARMWATCH_API_TOKEN` on the
machine where Claude Code runs.

For Prometheus, add `-metrics-token-file FILE` to the unit: that token
reads `/metrics` only. See [operations.md](../operations.md#monitoring-swarmwatch).

## Senders

Each sending machine needs the hub's address and an ingest token. The
one shared token is in `/etc/swarmwatch/swarmwatch.env`.

```sh
eval "$(swarmwatch env -grpc https://hub.example.com:4317 -http https://hub.example.com:4318 claude-code)"
export OTEL_EXPORTER_OTLP_HEADERS="Authorization=Bearer <ingest token>"
```

Keep the token in a 0600 file on the sender and read it per call rather
than exporting it from an rc file. [connecting-agents.md](../connecting-agents.md)
has a shell function for that, the settings for every runtime, private CAs
(`OTEL_EXPORTER_OTLP_CERTIFICATE`) and the `tailscale serve` variant.

### One token per sender

A shared token can only be rotated for everyone at once. To revoke one
machine without touching the others, give each its own token:

1. Create the directory and one file per sender. The file name is the
   sender's name; the content is its token (32+ characters).

   ```sh
   sudo install -d -m 0750 -o root -g swarmwatch /etc/swarmwatch/ingest-tokens
   sudo sh -c 'umask 027; openssl rand -hex 24 > /etc/swarmwatch/ingest-tokens/work-laptop'
   sudo chgrp swarmwatch /etc/swarmwatch/ingest-tokens/work-laptop
   ```

2. Add `-tokens-dir /etc/swarmwatch/ingest-tokens` to `ExecStart` and
   restart. The shared token from the environment file keeps working
   alongside.

The directory is re-read every `-token-reload-interval` (default 10s): add
a file to admit a sender, delete it to revoke one. A blank or invalid file
is skipped and that sender is refused; a reload never turns authentication
off.

### Names for the machines

`swarmwatch env` and `wrap` tag records with the sender's host name
(`SWARMWATCH_HOST_NAME`, else the OS hostname). On the hub,
`-hosts-config hosts.json` can name the machine behind each per-sender
token and fold a machine's other names into one:

```json
{"sources": {"work-laptop": "work-laptop"}, "aliases": {"work-laptop": ["MacBook-Air-3"]}}
```

Host names are display only. See
[connecting-agents.md](../connecting-agents.md#host-names).

### What the UI tells senders

The UI's connect commands show the receivers' listen addresses. For a hub,
tell it the URLs senders use:

```
-otlp-advertise-grpc https://hub.example.com:4317 -otlp-advertise-http https://hub.example.com:4318
```

## Stop and remove

```sh
sudo systemctl disable --now swarmwatch
sudo rm -f /etc/systemd/system/swarmwatch.service && sudo systemctl daemon-reload
```

This keeps the data, the backups and `/etc/swarmwatch`. Deleting them is
covered in [operations.md](../operations.md#uninstalling).

## Next

- Backups, restore drills, upgrades and certificate renewal:
  [operations.md](../operations.md).
