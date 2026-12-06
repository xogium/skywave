<!--
SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
SPDX-License-Identifier: MIT
-->

# Metadata

Each mount has a stream title, which players show while they play it. This page describes how the title is set and how listeners receive it.

## Setting the title

A source sets its mount's title with a request to /admin/metadata, authenticated with the mount's source user name and password; docs/admin.md describes the request. Liquidsoap and other Icecast-compatible sources do this on their own when the track changes.

The title belongs to the source that is streaming. A mount starts without a title, and its title is cleared when its source disconnects or another source takes it over.

Skywave stores the title as UTF-8. Control characters, such as line breaks and tabs, become spaces, and a title longer than 1024 bytes is cut at the last whole character before that length.

## ICY metadata

A player that sends the request header Icy-MetaData: 1 asks for ICY metadata, the way classic internet radio delivers the current title inside the stream. Skywave then adds an icy-metaint header to the response, giving the mount's icy_metaint setting, 16000 by default, and inserts a metadata block after every that many bytes of stream data, counting from the first byte after the response head. A block is a length byte, giving the block's size in units of 16 bytes, followed by that many bytes. Every block carries the field StreamTitle='...'; with the mount's current title, even when it has not changed, because some players, such as mpv 0.41, show a title only once it has arrived more than once. While the mount has no title, a block is a single zero byte. Players that do not send the header get the stream without any blocks.

Each block is encoded once when the title changes and shared by every listener, and the stream data around it is not copied, so ICY metadata costs little per listener.

The title is sent as UTF-8 without escaping, which is how players observed in testing, ffprobe and mpv, read it. Those players end the title at the first apostrophe followed by a semicolon, so Skywave sends that apostrophe as a right single quotation mark (U+2019) instead. Every other character, including a lone apostrophe, a semicolon and a double quote, is sent as it is.
