<!--
SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
SPDX-License-Identifier: MIT
-->

# Connecting sources

A source is the program that sends a stream to Skywave, such as ffmpeg or an audio encoder.
Each source streams to one mount, which is a path such as /live.
Skywave stores the stream as it arrives and never transcodes it.

Listeners play the stream from the same path; docs/mounts-and-fallback.md describes how.

## Setting up a mount

Make a hash of the source password with skywave hash-password, as docs/security.md describes, and put it in the [mount_defaults] table:

```toml
[mount_defaults]
source_user = "source"
source_password_hash = "$argon2id$v=19$m=65536,t=3,p=4$1ki0py4X1xGkBpOkpwEJNw$d0uflE7Mn7m0dNjbpYtk3So8iYdMHdTqGvgvnuS4DRE"
```

The hash in this example is of the password "change-me"; replace it with your own.
Nothing else is needed: a source with this user name and password can stream to any valid path, and Skywave creates the mount when the source connects and removes it when the source leaves, as docs/mounts-and-fallback.md describes.

To give a mount a user name, password hash or any other setting of its own, add a [[mount]] table for its path.
This configuration gives /live a larger buffer, and every other path the defaults:

```toml
[mount_defaults]
source_password_hash = "$argon2id$v=19$m=65536,t=3,p=4$1ki0py4X1xGkBpOkpwEJNw$d0uflE7Mn7m0dNjbpYtk3So8iYdMHdTqGvgvnuS4DRE"

[[mount]]
path = "/live"
buffer_size = 2097152
```

docs/configuration.md lists the settings, and docs/examples/mount.toml is a complete configuration with one listed mount.

## How a source connects

A source sends an HTTP request to the mount's path, with the user name and password in a Basic Authorization header, and then sends the stream as the request body.
Skywave accepts two request methods.

### PUT

The source sends a PUT request.
The body may be sent in chunked transfer encoding, with a Content-Length, or with neither, in which case the stream lasts until the source closes the connection.
ffmpeg uses the last form.

If the request has an Expect: 100-continue header, Skywave answers 100 Continue before the source sends any data, and then status 200.
Otherwise status 200 is the only response.

### SOURCE

The source sends a request with the method SOURCE in place of PUT, which older Icecast sources use.
The stream follows the request head without a length and lasts until the source closes the connection.
Skywave answers with status 200 using the HTTP version of the request.

### Over HTTP/2

On a TLS address that offers HTTP/2, a source that connects with HTTP/2 sends its stream as the request body, framed by HTTP/2, with either method; the stream lasts until the source ends the request or closes the connection.
Expect: 100-continue is answered as for PUT.

### The stream's content type

The request's Content-Type header gives the stream's format, for example audio/mpeg or audio/ogg.
Without one, the stream is stored as application/octet-stream.
Listeners receive the same Content-Type, along with X-Content-Type-Options: nosniff and a Content-Security-Policy of sandbox; default-src 'none', so that a browser that opens a stream never runs anything in it.

Only an audio or video type, such as audio/mpeg or video/webm, application/ogg, application/x-ogg or application/octet-stream is accepted.
A source that declares any other type, such as text/html or image/svg+xml, or a value that is not a well-formed media type, is refused with status 415 and logged as SW-SOURCE-TYPE-REFUSED: what it sent would otherwise reach listeners' browsers as a page of the server's own origin.

## Formats

Skywave splits MPEG audio, including MP3, and AAC streams into whole frames, and passes any other format through as it arrives.
docs/formats.md lists the content types for each and what splitting into frames changes.

## Streaming with ffmpeg

ffmpeg streams to Skywave through its icecast protocol, which uses PUT.
This sends a test tone to a mount at /live:

```sh
ffmpeg -re -f lavfi -i sine=frequency=440 -c:a libmp3lame -b:a 128k \
  -content_type audio/mpeg -f mp3 icecast://source:PASSWORD@localhost:8000/live
```

Replace PASSWORD with the source password.
Adding -legacy_icecast 1 before -f makes ffmpeg use SOURCE instead of PUT.
The -re option makes ffmpeg send at real-time pace; the next section explains why that matters.

## Sending at real-time pace

A source must send its audio about as fast as it plays.
For every stream it splits into frames, Skywave adds up the duration of the audio a source has sent and compares it with the time since its first audio arrived.
A source may run up to the mount's unpaced_allowance ahead, 10 seconds by default, which covers an encoder that sends its buffer at once when it connects, and one catching up after a stall on its network.

A source that goes further ahead, such as ffmpeg sending a file without -re, is handled according to the mount's unpaced_source setting.
With "throttle", the default, Skywave reads from it at real-time pace from then on, so the connection slows the sender down, and logs SW-SOURCE-UNPACED once, with the source's speed compared with real time.
With "refuse", Skywave disconnects it and logs SW-SOURCE-UNPACED.
Streams passed through without framing are not checked.
docs/monitoring.md describes how Skywave also measures the drift of a source's clock.

## Smoothing uneven arrivals

A source on a congested or wireless link may deliver its audio in bursts with gaps between them.
Listeners already have a few seconds of audio in their players, but a mount can also hold back some of the source's audio itself with its dejitter_buffer setting, off by default.

The mount then waits until it holds that much audio and releases it frame by frame at the pace of the audio, following the source's own clock, so its listeners and the mount's own timeline receive a steady flow, later by the buffer's depth.

When a gap is longer than the buffer holds, the buffer runs empty and Skywave logs SW-SOURCE-UNDERRUN; listeners wait until it holds its depth again.
A source that ends its stream has what the buffer holds played out first; a source that is replaced or disconnected has it dropped.

Streams Skywave passes through without framing are not buffered.
docs/configuration.md describes the setting.

## Setting the title

A source sets its mount's title with a GET request to /admin/metadata using its own user name and password.
Liquidsoap does this when the track's metadata changes; ffmpeg does not.
docs/admin.md describes the request and docs/metadata.md how the title reaches listeners.
A source can also send extended metadata, such as artist, album and an artwork URL, through /admin/metadata or POST /{mount}/metadata, and a source streaming Ogg can set the title and some of those fields with the comment header of a new link of its stream, as docs/metadata.md describes.

## When a source is refused

A request without credentials, or with a wrong user name or password, is answered with status 401 and a WWW-Authenticate header, and logged as SW-SOURCE-AUTH-FAILED.
The password is always checked, even when the user name is wrong, so the time a refusal takes does not reveal which part was wrong.

After 3 wrong user names or passwords from one address, or from one IPv6 /64 network, Skywave refuses that address for a while without checking its password: such requests get status 429 and a Retry-After header saying how many seconds to wait, even with the right password.
The delay starts at 2 seconds and doubles with each further failure, up to 5 minutes, and the start of each delay is logged as SW-AUTH-BACKOFF.
docs/security.md describes this in full.

A mount takes one source at a time.
By default, a second source for a mount that already has one is answered with status 403 and logged as SW-SOURCE-BUSY, and the first source keeps streaming.
With the mount's on_source_conflict set to "replace", the second source takes over the mount instead; docs/mounts-and-fallback.md describes both choices.

A source for a path with no [[mount]] table creates a mount there, unless server.max_mounts mounts created this way already exist; then it is answered with status 503 and logged as SW-MOUNT-LIMIT.
A source for a path that is not a valid mount path, or for an unlisted path while server.max_mounts is 0, is answered with status 404.

## When a stream ends

A stream ends when the source closes the connection or, for a PUT with a Content-Length, when the whole body has arrived; Skywave logs that the source ended its stream.
Skywave also ends it in these cases:

- The source sends nothing for longer than the mount's source_timeout, which is logged as SW-SOURCE-TIMEOUT.
- The connection fails, for example because it is reset, which is logged as SW-SOURCE-CONNECTION-LOST.
  ffmpeg using SOURCE resets the connection when it finishes, so its streams end this way even when every byte arrived.
- The source declares MPEG audio, AAC, Ogg or FLAC but sends no whole frames or pages of it, which is logged as SW-SOURCE-NO-FRAMES.
- The source sends an Ogg stream whose structure Skywave cannot follow, which is logged as SW-SOURCE-STREAM-REFUSED; docs/formats.md describes what it needs.
- The source sends audio more than the mount's unpaced_allowance ahead of real time while its unpaced_source is "refuse", which is logged as SW-SOURCE-UNPACED.
- Another source takes over the mount, when its on_source_conflict setting is "replace".
- Skywave shuts down.

Once the stream has ended, the mount is free for a new source.
Its listeners receive what is left in the mount's buffer, then the stream of the mount's fallback if it has one they can play, or else wait up to the mount's reconnect_grace for a source to continue the stream, and are disconnected if none does.
docs/mounts-and-fallback.md describes this.

## Passwords on the network

The Basic Authorization header carries the user name and password in plain text, encoded but not encrypted, so on a plain connection anyone who can watch the network between a source and Skywave can read the password.
Connect sources to an address that serves TLS, as docs/configuration.md describes, if they support it, and otherwise over a trusted network or through an encrypted tunnel.
Use a password that is not used anywhere else.
