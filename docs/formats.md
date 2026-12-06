<!--
SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
SPDX-License-Identifier: MIT
-->

# Formats

Skywave never transcodes: listeners receive the stream in the format the source sends. What Skywave does with a stream depends on whether it understands the format, which it decides from the Content-Type the source declares; docs/sources.md describes how sources connect.

## Formats Skywave splits into frames

Skywave understands two formats well enough to split their streams into whole frames, and chooses by the Content-Type the source declares, ignoring case and parameters:

- MPEG audio, including MP3, for audio/mpeg and audio/mp3. MPEG-1, MPEG-2 and MPEG 2.5 layers I, II and III are understood, except the rarely used free-format bitrate.
- AAC in ADTS framing, for audio/aac, audio/aacp and audio/x-aac.

For these formats, Skywave stores only whole frames, so every listener starts at the beginning of a frame and a source that takes over a mount does so between two frames. An ID3v2 tag in the stream, which encoders such as ffmpeg write at the start, is dropped. A frame that is still incomplete when the stream ends is dropped too, so listeners never receive a truncated frame.

Skywave trusts that it has found the frames only once three complete frames with the same sample rate and channel layout follow one another. Data that is not part of a frame, such as corruption on the source's link, is dropped, and Skywave continues at the next three whole frames; it logs SW-SOURCE-RESYNC, at most once a minute, and the line logged when the stream ends gives the bytes dropped. A source that declares one of these formats but sends 65536 bytes in a row with no whole frame is disconnected and logged as SW-SOURCE-NO-FRAMES, because its Content-Type does not match what it sends.

Any other format, including Ogg, is passed through as it arrives, without looking inside it. Skywave logs SW-SOURCE-PASSTHROUGH when such a source connects, because listeners may then start in the middle of a frame and a player may need a moment to find its place.
