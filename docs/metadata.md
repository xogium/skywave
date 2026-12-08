<!--
SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
SPDX-License-Identifier: MIT
-->

# Metadata

Each mount has metadata: its song, the display string players show while they play it, usually "Artist - Title" and also called the title, and extended fields such as artist, title, album, year, isrc and artwork_url. This page describes how the metadata is set and how listeners receive it.

## Setting the metadata

A source sets its mount's metadata with one of these requests, authenticated with the mount's source user name and password or the administrator's:

- GET /admin/metadata, the Icecast-compatible request that Liquidsoap and other sources send on their own when the track changes, with the song and, as RSAS added, an artwork URL in url and other fields as a JSON object in json. docs/admin.md describes it.
- POST /{mount}/metadata, RSAS's metadata update, with the song and any other fields, form-encoded or multipart. It is described below.
- POST /api/v1/metadata, Skywave's JSON API, with the same fields as POST /{mount}/metadata. docs/admin.md describes it.

Each update replaces the whole metadata: fields it leaves out are gone afterwards.

## Extended fields

A field's name is matched without regard to letter case or spelling style: Skywave turns it into snake case, lowercase words joined by underscores, so ArtworkUrl, artwork-url and ARTWORK_URL all set artwork_url, and ISRC sets isrc. After that, a name must be 1 to 64 characters of a to z, 0 to 9 and underscores; a field whose name cannot be turned into one refuses the update. Any name is accepted and kept, so a field Skywave gives no meaning to is passed on as it is.

An update holds at most 32 fields, which together, names and values as sent, take at most 16384 bytes; a larger update is refused with status 413. Each value is cleaned like the song, as the section on the audio titles belong to describes, and cut at 1024 bytes. In the JSON object of the json parameter, numbers and booleans become their text, so "year": 1997 is kept as "1997", null leaves the field out, and an object or a list refuses the update. When two fields have the same name once turned into snake case, the later one is kept.

The song is the song field when the update has one, even empty, which clears it. Otherwise Skywave makes it from the artist and title fields, as "Artist - Title", or whichever of the two is present, and an update with none of the three is refused with status 400. GET /admin/metadata always needs its song parameter, as in Icecast.

ICY metadata carries only the song. The extended fields are given by GET /{mount}/metadata and GET /{mount}/metadata-history, described below.

## POST /{mount}/metadata

Sets the metadata of the mount's source, as RSAS's metadata update does, with the administrator's or the mount's source user name and password in Basic auth, checked as for GET /admin/metadata. {mount} is the mount's path, so the request for /radio/main goes to /radio/main/metadata. The body is form-encoded (application/x-www-form-urlencoded) or multipart (multipart/form-data), and each of its fields is a field of the metadata, song included, as the section on extended fields describes. For example, with curl:

```sh
curl -u source:PASSWORD -F "artist=Example Artist" -F "title=Example Song" -F "duration=00:04:20" http://localhost:8000/live/metadata
```

Skywave does not store cover art in this version: an art part, any other part that holds a file, and an art_content_type field are read and left out, and Skywave logs at info level that the cover art was ignored. The body may take at most 16 MiB, cover art included.

The answer is a JSON object. On success, status 200 and a message field saying the metadata was updated. Otherwise an error field says why, with status 400 for a body Skywave cannot read or an update it refuses, 401 or 429 for credentials as with GET /admin/metadata, 404 when no mount exists at the path, 409 when no source is streaming to the mount, 413 for a body or fields over their limits, and 415 for a body that is neither form-encoded nor multipart. Every refusal other than 401 and 429 is logged as SW-METADATA-REFUSED, and a successful update at info level with the new song and the number of other fields.

A source streaming Ogg can also set the metadata inside its stream. Each link of a chained Ogg stream carries a comment header, and an encoder that chains starts a new link with the new track's tags when the track changes. Liquidsoap does this with both its Opus encoder, %ogg(%opus), and its %ffmpeg encoder writing Ogg Opus. An encoder that never chains keeps one link, so the title inside its stream does not change, and only /admin/metadata can change the mount's title. When a link's comment header has an ARTIST or TITLE field, Skywave replaces the mount's metadata: the song becomes "Artist - Title", or whichever of the two is present, and the fields artist, title, album, genre, isrc and label take the first non-empty value of the comment fields ARTIST, TITLE, ALBUM, GENRE, ISRC and LABEL, or ORGANIZATION when there is no LABEL, in any letter case; year takes the four digits that start DATE, such as 1997 from 1997-05-20, and is left out when DATE does not start with four digits. Other comment fields are not kept. Skywave logs the new song and the number of fields at info level. A link without ARTIST or TITLE leaves the metadata as it was. docs/formats.md describes chained Ogg streams. Whichever way the metadata was set last, through a request or the stream, is the one listeners receive.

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

The mount's listener_allow_from and listener_deny_from apply here as they do to its listeners: an address they refuse gets status 403. Its other listener rules, logins, signed links and the authentication webhook, are not asked for, because players read metadata without them, so the metadata of a mount that requires them can still be read by anyone its address lists allow. A path whose mount does not exist gives status 404. Both answer with a JSON object whose error field says what is wrong. Requests other than GET and POST, described above, are refused with status 405.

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
