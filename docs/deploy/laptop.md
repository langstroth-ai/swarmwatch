# Laptop: one person, one machine

Everything binds to 127.0.0.1, so no login and no token are needed. The
agents you run on this machine send to it directly.

| | |
|---|---|
| UI and API | http://127.0.0.1:7317 |
| OTLP/gRPC | 127.0.0.1:4317 |
| OTLP/HTTP | http://127.0.0.1:4318 |
| Data | `~/.swarmwatch` (`-data-dir`, env `SWARMWATCH_DATA_DIR`) |
| Auth | `none` |

## Run it in the foreground

```sh
swarmwatch serve --open
```

`serve` prints its addresses and "Next:" steps, and `--open` opens the UI.
On an empty database the home page is a welcome panel that shows the
command for each runtime and waits for the first run. Ctrl-C stops it
cleanly (it drains ingest and flushes); the data is kept.

In another shell:

```sh
swarmwatch verify            # end-to-end check; exits 0 when it works
eval "$(swarmwatch env claude-code)"
claude -p "use two subagents to ..."
```

Other runtimes and the status-line forwarder for plan windows are in
[connecting-agents.md](../connecting-agents.md).

## Keep it running in the background

Pick one. Each option keeps the data in `~/.swarmwatch` when you stop it.

### macOS: launchd user agent

1. Write the agent and load it:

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
   ```

2. Check it:

   ```sh
   swarmwatch verify -wait 30s --json
   ```

Logs go to `~/.swarmwatch/serve.log`. To stop it and remove the agent:

```sh
launchctl bootout gui/$(id -u)/swarmwatch
rm -f ~/Library/LaunchAgents/swarmwatch.plist
```

### Linux: systemd user unit

1. Write the unit and start it:

   ```sh
   SW=$(command -v swarmwatch)
   mkdir -p ~/.config/systemd/user ~/.swarmwatch && chmod 700 ~/.swarmwatch
   cat > ~/.config/systemd/user/swarmwatch.service <<EOF
   [Unit]
   Description=swarmwatch (loopback only)

   [Service]
   ExecStart=$SW serve -data-dir %h/.swarmwatch
   Restart=on-failure
   TimeoutStopSec=30

   [Install]
   WantedBy=default.target
   EOF
   systemctl --user daemon-reload
   systemctl --user enable --now swarmwatch
   systemctl --user restart swarmwatch   # picks up a changed unit or binary
   ```

2. Check it:

   ```sh
   swarmwatch verify -wait 30s --json
   ```

Logs: `journalctl --user -u swarmwatch`. To keep it running after you log
out, enable lingering once: `loginctl enable-linger "$USER"`. To stop it
and remove the unit:

```sh
systemctl --user disable --now swarmwatch
rm -f ~/.config/systemd/user/swarmwatch.service && systemctl --user daemon-reload
```

### From a checkout: hack/deploy/local.sh

The script builds the binary and runs it in the background with a pid
file. It does not survive a reboot.

```sh
hack/deploy/local.sh build                 # make all (UI) when npm exists, else the binary alone
hack/deploy/local.sh start --json          # background; ports, pid and log in the data dir
hack/deploy/local.sh verify --json         # health and a synthetic span read back as a run
hack/deploy/local.sh status --json
hack/deploy/local.sh stop --json           # SIGTERM, drains; data kept
```

Options: `--data-dir D` (else `SWARMWATCH_DATA_DIR`, else
`~/.swarmwatch`), and `--api-port`, `--otlp-grpc-port`, `--otlp-http-port`
to avoid clashing with another instance. The data directory then also
holds `swarmwatch.log`, `swarmwatch.pid` and `local.env` (the ports in
use). Make wraps the same commands: `make local-start`, `make
local-verify`, `make local-stop` (pass flags with `ARGS=...`).

Exit codes: `0` ok, `1` failed (the message says what to do next), `64`
usage error.

## A second instance, or ports already in use

Use other ports everywhere and tell every client:

```sh
D=$(mktemp -d)
swarmwatch serve -data-dir "$D" -listen 127.0.0.1:17317 -otlp-grpc 127.0.0.1:14317 -otlp-http 127.0.0.1:14318
swarmwatch verify -url http://127.0.0.1:17317 -otlp-http http://127.0.0.1:14318
eval "$(swarmwatch env -grpc http://127.0.0.1:14317 -http http://127.0.0.1:14318 claude-code)"
```

## Reaching it from another machine

Do not change `-listen` to a network address in mode `none`: `serve`
refuses it. To read the UI from another machine, use an SSH tunnel:

```sh
ssh -L 7317:127.0.0.1:7317 work-laptop
```

To let agents on other machines send to it, set it up as a
[home-lab hub](home-lab-hub.md) instead.

## Next

- Backups, upgrades, retention: [operations.md](../operations.md).
- Connect more runtimes: [connecting-agents.md](../connecting-agents.md).
