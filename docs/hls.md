<!--
SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
SPDX-License-Identifier: MIT
-->

# HLS

Skywave serves each mount's stream over HTTP Live Streaming (HLS, RFC 8216) as well as over a classic HTTP connection.
A player loads the mount's playlist at /{mount}/hls.m3u8, for example http://radio.example.com:8000/live/hls.m3u8, and then fetches the stream a few seconds at a time as segments.
Players that only speak HLS, such as Safari on iOS, can play a mount this way, and since each request stands on its own, a listener whose network changes keeps playing.

HLS is on for every mount by default.
The mount setting hls turns it off, and hls_segment and hls_window set the length of the segments and how many a playlist lists; see the [configuration reference](configuration.md).
Low-latency HLS is on by default too, which lets players that support it play about three seconds behind the source instead of about twelve; hls_part sets the length of its parts.

## Formats

MP3 (audio/mpeg) and AAC in ADTS (audio/aac and audio/aacp) streams are served over HLS as packed audio: each segment is a run of whole frames of the source's own stream, never transcoded, preceded by an ID3 tag that holds the timestamp of its first sample, as RFC 8216 section 3.4 requires.
Segments are served with the Content-Type audio/mpeg and the extension .mp3, or audio/aac and .aac.

Opus in Ogg, native FLAC (audio/flac) and FLAC in Ogg are served as fragmented MP4, following the published mappings of Opus and of FLAC into the ISO base media file format.
Each segment is one movie fragment holding whole Opus packets or FLAC frames of the source's own stream, never transcoded, and is served with the Content-Type audio/mp4 and the extension .m4s.
Players first fetch an initialization segment, which the media playlist names with EXT-X-MAP and which holds the decoder configuration: the Opus identification header, or FLAC's STREAMINFO.
The playlist gives the codec as Opus or fLaC, the spellings AVPlayer requires.
A FLAC frame that would last longer than 30 seconds, the longest hls_segment, by the sample rate its STREAMINFO declares is left out of HLS, so that a stream declaring a very low rate cannot make segments, and the waits that follow their length, hours long.

Ogg streams of Vorbis or Speex, and streams Skywave passes through without splitting them into frames, cannot be served over HLS: the playlist of a mount playing one is answered with status 404 and a sentence naming the stream's codec or Content-Type.
Of an Ogg stream that carries several logical streams, such as Ogg Skeleton beside the audio, Skywave packages the first Opus or FLAC stream of each link and leaves the others out.

## How segments are made

Skywave cuts a mount's stream into segments once, as its audio arrives, and every HLS listener of the mount receives the same segments.
A segment holds whole frames and is at most hls_segment long, 4 seconds by default, except that an MP3 or AAC segment can be one frame longer: Skywave ends a segment before the frame that would make it longer, unless that frame would be left alone in a segment of its own.
That happens when the stream ends, switches to another encoder's audio or changes its metadata one frame after a full segment; the frame then ends the full segment, so no audio is lost.
Some players, GStreamer among them, detect the format of each segment from its frames, cannot tell from a single one, and stop with an error.
To know which segment a frame belongs to, Skywave lists a full MP3 or AAC segment once two more frames have arrived, about 25 milliseconds later than it otherwise could at 44.1 kHz.
A segment still holds a single frame when the stream or the title lasts one frame in all, when the sample rate changes after that frame, or when the next frame is too long to fit with it in hls_segment; a frame longer than hls_segment is a segment of its own.
Segment lengths and timestamps come from the number of samples in the frames, not from the clock, so they stay exact however unevenly the source sends.

Each segment is numbered one higher than the one before it.
The first segment a mount cuts is numbered with the time the mount was made, which for a mount listed in the configuration is usually when Skywave started, in seconds since 1970-01-01 UTC, so that numbers keep rising when Skywave restarts and a player or cache never mistakes a new segment for an old one with the same number.
That holds as long as a mount cuts no more than one segment a second on average.
With an hls_segment of 1s, where each segment is a little shorter than a second, the numbers run ahead of the clock, by about 2 to 11 minutes a day measured with AAC and MP3, and a source that changes titles more than once a second has the same effect; after a restart, the numbers then start below the last ones used, and a cache in front of Skywave may serve old segments for new ones if hls_rewind keeps them that long.
An hls_segment of 2s or more avoids it.

A playlist lists the newest hls_window segments, 10 by default, or more while those last less than three times the playlist's target duration, the least that RFC 8216 allows for a live stream.
That happens with a small hls_window, since segments are a little shorter than hls_segment, and most of all when hls_segment is not a whole number of seconds: with an hls_window of 3, segments of 4s give a playlist of 4, and segments of 1.5s one of 5.
It also happens for a while when the source changes its titles every second or so, which makes short segments.
Skywave keeps as many segments again, plus one, after they leave the playlist, and each for at least its own length and that of the longest playlist that listed it, so a player that loaded an older copy of the playlist can still fetch every segment it listed.
A source that changes its title many times a second cannot make this grow without end: a playlist lists at most 600 segments for this reason, and without a rewind at most 1200 are kept.
When the stream changes to another format, such as from MP3 to AAC, the segments cut before the change keep their own extension and Content-Type for as long as they are kept.
Packed audio and fMP4 are never in the same playlist, since an EXT-X-MAP line applies to everything after it and players do not go from one to the other within a playlist.
When a stream packaged in the other way starts, such as an AAC stream after an Opus one, both playlists stay as they are until its first segment is cut, then begin at that segment; the older segments can still be fetched, but the rewind starts anew.
Segments are held in memory, except those of a rewind, which the section on rewind describes; at 128 kbit/s with the default settings, a mount's 21 segments take about 1.3 MB.
FLAC takes far more: music in stereo at 44.1 kHz often runs near 1000 kbit/s, for about 10.5 MB per mount with the default settings, which a lower hls_window or hls_segment reduces.

When a mount's stream ends, which is once reconnect_grace has passed when its source left, the segment being cut is finished and the playlist keeps the segments it has for as long as they last together, 40 seconds by default, so that listeners hear the end.
After that the mount is off the air over HLS too: its playlist is answered with 404, for new listeners and for sessions alike, until a stream starts, which then begins with none of the old segments.
Apple's player stops with an error at that answer, where it would otherwise play the last seconds again and again.
The rewind playlist stays, with what it holds.
The first segment of the next stream, from the same source reconnecting, another source or a stream that replaces it, is marked with EXT-X-DISCONTINUITY, so that players reset their decoder there.
An fMP4 stream that starts after a discontinuity has an initialization segment of its own.

A stream can also continue with another encoder's audio while listeners stay connected: when the mount switches to its fallback or its fallback_file or back, when a [mid-roll](rolls.md#mid-rolls) starts or ends, when a source takes the mount over, when a source reconnects within reconnect_grace, or when one of these happens on the fallback mount while the mount plays it.
Each of these ends the segment being cut where the other encoder's audio begins, and the next segment is marked with EXT-X-DISCONTINUITY, since its timestamps and encoder state do not follow on from the segment before.
Timestamps keep counting from where the previous segment ended.
A fallback_file that starts over is not marked, since the same encoder's audio goes on with the same parameters.
An fMP4 stream keeps its initialization segment across such a switch while the decoder configuration stays the same.

A chained Ogg stream, which starts a new link with new header packets, often at each track, plays on in the same segments while the decoder configuration stays the same: the same number of channels, channel mapping and, for FLAC, sample rate and bits per sample.
Header fields that each link sets anew, such as Opus's pre-skip and output gain, keep the values of the first link, as for listeners of the classic stream who are not sent the new headers.
A link that changes the configuration, from stereo to mono for example, ends the segment being cut, and the next segment starts after EXT-X-DISCONTINUITY with a new initialization segment.

## Rewind

The normal playlist reaches back about hls_segment times hls_window, 40 seconds by default.
With the mount setting hls_rewind, a mount also has a second playlist at /{mount}/hls-rewind.m3u8 that reaches back much further, up to 3 hours, so that a listener can go back to the start of a song or a programme, also one that began before they connected.
It is off by default.
For example, this keeps an hour:

```toml
[mount_defaults]
source_password_hash = "$argon2id$v=19$m=65536,t=3,p=4$1ki0py4X1xGkBpOkpwEJNw$d0uflE7Mn7m0dNjbpYtk3So8iYdMHdTqGvgvnuS4DRE"

[[mount]]
path = "/live"
hls_rewind = "1h"
```

The rewind playlist lists the same segments as the normal one and more before them, with their songs and dates, and has low latency too.
It starts out as long as the normal one and grows as the mount plays, and is empty again after Skywave restarts.
It lists at most 10800 segments, so a source that changes its metadata every second or more often gets a shorter rewind.

The rewind has an address of its own because players treat a long playlist differently:

- AVPlayer starts at the live end and lets the listener go back as far as the playlist reaches.
- VLC and ffmpeg start near the live end.
- mpv starts at the oldest segment and loads everything after it, so its listeners would hear the rewind's oldest audio.

Give the rewind address to players that let listeners seek in a live stream, and /{mount}/hls.m3u8 to all others.
The station index and the overview of the web admin mark mounts that have a rewind with an icon, as [Public pages](public-pages.md#playing-an-earlier-song) and [Web admin](web-admin.md#managing-a-mount) describe.
The player on the mount's public page uses the rewind to play earlier songs from their start, as [Playing an earlier song](public-pages.md#playing-an-earlier-song) describes.
Other players can read which songs the rewind still holds from the rewind field of GET /{mount}/song-log, as [Metadata](metadata.md#get-mountsong-log) describes.

Players load a live playlist again every few seconds, or every second with low latency, and an hour of 4-second segments makes a playlist of about 85 kB.
So the rewind playlist offers playlist delta updates: a player that supports them, such as AVPlayer, asks with _HLS_skip=YES for only the newest part of the playlist.
A player that does not loads all of it each time, which for a long rewind can take more bandwidth than the audio.

### Where the rewind is kept

Segments that have left the normal playlist are kept in files below server.cache_dir, /var/cache/skywave by default, in the directory skywave-hls, so a long rewind takes disk space instead of memory.
The segments of the normal playlist and one more stay in memory as well, since players load those all the time.
Files can only be read by the user Skywave runs as, and no player receives one without passing the mount's access rules.

A segment stays available after it leaves the rewind playlist for as long as that playlist is long, as RFC 8216 section 6.2.2 requires, so the disk holds about twice hls_rewind.
An hour of rewind takes about 115 MB at 128 kbit/s and about 900 MB for FLAC at 1000 kbit/s, for each mount and however many listeners it has.

Files are written outside the path of the stream, so a slow disk never delays listeners.
When a segment cannot be written, because the disk is full or too slow, the stream goes on and the rewind reaches back only to the segment after it; Skywave logs [SW-HLS-CACHE-FAILED](troubleshooting.md#sw-hls-cache-failed) and says when segments are kept again.

Skywave empties skywave-hls when it starts and stops, and locks it while it runs, so two servers cannot use the same cache_dir.

With hls_rewind_storage set to "memory", the rewind is kept in memory instead and no directory is used.
It then takes as much memory as it would take disk space.

### Rewind files in the system's file cache

Linux keeps files that were just written or read in memory that nothing else needs, its file cache, and so also the files of a rewind.
Tools that count this cache as the service's memory, such as systemctl status, then show Skywave using up to the size of its rewind files more than it does: about 115 MB for an hour of rewind at 128 kbit/s, for each mount.
The figure grows until the oldest files are removed, twice hls_rewind after the rewind began, and then stays about the same.
This is not memory that Skywave holds: skywave_process_resident_memory_bytes, which [Monitoring](monitoring.md#get-metrics) describes, leaves the cache out, and server.memory_limit has no effect on it.

When programs need the memory, Linux drops files from the cache by itself, and Skywave's streams go on.
A file dropped from the cache is still on disk, so on a system with little memory the rewind works the same, and a listener who goes far back makes Skywave read the disk.
The segments that live listeners load are in Skywave's own memory and need no disk.
The same holds under a limit such as MemoryMax in a systemd unit: the cache counts toward it, but is dropped before the limit stops anything, so the limit only needs room for Skywave's own memory, as [Limiting memory](installation.md#limiting-memory) describes, and a little more.

A cache_dir on a file system that is itself in memory, such as tmpfs, is different: files there take memory until Skywave removes them.

## Low-latency HLS

Skywave also serves each mount over low-latency HLS, as the second edition of the HLS specification (draft-pantos-hls-rfc8216bis) describes, unless the mount's hls_part is 0s.
Besides whole segments, it cuts each segment into partial segments, or parts, of whole frames no longer than hls_part, 1 second by default, except that a single frame longer than hls_part is a part of its own, and lists each part in the media playlist with an EXT-X-PART line as soon as it is cut.
A player that supports low-latency HLS can fetch the parts as they come and play about three parts behind the source, 3 seconds by default, as the playlist's PART-HOLD-BACK tells it, instead of about three segments behind; players that do not support it ignore the parts and play whole segments.

Parts are made like segments: every part of an MP3 or AAC stream starts with its own ID3 timestamp tag, and the first part of a segment also carries the segment's titles; every part of an fMP4 stream is a movie fragment of its own, and the first carries the segment's emsg box.
Every part is marked INDEPENDENT=YES, and a player can start at any of them.
An MP3 frame can need data from the frames before it, so a player that starts at an MP3 part may play its first few hundredths of a second wrongly or not at all, as happens wherever a player joins an MP3 stream.
A segment's parts hold exactly the audio of the segment.
Since parts end on frames, each is a little shorter than hls_part: 0.998 seconds for AAC at 44.1 kHz, for example, and the last part of a segment can be shorter still.
When an MP3 or AAC segment takes one frame more than hls_segment, as the section on how segments are made describes, that frame is a part of its own if it does not fit in the segment's last part.

The media playlist then also holds:

- EXT-X-SERVER-CONTROL with CAN-BLOCK-RELOAD=YES, and PART-HOLD-BACK of three times the part target, which tells players how far behind the newest part to play;
- EXT-X-PART-INF with PART-TARGET, the part target, which is hls_part, or the length of the longest part Skywave keeps when a frame longer than hls_part made one longer;
- the parts of each segment that ends within three target durations of the playlist's end, before the segment's EXTINF line;
- after the last whole segment, the parts cut so far of the segment being cut, preceded by its EXT-X-DISCONTINUITY, EXT-X-MAP and EXT-X-PROGRAM-DATE-TIME lines when it has them;
- while the mount has a stream, from its source or its fallback, an EXT-X-PRELOAD-HINT line naming the part that will be cut next.

A player can ask for the next part before it exists: a request for the part the preload hint names is held until the part is cut and then answered with it, or with 404 when the stream ends first or three target durations pass.
A player can likewise ask for the playlist to be held until it holds a given segment or part, with the delivery directives _HLS_msn and _HLS_part, as the section on GET /{mount}/hls.m3u8 describes.
No audio is copied for a held request.

Parts take memory besides the segments: Skywave keeps the parts of the segments that ended within the last six target durations, so that a player that loaded an older playlist can still fetch them, and those of the segment being cut.
With the default settings that is about 28 to 32 seconds of audio per mount, against 84 seconds of whole segments.

Low-latency HLS works best over HTTP/2, which lets a player hold a request for the next part and fetch others on the same connection.
Skywave offers HTTP/2 only on TLS listeners whose http2 key is set.
HTTP/3, offered on TLS listeners whose http3 key is set, also carries many requests on one connection.
Over HTTP/1.1, AVPlayer on macOS reads the parts, the preload hint and the blocking reloads, but plays as it would without them, three target durations behind the source, with no stalls: players may fall back to regular latency when the transport is not the one the specification's low-latency profile describes.

## Titles

Each segment carries the metadata of its audio as ID3v2.4 frames in UTF-8, the way RSAS 1.0.8 sends them: TIT2 with the title field, or the song when there is no title field, TPE1 with the artist, TALB with the album and TDRC with the year, plus a WXXX frame with the artwork_url field.
A frame whose field is not set is left out, and so is TDRC when the year is not a date ID3 accepts, such as 2004, 2004-05 or 2004-05-01.
A WXXX frame stores its URL in ISO-8859-1, so any byte of the URL outside printable ASCII is written as %XX.
A segment whose audio has no metadata carries none.
[Metadata](metadata.md) describes how the metadata is set.

In packed audio, the frames are in a second ID3 tag right after the timestamp tag.
In fMP4, they are an ID3 tag in an emsg box before the movie fragment, with the scheme https://aomedia.org/emsg/ID3, timed at the segment's first sample.
AVPlayer reports the titles of both.
GStreamer reports the titles of packed audio, and plays fMP4 but skips its emsg boxes, so it shows no titles for Opus and FLAC mounts.
ffmpeg 9.1, and players that use its HLS support such as mpv 0.42, report only the first title of packed audio, not the ones that follow, and none of fMP4.

A segment's metadata is that of all its audio: when the metadata changes, Skywave ends the segment being cut, so the new title starts with the first segment of the audio it belongs to, which can make the segment before it shorter than hls_segment.
Metadata sent again unchanged does not end a segment.
Each EXTINF line of the media playlist also gives the segment's song after its comma, as RSAS's playlists do, for players that show it.

## Dates

Each segment in the media playlist carries an EXT-X-PROGRAM-DATE-TIME tag with the wall-clock date of its first sample, in UTC with milliseconds, which players can use to show when a moment of the stream was broadcast or to keep several players in step.
There is no setting for it.

A date comes from when the segment's audio arrived from the source: the time the chunk in which the segment begins arrived, less the length of the audio from the segment's start to that chunk's end.
A segment is dated as soon as that chunk is read, since with low-latency HLS its first part is listed, with its date, before the segment is complete.
Arrival times jitter with the network and the source's sending, and a source's sample clock runs a little faster or slower than the server's clock, so Skywave does not date each segment by its arrival alone.
Instead, each segment's date is the previous segment's date plus that segment's length, corrected a little toward the date its arrival gives.
The correction follows a smoothed average of the difference, and is never more than 1 millisecond per second of audio, 1000 ppm.
Dates thus follow the source's clock over hours and days, while the difference between two dates never strays from the segment's length by more than a clock in error would.

The first segment of a stream, and the first after each EXT-X-DISCONTINUITY, is dated from its arrival alone, but never earlier than the end of the segment before it, so that dates never go back.
When the server's clock is set forward or back while a stream runs, or a source stalls and then continues, dates catch up at that same 1000 ppm: a difference of 2 seconds takes a little over half an hour.

Timestamps inside the segments are counted from the audio, not from these dates.
Packed audio timestamps are 33-bit numbers at 90 kHz, as RFC 8216 requires, and wrap to 0 about every 26.5 hours of audio; fMP4 decode times are 64-bit and do not wrap.

## Sessions and access

Each player that loads a mount's playlist is a listener of that mount, as a player of the classic stream is, from its first request until it stops asking.
The first request for /{mount}/hls.m3u8 goes through the mount's access rules: the address lists, then a login, a signed link or the mount's webhook, as for the classic stream (see [Securing a server](security.md)), and the listener limits, server.max_listeners, server.max_listeners_per_address and the mount's max_listeners, answering 503 when one is reached.
The rewind playlist starts a session in the same way, and either playlist can be loaded with a session the other started.
A player that is let in gets a session: Skywave answers with a short playlist that names the media playlist at hls.m3u8 with the request's query and a session parameter added, such as hls.m3u8?session=BVJJRF624ZX2V2J3HZBOFXFMEO, and the player reloads that URL from then on.

A session is counted and listed like any other listener: in the JSON API, /admin/listclients, /status-json.xsl and /metrics, with the player's address and user agent.
The bytes of the segments and parts it fetched are counted only on a mount that needs a login, a signed link or a webhook's approval: elsewhere segment addresses do not name the session, and its byte count stays 0.
A mount's webhook is asked once per session with listener_add and told listener_remove when the session ends, not at every request.

A session ends when no request has used it for three times the playlist's target duration, at least 10 seconds, not counting the time a request was held for audio, when an administrator disconnects it, or when the mount's max_listener_duration or the time a webhook allowed it passes.

A player that comes back with the session of an ended session goes through the access rules again and, if it is let in, continues under the same session ID when it may keep it.
On a mount without access rules that restrict listeners, a player keeps any well-formed ID that is not in use on another mount.
On a mount with them, a player keeps only an ID that Skywave issued for that mount and whose session ended less than ten minutes ago.
Any other ID, including after Skywave restarts, gets a new session, and the player is redirected with status 302 to its media playlist.
Skywave never keeps an ID it did not issue on such a mount, so that nobody can choose the ID of a session another listener then logs in to.

An administrator's disconnection is final for a minute: requests that use the session are refused with status 403 in that time.
So is an end because of max_listener_duration, after which the player has to open the mount again.
A session is not moved by /admin/moveclients or the JSON API's move-listeners, since its playlist names its mount; the answer says how many stayed for that reason, in stayed_hls in the JSON API.

On a mount whose access rules restrict listeners, with listener_users_file, listener_url_key_file or listener_webhook_url, the segment URLs in the playlist carry the session too, and a segment request without a live session of that mount is refused with status 403.
On a mount without them, segment URLs carry nothing, so caches and content delivery networks can share segments between listeners, unless the mount has address lists, as [Caching](#caching) describes.
The address lists apply to every request.

## Caching

The playlist that starts a session holds that session, so it is sent with Cache-Control: no-store.
Media playlists are sent with max-age=1, and private on a mount that not everyone may play: one that needs a login, a signed link or a webhook's approval, or that has address lists.
On a mount with parts, a media playlist that answers a request with _HLS_msn, and holds the segment or part asked for, stays right for longer, and is sent with a max-age of six target durations, 24 seconds with the default settings, as the specification recommends.
Parts are sent like segments.
Segments never change once cut and are sent with a max-age of the time they are kept for, 84 seconds with the default settings and a little over twice hls_rewind on a mount with a rewind: private on a mount that not everyone may play, so that no shared cache hands them to a listener the mount would refuse, and public on any other.

Every answer that is not a success, such as status 404 for a segment that does not exist yet or a mount without a source, is sent with no-store, so that no cache goes on giving it once there is something to play.

## Players on web pages

Playlists and segments carry Access-Control-Allow-Origin: *, so that players in web pages of other sites, such as hls.js, can load them with fetch.
Browsers send no cookies or logins with such requests, so this gives other sites nothing a listener could not already get.

### MP3 with hls.js

With low-latency HLS, which hls.js uses by default, hls.js 1.7.5 in Chrome plays only about one second of every segment of an MP3 mount, 4 seconds long by default, and skips the rest.
It gives the browser a wrong time for every MP3 part but the first of a segment, and the browser drops that audio.
AAC mounts play without gaps, and so does the player of Skywave's own [public pages](public-pages.md#the-player), which is not hls.js.

To avoid it, turn low latency off in the page that uses hls.js, so that it plays whole segments:

```js
const hls = new Hls({ lowLatencyMode: false });
```

If you cannot change the page, set hls_part to "0s" for the mount, which turns low-latency HLS off for all its listeners.
Either way, hls.js then plays about 12 seconds behind the source with the default settings, instead of about 3.

## Players

Skywave's interoperability tests play its HLS streams in every format above with AVPlayer, the player of Safari and iOS, on macOS, and with GStreamer's playbin on Linux, and check the playlists and segments against RFC 8216.

mpv, as of version 0.42, starts at the oldest segment of a live playlist instead of three segments from its end, and loads everything after it at once.
With the default settings its listeners are therefore about 40 seconds behind the source, and neither EXT-X-START nor its own live_start_index option changes that; a lower hls_window does.
mpv plays the classic stream at the mount's own path without this delay.

## GET /{mount}/hls.m3u8

Without a session, or with one that has ended, applies the mount's access rules and listener limits, starts a session, and answers with a playlist that names the session's media playlist, with Content-Type application/vnd.apple.mpegurl.
Its EXT-X-STREAM-INF line gives the peak bit rate of the listed segments as BANDWIDTH and the codec as CODECS.
With a live session of the mount in the session parameter, answers with the media playlist, which holds:

- EXT-X-VERSION 3, or 6 for fMP4;
- EXT-X-TARGETDURATION, which is hls_segment rounded up to whole seconds, or the length of the longest segment listed, rounded to the nearest second, when that is more;
- EXT-X-MEDIA-SEQUENCE;
- EXT-X-DISCONTINUITY-SEQUENCE, once a discontinuity has left the playlist;
- for each listed segment, an EXT-X-PROGRAM-DATE-TIME line, an EXTINF line with the segment's song after the comma, and a URL, such as ../hls/live/1796758415.aac.

For fMP4, an EXT-X-MAP line before the first segment, and before any segment whose initialization segment differs from the previous one's, names the initialization segment, such as ../hls/live/1796758415.mp4.
Unless hls_part is 0s, the media playlist also holds the parts and tags the section on low-latency HLS lists.

With the delivery directive _HLS_msn, a query parameter added after the session, the media playlist is held until it holds the whole segment of that media sequence number; with _HLS_part as well, until it holds that part of the segment, counted from 0, where a part number past a segment's last part stands for the first part of the next segment.
A request that resumes a session that had ended is answered at once.
The request is answered with 400 when _HLS_part comes without _HLS_msn, when either is not a number, when _HLS_msn is more than two segments ahead of the playlist, or when _HLS_part is more than three seconds of parts, or three parts if they are longer, ahead of the newest part.
It is answered with 503 when the playlist does not reach the segment or part within three target durations.
On a mount whose hls_part is 0s, the directives are ignored and the playlist is answered at once.

The answer is 404 when there is no such mount, when the mount has had no stream for longer than its playlist is long, when it has no segment yet, for about one segment's length after a source connects, when hls is false for the mount, and when the mount's stream cannot be served over HLS.
A session that an administrator or max_listener_duration ended less than a minute ago is answered with 403.
A request with a session the player may not keep, as the section on sessions and access describes, is answered with 302 to the media playlist of its new session.
Other methods than GET and HEAD are answered with 405.

## HEAD /{mount}/hls.m3u8

Answers like GET /{mount}/hls.m3u8 without a body.
Without a session it applies the access rules but starts no session.

## GET /{mount}/hls-rewind.m3u8

Answers like GET /{mount}/hls.m3u8, for the mount's rewind playlist, which the section on rewind describes.
The media playlist is named hls-rewind.m3u8 and lists every segment that hls_rewind covers, and its EXT-X-SERVER-CONTROL line also has CAN-SKIP-UNTIL, six target durations.

With the query parameter _HLS_skip=YES or _HLS_skip=v2, the answer is a playlist delta update: the segments followed by more than that of whole segments are left out, and an EXT-X-SKIP line gives their number in SKIPPED-SEGMENTS.
The parts of the segment being cut do not count toward it, since AVPlayer stops with an error when an update relies on them.
Its EXT-X-VERSION is 9.
A playlist too short to leave anything out is answered whole.

The answer is also 404 when the mount's hls_rewind is 0s.
A mount that has gone off the air still answers with its rewind playlist while it holds segments.

## HEAD /{mount}/hls-rewind.m3u8

Answers like GET /{mount}/hls-rewind.m3u8 without a body.
Without a session it applies the access rules but starts no session.

## GET /hls/{mount}/{seq}.{ext}

Answers with segment number seq of the mount, whose extension ext is mp3, aac or m4s, with its Content-Type and Content-Length and the Cache-Control described above.
With the extension mp4, answers with the fMP4 initialization segment named seq, the number of the first segment it was made for, with the Content-Type audio/mp4, for as long as a kept segment, or the one being cut, uses it.
A segment that is no longer kept, or was never cut, is answered with 404, as is a mount that does not exist.
On a mount whose access rules restrict listeners, a request without the session parameter of a live session of that mount is answered with 403.

For a part, the last element of the path is the segment's number, the part's number counted from 0, and the segment's extension, such as /hls/live/1796758415.2.aac; the part is answered with the same headers as a segment.
A request for the part the playlist's preload hint names is held until that part is cut.
A part that is no longer kept, or that was not cut and is not the hinted one, is answered with 404, as is a hinted part when the stream ends or three target durations pass before it is cut.

## HEAD /hls/{mount}/{seq}.{ext}

Answers like GET /hls/{mount}/{seq}.{ext} without a body, after the same wait for a hinted part.
