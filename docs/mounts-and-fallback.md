<!--
SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
SPDX-License-Identifier: MIT
-->

# Mounts and listeners

A mount is a path, such as /live, that one source streams to and any number of listeners play from. docs/sources.md explains how a source connects, and docs/configuration.md lists every mount setting.

## Mounts created on the fly

A mount does not have to be listed in the configuration. When a source connects to a path that has no [[mount]] table, Skywave creates a mount at that path with the settings in [mount_defaults], so a source can stream to /live, /asmr or any other valid path without any setup. Skywave logs that the mount was created on the fly. When that source disconnects, the mount is removed and logged as removed, and its path answers listeners with status 404 until a source connects again.

server.max_mounts caps how many mounts created on the fly exist at once, 100 by default. A source that would create one more is refused with status 503 and logged as SW-MOUNT-LIMIT. Setting server.max_mounts to 0 turns the feature off, so that sources can stream only to mounts listed in [[mount]] tables.

Anyone who has the password whose hash is in mount_defaults.source_password_hash can create mounts, up to server.max_mounts. To give a path a different password or other settings, list it in a [[mount]] table. A listed mount exists for as long as Skywave runs, even without a source.

## The mount's buffer

While a source is connected, the mount keeps the most recent part of its stream in memory, up to the mount's buffer_size in bytes. The stream is stored once, however many listeners there are, and passed to them as it is, without transcoding or copying it for each listener.

When the source disconnects, listeners first receive what is left in the buffer for them, then their connections are closed. The next source to connect starts a new buffer.

## When a second source connects

A mount has at most one source at a time. What happens when another source connects with the right credentials while one is streaming depends on the mount's on_source_conflict setting.

With "reject", the default, the new source is refused with status 403 and logged as SW-SOURCE-BUSY, and the current source keeps streaming.

With "replace", the new source takes the mount over. Skywave closes the current source's connection, its listeners receive what is left of its stream in the buffer and are then disconnected, and the new source starts a new buffer. This lets a source that reconnects after a network failure take its mount back at once, even before Skywave has noticed that its old connection is gone. It also lets anyone who has the source password take the mount from a source that is streaming.

## Listening to a mount

A listener plays a mount by requesting its URL with GET, for example:

```sh
curl -o recording.mp3 http://localhost:8000/live
```

or by opening the same URL in a media player. If the mount has a source, Skywave answers with status 200, the Content-Type the source declared, and Cache-Control: no-cache, no-store. The response has no length: the body is the stream, which continues until the listener disconnects or the stream ends. If the mount has no source, the answer is status 404 with the text "This mount has no source."

A new listener first receives up to the mount's burst_size in bytes of the most recent stream data at once, so that its player can fill its own buffer and start playing quickly, and then the stream as it arrives. For MPEG audio and AAC, the burst starts at the beginning of a frame, so a player can decode from the first byte; docs/sources.md describes how Skywave finds the frames. For any other format, the burst starts at a boundary between two reads from the source, which need not be a frame boundary, so a player may have to skip a partial frame at the start.

A HEAD request for a mount returns the same response head without a body.

## ICY metadata

A player that sends the request header Icy-MetaData: 1 asks for ICY metadata, the way classic internet radio delivers the current title inside the stream. Skywave then adds an icy-metaint header to the response, giving the mount's icy_metaint setting, 16000 by default, and inserts a metadata block after every that many bytes of stream data, counting from the first byte after the response head. A block is a length byte, giving the block's size in units of 16 bytes, followed by that many bytes. A block carries the field StreamTitle='...'; when the mount's title has changed since the listener's last block, and is a single zero byte otherwise, so the title is not resent every few seconds. Players that do not send the header get the stream without any blocks.

Each block is encoded once when the title changes and shared by every listener, and the stream data around it is not copied, so ICY metadata costs little per listener.

## Listener limits

server.max_listeners caps the number of listeners connected at once across every mount, 10000 by default, and a mount's max_listeners setting caps that mount, with no cap of its own by default. A listener that would go over either limit is refused with status 503 and a short text saying which limit was reached, and Skywave logs SW-LISTENER-LIMIT. A place becomes free as soon as a listener disconnects. HEAD requests are not counted.

## Listeners that fall behind

A listener whose connection cannot keep up with the stream is disconnected; Skywave never skips it ahead in the stream. This happens in two ways:

- The listener has not received data that is no longer in the mount's buffer. Skywave logs SW-LISTENER-LAGGED.
- A single write to the listener did not complete within server.listener_write_timeout, because the listener stopped reading. Skywave logs SW-LISTENER-STALLED.

A listener that reconnects starts again from the burst.

Each listener connection has an operating system send buffer of server.listener_send_buffer bytes. A smaller buffer keeps memory use per listener low; a larger one lets a listener with a briefly slow network fall further behind before a write blocks.
