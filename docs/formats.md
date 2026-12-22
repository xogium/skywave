<!--
SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
SPDX-License-Identifier: MIT
-->

# Formats

Skywave never transcodes: listeners receive the stream in the format the source sends.
What Skywave does with a stream depends on whether it understands the format, which it decides from the Content-Type the source declares; [Connecting sources](sources.md) describes how sources connect.

## Formats Skywave splits into frames

Skywave understands four formats well enough to split their streams into whole units, and chooses by the Content-Type the source declares, ignoring case and parameters:

- MPEG audio, including MP3, for audio/mpeg, audio/mp3, audio/x-mpeg, audio/x-mp3 and audio/mpeg3.
  MPEG-1, MPEG-2 and MPEG 2.5 layers I, II and III are understood, except the rarely used free-format bitrate.
- AAC in ADTS framing, for audio/aac, audio/aacp and audio/x-aac.
- Ogg, for application/ogg, application/x-ogg, audio/ogg, audio/x-ogg, audio/opus, audio/vorbis and audio/speex.
  A section below describes how Skywave handles it.
- Native FLAC, for audio/flac and audio/x-flac.
  A section below describes it too.

For MPEG audio and AAC, Skywave stores only whole frames, so every listener starts at the beginning of a frame and a source that takes over a mount does so between two frames.
An ID3v2 tag in the stream, which encoders such as ffmpeg write at the start, is dropped.
A frame that is still incomplete when the stream ends is dropped too, so listeners never receive a truncated frame.

Skywave trusts that it has found the frames only once three complete frames with the same sample rate and channel layout follow one another.
An Ogg page or a FLAC frame proves itself with its checksum, as the sections below describe, so one is enough.
An MPEG audio or AAC frame has no checksum Skywave can rely on, so it is passed on only once the header of the next frame, or an ID3v2 tag, follows it: a frame that lost bytes on the source's link is then dropped instead of reaching listeners joined to the start of the next frame.
Listeners therefore receive each such frame one frame after it arrives, about 26 milliseconds for MP3 at 44.1 kHz, and the last frame a source sends before it disconnects is not passed on.
Data that is not part of a frame, such as corruption on the source's link, is dropped, together with a frame it directly follows, which cannot be told from a damaged one, and Skywave continues at the next three whole frames; it logs [SW-SOURCE-RESYNC](troubleshooting.md#sw-source-resync), at most once a minute, and the line logged when the stream ends gives the bytes dropped.
In an Ogg stream, where a checksum tells a page from data that only looks like one, Skywave limits how much it checks in proportion to what the source sent: a stream made mostly of false page headers may lose whole pages as well.
A source that declares one of these formats but sends 65536 bytes in a row with no whole frame or page is disconnected and logged as [SW-SOURCE-NO-FRAMES](troubleshooting.md#sw-source-no-frames), because its Content-Type does not match what it sends.
A source that sends 16 MiB of data Skywave drops, such as ID3v2 tags or FLAC metadata blocks other than STREAMINFO, without a single whole frame between them is disconnected the same way, so that a mount does not stay live with no audio.

For MPEG audio layer III, AAC, native FLAC and FLAC in Ogg, Skywave also tells frames of digital silence from fields of the frames, without decoding them, and warns when a source sends nothing else for the mount's silence_warning; [Dead air from a source](monitoring.md#dead-air-from-a-source) describes it.

## MP3 streams that begin partway

An MP3 frame can keep part of its data in the frames before it.
When listeners go from one stream to the middle of another, the first frames of the new one lack that data, and a player would take it from the stream before, which is heard as a loud click.
Skywave therefore empties those frames, so that they play as silence, about 50 milliseconds of it and up to about 200 at low bitrates, and changes nothing else in the stream; the frames after them still find the data they need.

It does so where listeners move to the stream of a fallback mount or of another mount, where the stream goes on after a file, as [Files played around the stream](rolls.md#what-players-receive-at-each-change) describes, and at the start of a source's or relay's stream when its first frames refer to data that never came, as a relay's do.
An encoder that starts anew sends no such frames, so its stream is passed on unchanged.

## Ogg

An Ogg stream is a series of pages, each carrying its length and a checksum, and each belonging to a logical stream with its own codec.
Skywave checks every page's checksum, so a damaged page is dropped as data that is not part of a frame, and passes whole pages to listeners.

Each logical stream starts with header pages that a player needs before any audio.
Skywave recognises the header packets of Opus, Vorbis, FLAC and Speex, and of Ogg Skeleton alongside them.
It keeps the header pages of the stream and sends them to every new listener first, then audio from a page that begins with a new packet, once every logical stream is past its headers, so that the player can decode from the first byte after the headers.
The header pages of one stream may take up to 262144 bytes, which leaves room for a modest picture in the comment header.

Ogg streams can be chained: when one logical stream ends, or when a new one begins after audio, a new link of the chain starts with its own header pages.
Listeners already connected receive the new link's header pages in the stream, as players expect.
A listener that joins receives the header pages of the link its audio comes from, even when a newer link has started since.
The ARTIST and TITLE fields of each link's comment header set the mount's title, and some other fields its extended metadata, as [Extended fields](metadata.md#extended-fields) describes.

A listener that joins mid-stream sees the page sequence numbers jump after the header pages, because it did not receive the pages in between.
Ogg players treat that as a gap in the stream and continue.
Skywave does not renumber the pages, because that would mean changing the stream for each listener.

Skywave disconnects an Ogg source, and logs [SW-SOURCE-STREAM-REFUSED](troubleshooting.md#sw-source-stream-refused) with the reason, when its stream cannot be followed:

- a logical stream uses a codec Skywave does not recognise, such as video;
- the stream does not begin with the first page of each logical stream;
- an Ogg FLAC stream does not say how many header packets it has;
- one link starts more than 16 logical streams;
- the header pages of one link exceed 262144 bytes;
- one packet of audio, which pages may continue from one to the next, exceeds 262144 bytes;
- the stream sends more than 1048576 bytes, header pages included, before its first page where a listener could start playing, for example because every audio page continues the same packet or because another logical stream never ends its headers.

## Native FLAC

A native FLAC stream starts with the fLaC marker and metadata blocks, then frames.
Skywave keeps the marker and the STREAMINFO block, which a decoder needs, and sends them to every new listener first.
It drops every other metadata block, such as comments, seek tables, padding and embedded pictures, which mean nothing to a live listener, and marks STREAMINFO as the last metadata block so that a decoder finds the first frame right after it.
FLAC frames decode on their own, so a listener can start at any frame.

A source may go on with another FLAC stream on the same connection, as when it sends files one after another.
Skywave recognizes it by a fLaC marker with a STREAMINFO block right after it, and treats it as the start of a new stream: its own metadata blocks are dropped, and new listeners receive its STREAMINFO.
Listeners who are already connected cannot be sent a second STREAMINFO.
They play on when their players can go on with the first one: the sample rate, the number of channels, the bits per sample and the blocking strategy are the same, and the largest block size is no larger.
Otherwise they receive the end of the first stream and are disconnected, so that their players connect again and receive the new STREAMINFO, and Skywave logs [SW-SOURCE-NEW-STREAM](troubleshooting.md#sw-source-new-stream).
The source stays connected in both cases.
To keep every listener connected, convert the files to one sample rate, number of channels and bits per sample.

The marker and STREAMINFO a stream sends before its first frame may take up to 262144 bytes, which a real stream never comes near; a source that sends more, such as one that repeats the marker without end, is disconnected and [SW-SOURCE-STREAM-REFUSED](troubleshooting.md#sw-source-stream-refused) is logged with the reason.

A FLAC frame's header does not give the frame's length.
Skywave knows where a frame ends when the next frame's header follows, with a valid header checksum, or another stream's marker and STREAMINFO, and the frame's own checksum matches.
Because of that, the last frame a source sends before it disconnects is dropped: no header follows to confirm it.
Frames may be up to 131072 bytes, which fits 16384 samples of 24-bit stereo stored uncompressed; a stream with larger frames has no frames Skywave can find and is disconnected as [SW-SOURCE-NO-FRAMES](troubleshooting.md#sw-source-no-frames).
Skywave does not read titles from a native FLAC stream's comments.

## Other formats

Any other format with a content type that sources may use, as [Connecting sources](sources.md) describes, is passed through as it arrives, without looking inside it.
Skywave logs [SW-SOURCE-PASSTHROUGH](troubleshooting.md#sw-source-passthrough) when such a source connects, because listeners may then start in the middle of a frame and a player may need a moment to find its place.
A format whose stream begins with a header that players need, such as WebM or Matroska, plays only for the listeners connected from its start, because Skywave does not keep that header for those who join later.
