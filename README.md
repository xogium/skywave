<!--
SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
SPDX-License-Identifier: MIT
-->

# Skywave

Skywave is an audio streaming server written in Go, aiming to be compatible with the protocols that Icecast sources and listeners use.
It is a single static binary with no C dependencies.

## Current state

Skywave is in early development.
This version can make and validate a configuration file and run a server.

For connections, Skywave:

- listens on the configured addresses, and serves TLS with certificates from files that it reloads when they change, optionally with HTTP/2;
- takes each client's address from the PROXY protocol on addresses behind a proxy, and from the X-Forwarded-For header of trusted HTTP proxies;
- answers every request it does not serve with status 404.

For sources, it:

- accepts sources streaming to any mount path with HTTP PUT or the SOURCE method, creating mounts that are not in its configuration as sources connect;
- accepts Shoutcast sources, including Shoutcast 2's Ultravox 2.1 protocol, on addresses of their own, with stream IDs choosing their mounts;
- accepts encrypted SRT sources on UDP addresses of their own, with a passphrase for each mount and the stream ID choosing the mount;
- relays streams from Icecast, Shoutcast and other Skywave servers, with their ICY metadata, reconnecting when they end;
- splits MP3, AAC and native FLAC streams into whole frames and Ogg streams into whole pages, and sends new Ogg and FLAC listeners the stream's headers first, so that listeners can always decode from their first byte;
- measures how far each source's clock drifts from real time, and slows down sources that send faster than real time;
- warns when a source sends nothing but digital silence, for 30 seconds by default, telling MP3, AAC and FLAC silence from the encoded frames without decoding them;
- can hold back a source's audio and release it at an even pace, to smooth out uneven arrivals.

For listeners, it:

- streams each mount to any number of HTTP listeners, and MP3, AAC, Opus and FLAC mounts to HLS players too, with low-latency HLS for players that support it;
- can let HLS listeners go back up to 3 hours in a live stream, keeping the older audio on disk;
- lets in listeners from the addresses each mount allows and, where a mount asks for it, listeners who log in, bring a signed link that skywave sign-url makes, or are admitted by an Icecast-compatible authentication webhook;
- keeps listeners connected for a short grace time when a source disconnects, so that a source that reconnects continues the same stream;
- moves listeners to a fallback mount while a mount has no source, and back when a source returns, between two frames;
- plays an audio file of the station's own in a loop, such as a message saying that it will be back, while a mount has neither a source nor a fallback;
- lists the stations on air at /, and gives each mount a page with a player, what plays, its cover art and the songs it played at /{mount}/listen, usable on a phone and with a screen reader;
- lets listeners of that page play an earlier song from its start, on mounts that keep an HLS rewind.

For metadata, it:

- takes title and extended metadata updates from sources at /admin/metadata and /{mount}/metadata;
- sends titles, artwork URLs and extended fields to players that ask for ICY metadata, and to HLS players in each segment;
- gives each mount's metadata and its latest changes in JSON at /{mount}/metadata and /{mount}/metadata-history, and a live stream of its changes as Server-Sent Events;
- keeps a log of the songs each mount played, with where each starts in the mount's audio and how long it lasted, at /{mount}/song-log, so that a player that keeps what it received can go back to the start of a song;
- tells players the station's name, description, genres, website, bitrate, sample rate and channels in the icy- response headers that Icecast, Shoutcast and RSAS servers send, from what sources declare or the mount's settings;
- stores the cover art sources send and serves it at /art/{mount}/.

For administration and monitoring, it:

- describes the server, its mounts, their sources and listeners in a JSON API for an administrator, and in the XML of the Icecast-compatible /admin/listmounts, /admin/listclients and /admin/stats;
- disconnects listeners and sources, and moves listeners between mounts without disconnecting them, through the JSON API or the Icecast-compatible /admin/killclient, /admin/killsource and /admin/moveclients;
- has a web admin at /admin/, usable on a phone and with a screen reader, where the administrator signs in to see the server, its mounts, their sources and listeners, disconnect listeners and sources, move listeners, update metadata and cover art, and reload the configuration or, where that is turned on, change it, and a mount's source user to see and manage that mount, each optionally with a code from an authenticator app or a security key as a second step, or with a passkey alone;
- makes a first configuration file from the answers to a few questions, with skywave config, and sets the administrator's password in an existing one with skywave set-admin-password;
- comes with skywave ctl to administer a running server from the command line;
- converts an Icecast or RSAS configuration file into its own with skywave import-icecast, hashing the passwords it holds in plain text and reporting what has no equivalent;
- publishes a public JSON status at /status-json.xsl, answers health checks at /health, and serves Prometheus metrics at /metrics;
- tells webhooks when sources connect and disconnect, fall silent and play again, when mounts switch to their fallback, and when reloads are applied or rejected;
- logs in a readable text format;
- reloads its configuration on SIGHUP or through the JSON API without closing any connection, and shuts down gracefully on SIGINT or SIGTERM.

## Installing

Each release on GitHub, at https://github.com/xogium/skywave/releases, carries binaries for Linux, FreeBSD, macOS and Windows on amd64 and arm64, and for Linux on 32-bit ARMv7 and riscv64 on a best-effort basis, without testing.
It also carries packages for Debian, Ubuntu, Fedora and Arch Linux that install the binary and the systemd unit, and a SHA256SUMS file to check every download against.
docs/installation.md explains which file to choose, how to check it, and how to install it.

## Building

Building needs Go 1.27.5 or later.
From the repository root:

```sh
CGO_ENABLED=0 go build -o bin/skywave ./cmd/skywave
```

See docs/installation.md for details, including running Skywave as a systemd or launchd service.

## Commands

Run skywave followed by a subcommand.
The help subcommand lists every available subcommand:

```sh
bin/skywave help
```

The config subcommand asks a few questions, each on a line of its own, and writes a first configuration file from the answers:

```sh
bin/skywave config -config skywave.toml
```

The serve subcommand runs the server:

```sh
bin/skywave serve -config skywave.toml
```

The check subcommand validates a configuration file and reports every problem in it, with its line and column, then reads the files it names, such as certificates, as starting Skywave would:

```sh
bin/skywave check -config skywave.toml
```

The hash-password subcommand reads a password from standard input and prints its argon2id hash.
Its -memory, -time and -threads flags change the hash's costs; see docs/security.md before using them.

The version subcommand prints the binary's version, the commit it was built from and the Go version that built it:

```sh
bin/skywave version
```

Exit status 0 means success, 1 means the command ran and failed, and 2 means the command line was invalid.

## Configuration

Skywave is configured with a TOML file, which skywave config can make for you.
The only required key is the hash of the password sources use, which skywave hash-password makes, so this minimal file is complete:

```toml
[mount_defaults]
source_password_hash = "$argon2id$v=19$m=65536,t=3,p=4$1ki0py4X1xGkBpOkpwEJNw$d0uflE7Mn7m0dNjbpYtk3So8iYdMHdTqGvgvnuS4DRE"
```

The hash in this example is of the password "change-me"; replace it with your own.

With it, sources can stream to any path, such as /live, and listeners can play it from the same path.
docs/examples/mount.toml gives one mount settings of its own.
The other pages explain the rest:

- docs/sources.md: how sources connect;
- docs/formats.md: which formats Skywave understands;
- docs/mounts-and-fallback.md: how listeners play a mount;
- docs/metadata.md: how a mount's title is set and how listeners receive it;
- docs/hls.md: how players play a mount over HLS;
- docs/public-pages.md: the station index and each mount's page with a player;
- docs/admin.md: the endpoints other than mounts;
- docs/migrating.md: moving from Icecast, with skywave import-icecast.
Skywave can face the internet directly, without a reverse proxy; docs/security.md describes TLS, the optional PROXY protocol and X-Forwarded-For support, and when each applies.
See docs/configuration.md for every key, docs/monitoring.md for the log format and docs/troubleshooting.md for what each warning and error means.

## License

Skywave is released under the MIT license.
See LICENSE.
Release archives and packages also carry THIRD-PARTY-NOTICES, the licences of the Go standard library and of the Go modules the binary is built with.
