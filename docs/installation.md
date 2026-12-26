<!--
SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
SPDX-License-Identifier: MIT
-->

# Installing Skywave

## System requirements

Skywave runs on 64-bit Linux, FreeBSD, Windows and macOS, on x86-64 and arm64 processors.
Releases also carry Linux binaries for 32-bit ARMv7 and for riscv64, which are built but not tested.
It needs no other software: the binary is static and holds its web pages.

The figures below come from Skywave's own measurements with AAC streams; they are approximate, and a station's real use depends on its streams and its listeners.

### Minimum

One processor core and 256 MB of memory are enough for a few mounts and a few hundred listeners at the usual bit rates.
Most of that memory is for password checks, described below; Skywave itself uses about 17 MB with no mounts.

### Recommended

For a station with a few dozen mounts and up to a few thousand listeners, plan for two processor cores and 1 GB of memory.
The network is usually the limit before the processor or the memory: each listener takes its stream's bit rate, so 1000 listeners of a 128 kbit/s stream need 128 Mbit/s of upload.

### Memory

Each file that a mount's fallback_file, preroll_file, midroll_files or postroll_file names is held in memory whole, up to 32 MiB each, on top of the figures below.
Each mount keeps buffer_size bytes of its stream, 1 MiB by default, and, with HLS on, its recent segments: about 1.5 MB for a 128 kbit/s stream with the default HLS settings, and about 2.2 MB at 192 kbit/s.
The parts of low-latency HLS are pieces of those segments and take next to nothing more, except for Opus and FLAC streams, whose parts are held on their own and add about a third.
[HLS](hls.md) describes how the HLS settings change that.
A rewind on disk adds files that Linux caches in unused memory, which systemctl status counts as the service's but which Linux takes back when it is needed; [Where the rewind is kept](hls.md#where-the-rewind-is-kept) describes this too.
Cover art adds the size of the images in use, at most server.art_total_bytes.

Each progressive listener adds about 8 KB, or about 14 KB over TLS, about 61 KB over HTTP/2 and about 80 KB over HTTP/3, as the configuration reference describes for [HTTP/2](configuration.md#serverlistenerhttp2) and [HTTP/3](configuration.md#serverlistenerhttp3).
On a mount whose stream is passed on one small page or frame at a time, such as Ogg Opus, FLAC, or any mount with the de-jitter buffer on, a listener adds about 15 KB, with or without ICY metadata, because what it is sent first on connecting is hundreds of such pieces.
An HLS session adds about 1.2 KB.
The operating system also gives each listener connection a send buffer of up to server.listener_send_buffer bytes, 64 KiB by default, which is kernel memory rather than Skywave's.

Each password check takes 64 MiB of memory for a moment with the default costs, and two run at a time, so allow 128 MiB on top of the rest.
Skywave remembers successful logins for 15 minutes, so a source or listener that reconnects costs no check, but remembered logins are lost on a restart.
When many sources and listeners log in at once, as they do after a restart, each check reuses the memory of the one before it, and the memory is returned once no check is running: with 17 sources reconnecting at once, Skywave briefly held about 200 MB while its steady use was about 40 MB.

The Go runtime collects garbage once the heap has grown to about twice the memory in use, so the process's resident size is usually larger than the sum above, up to about twice it.

On Linux, skywave serve turns transparent huge pages off for itself when it starts, whatever /sys/kernel/mm/transparent_hugepage/enabled says; other programs keep them.
With them, Linux can fill memory that Skywave gave back again, and Skywave then holds it long after the listeners who needed it have left.
When Linux refuses, for example because a container's system call filter forbids prctl, Skywave says so in the log and runs with them.

### Processor

A source costs little processor time: one 192 kbit/s AAC source that writes each frame separately, as most encoders do, took about 0.4% of one current processor core, mostly in the operating system receiving the data and waking Skywave for it.
Listeners cost more in total: one core sent between about 250 Mbit/s of listener streams, with 500 listeners spread over 17 mounts, and about 500 Mbit/s, with 2000, since listeners of the same mount share much of the work.
TLS made little difference on a processor with AES instructions.
Older processors may need about twice as much time for the same work.

### Limiting memory

server.memory_limit sets a soft limit on Skywave's memory, such as 268435456 for 256 MiB, which a reload applies at once.
As Skywave nears it, the garbage collector runs more often to stay below it, so Skywave holds less than the twice its live memory it would otherwise reach, and short peaks such as the logins after a restart stay smaller.
It is a soft limit: Skywave never fails or refuses anything because of it, but set below what Skywave needs it makes the collector run almost constantly and costs processor time.
Set it somewhat above the memory Skywave needs, which skywave_go_heap_live_bytes reports, for example at one and a half times it.
The [configuration reference](configuration.md) describes the key.

The Go runtime also reads a soft memory limit from the environment variable GOMEMLIMIT, such as 256MiB, which applies when server.memory_limit is not set.

The metric skywave_go_memory_limit_bytes reports the limit in force, and [Monitoring](monitoring.md#get-metrics) describes the other memory metrics.

## Downloading a release

Each Skywave release on GitHub, at https://github.com/xogium/skywave/releases, carries ready-made binaries, Linux packages and a list of checksums.
The binaries are built with cgo off, stripped of debugging information, and reproducible: building the release's tag with scripts/release.sh and the Go version that go.mod pins gives the same bytes.
skywave version prints the version a binary was built from.

### Which file to download

Each archive holds the skywave binary, LICENSE, THIRD-PARTY-NOTICES, README.md, CHANGELOG.md and the docs directory; the Linux archives also hold contrib/systemd.
THIRD-PARTY-NOTICES holds the licences of the Go standard library and of the Go modules the binary is built with, which apply to the binary alongside Skywave's own.
The archives are named skywave-VERSION-SYSTEM-ARCHITECTURE, for example skywave-v1.2.3-linux-amd64.tar.gz:

- linux-amd64 and linux-arm64: Linux on 64-bit x86 and 64-bit ARM, such as a Raspberry Pi 4 or 5 running a 64-bit system;
- linux-armv7: Linux on 32-bit ARMv7, such as a Raspberry Pi 2 or a Raspberry Pi running a 32-bit system, built the same way but not tested, and provided on a best-effort basis;
- linux-riscv64: Linux on 64-bit RISC-V, built the same way but not tested, and provided on a best-effort basis;
- freebsd-amd64 and freebsd-arm64: FreeBSD;
- darwin-amd64 and darwin-arm64: macOS on Intel and on Apple silicon;
- windows-amd64.zip and windows-arm64.zip: Windows, with the binary named skywave.exe.

Only some of these systems run the automated tests, as [What has been tested](limitations.md#what-has-been-tested) says.

To install a binary from an archive on Linux, FreeBSD or macOS, unpack it and copy the binary into place, for example:

```sh
tar -xzf skywave-v1.2.3-linux-amd64.tar.gz
sudo install -m 0755 skywave-v1.2.3-linux-amd64/skywave /usr/local/bin/skywave
```

### Checking a download

SHA256SUMS lists the SHA-256 checksum of every other file in the release.
Download it into the same directory as the files and check them; --ignore-missing skips the files that were not downloaded:

```sh
sha256sum --check --ignore-missing SHA256SUMS
```

On a system without sha256sum, use shasum -a 256 --check --ignore-missing SHA256SUMS instead.

Every file that SHA256SUMS lists also has a build provenance attestation, signed by GitHub, which records the repository, tag and workflow that built it.
With the GitHub command-line tool, check a file against it:

```sh
gh attestation verify skywave-v1.2.3-linux-amd64.tar.gz --repo xogium/skywave
```

### Linux packages

The packages work on Debian, Ubuntu, Fedora, Arch Linux and distributions derived from them, for amd64 (x86_64), arm64 (aarch64) and, untested and on a best-effort basis, 32-bit ARMv7 (armhf on Debian and Ubuntu, armv7hl for RPM and armv7h on Arch Linux) and riscv64.
They depend on nothing else.
Each release workflow installs, runs and removes the amd64 packages on current Debian, Ubuntu, Fedora and Arch Linux before attaching them.

Install the package for your distribution and architecture with its package manager.
On Debian and Ubuntu:

```sh
sudo apt install ./skywave_1.2.3-1_amd64.deb
```

On Fedora:

```sh
sudo dnf install ./skywave-1.2.3-1.x86_64.rpm
```

On Arch Linux:

```sh
sudo pacman -U skywave-1.2.3-1-x86_64.pkg.tar.zst
```

Packages that scripts/release.sh builds from a commit without a version tag carry the commit's Go pseudo-version as a pre-release, so that package managers sort them after the release before them and before the next one.
On Debian and Ubuntu it follows a tilde, as in 0.0.0~20261211083108-c56a01461806, and on Fedora a tilde with an underscore in place of the hyphen, as in 0.0.0~20261211083108_c56a01461806; Arch Linux versions may not hold hyphens or tildes, so there it follows the word pre, as in 0.0.0pre20261211083108.c56a01461806, and a release candidate such as v1.0.0-rc.1 becomes 1.0.0rc.1.
In the names of the files, a dot takes the place of the tilde.

A package installs:

- the binary as /usr/bin/skywave;
- the systemd unit as /usr/lib/systemd/system/skywave.service, the same as contrib/systemd/skywave.service except that it runs /usr/bin/skywave;
- the system user and group skywave, which the unit runs as, created before the files are unpacked and described in /usr/lib/sysusers.d/skywave.conf;
- an empty /etc/skywave directory that belongs to the user skywave, who alone can read it; on Arch Linux, systemd-tmpfiles creates it when the package is installed, from /usr/lib/tmpfiles.d/skywave.conf, which the package installs instead of the directory;
- the documentation and the example configurations under /usr/share/doc/skywave, with the certbot deploy hook described under TLS certificates under systemd as /usr/share/doc/skywave/examples/certbot-deploy-hook;
- Skywave's licence and THIRD-PARTY-NOTICES, the licences of what the binary is built with, in /usr/share/doc/skywave on Debian and Ubuntu and in /usr/share/licenses/skywave on Fedora and Arch Linux.

It installs no configuration, and it neither enables nor starts the service.
Make the configuration as the user skywave with skywave config, which asks questions and writes the file, as [Creating a configuration](configuration.md#creating-a-configuration) describes:

```sh
sudo -u skywave -- skywave config -config /etc/skywave/skywave.toml
```

Then start the service as described under Running as a systemd service, skipping the steps that install the binary and the unit.

To write the configuration by hand instead, start from an example:

```sh
sudo -u skywave -- install -m 0600 /usr/share/doc/skywave/examples/minimal.toml /etc/skywave/skywave.toml
```

The example's password hash is of the password "change-me"; replace it with a hash that skywave hash-password makes, as [Password hashing](security.md#password-hashing) describes.

Upgrading the package leaves /etc/skywave/skywave.toml as it is, and does not restart the service: the old version keeps running until sudo systemctl restart skywave, which an upgrade that fixes a security problem needs.
Stop and disable the service before removing the package.
Removing it leaves the user skywave, /etc/skywave and the files in it.

For a binary installed by hand, first follow the steps under [Early development](limitations.md#early-development), then replace /usr/local/bin/skywave with the new version's, compare the new version's contrib/systemd/skywave.service with the installed unit, and restart the service.

To change the packaged unit, such as to listen on a port below 1024, do not edit /usr/lib/systemd/system/skywave.service, which an upgrade replaces.
Put the changed lines in a drop-in file instead, which sudo systemctl edit skywave creates, and write PrivateUsers=false there in place of deleting the PrivateUsers=true line.

### macOS

The macOS binaries are not signed or notarized by Apple.
Downloaded with curl, they run as they are:

```sh
curl -LO https://github.com/xogium/skywave/releases/download/v1.2.3/skywave-v1.2.3-darwin-arm64.tar.gz
```

A file downloaded with a web browser is marked as quarantined, and macOS refuses to run the binary unpacked from it.
Remove the mark from the unpacked binary before running it:

```sh
xattr -d com.apple.quarantine skywave-v1.2.3-darwin-arm64/skywave
```

## Building from source

Skywave is built with the Go toolchain.
The go.mod file pins Go 1.27.5; with the default GOTOOLCHAIN setting, an older installed Go downloads that version automatically.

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

Skywave also builds for 32-bit systems.
For 32-bit ARM Linux on ARMv7, such as a Raspberry Pi 2 or a Raspberry Pi running a 32-bit system, also set GOARM:

```sh
CGO_ENABLED=0 GOOS=linux GOARCH=arm GOARM=7 go build -o bin/skywave-linux-armv7 ./cmd/skywave
```

On a 32-bit system, server.art_total_bytes is at most 2147483647.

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
skywave config makes a first configuration file by asking questions, as [Creating a configuration](configuration.md#creating-a-configuration) describes.
Log lines go to standard error; see [Logs](monitoring.md#logs) for their format.

Skywave never runs as root: started as root, skywave serve and every other skywave command log [SW-ROOT-REFUSED](troubleshooting.md#sw-root-refused) and exit with status 1, whoever owns the configuration.
Run them as the user skywave, as the unit of [Running as a systemd service](#running-as-a-systemd-service) does for skywave serve, or with sudo -u skywave in front of the command.
To listen on a port below 1024, give skywave serve the CAP_NET_BIND_SERVICE capability, as that section describes for the unit, or listen on a higher port behind a reverse proxy.

In this version Skywave:

- accepts HTTP connections on every address in server.listen and in [[server.listener]] tables, with TLS or the PROXY protocol where a table asks for them;
- accepts sources streaming to mounts over HTTP, the Shoutcast protocols and SRT, and relays other servers, as [Connecting sources](sources.md) describes;
- streams each mount to its listeners, as [Mounts and listeners](mounts-and-fallback.md) describes, and over HLS, as [HLS](hls.md) describes;
- serves the pages for listeners that [Public pages](public-pages.md) describes;
- serves [the web admin](web-admin.md) and the [administration endpoints](admin.md);
- answers every other request with status 404.

Skywave stops on SIGINT or SIGTERM.
It stops accepting connections, disconnects every source and listener at once, waits up to server.shutdown_timeout for other open connections to finish, closes any that remain, and exits with status 0.
A second SIGINT or SIGTERM during that wait stops it immediately.
SIGHUP makes it reload its configuration file without closing any connection, as [Reloading the configuration](configuration.md#reloading-the-configuration) describes.

If it runs as root, the configuration is invalid or an address cannot be bound, Skywave logs why and exits with status 1 without serving anything.

## Running as a systemd service

The Linux packages install the binary and the unit themselves, as described under Linux packages; the steps below are for a binary installed by hand.

The unit runs skywave serve as the system user skywave, which has no password, no home directory and no login shell.
Create it from the sysusers.d entry Skywave ships, contrib/systemd/skywave.sysusers, in an unpacked Linux archive or a copy of the Skywave repository:

```sh
sudo install -D -m 0644 contrib/systemd/skywave.sysusers /etc/sysusers.d/skywave.conf
sudo systemd-sysusers /etc/sysusers.d/skywave.conf
```

Install the binary as /usr/local/bin/skywave and the configuration as /etc/skywave/skywave.toml.
The configuration holds the password hashes, so make the directory belong to the user skywave, readable by that user only:

```sh
sudo install -d -m 0700 -o skywave -g skywave /etc/skywave
```

Then make and change every file in it as the user skywave, never as root, such as with sudo -u skywave in front of the command.
Root working in a directory that another user can change could be led to another file of the system by a link that user put there; as the user skywave, such a link leads nowhere that user could not already write.
skywave config, skywave set-admin-password and skywave import-icecast -output refuse to write in a directory that belongs to another user than the one they run as.
To make the configuration with skywave config:

```sh
sudo -u skywave -- skywave config -config /etc/skywave/skywave.toml
```

To change it by hand:

```sh
sudo -u skywave -- nano /etc/skywave/skywave.toml
```

Give every file the configuration names, such as a listener_users_file, a relay_password_file or an srt_passphrase_file, the same owner and mode 0600; a relative name is relative to /etc/skywave.

Skywave ships a unit file, contrib/systemd/skywave.service; install it:

```sh
sudo install -m 0644 contrib/systemd/skywave.service /etc/systemd/system/skywave.service
```

The unit needs systemd 247 or later.

To let users of the web admin turn on TOTP and add security keys, add the line state_dir = "/var/lib/skywave" to the [server] table of the configuration: it is a directory the unit lets the service write to.
Security keys and passkeys also need server.public_url set to the https address users open the web admin at.

The unit also lets the service write to /var/cache/skywave, the default server.cache_dir, where mounts with hls_rewind keep their older HLS segments; [Where the rewind is kept](hls.md#where-the-rewind-is-kept) says how much space they take.
To keep them elsewhere, set server.cache_dir, make the directory for the user skywave, and name it in a line ReadWritePaths= in a drop-in made with sudo systemctl edit skywave.

To let the administrator change the configuration in the web admin, as [Changing the configuration](web-admin.md#changing-the-configuration) describes, set edit_config = true in the [admin] table, and let the service replace the file, which the unit otherwise prevents; [Securing a server](security.md#changing-the-configuration-in-the-web-admin) says what this means for security.
Run sudo systemctl edit skywave and, under the Service section heading, add the line ReadWritePaths=/etc/skywave, which lifts the unit's protection for that directory.
Restart the service to apply it.

Do not make /etc/skywave writable by a group: another member of the group could then put a link to another file in place of a file there, and a command that the user skywave runs on it, or Skywave itself, would change the file the link leads to.
skywave check warns of every file in a directory that users other than root and the directory's owner can change.

Commands that change the state, such as skywave reset-two-step, also run as the user skywave, so that the service can still read the file they write:

```sh
sudo -u skywave -- skywave reset-two-step -config /etc/skywave/skywave.toml -admin
```

To apply changes to the configuration without closing any connection, check it as the user skywave and reload the service:

```sh
sudo -u skywave -- skywave check -config /etc/skywave/skywave.toml
sudo systemctl reload skywave
```

systemctl reload sends Skywave SIGHUP (ExecReload), and Skywave reads /etc/skywave/skywave.toml and every file it names again, including files added since it started.
POST /api/v1/reload and skywave ctl reload do the same.
systemctl reload returns as soon as the signal is sent; whether the reload was accepted is in the journal, as "The configuration was reloaded." or [SW-RELOAD-REJECTED](troubleshooting.md#sw-reload-rejected), and in the status line of systemctl status skywave, described below.
[Reloading the configuration](configuration.md#reloading-the-configuration) describes what a reload changes.

With systemd 253 or later, systemctl reload can instead wait until the reload is over.
Open a drop-in for the service with sudo systemctl edit skywave, and in it:

- add a [Service] section header;
- under it, add the line Type=notify-reload, under which systemd sends SIGHUP itself and waits for Skywave to say the reload is over;
- under it, add the line ExecReload= with nothing after the equals sign, which removes the unit's ExecReload so that Skywave is not sent SIGHUP twice.

systemctl reload then returns once Skywave has applied the new configuration or rejected it.
It succeeds in both cases, since a rejected reload leaves Skywave running as it was; the status line says which happened.

The unit's service type is notify: Skywave tells systemd when it is ready, reloading and stopping, through the socket systemd names in the NOTIFY_SOCKET environment variable.
systemctl start returns once Skywave listens on every configured address, so units ordered after skywave.service start when it can take connections, and a configuration that cannot start makes systemctl start fail.
The status line of systemctl status skywave says what Skywave is doing: Serving, then after each reload when it happened and whether it was applied or rejected, with the first problem of a rejected file.
If Skywave cannot reach the socket, it logs [SW-SYSTEMD-NOTIFY-FAILED](troubleshooting.md#sw-systemd-notify-failed) and keeps running.

### The service watchdog

The unit sets WatchdogSec=30s, which turns on Skywave's service watchdog: Skywave tells systemd regularly that it can still serve, and systemd restarts it when it stops saying so.
Every quarter of the interval, Skywave checks, one after another:

- that no accept loop has spent half the interval or longer handing one new connection on;
- that the locks taken while accepting connections, serving listeners and sources, checking passwords and serving the web admin can each be taken.

Each time the checks pass, and on every quarter of the interval while the last pass was less than half the interval ago, Skywave tells systemd that it is healthy.
None of these locks is held while waiting for the network, a disk or the log, so the checks pass within moments, however busy Skywave is, unless something is stuck for good, as a deadlock would leave it.
A check that waits for a lock waits as long as it takes, rather than giving up after a timeout, and no new round of checks starts while one waits.

When part of Skywave is stuck, the checks stop passing, Skywave stops telling systemd that it is healthy and logs [SW-WATCHDOG-STUCK](troubleshooting.md#sw-watchdog-stuck) naming the check that is stuck.
Once a whole interval passes without the message, systemd ends Skywave with SIGABRT, on which Skywave writes the stack of every goroutine to the journal, showing where it was stuck, and Restart=on-failure starts it again.
A stall that ends within three quarters of the interval after the last passing round never leads to a restart; with the unit's 30 seconds, that is over 20 seconds.
systemd first expects the message once Skywave says it is ready, so the watchdog never cuts a start short; TimeoutStartSec bounds the start.

Some things are left out of the checks, because a restart would not help or because they may legitimately wait:

- reloads, since a reload stuck reading a file on an unreachable file system leaves Skywave serving with its configuration, and a restart could not read the file either;
- the state file in server.state_dir, whose lock waits for skywave reset-two-step;
- the log, whose writes wait for the journal;
- SRT listeners and relays, whose locks wait for their sockets to close.

The ping is sent from a goroutine that waits for nothing else, so a stalled journal never stops it.

To change the interval, set WatchdogSec in a drop-in made with sudo systemctl edit skywave, and restart the service, since Skywave reads the interval when it starts.
WatchdogSec=0 turns the watchdog off.

The unit starts Skywave again five seconds after it fails or stops on an error, for as long as it keeps failing, and sets the open-file limit (LimitNOFILE) to 65536.
It sets no start limit, so a configuration that cannot start, such as one with a mistake, is retried every five seconds, with its problems in the journal each time, and Skywave comes up on its own once the file is fixed, without systemctl reset-failed or systemctl start.
systemctl start itself still fails at once on such a configuration, as described above.
It also confines the service:

- the process has no capabilities and cannot gain privileges;
- it runs in its own user namespace, so that it cannot see the host's other users;
- it sees the file system read-only, apart from its own private /tmp, its state directory, /var/lib/skywave, and its cache directory, /var/cache/skywave, both of which systemd makes for it, owned by the user skywave with mode 0700;
- it cannot see home directories, devices or other users' processes;
- it cannot change kernel settings, the clock or the host name;
- it may only open IPv4 and IPv6 sockets, and Unix sockets to reach systemd's notification socket, and may only make the system calls an ordinary service needs;
- it creates files readable only by its own user;
- it owns /etc/skywave and reads it as its owner, but cannot change it unless a drop-in adds ReadWritePaths=/etc/skywave for admin.edit_config.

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
sudo -u skywave -- skywave check -config /etc/skywave/skywave.toml
sudo systemctl daemon-reload
sudo systemctl enable --now skywave
```

systemctl stop sends SIGTERM, so the service shuts down gracefully.
Skywave tells systemd it is stopping and asks it to wait server.shutdown_timeout plus 15 seconds, the time to finish open connections and send the last events, so a server.shutdown_timeout longer than the unit's TimeoutStopSec does not get Skywave killed while connections are still finishing.
Logs are in the journal:

```sh
journalctl -u skywave
```

### TLS certificates under systemd

The service cannot read a private key that only root may read, such as the privkey.pem files certbot writes.
Copy the certificate and key into /etc/skywave instead, owned by the user skywave with mode 0600 like the configuration.
Skywave ships a certbot deploy hook, contrib/systemd/certbot-deploy-hook, that does this each time certbot obtains or renews a certificate.
Install it where certbot does not run it for every certificate, and attach it to the certificate Skywave uses, naming that certificate after the hook; this needs certbot 2.3 or later:

```sh
sudo install -m 0755 contrib/systemd/certbot-deploy-hook /etc/letsencrypt/skywave-deploy-hook
sudo certbot reconfigure --cert-name stream.example.com --deploy-hook "/etc/letsencrypt/skywave-deploy-hook stream.example.com"
```

Do not put it in /etc/letsencrypt/renewal-hooks/deploy: certbot runs the hooks there for every certificate on the machine, and the hook copies only the certificates its arguments name, so it would copy nothing there, and says so.
Naming the certificates keeps the private keys of other services, such as a mail server's, out of the directory Skywave can read.

certbot runs it with the certificate's directory, such as /etc/letsencrypt/live/stream.example.com.
It copies fullchain.pem and privkey.pem from there into /etc/skywave as the directory's name followed by .crt and .key, such as stream.example.com.crt and stream.example.com.key.
It reads them as root, and writes them as the user skywave, with runuser.
certbot runs deploy hooks only after it obtains or renews a certificate, so run the hook once by hand for a certificate that already exists:

```sh
sudo RENEWED_LINEAGE=/etc/letsencrypt/live/stream.example.com /etc/letsencrypt/skywave-deploy-hook stream.example.com
```

Then name the files without a directory in the configuration, since a relative name is relative to /etc/skywave:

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

Then reload the service:

```sh
sudo systemctl reload skywave
```

After each renewal, the hook copies the new files.
Skywave checks its certificate files every minute and loads a certificate again when its files have changed, as [Reloading the configuration](configuration.md#reloading-the-configuration) describes, so it presents the renewed certificate within a minute without a reload and without closing any connection.

### Running in a separate root directory

The unit does not set RootDirectory, which runs a service with another directory as its root file system, so that it cannot see the host's files at all.
This is an advanced option.

Skywave is a single static binary, so the root needs little: the binary, bind-mounted read-only from the host with a line such as BindReadOnlyPaths=/usr/local/bin/skywave, and MountAPIVFS=true, because the Go runtime reads its CPU limits from /proc and /sys.
The configuration needs to be there too, with a line such as BindReadOnlyPaths=/etc/skywave.

Skywave reads no other files, apart from the files the configuration names, such as TLS certificates and keys or a relay_password_file, which are in /etc/skywave when set up as described above.
It writes only to server.state_dir, to server.cache_dir when a mount keeps its HLS rewind on disk, and to the configuration file when admin.edit_config is true.
Without relays, event webhooks and listener webhooks, it looks up no host names.
Any of these also needs /etc/resolv.conf, /etc/hosts and /etc/nsswitch.conf to look up the host name of the server it connects to and, for an https URL, the system's certificate authorities, such as /etc/ssl/certs, to check that server's certificate.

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
If the limit is lower, it logs [SW-FILE-LIMIT-LOW](troubleshooting.md#sw-file-limit-low) with the limit and the number needed, and keeps running.
A listener who goes back to an HLS segment that hls_rewind keeps on disk also uses a file descriptor while the segment is sent, which counts as a connection does.
Skywave keeps 64 file descriptors and one per listening address for its own use, and closes connections beyond the rest as soon as it accepts them, logging [SW-CONNECTION-LIMIT](troubleshooting.md#sw-connection-limit) at most once a minute.
The systemd unit in contrib/systemd and the launchd example above set the limit to 65536, which is enough for the default server.max_listeners of 10000.
