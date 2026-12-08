<!--
SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
SPDX-License-Identifier: MIT
-->

# HLS

Skywave serves each mount's stream over HTTP Live Streaming (HLS, RFC 8216) as well as over a classic HTTP connection. A player loads the mount's playlist at /{mount}/hls.m3u8, for example http://radio.example.com:8000/live/hls.m3u8, and then fetches the stream a few seconds at a time as segments. Players that only speak HLS, such as Safari on iOS, can play a mount this way, and since each request stands on its own, a listener whose network changes keeps playing.

HLS is on for every mount by default. The mount setting hls turns it off, and hls_segment and hls_window set the length of the segments and how many a playlist lists; see docs/configuration.md.

## Formats

MP3 (audio/mpeg) and AAC in ADTS (audio/aac and audio/aacp) streams are served over HLS as packed audio: each segment is a run of whole frames of the source's own stream, never transcoded, preceded by an ID3 tag that holds the timestamp of its first sample, as RFC 8216 section 3.4 requires. Segments are served with the Content-Type audio/mpeg and the extension .mp3, or audio/aac and .aac.

Ogg, native FLAC and streams Skywave passes through without splitting them into frames cannot be served over HLS yet: the playlist of a mount playing one is answered with status 404 and a sentence naming the stream's Content-Type.

## How segments are made

Skywave cuts a mount's stream into segments once, as its audio arrives, and every HLS listener of the mount receives the same segments. A segment holds whole frames and is never longer than hls_segment, 4 seconds by default: Skywave ends a segment before the frame that would make it longer. Segment lengths and timestamps come from the number of samples in the frames, not from the clock, so they stay exact however unevenly the source sends.

Each segment is numbered one higher than the one before it. The first segment a mount cuts is numbered with the time Skywave started, in seconds since 1970-01-01 UTC, so that numbers keep rising when Skywave restarts and a player or cache never mistakes a new segment for an old one with the same number.

A playlist lists the newest hls_window segments, 10 by default. Skywave keeps twice that many more segments, plus one, after they leave the playlist, so a player that loaded an older copy of the playlist can still fetch every segment it listed. Segments are held in memory only; at 128 kbit/s with the default settings, a mount's 31 segments take about 2 MB.

When a mount's stream ends, the segment being cut is finished and the playlist keeps the segments it has. The first segment of the next stream, from the same source reconnecting, another source or a stream that replaces it, is marked with EXT-X-DISCONTINUITY, so that players reset their decoder there.

## Sessions and access

Each player that loads a mount's playlist is a listener of that mount, as a player of the classic stream is, from its first request until it stops asking. The first request for /{mount}/hls.m3u8 goes through the mount's access rules: the address lists, then a login, a signed link or the mount's webhook, as for the classic stream (see docs/security.md), and the listener limits, server.max_listeners and the mount's max_listeners, answering 503 when one is reached. A player that is let in gets a session: Skywave answers with a short playlist that names the media playlist at hls.m3u8 with the request's query and a session parameter added, such as hls.m3u8?session=BVJJRF624ZX2V2J3HZBOFXFMEO, and the player reloads that URL from then on.

A session is counted and listed like any other listener: in the JSON API, /admin/listclients, /status-json.xsl and /metrics, with the player's address and user agent and the bytes of the segments it fetched. A mount's webhook is asked once per session with listener_add and told listener_remove when the session ends, not at every request.

A session ends when no request has used it for three times the playlist's target duration, at least 10 seconds, when an administrator disconnects it, or when the time a webhook allowed it passes. A player that comes back with the session of an ended session goes through the access rules again and, if it is let in, continues under the same session. An administrator's disconnection is final for a minute: requests that use the session are refused with status 403 in that time. A session is not moved by /admin/moveclients or the JSON API's move-listeners, since its playlist names its mount; the answer says how many stayed for that reason, in stayed_hls in the JSON API.

On a mount whose access rules restrict listeners, with listener_users_file, listener_url_key_file or listener_webhook_url, the segment URLs in the playlist carry the session too, and a segment request without a live session of that mount is refused with status 403. On a mount without them, segment URLs carry nothing, so caches and content delivery networks can share segments between listeners. The address lists apply to every request.

## Caching

The playlist that starts a session holds that session, so it is sent with Cache-Control: no-store. Media playlists are sent with max-age=1, and private on a mount whose access rules restrict listeners. Segments never change once cut and are sent with a max-age of the time they are kept for, 84 seconds with the default settings: public on a mount without access rules, private on one with them.

## Players

Skywave's interoperability tests play its HLS streams with AVPlayer, the player of Safari and iOS, on macOS, and with GStreamer's playbin on Linux, and check the playlists and segments against RFC 8216.

## GET /{mount}/hls.m3u8

Without a session, or with one that has ended, applies the mount's access rules and listener limits, starts a session, and answers with a playlist that names the session's media playlist, with Content-Type application/vnd.apple.mpegurl. Its EXT-X-STREAM-INF line gives the peak bit rate of the listed segments as BANDWIDTH and the codec as CODECS. With a live session of the mount in the session parameter, answers with the media playlist: EXT-X-VERSION 3, EXT-X-TARGETDURATION, which is hls_segment rounded up to whole seconds, EXT-X-MEDIA-SEQUENCE, EXT-X-DISCONTINUITY-SEQUENCE once a discontinuity has left the playlist, and one EXTINF line and URL per listed segment, such as ../hls/live/1796758415.aac.

The answer is 404 when there is no such mount, when the mount has no source and no segments, when it has no segment yet, for about one segment's length after a source connects, when hls is false for the mount, and when the mount's stream cannot be served over HLS. A session that an administrator disconnected less than a minute ago is answered with 403. Other methods than GET and HEAD are answered with 405.

## HEAD /{mount}/hls.m3u8

Answers like GET /{mount}/hls.m3u8 without a body. Without a session it applies the access rules but starts no session.

## GET /hls/{mount}/{seq}.{ext}

Answers with segment number seq of the mount, whose extension ext is mp3 or aac, with its Content-Type and Content-Length and the Cache-Control described above. A segment that is no longer kept, or was never cut, is answered with 404, as is a mount that does not exist. On a mount whose access rules restrict listeners, a request without the session parameter of a live session of that mount is answered with 403.

## HEAD /hls/{mount}/{seq}.{ext}

Answers like GET /hls/{mount}/{seq}.{ext} without a body.
