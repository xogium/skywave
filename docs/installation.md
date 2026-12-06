<!--
SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
SPDX-License-Identifier: MIT
-->

# Installing Skywave

## Building from source

Skywave is built with the Go toolchain. The go.mod file pins Go 1.27.4; with the default GOTOOLCHAIN setting, an older installed Go downloads that version automatically.

Skywave never uses cgo, so the result is a static binary. From the repository root:

```sh
CGO_ENABLED=0 go build -o bin/skywave ./cmd/skywave
```

To build for another platform, set GOOS and GOARCH. For example, for 64-bit ARM Linux:

```sh
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -o bin/skywave-linux-arm64 ./cmd/skywave
```

Check the build by listing the subcommands:

```sh
bin/skywave help
```

## Running Skywave

Start the server with the serve subcommand and the path to a configuration file:

```sh
skywave serve -config /etc/skywave/skywave.toml
```

Without -config, Skywave reads skywave.toml in the current directory. Log lines go to standard error; see docs/monitoring.md for their format.

In this version Skywave accepts HTTP connections on every address in server.listen, accepts sources streaming to mounts as docs/sources.md describes, streams each mount to its listeners as docs/mounts-and-fallback.md describes, and answers every other request with status 404, because other endpoints do not exist yet.

Skywave stops on SIGINT or SIGTERM. It stops accepting connections, disconnects every source and listener at once, waits up to server.shutdown_timeout for other open connections to finish, closes any that remain, and exits with status 0. A second SIGINT or SIGTERM during that wait stops it immediately. SIGHUP is logged and ignored, because this version cannot reload its configuration.

If the configuration is invalid or an address cannot be bound, Skywave logs why and exits with status 1 without serving anything.

## Running as a systemd service

Create an unprivileged user for the service:

```sh
sudo useradd --system --no-create-home --shell /usr/sbin/nologin skywave
```

Install the binary as /usr/local/bin/skywave and the configuration as /etc/skywave/skywave.toml, then save this unit as /etc/systemd/system/skywave.service:

```ini
[Unit]
Description=Skywave audio streaming server
After=network-online.target
Wants=network-online.target

[Service]
User=skywave
Group=skywave
ExecStart=/usr/local/bin/skywave serve -config /etc/skywave/skywave.toml
Restart=on-failure
LimitNOFILE=65536
NoNewPrivileges=true
ProtectSystem=strict
ProtectHome=true
PrivateTmp=true

[Install]
WantedBy=multi-user.target
```

To listen on a port below 1024, add AmbientCapabilities=CAP_NET_BIND_SERVICE to the Service section.

Validate the configuration, then enable and start the service:

```sh
skywave check -config /etc/skywave/skywave.toml
sudo systemctl daemon-reload
sudo systemctl enable --now skywave
```

systemctl stop sends SIGTERM, so the service shuts down gracefully. Logs are in the journal:

```sh
journalctl -u skywave
```

## Running as a launchd daemon on macOS

Save this property list as /Library/LaunchDaemons/skywave.plist, adjusting the paths and user name:

```xml
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key>
  <string>skywave</string>
  <key>ProgramArguments</key>
  <array>
    <string>/usr/local/bin/skywave</string>
    <string>serve</string>
    <string>-config</string>
    <string>/usr/local/etc/skywave/skywave.toml</string>
  </array>
  <key>UserName</key>
  <string>_skywave</string>
  <key>KeepAlive</key>
  <dict>
    <key>SuccessfulExit</key>
    <false/>
  </dict>
  <key>SoftResourceLimits</key>
  <dict>
    <key>NumberOfFiles</key>
    <integer>65536</integer>
  </dict>
  <key>HardResourceLimits</key>
  <dict>
    <key>NumberOfFiles</key>
    <integer>65536</integer>
  </dict>
  <key>StandardErrorPath</key>
  <string>/usr/local/var/log/skywave.log</string>
</dict>
</plist>
```

The user named in UserName must exist. Load and start the daemon:

```sh
sudo launchctl bootstrap system /Library/LaunchDaemons/skywave.plist
```

To stop it, which sends SIGTERM:

```sh
sudo launchctl bootout system/skywave
```

## File descriptor limits

Every open connection uses one file descriptor, so the process's open-file limit caps how many connections Skywave can hold. On Linux, macOS and FreeBSD the Go runtime raises the soft limit to the hard limit at startup, so the hard limit is what counts. Set it with LimitNOFILE in a systemd unit, with HardResourceLimits in a launchd property list, or with ulimit -Hn in the shell that starts Skywave.

At startup on these systems, skywave serve compares the limit with what its configuration can need: server.max_listeners, plus one source for each mount listed in a [[mount]] table, plus server.max_mounts for mounts created on the fly, plus one per listening address, plus 64 for everything else. If the limit is lower, it logs SW-FILE-LIMIT-LOW with the limit and the number needed, and keeps running; connections beyond the limit fail. The service examples above set the limit to 65536, which is enough for the default server.max_listeners of 10000.
