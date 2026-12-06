<!--
SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
SPDX-License-Identifier: MIT
-->

# Metadata

Each mount has a stream title, which players show while they play it. This page describes how listeners receive it.

## ICY metadata

A player that sends the request header Icy-MetaData: 1 asks for ICY metadata, the way classic internet radio delivers the current title inside the stream. Skywave then adds an icy-metaint header to the response, giving the mount's icy_metaint setting, 16000 by default, and inserts a metadata block after every that many bytes of stream data, counting from the first byte after the response head. A block is a length byte, giving the block's size in units of 16 bytes, followed by that many bytes. A block carries the field StreamTitle='...'; when the mount's title has changed since the listener's last block, and is a single zero byte otherwise, so the title is not resent every few seconds. Players that do not send the header get the stream without any blocks.

Each block is encoded once when the title changes and shared by every listener, and the stream data around it is not copied, so ICY metadata costs little per listener.
