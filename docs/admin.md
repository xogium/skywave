<!--
SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
SPDX-License-Identifier: MIT
-->

# Administration endpoints

This page describes the HTTP endpoints that programs use to watch and manage Skywave: the JSON API, the endpoints that Icecast's tools use, and the health check.
To do the same by hand, use [the web admin](web-admin.md) or [the ctl command](ctl.md).

Other pages describe the other endpoints:

- [Metadata](metadata.md) describes those for metadata, cover art and the song log of a mount;
- [HLS](hls.md) describes those for HLS;
- [Public pages](public-pages.md) describes the pages for listeners;
- [Monitoring](monitoring.md#get-metrics) describes GET /metrics.

Any other path that is not a mount is answered with status 404.

## Credentials

The JSON API and the Icecast-compatible endpoints take a user name and password, sent in a Basic Authorization header.
Two kinds are accepted:

- The administrator's, set with admin.user and admin.password_hash in the [admin] table, which the [configuration reference](configuration.md) describes.
  They are accepted by every one of these endpoints.
- A mount's source user name and password, the ones a source streams with.
  They are accepted only by endpoints about that mount, which name it with the mount parameter.

When the user name sent is the administrator's, only the administrator's password is checked, even on an endpoint about a mount whose source user has the same name.
That source's title updates are then refused as wrong passwords, so give the two different names; skywave check says in a note when they are the same.
Passwords are checked the same way as sources', with the same limit on checks running at once, the same backoff after repeated failures, and the same remembered logins; [Repeated failed logins](security.md#repeated-failed-logins) describes them.

The pages of the web admin take no such header: they need the cookie of a session, which signing in opens.

When no admin.password_hash is set, endpoints that need the administrator answer 403 and log [SW-ADMIN-DISABLED](troubleshooting.md#sw-admin-disabled), and endpoints about a mount accept only its source credentials.

A request that a browser sends for a page of another site is refused with status 403 before its credentials are checked, when it could change something: on every endpoint that uses POST, and on /admin/metadata, /admin.cgi, /admin/killclient, /admin/killsource and /admin/moveclients.
Pages of the origins listed in server.trusted_origins may send them.
This refusal is plain text on every endpoint, not JSON or XML, and is logged as [SW-CROSS-SITE-REFUSED](troubleshooting.md#sw-cross-site-refused).
[Requests from other sites](security.md#requests-from-other-sites) explains why.

## The JSON API

The JSON API lives under /api/v1/, and is the one to use in programs and scripts.
Every response is a JSON object, sent with Content-Type application/json and Cache-Control no-store.
A refused or failed request is answered with an object whose error field is a sentence saying why, and usually one of these statuses; the sections of some endpoints add others:

- 400 when a required parameter is missing or invalid.
- 401, with a WWW-Authenticate header, when the request has no credentials or wrong ones.
  This is logged as [SW-ADMIN-AUTH-FAILED](troubleshooting.md#sw-admin-auth-failed).
- 403 when the endpoint needs the administrator and no admin.password_hash is set, or when a page of another site made a browser send the request, as [Credentials](#credentials) describes.
- 404 when the mount parameter names no mount, or a listener ID names no listener of the mount.
- 405, with an Allow header, when the request uses another method than the one the endpoint accepts; HEAD is accepted only by /health.
- 408 when a body sends nothing for server.request_body_timeout, or takes more than a minute in all.
- 409 when the mount has no source to act on.
- 429, with a Retry-After header, while the client's addresses are backed off after repeated failures.

Endpoints that read use GET and take their parameters in the query string.
Endpoints that act use POST and take their parameters in the query string or in a form-encoded body (application/x-www-form-urlencoded) of at most 64 KiB; they answer an object whose message field says what was done.
When the query string names the mount, the credentials are checked before the body is read, and a body that names another mount is answered with 400.

Times are in UTC in RFC 3339 format, uptime_seconds and connected_seconds are whole seconds, and other durations are given to the millisecond.
Addresses are given as host:port, with IPv6 addresses in brackets.

For example, with curl:

```sh
curl -u admin http://localhost:8000/api/v1/mounts
```

curl asks for the administrator's password, which keeps it out of the shell's history and the list of running processes, where a password on the command line would show.

## GET /api/v1/status

Describes the server.
It needs the administrator's credentials.
The object has these fields:

- version: the version of the running skywave binary, as skywave version prints it, or "(devel)" for one built outside a git checkout.
- started: when the server started.
- uptime_seconds: how long it has been running.
- listeners: how many listeners are connected across every mount.
- max_listeners: server.max_listeners.
- mounts: how many mounts exist, listed or created on the fly.

## GET /api/v1/mounts

Describes every mount, listed in [[mount]] tables or created on the fly, in order of path.
It needs the administrator's credentials.
The object has one field, mounts, a list of mount objects as GET /api/v1/mount describes them.

## GET /api/v1/mount

Describes one mount, named by the mount parameter, for example /api/v1/mount?mount=/live.
It accepts the administrator's credentials or the mount's source credentials.
The object has these fields:

- path: the mount's path.
- listed: true for a mount listed in a [[mount]] table, false for one a source created on the fly.
- fallback: the path of the mount's fallback, or an empty string.
- fallback_file: the name of the mount's fallback_file without its directory, or an empty string.
- midroll_files: the names of the mount's midroll_files without their directories, in the order they play.
- content_type: the type of the stream listeners receive, or an empty string when no stream is running.
- title: the newest title of that stream, or an empty string.
  A listener behind the newest audio may still be receiving an earlier title, as [Metadata](metadata.md) describes.
- source: the connected source, or null.
  Its fields are:

  - remote, the source's address;
  - user_agent, the User-Agent header it sent, or an empty string for an SRT source, which sends none;
  - content_type, the type it declared;
  - connected, when it connected, and connected_seconds, how long ago that was;
  - timing, described below;
  - dejitter, the source's de-jitter buffer, or null when the mount has no dejitter_buffer or the source's stream is passed through without splitting it into frames;
  - srt, the source's SRT link, or null for a source that does not stream over SRT.

  dejitter has three fields:

  - target_seconds, the mount's dejitter_buffer;
  - depth_seconds, the audio the buffer holds now, to the millisecond;
  - underruns, how many times it has run empty during the source's connection, each logged as [SW-SOURCE-UNDERRUN](troubleshooting.md#sw-source-underrun).

  The [configuration reference](configuration.md) describes the buffer.

  srt has six fields:

  - rtt_ms, the smoothed round-trip time in milliseconds;
  - latency_ms, how long SRT holds each packet, as the source and Skywave agreed;
  - packets_received, the data packets that arrived, resent ones included;
  - packets_lost, those found missing on arrival;
  - packets_retransmitted, those that arrived after being sent again;
  - packets_dropped, those thrown away on arrival, because they came too late to be played, had been received already or could not be decrypted; a packet that never arrives is not counted here.

  [Monitoring](monitoring.md) describes what they show.
- playing_fallback: true while listeners receive the fallback's stream or the fallback_file, which they may do while source is set too, until that source sends its first audio.
- playing_fallback_file: true while what they receive is the fallback_file.
- listeners: how many listeners are connected.
- max_listeners: the mount's max_listeners, 0 when only the server-wide limit applies.
- metadata_ext: the fields of the metadata listeners receive now, as GET /{mount}/metadata gives them in its metadata_ext field, described in [Metadata](metadata.md#get-mountmetadata); an empty object when there is none.
- media_seconds: the length of the audio the mount has played, counted from the frames of every source and fallback since the mount was made, to the millisecond.
  It keeps counting across a change of source, a switch to or from the fallback, and a time without a stream, which it does not count.
  Streams Skywave passes through without splitting them into frames add nothing.

The source's timing field describes how its audio has arrived against real time, as [Monitoring](monitoring.md) explains, updated once a second while audio arrives.
It is null for a stream Skywave passes through without splitting it into frames, and for the first second of a framed stream.
Its fields are:

- audio_seconds: the length of the audio received.
- speed: the audio received per second of real time since the first audio arrived, 1 for a source sending at real-time pace.
- burst_seconds: how far the audio is ahead of real time now, compared with the least it has been, and peak_burst_seconds, the most that has been.
- drift_ppm: the drift of the source's clock in parts per million, positive when it sends audio faster than real time, and jitter_ms, the spread of its arrival times in milliseconds.
  Both are null for about the first five minutes.
- silence_seconds: how long the source's latest audio has been digital silence without a break, as [Dead air from a source](monitoring.md#dead-air-from-a-source) explains; 0 when the latest audio is not silent, and always 0 for a format Skywave does not check, such as Opus.

## GET /api/v1/listeners

Lists the listeners connected to one mount, named by the mount parameter, in the order they connected.
It accepts the administrator's credentials or the mount's source credentials.
The object has two fields: mount, the mount's path, and listeners, a list of objects with these fields:

- id: the listener's ID, a number no other listener of this server has had since it started.
- remote: the listener's address.
- user_agent: the User-Agent header the listener sent.
- connected: when the listener connected, and connected_seconds, how long ago that was.
- bytes_sent: how many bytes have been written to the listener, ICY metadata and the response head included; for an HLS listener, only the segments and parts sent, as [How segments are made](hls.md#how-segments-are-made) describes.

## POST /api/v1/kick-listener

Disconnects one listener of a mount.
It accepts the administrator's credentials or the mount's source credentials.
The parameters are mount, the mount's path, and id, the listener's ID as GET /api/v1/listeners gives it.
The listener's connection is closed at once, and Skywave logs the request at info level and the disconnection as "A listener was disconnected by an administrator."
For an HLS listener, the session is ended instead, which is logged as "An HLS listener's session was ended by an administrator."
A player that reconnects is a new listener with a new ID.

For example:

```sh
curl -u admin -X POST 'http://localhost:8000/api/v1/kick-listener?mount=/live&id=12'
```

## POST /api/v1/kill-source

Disconnects the source of a mount, named by the mount parameter.
It accepts the administrator's credentials or the mount's source credentials.
The mount then behaves as when its source disconnects on its own: its listeners move to its fallback at once, or wait for a source to come back within its reconnect_grace and are then disconnected, as [Fallbacks](mounts-and-fallback.md#fallbacks) describes.
A source that reconnects is accepted as usual; to keep one out, change its password.
A relay, as [Relaying another server's stream](sources.md#relaying-another-servers-stream) describes, connects again after about a second, or after longer when it was disconnected several times in a row.
Skywave logs the request at info level and the disconnection as "The source was disconnected by an administrator."

## POST /api/v1/midroll

Plays the next of a mount's midroll_files in the place of its source's stream, for every listener; the mount parameter names the mount.
It accepts the administrator's credentials or the mount's source credentials.
The file starts with the next audio that the source sends, and the answer's message names the file and says how long it lasts.
[Mid-rolls](rolls.md#mid-rolls) describes what listeners receive.

It answers 409, with the reason in its error field, when the mount has no midroll_files, when no source's stream plays on it, when a mid-roll is already playing, or when none of the files matches the stream.
Skywave logs the request, the start of the file and its end at info level.

For example:

```sh
curl -u admin -X POST 'http://localhost:8000/api/v1/midroll?mount=/live'
```

## POST /api/v1/move-listeners

Moves the listeners of a mount to another mount without disconnecting them.
It accepts the administrator's credentials, or the source credentials of the mount the listeners leave when they are also the destination's source credentials, as when both mounts take theirs from [mount_defaults].
Moved listeners join the destination without passing its own access rules, so moving them into a mount with other source credentials needs the administrator; such a request is answered with 403.
The parameters are mount, the mount whose listeners move, and destination, the mount they move to.
[Mounts and listeners](mounts-and-fallback.md) describes what the two streams must have in common and what listeners receive at the switch.

The answer has the fields message, moved, how many listeners were moved, stayed, how many stayed because the destination reached its max_listeners, and stayed_hls, how many HLS listeners stayed, since an HLS session cannot switch mounts (see [Sessions and access](hls.md#sessions-and-access)).
A destination that is missing or the same as mount answers 400, and one that does not exist answers 404.
When the two mounts are not both playing streams that can continue each other, nobody is moved and the answer is 409, with the reason in its error field.
Skywave logs the move at info level, and each listener's switch.

For example:

```sh
curl -u admin -X POST 'http://localhost:8000/api/v1/move-listeners?mount=/live&destination=/backup'
```

## POST /api/v1/metadata

Sets the metadata of a mount's source, like POST /{mount}/metadata does.
It accepts the administrator's credentials or the mount's source credentials.
The parameters, in the query or a form-encoded body, are mount, the mount's path, and the fields of the metadata, all in UTF-8: song, the new title, which may be empty to clear it, and any others, such as artist, title and album.
[Metadata](metadata.md) describes the fields, their limits and how the song is made from artist and title when song is left out.

The metadata reaches listeners with the audio the source sends after it.
Setting the metadata the source already has changes nothing.

Skywave logs the new song and the number of other fields at info level, and answers with a message saying the metadata was updated, or an error:

- 400 for parameters that are not UTF-8 or an update Skywave refuses;
- 409 when the mount has no source;
- 413 when the names and values of the fields take more than 16384 bytes together; more than 32 fields, or a field that is not valid, are answered with 400.

## POST /api/v1/reload

Reloads the configuration file, as SIGHUP does, for the administrator.
It takes no parameters.
[Reloading the configuration](configuration.md#reloading-the-configuration) describes what a reload changes and how each key applies.

When the reload is applied, the answer has status 200 and the field message, then these lists of strings, each empty when nothing changed:

- mounts_added, mounts_listed, mounts_removed and mounts_kept: the mount paths that were added, became listed, were removed, or stayed with their old settings until their source leaves;
- buffer_pending: the mounts whose new buffer_size waits for their next stream;
- fallback_switched: the mounts without a source whose listeners switched to a changed fallback, fallback_file or fallback_file_title;
- listen_added and listen_removed: the addresses of server.listen and of the [[server.listener]] tables that were bound and closed; SRT addresses are not listed;
- restart_pending: the settings whose new values wait until Skywave next starts, such as "server.cache_dir" or "the latency of the SRT address 192.0.2.1:9000".

When the reload is rejected, nothing changes, and the answer has status 422 and the fields error, a sentence, and problems, a list holding each problem as a sentence: those of the file, or an address that could not be bound.
Each is also logged as [SW-RELOAD-REJECTED](troubleshooting.md#sw-reload-rejected).
Status 503 means the server could not attempt the reload, for example because it is shutting down.

For example:

```sh
curl -u admin -X POST http://localhost:8000/api/v1/reload
```

## GET /health

Answers status 200 with the object {"status": "ok"} while Skywave is running.
It needs no credentials, so monitoring systems and load balancers can use it.
Unlike the other endpoints, it also accepts HEAD, which is answered with the status alone.

## The Icecast-compatible endpoints

The Icecast-compatible endpoints under /admin/ answer the requests that Icecast-compatible sources and administration tools send, in the XML forms those tools read.
They accept only GET and take their parameters in the query string.

A refused or failed request is answered with an XML document, of type text/xml, holding an iceresponse element with a message element, a sentence saying why, and a return element of 0.
The statuses are those of the JSON API, listed above; a 401 is logged as [SW-ADMIN-AUTH-FAILED](troubleshooting.md#sw-admin-auth-failed), except on /admin/metadata, which logs [SW-METADATA-AUTH-FAILED](troubleshooting.md#sw-metadata-auth-failed).
Endpoints that act on a mount answer success in the same form, with a return element of 1.

The lists of mounts describe each mount that has a source, plays its fallback, or has listeners.
Mounts with none of these are left out.
Times since a connection are whole seconds, start times are in UTC, and addresses are given without their port.

## GET /admin/metadata

Sets the metadata of a mount, the way Icecast-compatible sources and tools such as Liquidsoap do, with the parameters RSAS added for extended metadata.
[Metadata](metadata.md) describes the fields and how listeners receive them.

The request is a GET with these query parameters:

- mount is the mount's path, such as /live, with its leading slash.
  It is required.
- mode must be updinfo.
  It is required.
- song is the new title.
  It is required, and may be empty to clear the title.
- url is optional and sets the artwork_url field.
  It must be an absolute http or https URL of at most 1024 bytes; any other is left out, and the title is set without it.
- json is optional and holds a JSON object of other fields, such as {"artist": "Example Artist", "album": "Example Album"}, at most 16384 bytes, as [Metadata](metadata.md) describes.
  A song in it is replaced by the song parameter.
- charset is optional and names the character set of song, url and json.
  UTF-8, ISO-8859-1 and windows-1252 are accepted, in any letter case, as are utf8, latin1, latin-1 and cp1252.
  Without it, song is read as UTF-8, or as windows-1252 if it is not valid UTF-8, as some older encoders send.
  UTF-8 that was only cut in the middle of its last character loses that character instead.

Text labeled ISO-8859-1, latin1 or latin-1 is read as windows-1252, the way the WHATWG Encoding Standard treats the iso-8859-1 label, because encoders that say Latin-1 usually send their system's windows-1252 text.
The two differ only in the bytes 0x80 to 0x9F, which windows-1252 uses for characters such as curly quotation marks, dashes, the ellipsis and the euro sign.
The five bytes in that range that windows-1252 leaves undefined, 0x81, 0x8D, 0x8F, 0x90 and 0x9D, become control characters, which Skywave then turns into spaces like any other control character.

The request must carry, in a Basic Authorization header, either the administrator's user name and password, from the [admin] table, or the mount's source user name and password: the same credentials a source uses to stream to that mount.
A source that stays connected while a reload changes them can keep using those it connected with, as [Changing a source password](security.md#changing-a-source-password) describes.
When the user name is the administrator's, only the administrator's password is checked.
Passwords are checked the same way as a source's, as [Securing a server](security.md) describes.
An update with the same credentials as a successful check in the last 15 minutes is accepted without checking the password with argon2id again, as encoders send one with every song change.

The title belongs to the source currently streaming to the mount, and applies to the audio it sends from then on: listeners receive it together with that audio, as [Metadata](metadata.md) describes.
Another source's stream starts without a title, so a new source has none until it sends one.
While the mount waits for a source to come back, within its reconnect_grace, listeners keep the last title, but it cannot be changed, since no source is streaming.

Skywave answers with an XML document of type text/xml, in the form Icecast-compatible tools read: an iceresponse element holding a message element, a sentence saying what happened, and a return element, 1 when the title was set and 0 otherwise.
The status is one of these:

- 200 when the metadata was set.
  The message is "The metadata was updated.", or, when the url or an artwork_url in json was left out, says so and why.
  Setting the metadata the mount already has changes nothing for listeners.
- 400 when mount, mode or song is missing, mode is not updinfo, charset names a character set Skywave does not support, or json is not a JSON object of fields Skywave accepts.
  The message says which.
- 413 when json takes more than 16384 bytes.
- 401, with a WWW-Authenticate header, when the request has no credentials or wrong ones.
  This is logged as [SW-METADATA-AUTH-FAILED](troubleshooting.md#sw-metadata-auth-failed).
- 429, with a Retry-After header giving the seconds to wait, when too many wrong user names or passwords came from the client's address, as [Repeated failed logins](security.md#repeated-failed-logins) describes.
  The password is not checked.
  The start of the backoff is logged once as [SW-AUTH-BACKOFF](troubleshooting.md#sw-auth-backoff).
- 404 when no mount exists at that path.
- 405, with an Allow header, for any method other than GET.
- 409 when the mount exists but no source is streaming to it, so there is no title to set.

Every refusal other than 401, 405 and 429 is logged as [SW-METADATA-REFUSED](troubleshooting.md#sw-metadata-refused), except that of a request sent for a page of another site, which is logged as [SW-CROSS-SITE-REFUSED](troubleshooting.md#sw-cross-site-refused).
An update made without its image is logged as [SW-METADATA-ART-LEFT-OUT](troubleshooting.md#sw-metadata-art-left-out).
A successful update is logged at info level with the new song, the number of other fields, and in icy_left_out the ICY fields left out because the block would be too large, as [ICY metadata](metadata.md#icy-metadata) describes.

For example, with curl:

```sh
curl -u source 'http://localhost:8000/admin/metadata?mount=/live&mode=updinfo&song=Artist%20-%20Title'
```

curl asks for the mount's source password.
The title must be URL-encoded; curl --get with --data-urlencode song=... does this for you.
With extended fields:

```sh
curl -u source --get http://localhost:8000/admin/metadata --data-urlencode mount=/live --data-urlencode mode=updinfo \
  --data-urlencode "song=Example Artist - Example Song" --data-urlencode url=https://example.com/cover.jpg \
  --data-urlencode 'json={"artist": "Example Artist", "title": "Example Song", "year": "1997"}'
```

## GET /admin.cgi

Sets the title of a Shoutcast source's mount, the way Shoutcast encoders do: they send this request to the port they were given, one below the port of the Shoutcast address they stream to, which [Shoutcast sources](sources.md#shoutcast-sources) describes.

The request is a GET with these query parameters:

- mode must be updinfo.
  It is required.
- pass holds the credentials: the mount's source password, or a user name and a password joined by a colon, where the user name is the mount's source_user or the administrator's.
  It is required.
- song is the new title.
  It is required, and may be empty to clear the title.
  It is read as UTF-8, or as windows-1252 if it is not valid UTF-8.
- sid is optional and gives the stream ID, from 1 to 65535.

With sid, the title is for the [[mount]] whose shoutcast_id is sid.
Without it, or with sid 1 when no mount has that stream ID, it is for the shoutcast_mount of the Shoutcast address whose port is one more than the port the request arrived on, or, when no address has that port, for the shoutcast_mount that every Shoutcast address shares.
Other parameters are ignored.

Passwords are checked as for /admin/metadata, and the title applies the same way.
Skywave answers in the same form as /admin/metadata, with the same statuses, except that a missing pass parameter gets 401 and a stream ID or address with no mount gets 404.
Refusals are logged as [SW-METADATA-AUTH-FAILED](troubleshooting.md#sw-metadata-auth-failed) and [SW-METADATA-REFUSED](troubleshooting.md#sw-metadata-refused).

The password travels in the URL, so anyone who can see the request, in the network or in a proxy's logs, can read it; Skywave never logs it.

## GET /admin/listmounts

Lists the mounts, for the administrator.
The answer is an icestats element holding a source element per mount, whose mount attribute is the mount's path.
Each source element holds:

- fallback: the path of the mount's fallback, or nothing.
- listeners: how many listeners are connected.
- Connected: how long the mount's source has been connected, or 0 without a source.
- content-type: the type of the stream listeners receive.

For example:

```sh
curl -u admin http://localhost:8000/admin/listmounts
```

## GET /admin/listclients

Lists the listeners of the mount named by the mount parameter, for the administrator or the mount's source.
Any mount can be named, including one without a source.
The answer is an icestats element holding one source element, whose mount attribute is the mount's path.
It holds a Listeners element with the number of listeners, then a listener element per listener, in the order they connected, each holding:

- IP: the listener's address.
- UserAgent: the User-Agent header it sent.
- Connected: how long it has been connected.
- ID: its ID, which /admin/killclient takes, the same as the JSON API's.

For example:

```sh
curl -u admin 'http://localhost:8000/admin/listclients?mount=/live'
```

## GET /admin/stats

Describes the server and its mounts, for the administrator.
The answer is an icestats element holding:

- host: the host name the request was sent to, from its Host header.
- listeners: how many listeners are connected across every mount.
- server_id: Skywave followed by its version.
- server_start: when Skywave started, in the form Mon, 02 Jan 2006 15:04:05 +0000.
- server_start_iso8601: the same time, in the form 2006-01-02T15:04:05+0000.
- sources: how many mounts have a source.
- a source element per mount, whose mount attribute is the mount's path.

Each source element holds:

- listeners: how many listeners are connected.
- listenurl: the URL of the mount, built from the address the request was sent to.
- max_listeners: the mount's max_listeners, or unlimited.
- server_type: the type of the stream listeners receive.
- source_ip and user_agent: the address and User-Agent header of the mount's source.
- stream_start and stream_start_iso8601: when the source connected, in the forms server_start uses.
- title: the newest title of the stream.

Elements without a value, such as those about the source of a mount playing its fallback, are left out.

## GET /admin/stats.xml

The same as GET /admin/stats.

## GET /admin/killclient

Disconnects one listener, like POST /api/v1/kick-listener, for the administrator or the mount's source.
The parameters are mount, the mount's path, and id, the listener's ID as /admin/listclients lists it.
A listener ID that is not a number is answered with 400, and one the mount has no listener with with 404.

## GET /admin/killsource

Disconnects the source of the mount named by the mount parameter, like POST /api/v1/kill-source, for the administrator or the mount's source.
A mount without a source is answered with 409.

## GET /admin/moveclients

Moves the listeners of the mount named by the mount parameter to the mount named by the destination parameter, like POST /api/v1/move-listeners and under the same rules, which [Moving listeners to another mount](mounts-and-fallback.md#moving-listeners-to-another-mount) describes.
It is allowed for the administrator, or for the source of the mount they leave when its credentials are also the destination's source credentials; otherwise the answer is 403.
The message says how many listeners moved, how many stayed because the destination reached its max_listeners, and how many HLS listeners stayed, since an HLS session cannot switch mounts.

A destination that is missing or the same as mount is answered with 400, and one that does not exist with 404.
When the two mounts are not both playing streams that can continue each other, nobody is moved and the answer is 409, with the reason in its message.

For example:

```sh
curl -u admin 'http://localhost:8000/admin/moveclients?mount=/live&destination=/backup'
```

## GET /status-json.xsl

Describes the server and its mounts in JSON, the way web players and station widgets written for Icecast read it.
It needs no credentials.
The answer, of type application/json, carries the header Access-Control-Allow-Origin: * so that pages on other sites can read it.

The answer is an object with one field, icestats, an object holding:

- host, server_id, server_start and server_start_iso8601, as /admin/stats gives them, except that server_id is Skywave alone, without the version.
- source, describing the mounts that have a source, play their fallback, or have listeners, and that may have a public page: a mount with public_page = false, or whose listeners must sign in, with listener_users_file, listener_url_key_file or listener_webhook_url, is left out.
  So is a mount whose listener_allow_from or listener_deny_from refuses the client's address, as its public page and metadata are.
  With one such mount, source is an object; with several, it is a list of objects in order of path; with none, source is left out.
  Players written for Icecast expect these three shapes.

Each object describing a mount holds listeners, listenurl, server_type, stream_start, stream_start_iso8601 and title, as /admin/stats gives them.
Fields without a value are left out.

The mount parameter limits the answer to that mount, whose source is then an object, or is left out when no such mount is described.
For example:

```sh
curl 'http://localhost:8000/status-json.xsl?mount=/live'
```

## Requests of the web admin

The sections from here on describe the requests that the pages of [the web admin](web-admin.md) and their script make.
They are listed for completeness, and for those who filter requests in a proxy: they need the cookie of a session and answer with pages, so programs should use the JSON API instead.

## GET /admin

Redirects with status 301 to /admin/.

## GET /admin/

The overview.
For the administrator it shows the server's listeners against server.max_listeners, its number of mounts, how long it has been running, when it started and its version, and a card for each mount.
For a source user it shows the card of that user's mount.
A mount's card links to its page and says whether the mount is live, plays its fallback or its fallback_file, or is off air, what it plays, its listeners against its max_listeners, its format and how long its source has been connected.

Without a session, this and every other page redirects with status 303 to the sign-in page, which returns to the page asked for after signing in.

## GET /admin/mount

The page of the mount named by the mount parameter, for example /admin/mount?mount=/live.
It shows:

- what the mount plays now, with its cover art and extended metadata fields;
- its listeners, format, fallback, fallback_file and midroll_files if it has any, the audio it has published and whether the configuration lists it;
- its source's address, software, format and connection time, with the source's timing, including how long its latest audio has been digital silence, and its de-jitter buffer and SRT link when it has them;
- a table of its listeners with their ID, address, player, connection time and the data sent to them;
- unless its song_log is 0s, a table of the songs it played, newest first, with their artist, start and length.

The table of songs has the newest 10 and a link to all of them, which the query songs=all gives.
While the figures are updated, a song that is no longer among the newest stays at the end until the page is loaded again.
The length of the song that plays is the one its source declared, if any.

It answers 400 without a mount parameter, 404 when the parameter names no mount, and 403 when a source user asks for another mount than its own.

The page also holds the mount's forms: a Disconnect button for each listener and one for the source; while the mount has a source and midroll_files, a button that plays the next of them; for the administrator, when the mount has listeners and other mounts exist, a choice of mount to move every listener to; and, while the mount has a source, the metadata form.

## POST /admin/mount/kick

Disconnects a listener of the mount the mount parameter in the query string names, for example /admin/mount/kick?mount=/live, with the form field id holding the listener's ID.
Without the form field confirm set to yes, it answers with a page that asks whether to disconnect that listener, giving its address and player.
With it, it disconnects the listener, logs it as POST /api/v1/kick-listener does, and redirects with status 303 to the mount's page, which says that the listener was disconnected, or that it was no longer connected.

The actions on a mount answer 403 when a source user acts on another mount than its own, and 404 when the mount parameter names no mount.
Without a session they redirect with status 303 to the sign-in page.
Their form bodies may take at most 16 KiB, except the metadata form's.

## POST /admin/mount/kill-source

Disconnects the source of the mount the mount parameter names.
Without the form field confirm set to yes, it answers with a page that asks first, giving the source's address and, for a mount with a fallback or a fallback_file, what listeners hear until a source returns.
With it, it disconnects the source and redirects with status 303 to the mount's page, which says that the source was disconnected, or that the mount had none.

## POST /admin/mount/midroll

Plays the next mid-roll file of the mount the mount parameter names, as POST /api/v1/midroll does.
It redirects with status 303 to the mount's page, which names the file and says how long it lasts, or says why none was started.

## POST /admin/mount/move

Moves every listener of the mount the mount parameter names to the mount the form field destination names, without disconnecting them, as POST /api/v1/move-listeners does.
Only the administrator may move listeners; a source user is answered with 403.
It redirects with status 303 to the mount's page, which says how many listeners moved and how many stayed and why, or why none could move, for example because the destination is not playing a stream.

## POST /admin/mount/metadata

Sets the metadata of the mount the mount parameter names, from a multipart/form-data or form-encoded body of at most 16 MiB, as POST /{mount}/metadata does, with the fields song, artist, title, album, year, genre, label, isrc, duration and artwork_url, and the cover art file in the part named art; [Metadata](metadata.md#post-mountmetadata) describes each.
The update replaces all of the mount's metadata.
Fields left empty are left out, as is the art part when no file was chosen; an empty song is made from the artist and title.
A file sent as art is stored and named by artwork_url, in place of any address typed in that field.
It redirects with status 303 to the mount's page, which says that the metadata was updated, or why not: no song, artist or title, no source, fields that are too large, or a field name that is not valid.
Cover art or an artwork_url that cannot be used is left out, as [Metadata](metadata.md#post-mountmetadata) describes, and the page says so.
When the metadata was not updated, or was without its cover art, the form on that page holds what was sent, except the file.
Refusals are logged as [SW-METADATA-REFUSED](troubleshooting.md#sw-metadata-refused).

## POST /admin/mount/reset-two-step

Turns off the TOTP and removes the security keys and passkeys of the source user of the mount the mount parameter names, for the administrator only; a source user is answered with 403.
Without the form field confirm set to yes, it answers with a page that asks first.
With it, it removes them from state.json, logs it at info level, and redirects with status 303 to the mount's page, which says that the second step is off, or that the source user had none.
The mount's page shows the form only while server.state_dir is set and the source user has TOTP or a key.

## POST /admin/reload

Reloads the configuration file, as SIGHUP and POST /api/v1/reload do, for the administrator only; a source user is answered with 403.
It redirects with status 303 to the overview, which lists what the reload changed, or says that the running configuration stays in effect and lists every problem that rejected the reload.

## GET /admin/config

What the configuration file holds, with links to change it, for the administrator only; [Changing the configuration](web-admin.md#changing-the-configuration) describes it.
This and the other configuration pages read the file anew for each request.
They answer 403 to a source user, 404 when the server was started without a configuration file or the address names nothing in it, and 409 when the file has problems.

## GET /admin/config/edit

The form with the settings of one table, which the query string names with table: mount, mount_defaults, server, server.listener, server.srt, tls.certificate or event_webhook.
For those that the file can have several of, index gives which one, counted from 1 in the file's order; a mount can be named with path instead, as in /admin/config/edit?table=mount&path=/live.
The query level=advanced gives the advanced settings.

## POST /admin/config/edit

Takes the form of GET /admin/config/edit, with the same query string, each setting under its full name in the [configuration reference](configuration.md), such as mount.path, and the version of the file the form was made from in the field version.
A setting that the form does not send stays as it is, and one sent empty is removed from the file.
Source passwords are the exception: the field named after the hash, such as mount.source_password_hash, takes the new password itself, not a hash, and changes nothing when it is empty; setting mount.source_password_hash.clear to yes removes a mount's own password.
It answers 422 with the form and its problems when a value cannot be used or nothing was changed, and otherwise with a page that lists the changes.
With the field confirm set to yes and the administrator's password in the field password, it saves the changes, reloads, and redirects with status 303 to the Configuration page, which says what was done or why nothing was, for example because the file changed after the form was made.
A wrong password is answered with 401, and after repeated failures with 429, as for the JSON API, and is logged as [SW-ADMIN-AUTH-FAILED](troubleshooting.md#sw-admin-auth-failed).
It answers 403 when the configuration cannot be changed in the web admin.
The body may take at most 256 KiB, as for the other forms of the configuration pages.

## GET /admin/config/add

The form for a new table of the kind that table names in the query string: mount, server.listener, server.srt, tls.certificate or event_webhook.
For a mount, path fills in its path.

## POST /admin/config/add

Takes the form of GET /admin/config/add as POST /admin/config/edit does, and adds the table at the end of the others of its kind.

## GET /admin/config/remove

Asks whether to remove the table that the query string names as for GET /admin/config/edit.

## POST /admin/config/remove

Removes that table, with the fields version, confirm and password as for POST /admin/config/edit.

## GET /admin/sign-in

The sign-in form, with the fields User name, Password and Mount, and, while keys can be used, a button that signs in with a passkey.
A next parameter names the page of the web admin to go to after signing in; anything else, such as an address on another site, is ignored in favour of the overview.
With an open session it redirects with status 303 to that page.

## POST /admin/sign-in

Signs in with the form's fields user, password, mount and next, sent form-encoded in a body of at most 16 KiB.
On success it sets the session cookie and redirects with status 303 to the page next names.
When the user has TOTP or a key, it instead opens a session that waits for a second step, with a cookie that lasts ten minutes, and redirects to /admin/sign-in/code; when admin.require_two_step is set and the administrator has neither, it redirects to /admin/totp, and that session may use only /admin/totp and /admin/keys.
Otherwise it shows the form again, with the user name and mount filled in but never the password, and a sentence saying why: status 401 for a wrong user name or password or a mount that does not exist, 403 when the mount field is empty and no admin.password_hash is set, and 429 with a Retry-After header while the client's addresses are backed off.
A body that sends nothing for server.request_body_timeout, or takes more than a minute in all, is answered with 408.

## POST /admin/sign-out

Ends the session, clears the cookie, and redirects with status 303 to the sign-in page, which says that the user has signed out.
It also ends a session that waits for a second step.

## GET /admin/sign-in/code

The page that asks for a second step after a right password: the field Code when the user has TOTP, and a button that uses a security key when the user has a key.
Only a session that waits for a second step can open it; a signed-in session is redirected to the overview, a session that must set up a second step to /admin/totp, and any other request to the sign-in page.

## POST /admin/sign-in/code

Checks the form field code, form-encoded in a body of at most 16 KiB, as a code from the authenticator app or as a recovery code.
When it is right, it ends the waiting session, opens a signed-in one with a new token and cookie, and redirects with status 303 to the page the sign-in form named.
A wrong code answers the page again with status 401 and a sentence saying so; the fifth in a row locks the account's codes and ends the waiting session.
While the client's addresses are backed off, or the account's codes are locked, it answers 429 with a Retry-After header, without checking the code.
It looks again once the body has arrived, and also answers 429 when other codes for the account being checked at that moment would already make five; a right code whose waiting session ended meanwhile, because the account locked or the session expired, does not sign in.
When TOTP was turned off since the password was given, any code signs in, unless the user has a key, which is then answered with 409.

## GET /admin/totp

The Authenticator app page for the signed-in user: while TOTP is off, a new secret as a link, a QR code and a key, with a form to confirm it; while it is on, the forms that make new recovery codes and turn TOTP off.
Without server.state_dir it says that TOTP needs it.

## POST /admin/totp/on

Turns TOTP on with the secret the page offered, when the form field code is the code the app shows for it now.
It answers with a page that shows the ten recovery codes, once, and a link on: to the Authenticator app page, or for an administrator made to set TOTP up, to the page the sign-in form named, with a new signed-in session.
A user whose only second steps are keys must first confirm one of them with POST /admin/keys/confirm; without that, the page is answered again with status 403.
A wrong code answers the page again with status 422, a secret offered more than ten minutes ago with 409 and a new one, and a request without server.state_dir with 409.

## POST /admin/totp/recovery-codes

Replaces the recovery codes with ten new ones, when the form field code is a right code from the app or a recovery code, and answers with a page that shows them once.
A wrong code answers the Authenticator app page again with status 401, and counts as on the code page.

## POST /admin/totp/off

Turns TOTP off, when the form field code is a right code from the app or a recovery code, and redirects with status 303 to the Authenticator app page.
For the administrator while admin.require_two_step is set and no key is left, it changes nothing and the page says why.
A wrong code answers as for new recovery codes.

## GET /admin/keys

The Security keys page for the signed-in user, or for an administrator made to set up a second step: the user's keys, each with its kind, when it was added and last used, and a form that removes it, then the form that adds a key.
Without server.state_dir, or without a server.public_url that allows keys, it says what is missing.

## POST /admin/keys/begin

Starts adding a key, for the script of the Security keys page.
It takes a JSON body of at most 64 KiB, with Content-Type application/json, holding password, the user's password, code, a code from the authenticator app or a recovery code when the user has TOTP, and passkey, true to add a passkey.
It answers with a JSON object holding ceremony, an ID to send back, and options, to give to navigator.credentials.create.
A user whose only second steps are keys gets 403 unless the session confirmed one of them with POST /admin/keys/confirm in the last 5 minutes and has not added or removed a key or added TOTP with that confirmation yet.
A wrong password or code answers 401 with a JSON object whose error field says why, and counts as on the sign-in form, and 429 is answered while the client's addresses are backed off or the account is locked; a user with 20 keys gets 409, and so does a request while keys cannot be used.
Like the other key endpoints, it answers 415 to a body that is not JSON, which a form on another site cannot send, and 401 without a session.

## POST /admin/keys/add

Finishes adding a key, with a JSON body holding ceremony, name, and credential, the browser's answer as the toJSON method of PublicKeyCredential writes it.
When the key is right, it is stored, logged at info level with its name, and the answer is a JSON object whose next field names the page to open: the Security keys page, or for an administrator made to set up a second step, the page the sign-in form named, with a new signed-in session.
A name that is empty, longer than 64 bytes or holds a line break answers 422, as does an answer the key did not sign right; a ceremony that is unknown, expired, already used or started by another session answers 409.

## POST /admin/keys/confirm/begin

Starts confirming one of the signed-in user's keys, for the script of the Security keys and Authenticator app pages, with an empty JSON object as the body.
It answers as POST /admin/keys/begin does, with options for navigator.credentials.get listing the user's keys, 409 when the user has none, or 429 with a Retry-After header while the client's addresses are backed off or the account is locked.

## POST /admin/keys/confirm

Finishes confirming a key, with a JSON body holding ceremony and credential.
When the key is right, the session may add one key, remove one or turn TOTP on within the next 5 minutes, and the answer is an empty JSON object, after which the script reloads the page.
A key that is not accepted answers 401 and counts toward the account's lock, as a wrong code would.

## POST /admin/keys/remove

Removes the key the form field id names, after a page that asks first unless confirm is yes, and redirects with status 303 to the Security keys page.
The form field password must then hold the user's password, and code a code from the authenticator app or a recovery code when the user has TOTP; a wrong one answers with that page again, with status 401, and counts as on the sign-in form.
A user whose only second steps are keys must first confirm one of them with POST /admin/keys/confirm; without that, nothing is removed and the Security keys page says so.
For the administrator while admin.require_two_step is set, it does not remove the last key while TOTP is off.

## POST /admin/sign-in/key/begin

Starts the second step with a key, for a session that waits for one, with an empty JSON object as the body.
It answers as POST /admin/keys/begin does, with options for navigator.credentials.get listing the user's keys, or 429 with a Retry-After header while the client's addresses are backed off or the account is locked.

## POST /admin/sign-in/key

Finishes the second step, with a JSON body holding ceremony and credential.
When the key is right, it ends the waiting session, opens a signed-in one with a new token and cookie, and answers with a JSON object whose next field names the page the sign-in form named.
A key that is not accepted answers 401, as a wrong code would.

## POST /admin/sign-in/passkey/begin

Starts a sign-in with a passkey alone, for anyone, with an empty JSON object as the body.
It answers with a ceremony and options for navigator.credentials.get that list no keys, so that the browser offers every passkey it has for the host, or 429 while the client's addresses are backed off.
One address may have at most 16 such ceremonies waiting; starting another ends its oldest, whose sign-in then answers 409.

## POST /admin/sign-in/passkey

Finishes a sign-in with a passkey, with a JSON body holding ceremony, credential and next, the page to go to, which is checked as on the sign-in form.
When the passkey belongs to an account that can sign in, it opens a signed-in session for it and answers with a JSON object whose next field names that page.
A security key added for the second step only, a passkey that did not check its owner, and one no account has, answer 401.

## GET /admin/skywave.css

The pages' stylesheet.
The pages link it with a v parameter that changes whenever the stylesheet does; such a request may be cached for a year, and any other is revalidated.

## GET /admin/logo.svg

Skywave's logo, an SVG image, which the pages show at their top and give to the browser as their icon.
The pages link it with a v parameter, as they do the stylesheet, and it is cached in the same way.

## GET /admin/skywave.js

The pages' script, which moves the focus to the result of an action, runs the updates of the figures that [Updating the figures](web-admin.md#updating-the-figures) describes, adds and uses security keys and passkeys, and runs the player of the public pages and keeps their list of songs up to date, as [Public pages](public-pages.md) describes.
The pages work without it, except for keys.
It is cached like the stylesheet, and is loaded by the pages for a signed-in user, the public pages, the sign-in page while passkeys can be used, and the second step page of a user with a key.
