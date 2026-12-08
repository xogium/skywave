<!--
SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
SPDX-License-Identifier: MIT
-->

# Metadata

Each mount has a stream title, which players show while they play it. This page describes how the title is set and how listeners receive it.

## Setting the title

A source sets its mount's title with a request to /admin/metadata, authenticated with the mount's source user name and password or the administrator's; docs/admin.md describes the request. Liquidsoap and other Icecast-compatible sources do this on their own when the track changes.

A source streaming Ogg can also set the title inside its stream. Each link of a chained Ogg stream carries a comment header, and an encoder that chains starts a new link with the new track's tags when the track changes. Liquidsoap does this with both its Opus encoder, %ogg(%opus), and its %ffmpeg encoder writing Ogg Opus. An encoder that never chains keeps one link, so the title inside its stream does not change, and only /admin/metadata can change the mount's title. When a link's comment header has an ARTIST or TITLE field, Skywave sets the mount's title to "Artist - Title", or to whichever of the two is present, using the first value of each, and logs the new title at info level. A link without either field leaves the title as it was. docs/formats.md describes chained Ogg streams. Whichever way the title was set last, through /admin/metadata or the stream, is the one listeners receive.

The title belongs to the source that is streaming. A mount starts without a title. Its listeners keep the title while the mount waits for its source to come back, within its reconnect_grace, and a new source's stream starts without a title until that source sends one.

## Titles and the audio they belong to

A new title applies to the audio the source sends after it, not to audio already on its way to listeners. Skywave records the title with that audio, so each listener receives a title together with the audio it belongs to, however far behind the newest audio the listener is. A listener that joins receives a burst of recent audio, as docs/mounts-and-fallback.md describes; if the burst begins in the previous song, the listener first receives that song's title and receives the new title only when it reaches the new song's audio. A mount playing its fallback's stream passes on the fallback's titles the same way, each with its own audio. The same holds when another source's stream follows, or the fallback's stream follows a source's or the other way round: a listener receives the old stream's title until it reaches the new stream's audio, then the new stream's title; a new source's stream has none until that source sends one. A title set while a source sends no audio reaches listeners with the next audio it sends. On a mount with a dejitter_buffer, a title set through /admin/metadata waits in the buffer behind the audio the source sent before it, like a title inside the stream, so it still reaches listeners with the audio sent after it; docs/configuration.md describes the buffer.

Skywave stores the title as UTF-8. Control characters, such as line breaks and tabs, become spaces, and a title longer than 1024 bytes is cut at the last whole character before that length.

## GET /{mount}/metadata

Gives the metadata a mount's listeners receive now, in JSON, in the shape that players written for RSAS's metadata API read. It needs no credentials, and the answer carries the header Access-Control-Allow-Origin: * so that web pages on other sites can read it. {mount} is the mount's path, so the metadata of /radio/main is at /radio/main/metadata.

The answer is an object with two fields: metadata, the song, the display string that ICY metadata also carries, and metadata_ext, an object holding each field of the metadata by name, with the song under song. Both are empty when the mount has no stream or its stream has no metadata. For example:

```json
{
  "metadata": "Example Artist - Example Song",
  "metadata_ext": {
    "song": "Example Artist - Example Song"
  }
}
```

The mount's listener_allow_from and listener_deny_from apply here as they do to its listeners: an address they refuse gets status 403. Its other listener rules, logins, signed links and the authentication webhook, are not asked for, because players read metadata without them, so the metadata of a mount that requires them can still be read by anyone its address lists allow. A path whose mount does not exist gives status 404. Both answer with a JSON object whose error field says what is wrong. Requests other than GET are refused with status 405.

## GET /{mount}/metadata-history

Lists the mount's latest metadata, newest first, as a JSON array, with the same headers, address lists and errors as GET /{mount}/metadata, and without credentials. Skywave adds an entry each time the metadata its listeners receive changes, from the time the first audio carrying it is sent: the source's metadata, a new source's, and the fallback's while the mount plays it. Metadata the same as the newest entry's adds nothing. The mount's metadata_history setting says how many entries it keeps, 10 by default; the list is lost when Skywave stops or the mount is removed.

Each entry is an object with two fields: metadata, an object holding song and metadata_ext as GET /{mount}/metadata gives them, and timestamp, when listeners began to receive it, in milliseconds since 1970-01-01 UTC. For example:

```json
[
  {
    "metadata": {
      "song": "Example Artist - Example Song",
      "metadata_ext": {
        "song": "Example Artist - Example Song"
      }
    },
    "timestamp": 1796078890142
  }
]
```

## ICY metadata

A player that sends the request header Icy-MetaData: 1 asks for ICY metadata, the way classic internet radio delivers the current title inside the stream. Skywave then adds an icy-metaint header to the response, giving the mount's icy_metaint setting, 16000 by default, and inserts a metadata block after every that many bytes of stream data, counting from the first byte after the response head. A block is a length byte, giving the block's size in units of 16 bytes, followed by that many bytes. Every block carries the field StreamTitle='...'; with the title of the audio sent just before the block, even when it has not changed, because some players, such as mpv 0.41, show a title only once it has arrived more than once. While that audio has no title, a block is a single zero byte. Players that do not send the header get the stream without any blocks.

Each block is encoded once when the title changes and shared by every listener, and the stream data around it is not copied, so ICY metadata costs little per listener.

The title is sent as UTF-8 without escaping, which is how players observed in testing, ffprobe and mpv, read it. Those players end the title at the first apostrophe followed by a semicolon, so Skywave sends that apostrophe as a right single quotation mark (U+2019) instead. Every other character, including a lone apostrophe, a semicolon and a double quote, is sent as it is.
