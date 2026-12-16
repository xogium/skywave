<!--
SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
SPDX-License-Identifier: MIT
-->

# Skywave

Skywave is an audio streaming server for radio stations: sources such as ffmpeg, DJ software or radio automation send it live audio, and it passes that audio on to any number of listeners.
It is compatible with the protocols that Icecast's sources, listeners and tools use.
It is written in Go, and is a single static binary with no C dependencies, configured by one TOML file.

Skywave is in early development: it can be tried out, but its configuration and interfaces can still change.
[Known limitations](docs/limitations.md) says what it leaves out and what has been tested.
The documentation can also be read at https://xogium.github.io/skywave/.

## What it does

For sources, it:

- takes streams from Icecast encoders, Shoutcast encoders and SRT, and relays other servers;
- understands MP3, AAC, Opus, Vorbis and FLAC without ever transcoding them, and lets listeners join on a whole frame;
- measures clock drift, warns about dead air, and can smooth out audio that arrives unevenly.

For listeners, it:

- streams over plain HTTP, and over HLS with low latency and up to 3 hours of rewind;
- gives each station a page with a player, cover art and the songs it played, usable on a phone and with a screen reader;
- keeps listeners connected when a source drops, and moves them to a fallback mount or an audio file until it returns;
- plays your own [audio files](docs/rolls.md) to each listener before and after the stream, and to everybody during it;
- sends titles, artwork and extended metadata in ICY, HLS, JSON and Server-Sent Events;
- restricts a mount, where it asks for that, by address, login, signed link or webhook.

For the people who run it, it:

- has a web admin with an optional second step or passkey, a command-line client and a JSON API;
- answers the administration requests that Icecast's tools send;
- serves HTTPS, HTTP/2 and HTTP/3 itself, and works behind a proxy;
- limits connections and failed logins for each address;
- writes logs as text or JSON, serves Prometheus metrics and calls webhooks on events;
- reloads its configuration without closing a connection.

## Quick start

Download the file for your system from the [releases page](https://github.com/xogium/skywave/releases), if it has one, or build Skywave with Go 1.27.5 or later:

```sh
git clone https://github.com/xogium/skywave.git
cd skywave
CGO_ENABLED=0 go build -o skywave ./cmd/skywave
```

Make a configuration by answering a few questions; it shows the passwords it made once, at the end:

```sh
./skywave config -config skywave.toml
```

Start the server:

```sh
./skywave serve -config skywave.toml
```

Send it a music file with ffmpeg, with the source password in place of PASSWORD:

```sh
ffmpeg -re -i music.mp3 -vn -c:a libmp3lame -b:a 128k \
  -content_type audio/mpeg -f mp3 icecast://source:PASSWORD@localhost:8000/live
```

Then listen at http://localhost:8000/live/listen, and manage the server at http://localhost:8000/admin/.

[Getting started](docs/getting-started.md) explains each of these steps, and what to check when one does not work.

## Configuration

The only required key is the hash of the password that sources use, so this file is complete:

```toml
[mount_defaults]
source_password_hash = "$argon2id$v=19$m=65536,t=3,p=4$1ki0py4X1xGkBpOkpwEJNw$d0uflE7Mn7m0dNjbpYtk3So8iYdMHdTqGvgvnuS4DRE"
```

The hash in this example is of the password "change-me"; replace it with your own, which skywave hash-password makes.
With this file, sources can stream to any path, such as /live, and listeners can play it from the same path.

skywave check reports every problem in a configuration file, with its line and column, and skywave help lists the other commands.

## Documentation

The [documentation's front page](docs/README.md) lists every page by what you want to do.
These are the ones most people need:

- [Getting started](docs/getting-started.md): from nothing to a stream that plays in a browser.
- [Installing Skywave](docs/installation.md): packages, building, and running it as a service.
- [Moving from Icecast](docs/migrating.md): converting an Icecast or RSAS configuration file.
- [Connecting sources](docs/sources.md) and [Mounts and listeners](docs/mounts-and-fallback.md): how audio comes in and goes out.
- [Configuration reference](docs/configuration.md): every key.
- [Securing a server](docs/security.md): HTTPS, passwords, proxies and limits.
- [Troubleshooting](docs/troubleshooting.md): what to do when something goes wrong.

The [change log](CHANGELOG.md) lists what changed.

## Reporting problems

Report bugs in the [issues](https://github.com/xogium/skywave/issues).
For a security problem, follow [Reporting a vulnerability](https://github.com/xogium/skywave/blob/main/.github/SECURITY.md) instead, so that it stays private until there is a fix.

## License

Skywave is released under the MIT license.
See [LICENSE](LICENSE).
Release archives and packages also carry THIRD-PARTY-NOTICES, the licences of the Go standard library and of the Go modules the binary is built with.
