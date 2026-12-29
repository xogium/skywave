<!--
SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
SPDX-License-Identifier: MIT
-->

# Metadata

Each mount has metadata: its song, the display string players show while they play it, usually "Artist - Title" and also called the title, and extended fields such as artist, title, album, year, isrc and artwork_url.
This page describes how the metadata is set and how listeners receive it.

## Setting the metadata

A source sets its mount's metadata with one of these requests, authenticated with the mount's source user name and password or the administrator's:

- GET /admin/metadata, the Icecast-compatible request that Liquidsoap and other sources send on their own when the track changes, with the song and, as RSAS added, an artwork URL in url and other fields as a JSON object in json.
  [Administration endpoints](admin.md) describes it.
- GET /admin.cgi, the request Shoutcast encoders send, with the song alone.
  [Administration endpoints](admin.md) describes it.
- POST /{mount}/metadata, RSAS's metadata update, with the song and any other fields, form-encoded or multipart.
  It is described below.
- POST /api/v1/metadata, Skywave's JSON API, with the same fields as POST /{mount}/metadata.
  [Administration endpoints](admin.md) describes it.

All but the JSON API also accept the credentials a connected source logged in with before a reload changed them, as [Changing a source password](security.md#changing-a-source-password) describes.

Each update replaces the whole metadata: fields it leaves out are gone afterwards.

## Extended fields

A field's name is matched without regard to letter case or spelling style: Skywave turns it into snake case, lowercase words joined by underscores, so ArtworkUrl, artwork-url and ARTWORK_URL all set artwork_url, and ISRC sets isrc.
After that, a name must be 1 to 64 characters of a to z, 0 to 9 and underscores; a field whose name cannot be turned into one refuses the update.
Any name is accepted and kept, so a field Skywave gives no meaning to is passed on as it is.

An update holds at most 32 fields; one with more is refused with status 400.
A mount that relays another server takes as many fields from it, and the song besides; when it cannot use them, it keeps the title alone and logs [SW-RELAY-FIELDS-LEFT-OUT](troubleshooting.md#sw-relay-fields-left-out).
Together, names and values as sent, they take at most 16384 bytes; a larger update is refused with status 413.
Each value is cleaned like the song, as the section on the audio titles belong to describes, and cut at 1024 bytes.
In the JSON object of the json parameter, numbers and booleans become their text, so "year": 1997 is kept as "1997", null leaves the field out, and an object or a list refuses the update.
When two fields have the same name once turned into snake case, the one whose name as sent sorts last is kept, with capitals before small letters; when a form gives the same name twice, its first value is kept.

The artwork_url field, however it is sent, must be empty or an absolute http or https URL of at most 1024 bytes, since players show the image at that address.
Any other value, such as a javascript: or data: address, or a longer one, is left out: the update is made without it, the answer says why, and Skywave logs it as [SW-METADATA-ART-LEFT-OUT](troubleshooting.md#sw-metadata-art-left-out).
Cover art sent in the update itself, as the section on cover art describes, sets artwork_url to its stored address instead.

The song is the song field when the update has one, even empty, which clears it.
Otherwise Skywave makes it from the artist and title fields, as "Artist - Title", or whichever of the two is present, and an update with none of the three is refused with status 400.
GET /admin/metadata always needs its song parameter, as in Icecast.

ICY metadata carries the song and, as RSAS does, the artwork URL and every field as JSON, as the section on ICY metadata describes.
GET /{mount}/metadata, GET /{mount}/metadata-history and GET /{mount}/song-log, described below, give the fields too.

## POST /{mount}/metadata

Sets the metadata of the mount's source, as RSAS's metadata update does, with the administrator's or the mount's source user name and password in Basic auth, checked as for GET /admin/metadata. {mount} is the mount's path, so the request for /radio/main goes to /radio/main/metadata.
The body is form-encoded (application/x-www-form-urlencoded) or multipart (multipart/form-data), and each of its fields is a field of the metadata, song included, as the section on extended fields describes.
For example, with curl:

```sh
curl -u source -F "artist=Example Artist" -F "title=Example Song" -F "duration=00:04:20" http://localhost:8000/live/metadata
```

curl asks for the source password, which keeps it out of the shell's history and the list of running processes.

A multipart body can also carry cover art, as a part named art holding a JPEG, PNG or WebP image, as described in the section on cover art below.
Skywave stores the image and sets the artwork_url field to its address, replacing any artwork_url the body also sends.
For example:

```sh
curl -u source -F "song=Example Artist - Example Song" -F "art=@cover.jpg" http://localhost:8000/live/metadata
```

Only the first part named art counts.
Other parts that hold a file are read and left out, and so is an art_content_type field, since Skywave tells the type from the image itself.
A form-encoded body cannot carry cover art: an art field in one is left out, like cover art that cannot be used.
The body may take at most 16 MiB, cover art included.

The answer is a JSON object.
On success, it has status 200 and a message field saying the metadata was updated.
When the update was made without its cover art or its artwork_url, because Skywave cannot use it, an art_left_out field says why.
Otherwise an error field says why, with one of these statuses:

- 400 for a body Skywave cannot read or an update it refuses;
- 401 or 429 for credentials, as with GET /admin/metadata;
- 404 when no mount exists at the path;
- 408 when the body stops arriving for server.request_body_timeout, or takes more than a minute in all;
- 409 when no source is streaming to the mount;
- 413 for a body or fields over their limits;
- 415 for a body that is neither form-encoded nor multipart.

Cover art that cannot be used does not stop the update: the song and the other fields are set, without the image.
That is so for cover art larger than server.art_max_bytes, for a file that is empty or not a JPEG, PNG or WebP image, and for cover art that would take the stored art past server.art_total_bytes, or the mount's art past its share, described under cover art below.
It is logged as [SW-METADATA-ART-LEFT-OUT](troubleshooting.md#sw-metadata-art-left-out).
Every refusal other than 401 and 429 is logged as [SW-METADATA-REFUSED](troubleshooting.md#sw-metadata-refused), and a successful update at info level with the new song, the number of other fields, for cover art its path and size, and in icy_left_out any ICY fields left out.

A source streaming Ogg can also set the metadata inside its stream.
Each link of a chained Ogg stream carries a comment header, and an encoder that chains starts a new link with the new track's tags when the track changes.

Liquidsoap does this with both its Opus encoder, %ogg(%opus), and its %ffmpeg encoder writing Ogg Opus.
An encoder that never chains keeps one link, so the title inside its stream does not change, and only /admin/metadata can change the mount's title.

When a link's comment header has an ARTIST or TITLE field, Skywave replaces the mount's metadata:

- the song becomes "Artist - Title", or whichever of the two is present;
- the fields artist, title, album, genre, isrc and label take the first non-empty value of the comment fields ARTIST, TITLE, ALBUM, GENRE, ISRC and LABEL, or ORGANIZATION when there is no LABEL, in any letter case;
- year takes the four digits that start DATE, such as 1997 from 1997-05-20, and is left out when DATE does not start with four digits.

Other comment fields are not kept.
Skywave logs the new song, the number of fields and any ICY fields left out at info level.
A link without ARTIST or TITLE leaves the metadata as it was.

[Formats](formats.md) describes chained Ogg streams.
Whichever way the metadata was set last, through a request or the stream, is the one listeners receive.

The title belongs to the source that is streaming.
A mount starts without a title.
Its listeners keep the title while the mount waits for its source to come back, within its reconnect_grace, and a new source's stream starts without a title until that source sends one.

## Titles and the audio they belong to

A new title applies to the audio the source sends after it, not to audio already on its way to listeners.
Skywave records the title with that audio, so each listener receives a title together with the audio it belongs to, however far behind the newest audio the listener is.
A listener that joins receives a burst of recent audio, as [The mount's buffer](mounts-and-fallback.md#the-mounts-buffer) describes; if the burst begins in the previous song, the listener first receives that song's title and receives the new title only when it reaches the new song's audio.

A mount playing its fallback's stream passes on the fallback's titles the same way, each with its own audio.
A mount playing its fallback_file gives the title in fallback_file_title, or without one the title in the comment header of an Ogg file; the metadata history gets one entry for it, however many times the file repeats.
The same holds when another source's stream follows, or the fallback's stream follows a source's or the other way round: a listener receives the old stream's title until it reaches the new stream's audio, then the new stream's title; a new source's stream has none until that source sends one.

A title set while a source sends no audio reaches listeners with the next audio it sends.
On a mount with a dejitter_buffer, a title set through /admin/metadata waits in the buffer behind the audio the source sent before it, like a title inside the stream, so it still reaches listeners with the audio sent after it; the [configuration reference](configuration.md#mount_defaultsdejitter_buffer) describes the buffer.

HLS players receive titles the same way: each segment carries the metadata of its own audio, as [Titles](hls.md#titles) describes.

Skywave stores the title as UTF-8.
Control characters, such as line breaks and tabs, become spaces, and a title longer than 1024 bytes is cut at the last whole character before that length.
The bidirectional embedding, override and isolate characters, U+202A to U+202E and U+2066 to U+2069, are removed, since they can make a title display reversed in players and pages; the left-to-right and right-to-left marks and the zero-width joiners, which real titles need, stay.
The same applies to every metadata field.

## GET /{mount}/metadata

Gives the metadata a mount's listeners receive now, in JSON, in the shape that players written for RSAS's metadata API read.
It needs no credentials, and the answer carries the header Access-Control-Allow-Origin: * so that web pages on other sites can read it. {mount} is the mount's path, so the metadata of /radio/main is at /radio/main/metadata.

The answer is an object with two fields: metadata, the song, the display string that ICY metadata also carries, and metadata_ext, an object holding each field of the metadata by name, with the song under song.
Both are empty when the mount has no stream or its stream has no metadata.
For example:

```json
{
  "metadata": "Example Artist - Example Song",
  "metadata_ext": {
    "song": "Example Artist - Example Song"
  }
}
```

The mount's listener_allow_from and listener_deny_from apply here as they do to its listeners: an address they refuse gets status 403.
Its other listener rules, logins, signed links and the authentication webhook, are not asked for, because players read metadata without them, so the metadata of a mount that requires them can still be read by anyone its address lists allow.
A path whose mount does not exist gives status 404.
Both answer with a JSON object whose error field says what is wrong.
Requests other than GET and POST, described above, are refused with status 405.

### Following changes with Server-Sent Events

A GET with the header Accept: text/event-stream, which a web page's EventSource sends, gets a stream of the mount's metadata instead, as RSAS gives it: one event each time the metadata changes, kept open until the client leaves.
For example:

```sh
curl -N -H "Accept: text/event-stream" http://localhost:8000/live/metadata
```

The answer has Content-Type text/event-stream, Cache-Control: no-cache, no-store, and the same Access-Control-Allow-Origin and address lists as the JSON answer.
Each event is a data line holding the same object as the JSON answer, on one line, then an id line and a blank line, with no event name, so a page reads it in its EventSource's onmessage handler:

```
data: {"metadata":"Example Artist - Example Song","metadata_ext":{"artist":"Example Artist","song":"Example Artist - Example Song"}}
id: 8805285095037548838
```

The first event is the current metadata, sent at once.
After that an event is sent when the metadata changes, with no event for an update that changes nothing.
The id is a hash of the event's data, so the same metadata always has the same id, even after Skywave restarts.
A client that reconnects with a Last-Event-ID header naming the current metadata, as EventSource does on its own, does not get it again, only the changes that follow.
While nothing changes, a comment line, ": keepalive", is sent every 15 seconds so that proxies do not close the stream as idle.

A stream ends when the client leaves, when the client does not accept a write within 10 seconds, when the mount is removed, or when Skywave shuts down.
Open event streams across every mount are limited to server.max_listeners, like listeners, and those of one address to server.max_listeners_per_address; a stream over either limit is refused with status 503.
They do not count as listeners.

## GET /{mount}/metadata-history

Lists the mount's latest metadata, newest first, as a JSON array, with the same headers, address lists and errors as GET /{mount}/metadata, and without credentials.
Skywave adds an entry each time the metadata its listeners receive changes, from the time the first audio carrying it is sent: the source's metadata, a new source's, and the fallback's while the mount plays it.
Metadata the same as the newest entry's adds nothing.
The mount's metadata_history setting says how many entries it keeps, 10 by default; the list is lost when Skywave stops or the mount is removed.

Each entry is an object with two fields: metadata, an object holding song and metadata_ext as GET /{mount}/metadata gives them, and timestamp, when listeners began to receive it, in milliseconds since 1970-01-01 UTC.
For example:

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

## GET /{mount}/song-log

Lists the songs the mount played, newest first, with where each starts in the mount's audio and how long it lasted, as a JSON object.
A player that keeps the audio it receives can use it to go back to the start of a song, as the next section describes; Skywave keeps no audio for this.
On a mount with hls_rewind, which does keep audio, it also says which songs can still be played from the rewind.
It has the same headers, address lists and errors as GET /{mount}/metadata, and needs no credentials.
The mount's song_log setting says how far back it goes, 6 hours by default; with 0s, the answer is status 404.
For example:

```json
{
  "timeline": "6f1c09b2a4d85e37",
  "position_seconds": 5410.25,
  "songs": [
    {
      "song": "Example Artist - Second Song",
      "metadata_ext": {
        "duration": "00:04:20",
        "song": "Example Artist - Second Song"
      },
      "timestamp": 1796078890142,
      "position_seconds": 5234.12,
      "duration_seconds": null,
      "declared_duration_seconds": 260,
      "rewind": "full"
    },
    {
      "song": "Example Artist - First Song",
      "metadata_ext": {
        "song": "Example Artist - First Song"
      },
      "timestamp": 1796078676022,
      "position_seconds": 5020,
      "duration_seconds": 214.12,
      "declared_duration_seconds": null,
      "rewind": "partial"
    }
  ]
}
```

Positions are places on the mount's timeline: the length, in seconds to the millisecond, of all the audio the mount played before that point, from every source and fallback.
The timeline goes on when sources change, and stands still while the mount has no stream.

The object has these fields:

- timeline: a name for the timeline.
  The mount gets another one, and positions start at 0 again, when Skywave restarts or the mount is removed and created again, so positions under different names cannot be compared.
- position_seconds: the end of the newest audio.
- songs: the songs, each with these fields:

  - song and metadata_ext, the song's newest metadata, as GET /{mount}/metadata gives them;
  - timestamp, when the song's first audio was sent, in milliseconds since 1970-01-01 UTC;
  - position_seconds, where the song starts;
  - duration_seconds, how much audio the song had, or null while it is still playing;
  - declared_duration_seconds, the length the source gave in the duration field of its extended metadata, or null when it gave none that Skywave can read;
  - rewind, how much of the song the mount's HLS rewind holds, as below, or null when the mount has no rewind.

The rewind field tells a player which songs it can offer to play from /{mount}/hls-rewind.m3u8, which [Rewind](hls.md#rewind) describes, without loading that playlist:

- "full": the song is there from its start, up to the newest audio while it is still playing.
- "partial": the song's start is gone, and the rest is there.
- "none": none of the song is there, because it is too old, it was never served over HLS, or the mount is playing a format that HLS cannot carry.

It says how things are when the log is read: a song leaves the rewind as time passes, so a player that shows it should get the log again now and then, and still expect a song to be gone.
It says nothing of audio a player kept itself.

A duration field is read as HH:MM:SS, MM:SS or a number of seconds, up to 24 hours.
It is known from the moment the song starts, but the song may be cut short or faded into the next, so use duration_seconds once there is one.

A song starts with the first audio whose song text differs from the one before, and ends where the next one starts, where audio without a song starts, or where the stream ends.
These rules follow from it:

- A change of other fields, such as cover art that arrives after the title, updates the song and starts no new one.
- The same song coming back within a minute with no other in between goes on, as when a source reconnects and sends its title again.
- The same song played twice in a row is one song.
- A [mid-roll](rolls.md#mid-rolls) is no song: the song before it goes on.
- A fallback's songs are listed like any others, and a fallback_file that repeats is one song.
- A song starts where the source changed its title, which can be slightly before or after the music changes.

position_seconds and duration_seconds are null for a song in a format Skywave passes through without splitting it into frames, since it cannot count its audio.
The log is lost when Skywave stops or the mount is removed.
It does not keep cover art stored, so an old song's artwork_url may answer 404.

### Going back to a song in a player

When the mount keeps a song log, the response head of its stream tells each listener where the audio it receives starts:

- Skywave-Timeline, the name of the mount's timeline;
- Skywave-Position, the position of the first audio sent, in seconds, such as 5234.120.

A player that keeps the audio it receives can find a song in it this way:

1. Read both headers when the stream starts, and from then on count the length of the audio decoded.
   ICY metadata blocks are not audio and do not count.
2. Get /{mount}/song-log, again whenever the title changes.
   If its timeline is not the one in the header, the log does not belong to this audio.
3. A song starts its position_seconds minus Skywave-Position into the audio received.
   When the result is negative, the song began before the player connected, and its start was never received.

No clock takes part, so it does not matter how far the player is behind the source.
A [pre-roll](rolls.md#pre-rolls) takes the place of as much of the stream as it lasts, so the positions after it are still right, to within half a frame, or half an Ogg page.
Decoders may add or leave out some tens of milliseconds where a stream or a link of a chained Ogg stream starts.

Some things end the count:

- A player that connects again gets new headers, for the audio of the new connection.
- A listener an administrator moves to another mount receives that mount's audio on the same connection, which the headers no longer describe.
  The player can tell from titles that are not in the log.
- With a burst_size of 0, the position of an Ogg stream can be off by a page, since the listener waits for the next page it can start at.

HLS players need no headers: each segment carries its own song and date, as [Dates](hls.md#dates) describes, and they can go back as far as the playlist reaches: 40 seconds by default, or up to 3 hours on a mount with hls_rewind, also before they connected.

## Cover art

Cover art arrives with POST /{mount}/metadata, as described above, or from the server a relay mount relays, when the stream's metadata names an image on that server's host, as [Relaying another server's stream](sources.md#relaying-another-servers-stream) describes.
Skywave keeps it in memory, once per mount for each distinct image, named by the SHA-256 hash of its bytes, so a source that sends the same image with every update stores it once and it keeps the same address.
The image's type comes from its first bytes, the signature every JPEG, PNG and WebP file starts with, and gives the address its extension: jpg, png or webp.
Any other kind of file is left out of the update.

The image's address is /art/{mount}/{hash}.{ext}, where {hash} is the hash in 64 lowercase hexadecimal digits, such as /art/live/9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08.jpg for the mount /live.
The artwork_url field holds that path, after server.public_url when it is set, as the [configuration reference](configuration.md#serverpublic_url) describes.

An image stays stored while anything still refers to it: the mount's current metadata, an entry of its metadata history, or audio still in the mount's buffer whose metadata names it.
Once nothing does, Skywave drops it, and its address answers 404.
Art is lost when Skywave stops, and with the mount's history when the mount is removed.

server.art_max_bytes limits each image, 1 MiB by default, and server.art_total_bytes all stored images together, across every mount, 64 MiB by default.
Each mount's images may also take at most its metadata_history plus 2 times server.art_max_bytes, 12 MiB with the defaults, which is room for every image its history and its current metadata can name, so that one mount cannot fill the store for the others.
When a new image would pass either limit, Skywave first drops the images nothing refers to any more, then leaves the image out of the update if the limit would still be passed.
It drops them at most once every 10 seconds, so the image of an update made just after another lost its own may be left out as well, even if images could be dropped by then.

## GET /art/{mount}/{hash}.{ext}

Gives a stored cover art image, with its type in Content-Type.
It needs no credentials, and the answer carries Access-Control-Allow-Origin: * as the metadata does.
The image at an address never changes, so the answer carries Cache-Control: public, max-age=31536000, immutable, which lets players, browsers and proxies keep it for a year, and an ETag holding its hash, so a request with If-None-Match is answered with status 304.
For a mount that is not open to everyone, such as one with listener_allow_from, private takes the place of public, so that only the player or browser itself keeps the image.
Range requests are answered as for any file.

The mount's listener_allow_from and listener_deny_from apply as for GET /{mount}/metadata, with status 403.
A mount that does not exist, an image that is not stored or has been dropped, or an extension that does not match the image's type gives status 404.
Each refusal answers with a JSON object whose error field says what is wrong.
Requests other than GET and HEAD are refused with status 405.

## HEAD /art/{mount}/{hash}.{ext}

Answers as GET /art/{mount}/{hash}.{ext} does, with the same headers, Content-Length included, but without the image.

## ICY metadata

A player that sends the request header Icy-MetaData: 1 asks for ICY metadata, the way classic internet radio delivers the current title inside the stream.
Skywave then adds an icy-metaint header to the response, giving the mount's icy_metaint setting, 16000 by default, and inserts a metadata block after every that many bytes of stream data, counting from the first byte after the response head.
A block is a length byte, giving the block's size in units of 16 bytes, followed by that many bytes.

A block carries the field StreamTitle='...'; with the title of the audio sent just before it, followed, when that metadata has extended fields, by the fields described below.
When a listener joins, and each time the metadata of the audio it receives changes, the title goes in two blocks in a row, and blocks after that are a single zero byte, which players read as no change, until the metadata changes again.
Two blocks are sent because mpv 0.41 ignores the first metadata block of a connection, whatever it holds, and shows any later one.

While the audio has no metadata, a block is a single zero byte; after an update that clears the title, and when audio without metadata follows audio with some, as after a pre-roll that has a title, two blocks say StreamTitle='';.
Players that do not send the header get the stream without any blocks.

When the metadata has fields besides the song, the block carries them after StreamTitle in the form RSAS 1.0.8 sends:

- StreamUrl='...'; with the artwork_url field, when it is set.
  Players such as foobar2000 2.2 and later show the image at that address as cover art.
- json='...'; with every field and the song, under song, as a JSON object in compact form with its keys in alphabetical order, such as json='{"artist":"Example Artist","song":"Example Artist - Example Song","title":"Example Song"}';.
  Characters outside ASCII are sent as UTF-8, not escaped.

A block may hold at most 4080 bytes.
When the fields would make it larger, json is left out, and then StreamUrl if it is still too large; StreamTitle always fits.
The update that set the metadata is logged with icy_left_out naming what was left out.
The fields are still given by GET /{mount}/metadata.
A mount whose metadata is only a song, as set by an Icecast-compatible source through /admin/metadata without url or json, gets StreamTitle alone.

Each block is encoded once when the metadata changes and shared by every listener, and the stream data around it is not copied, so ICY metadata costs little per listener.

Each value is sent between apostrophes as UTF-8 without escaping, which is how RSAS sends it and how players observed in testing, ffprobe and mpv, read it, and those players read the title correctly when StreamUrl and json follow it.
They end a field at the first apostrophe followed by a semicolon, so Skywave sends that apostrophe as a right single quotation mark (U+2019) instead, in every field.
Every other character, including a lone apostrophe, a semicolon and a double quote, is sent as it is.
