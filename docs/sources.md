<!--
SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
SPDX-License-Identifier: MIT
-->

# Connecting sources

A source is the program that sends a stream to Skywave, such as ffmpeg or an audio encoder. Each source streams to one mount, which is a path such as /live. Skywave stores the stream as it arrives and never transcodes it.

Listeners play the stream from the same path; docs/mounts-and-fallback.md describes how.

## Setting up a mount

Make a hash of the source password with skywave hash-password, as docs/security.md describes, and put it in the [mount_defaults] table:

```toml
[mount_defaults]
source_user = "source"
source_password_hash = "$argon2id$v=19$m=65536,t=3,p=4$1ki0py4X1xGkBpOkpwEJNw$d0uflE7Mn7m0dNjbpYtk3So8iYdMHdTqGvgvnuS4DRE"
```

The hash in this example is of the password "change-me"; replace it with your own. Nothing else is needed: a source with this user name and password can stream to any valid path, and Skywave creates the mount when the source connects and removes it when the source leaves, as docs/mounts-and-fallback.md describes.

To give a mount a user name, password hash or any other setting of its own, add a [[mount]] table for its path. This configuration gives /live a larger buffer, and every other path the defaults:

```toml
[mount_defaults]
source_password_hash = "$argon2id$v=19$m=65536,t=3,p=4$1ki0py4X1xGkBpOkpwEJNw$d0uflE7Mn7m0dNjbpYtk3So8iYdMHdTqGvgvnuS4DRE"

[[mount]]
path = "/live"
buffer_size = 2097152
```

docs/configuration.md lists the settings, and docs/examples/mount.toml is a complete configuration with one listed mount.

## How a source connects

A source sends an HTTP request to the mount's path, with the user name and password in a Basic Authorization header, and then sends the stream as the request body. Skywave accepts two request methods.

### PUT

The source sends a PUT request. The body may be sent in chunked transfer encoding, with a Content-Length, or with neither, in which case the stream lasts until the source closes the connection. ffmpeg uses the last form.

If the request has an Expect: 100-continue header, Skywave answers 100 Continue before the source sends any data, and then status 200. Otherwise status 200 is the only response.

### SOURCE

The source sends a request with the method SOURCE in place of PUT, which older Icecast sources use. The stream follows the request head without a length and lasts until the source closes the connection. Skywave answers with status 200 using the HTTP version of the request.

### The stream's content type

The request's Content-Type header gives the stream's format, for example audio/mpeg or audio/ogg. Without one, the stream is stored as application/octet-stream. Listeners receive the same Content-Type.

## Formats Skywave splits into frames

Skywave understands two formats well enough to split their streams into whole frames, and chooses by the Content-Type the source declares, ignoring case and parameters:

- MPEG audio, including MP3, for audio/mpeg and audio/mp3. MPEG-1, MPEG-2 and MPEG 2.5 layers I, II and III are understood, except the rarely used free-format bitrate.
- AAC in ADTS framing, for audio/aac, audio/aacp and audio/x-aac.

For these formats, Skywave stores only whole frames, so every listener starts at the beginning of a frame and a source that takes over a mount does so between two frames. An ID3v2 tag in the stream, which encoders such as ffmpeg write at the start, is dropped. A frame that is still incomplete when the stream ends is dropped too, so listeners never receive a truncated frame.

Skywave trusts that it has found the frames only once three complete frames with the same sample rate and channel layout follow one another. Data that is not part of a frame, such as corruption on the source's link, is dropped, and Skywave continues at the next three whole frames; it logs SW-SOURCE-RESYNC, at most once a minute, and the line logged when the stream ends gives the bytes dropped. A source that declares one of these formats but sends 65536 bytes in a row with no whole frame is disconnected and logged as SW-SOURCE-NO-FRAMES, because its Content-Type does not match what it sends.

Any other format, including Ogg, is passed through as it arrives, without looking inside it. Skywave logs SW-SOURCE-PASSTHROUGH when such a source connects, because listeners may then start in the middle of a frame and a player may need a moment to find its place.

## Streaming with ffmpeg

ffmpeg streams to Skywave through its icecast protocol, which uses PUT. This sends a test tone to a mount at /live:

```sh
ffmpeg -re -f lavfi -i sine=frequency=440 -c:a libmp3lame -b:a 128k \
  -content_type audio/mpeg -f mp3 icecast://source:PASSWORD@localhost:8000/live
```

Replace PASSWORD with the source password. Adding -legacy_icecast 1 before -f makes ffmpeg use SOURCE instead of PUT.

## When a source is refused

A request without credentials, or with a wrong user name or password, is answered with status 401 and a WWW-Authenticate header, and logged as SW-SOURCE-AUTH-FAILED. The password is always checked, even when the user name is wrong, so the time a refusal takes does not reveal which part was wrong.

A mount takes one source at a time. By default, a second source for a mount that already has one is answered with status 403 and logged as SW-SOURCE-BUSY, and the first source keeps streaming. With the mount's on_source_conflict set to "replace", the second source takes over the mount instead; docs/mounts-and-fallback.md describes both choices.

A source for a path with no [[mount]] table creates a mount there, unless server.max_mounts mounts created this way already exist; then it is answered with status 503 and logged as SW-MOUNT-LIMIT. A source for a path that is not a valid mount path, or for an unlisted path while server.max_mounts is 0, is answered with status 404.

## When a stream ends

A stream ends when the source closes the connection or, for a PUT with a Content-Length, when the whole body has arrived; Skywave logs that the source ended its stream. Skywave also ends it in these cases:

- The source sends nothing for longer than the mount's source_timeout, which is logged as SW-SOURCE-TIMEOUT.
- The connection fails, for example because it is reset, which is logged as SW-SOURCE-CONNECTION-LOST. ffmpeg using SOURCE resets the connection when it finishes, so its streams end this way even when every byte arrived.
- The source declares MPEG audio or AAC but sends no whole frames of it, which is logged as SW-SOURCE-NO-FRAMES.
- Another source takes over the mount, when its on_source_conflict setting is "replace".
- Skywave shuts down.

Once the stream has ended, the mount is free for a new source. Its listeners receive what is left in the mount's buffer and are then disconnected.

## Passwords on the network

The Basic Authorization header carries the user name and password in plain text, encoded but not encrypted. This version of Skywave does not support TLS, so anyone who can watch the network between a source and Skywave can read the password. Connect sources over a trusted network or through an encrypted tunnel, and use a password that is not used anywhere else.
