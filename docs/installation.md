<!--
SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
SPDX-License-Identifier: MIT
-->

# Installing Skywave

## Building from source

Skywave is built with the Go toolchain.
The go.mod file pins Go 1.27.4; with the default GOTOOLCHAIN setting, an older installed Go downloads that version automatically.

Skywave never uses cgo, so the result is a static binary.
From the repository root:

```sh
CGO_ENABLED=0 go build -o bin/skywave ./cmd/skywave
```

To build for another platform, set GOOS and GOARCH.
For example, for 64-bit ARM Linux:

```sh
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -o bin/skywave-linux-arm64 ./cmd/skywave
```

Check the build by listing the subcommands:

```sh
bin/skywave help
```

skywave version prints the version of a binary, the commit it was built from and the Go version that built it.
The Go toolchain records the version when it builds from a git checkout: a commit with a version tag, such as v1.2.3, and no uncommitted changes gets that version, anything else a pseudo-version made from its date and commit hash, and a build outside a git checkout reports (devel).

```sh
bin/skywave version
```

## Running Skywave

Start the server with the serve subcommand and the path to a configuration file:

```sh
skywave serve -config /etc/skywave/skywave.toml
```

Without -config, Skywave reads skywave.toml in the current directory.
Log lines go to standard error; see docs/monitoring.md for their format.

In this version Skywave:

- accepts HTTP connections on every address in server.listen and in [[server.listener]] tables, with TLS or the PROXY protocol where a table asks for them;
- accepts sources streaming to mounts, as docs/sources.md describes;
- streams each mount to its listeners, as docs/mounts-and-fallback.md describes;
- serves the administration endpoints that docs/admin.md describes;
- answers every other request with status 404.

Skywave stops on SIGINT or SIGTERM.
It stops accepting connections, disconnects every source and listener at once, waits up to server.shutdown_timeout for other open connections to finish, closes any that remain, and exits with status 0.
A second SIGINT or SIGTERM during that wait stops it immediately.
SIGHUP makes it reload its configuration file without closing any connection, as docs/configuration.md describes.

If the configuration is invalid or an address cannot be bound, Skywave logs why and exits with status 1 without serving anything.

## Running as a systemd service

Install the binary as /usr/local/bin/skywave and the configuration as /etc/skywave/skywave.toml.
The configuration holds the password hashes, so make it readable by root only:

```sh
sudo chown root:root /etc/skywave/skywave.toml
sudo chmod 0600 /etc/skywave/skywave.toml
```

Skywave ships a unit file, contrib/systemd/skywave.service; install it from a copy of the Skywave repository:

```sh
sudo install -m 0644 contrib/systemd/skywave.service /etc/systemd/system/skywave.service
```

The unit needs systemd 247 or later.
It runs skywave serve as a dynamic user, one that systemd allocates while the service runs (DynamicUser), so no account needs to be created.
systemd reads the configuration when the service starts and gives the service a copy in a private directory that only the service can read (LoadCredential); Skywave reads it from there.

To apply changes to /etc/skywave/skywave.toml without closing any connection, check the file and reload the service:

```sh
sudo skywave check -config /etc/skywave/skywave.toml
sudo systemctl reload skywave
```

With systemd 260 or later, systemctl reload copies the file into the service's directory again (RefreshOnReload=credentials) and then sends Skywave SIGHUP (ExecReload), so Skywave reads the new file.
Older versions of systemd log that RefreshOnReload is an unknown key and ignore it; there, systemctl reload makes Skywave read the copy it started with again, and changes to the file take effect only when the service is restarted.
In both cases, POST /api/v1/reload and skywave ctl reload read the copy in the service's directory, which only systemctl reload refreshes.
systemctl reload returns as soon as the signal is sent; whether the reload was accepted is in the journal, as "The configuration was reloaded." or SW-RELOAD-REJECTED.
docs/configuration.md describes what a reload changes.

The unit restarts Skywave if it fails, and sets the open-file limit (LimitNOFILE) to 65536.
It also confines the service:

- the process has no capabilities and cannot gain privileges;
- it runs in its own user namespace, so that it cannot see the host's other users;
- it sees the file system read-only, apart from its own private /tmp;
- it cannot see home directories, devices, other users' processes, or the parts of /proc that describe the system rather than processes;
- it cannot change kernel settings, the clock or the host name;
- it may only open IPv4 and IPv6 sockets, and may only make the system calls an ordinary service needs;
- it creates files readable only by its own user.

A system call outside that set fails with an error instead of stopping the process.
Comments in the file group the settings.

To listen on a port below 1024, the service needs the CAP_NET_BIND_SERVICE capability.
In the installed copy of the unit:

- add the line AmbientCapabilities=CAP_NET_BIND_SERVICE to the Service section;
- replace the empty CapabilityBoundingSet= line with CapabilityBoundingSet=CAP_NET_BIND_SERVICE, because the empty bounding set removes every capability, including one granted as ambient;
- delete the PrivateUsers=true line, because a capability held inside the service's own user namespace does not apply to the host's network.

The comment at the top of the unit says the same.

Alternatively, leave the unit as shipped and lower the sysctl net.ipv4.ip_unprivileged_port_start, the lowest port that a program may listen on without the capability; the change applies to every program on the host.

Validate the configuration, then enable and start the service:

```sh
sudo skywave check -config /etc/skywave/skywave.toml
sudo systemctl daemon-reload
sudo systemctl enable --now skywave
```

systemctl stop sends SIGTERM, so the service shuts down gracefully.
Logs are in the journal:

```sh
journalctl -u skywave
```

### TLS certificates under systemd

The service runs as a dynamic user, which cannot read a private key that only root may read, such as the privkey.pem files certbot writes.
Pass the certificate and key to the service the way the unit passes the configuration, with LoadCredential, in a drop-in file.
Skywave ships one for a certbot certificate, contrib/systemd/skywave.service.d/tls.conf; install it:

```sh
sudo install -D -m 0644 contrib/systemd/skywave.service.d/tls.conf /etc/systemd/system/skywave.service.d/tls.conf
```

In the installed copy, replace stream.example.com with your certificate's name in all four places.
Then name the files without a directory in the configuration.
A relative name is relative to the configuration file's directory, which under the unit is the service's private credentials directory:

```toml
[server]
listen = []

[[server.listener]]
address = "0.0.0.0:8443"
tls = true

[[tls.certificate]]
certificate_file = "stream.example.com.crt"
key_file = "stream.example.com.key"

[mount_defaults]
source_password_hash = "$argon2id$v=19$m=65536,t=3,p=4$1ki0py4X1xGkBpOkpwEJNw$d0uflE7Mn7m0dNjbpYtk3So8iYdMHdTqGvgvnuS4DRE"
```

Then reload systemd and restart the service:

```sh
sudo systemctl daemon-reload
sudo systemctl restart skywave
```

systemd copies credentials when the service starts and, with systemd 260 or later, when it reloads, so a renewed certificate reaches Skywave only then.
Make certbot reload Skywave after each renewal with a deploy hook, an executable file such as /etc/letsencrypt/renewal-hooks/deploy/skywave containing:

```sh
#!/bin/sh
systemctl reload skywave
```

With systemd older than 260, write systemctl restart skywave instead, which disconnects every listener and source.

### Running in a separate root directory

The unit does not set RootDirectory, which runs a service with another directory as its root file system, so that it cannot see the host's files at all.
This is an advanced option.

Skywave is a single static binary, so the root needs little: the binary, bind-mounted read-only from the host with a line such as BindReadOnlyPaths=/usr/local/bin/skywave, and MountAPIVFS=true, because the Go runtime reads its CPU limits from /proc and /sys.
The configuration arrives through LoadCredential, as in the shipped unit.

Skywave reads no other files, apart from TLS certificates and keys, which can arrive through LoadCredential too, as described below, and the files the configuration names, such as relay_password_file; it writes none.
Without relays, it looks up no host names.
A mount with a relay_url also needs /etc/resolv.conf, /etc/hosts and /etc/nsswitch.conf to look up the host name of the server it relays from and, for an https URL, the system's certificate authorities, such as /etc/ssl/certs, to check that server's certificate.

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

The user named in UserName must exist.
Load and start the daemon:

```sh
sudo launchctl bootstrap system /Library/LaunchDaemons/skywave.plist
```

To stop it, which sends SIGTERM:

```sh
sudo launchctl bootout system/skywave
```

## File descriptor limits

Every open connection uses one file descriptor, so the process's open-file limit caps how many connections Skywave can hold.
On Linux, macOS and FreeBSD the Go runtime raises the soft limit to the hard limit at startup, so the hard limit is what counts.
Set it with LimitNOFILE in a systemd unit, with HardResourceLimits in a launchd property list, or with ulimit -Hn in the shell that starts Skywave.

At startup on these systems, skywave serve compares the limit with what its configuration can need: server.max_listeners, plus one source for each mount listed in a [[mount]] table, plus server.max_mounts for mounts created on the fly, plus one per listening address, plus 64 for everything else.
If the limit is lower, it logs SW-FILE-LIMIT-LOW with the limit and the number needed, and keeps running.
Skywave keeps 64 file descriptors and one per listening address for its own use, and closes connections beyond the rest as soon as it accepts them, logging SW-CONNECTION-LIMIT at most once a minute.
The systemd unit in contrib/systemd and the launchd example above set the limit to 65536, which is enough for the default server.max_listeners of 10000.
