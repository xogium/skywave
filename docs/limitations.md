<!--
SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
SPDX-License-Identifier: MIT
-->

# Known limitations

This page gathers what to know before you rely on Skywave: how settled it is, what it leaves out, and what has been tested.

## Early development

Skywave is in early development.
Configuration keys, the JSON API, log message IDs and metric names can still change from one version to the next, without a period in which both work.

Before you change version:

- read the [change log](https://github.com/xogium/skywave/blob/main/CHANGELOG.md);
- keep a copy of the configuration file, and of the state directory if you set server.state_dir;
- run skywave check with the new version, which reports every key it does not know.

Try Skywave beside the server you use now before you move a station to it.

## Audio

- Skywave never converts audio.
  A fallback, or a file played around the stream, must have the format, sample rate and channels of the stream, as [What a fallback's stream must match](mounts-and-fallback.md#what-a-fallbacks-stream-must-match) lists.
- Ogg Vorbis and Speex streams play to listeners, but not over HLS, and a mount that plays one cannot switch to a fallback of that format.
- Ogg Vorbis files cannot be played around a stream, since players fail at the change, as [Files that match the stream](rolls.md#files-that-match-the-stream) explains; send Opus or FLAC instead.
- In MP3, the change from such a file to the stream has a short silence, about 50 milliseconds and up to about 200 at low bitrates.
  [What players receive at each change](rolls.md#what-players-receive-at-each-change) gives the details for each format.
- Apple's player, AVPlayer, plays native FLAC only over HLS.

## Listening over HLS

- HLS listeners hear mid-rolls, but neither [pre-rolls](rolls.md#pre-rolls) nor [post-rolls](rolls.md#post-rolls).
- They stay on their mount when an administrator moves its listeners to another.
- The player of the [public pages](public-pages.md#the-player) plays HLS where it can, so this applies to its listeners too; on a mount with a pre-roll or a post-roll it plays the classic stream.
- Web pages that play an MP3 mount with hls.js in Chrome must turn its low latency off, or most of the audio is skipped, as [MP3 with hls.js](hls.md#mp3-with-hlsjs) describes.

## Running the server

- Skywave does not obtain TLS certificates: a program such as certbot does, and Skywave reads the files, as [TLS](security.md#tls) describes.
- A reload keeps every connection, but a new version needs a restart, which disconnects sources and listeners; most players and encoders connect again on their own.
- Song logs, metadata histories and the HLS rewind start empty again after a restart, and everybody has to sign in to the web admin again.
- On Windows, one UDP packet larger than SRT allows disconnects the SRT sources of the address it is sent to, as [SW-SRT-LISTEN-FAILED](troubleshooting.md#sw-srt-listen-failed) explains; they can connect again within about a second.
- There is no video, and no listing in public station directories.
- HTTP/3 cannot pass through a proxy that forwards TCP, so an address behind one cannot offer it, and Skywave does not count or log QUIC handshakes that fail, only those it refuses because too many are under way.
- What an Icecast configuration has that Skywave does not is in [What does not carry over](migrating.md#what-does-not-carry-over).

## What has been tested

Automated tests run on Linux, on 64-bit and 32-bit x86 processors, on every push.
There they also play streams with ffmpeg, mpv, GStreamer and Liquidsoap.
The same tests run on macOS on Apple silicon, there with Apple's players, ffmpeg and mpv.

On every push, automated tests run on FreeBSD and Windows too, on 64-bit x86 processors, but without playing streams with those programs.
Tests of what a system does not have, such as systemd or, on Windows, file modes, are left out there.
The Linux versions for 64-bit ARM, 32-bit ARM and riscv64 are only built as well.

Reports from other systems, encoders and players are welcome in the [issues](https://github.com/xogium/skywave/issues).
To report a security problem, see [Reporting a vulnerability](https://github.com/xogium/skywave/blob/main/.github/SECURITY.md) instead.
