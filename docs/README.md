<!--
SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
SPDX-License-Identifier: MIT
-->

# Skywave documentation

Skywave is an audio streaming server: sources send it live audio, and it passes that audio on to any number of listeners.
These pages describe what the current code does.

If you are new here, start with [Getting started](getting-started.md), which goes from nothing to a stream that plays in a browser.

## Setting up

- [Getting started](getting-started.md): a first server, a first source and a first listener, step by step.
- [Installing Skywave](installation.md): what it needs, the releases and packages, building it, and running it as a service.
- [Moving from Icecast](migrating.md): converting an Icecast or RSAS configuration file, and what differs.
- [Known limitations](limitations.md): what to know before you rely on Skywave, and what has been tested.

## Broadcasting

- [Connecting sources](sources.md): ffmpeg, Icecast and Shoutcast encoders, SRT, and relaying another server.
- [Mounts and listeners](mounts-and-fallback.md): how mounts work, what listeners hear when a source leaves, and who may listen.
- [Files played around the stream](rolls.md): a greeting for each new listener, announcements during the stream, and a goodbye.
- [Formats](formats.md): MP3, AAC, Ogg, FLAC and the rest, and what Skywave can do with each.
- [Metadata](metadata.md): titles, cover art, the song log, and how players receive them.

## Listening

- [Public pages](public-pages.md): the list of stations and each mount's page with a player.
- [HLS](hls.md): playing a mount over HTTP Live Streaming, with low latency and rewind.

## Running the server

- [The web admin](web-admin.md): watching and managing the server from a browser, and protecting the sign-in with a second step.
- [The ctl command](ctl.md): the same from the command line.
- [Securing a server](security.md): passwords, HTTPS, proxies and limits.
- [Monitoring](monitoring.md): logs, metrics and event webhooks.
- [Troubleshooting](troubleshooting.md): what to do when something goes wrong, by symptom and by log message.

## Reference

- [Configuration reference](configuration.md): every key of the configuration file, with its default.
- [Administration endpoints](admin.md): the JSON API and the Icecast-compatible endpoints, for programs.
- [minimal.toml](examples/minimal.toml) and [mount.toml](examples/mount.toml): complete example configurations.

The [change log](https://github.com/xogium/skywave/blob/main/CHANGELOG.md) lists what changed, and the source code is at [github.com/xogium/skywave](https://github.com/xogium/skywave).
