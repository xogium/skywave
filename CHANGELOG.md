<!--
SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
SPDX-License-Identifier: MIT
-->

# Changelog

All notable changes to Skywave are recorded here.
Releases follow semantic versioning.

## Unreleased

### Added

- The skywave command, with a help subcommand that lists the available subcommands.
  Exit status 2 reports an invalid command line.
- skywave check validates a TOML configuration file and reports every problem in it with its file, line and column.
  Unknown keys are errors.
- The [server] table with listen, shutdown_timeout, read_header_timeout and max_header_bytes.
  By default Skywave listens on port 8000 of every IPv4 and every IPv6 address.
  See docs/configuration.md.
- Requests that a page of another site makes a browser send are refused with status 403 and logged as SW-CROSS-SITE-REFUSED when they could change something: every method but GET, HEAD and OPTIONS, and the /admin/ actions that use GET.
  server.trusted_origins lists the origins of pages that may.
  See docs/security.md.
- server.request_body_timeout bounds how long the body of a JSON API, /admin or metadata request may go without sending anything, 10 seconds by default; such a body must also arrive within a minute in all, and is otherwise answered with 408.
  A request refused before its body is read is answered at once and its connection closed.
  See docs/configuration.md.
- skywave serve listens on every address in server.listen, answers requests it does not serve with status 404, and shuts down gracefully on SIGINT or SIGTERM within server.shutdown_timeout.
  A second signal stops it immediately.
  See docs/installation.md.
- Readable text logs on standard error, with message IDs on every warning and error.
  See docs/monitoring.md and docs/troubleshooting.md.
- The [log] table: log.level selects the least severe level written, and log.format selects the text format or JSON lines.
  See docs/configuration.md and docs/monitoring.md.
- skywave hash-password reads a password from standard input and prints an argon2id hash in PHC string format.
  The -memory, -time and -threads flags set the hash's costs, which default to 64 MiB, 3 passes and 4 lanes.
  See docs/security.md.
- The [mount_defaults] table holds the settings every mount uses, including the source user name and the argon2id hash of the source password, which every configuration must now set.
  [[mount]] tables define mounts by path and may override any of those settings.
  See docs/configuration.md.
- Sources can stream to a mount with HTTP PUT, in chunked encoding, with a Content-Length or until the connection closes, or with the SOURCE method.
  One source per mount; others are refused with status 403.
  A source that sends nothing for mount.source_timeout is disconnected.
  See docs/sources.md.
  A source must declare an audio or video type, application/ogg, application/x-ogg or application/octet-stream; any other Content-Type is refused with status 415 and logged as SW-SOURCE-TYPE-REFUSED, and every stream is sent to listeners with X-Content-Type-Options: nosniff and a Content-Security-Policy that lets a browser play the stream and refuses everything else.
- Listeners can play a mount with GET, receiving the mount's burst_size in bytes of recent data at once and then the live stream.
  The mount keeps buffer_size bytes of recent data for streams whose frames or Ogg pages are 64 bytes or larger.
  A listener that falls behind the mount's buffer, or does not accept a write within server.listener_write_timeout, is disconnected with a logged reason.
  server.listener_send_buffer sets the socket send buffer for listeners.
  See docs/mounts-and-fallback.md.
- A mount's on_source_conflict setting chooses whether a source that connects to a mount that already has one is refused, the default, or takes the mount over.
  See docs/mounts-and-fallback.md.
- A source can stream to any valid path without a [[mount]] table: Skywave creates a mount there with the settings in [mount_defaults] and removes it when the source disconnects.
  server.max_mounts limits how many such mounts exist at once, 100 by default, and 0 turns them off.
  See docs/mounts-and-fallback.md.
- Sources that declare MPEG audio (audio/mpeg) or AAC in ADTS (audio/aac, audio/aacp) are split into whole frames: listeners start at a frame boundary, ID3v2 tags and data that is not part of a frame are dropped, a truncated last frame is never sent, and a source that sends no frames of its declared format is disconnected.
  Other formats are passed through as before, with a warning.
  See docs/formats.md.
- Ogg streams, declared as application/ogg, audio/ogg, audio/opus or audio/vorbis, are split into whole pages with their checksums checked.
  The header pages of Opus, Vorbis, FLAC and Speex streams, up to 262144 bytes, are kept and sent to every new listener first, and listeners join on a page that begins a new packet, so they can decode from the first byte.
  Chained streams keep working for connected listeners, and a joining listener gets the headers of the link it starts in.
  A stream Skywave cannot follow is disconnected and logged as SW-SOURCE-STREAM-REFUSED.
  See docs/formats.md.
- Native FLAC streams, declared as audio/flac or audio/x-flac, are split into whole frames, found by their header and frame checksums.
  New listeners receive the fLaC marker and STREAMINFO first, then start at a frame; other metadata blocks, such as embedded pictures, are dropped.
  Frames may be up to 131072 bytes.
  See docs/formats.md.
- The ARTIST and TITLE fields of the comment header of each link of a chained Ogg stream set the mount's title, as "Artist - Title", so listeners asking for ICY metadata receive it.
  See docs/metadata.md.
- ICY metadata for listeners that send Icy-MetaData: 1: an icy-metaint header and a metadata block every icy_metaint bytes, set by the new mount setting icy_metaint, 16000 by default.
  Blocks carry the title of the audio sent just before them, so a listener behind the newest audio, such as one that joined with a burst reaching back into the previous song, receives each title with the song it belongs to.
  A title goes in two blocks in a row when a listener joins and when it changes, then empty blocks follow, since mpv 0.41 ignores the first block of a connection.
  See docs/metadata.md.
- GET /admin/metadata?mount=...&mode=updinfo&song=... sets the title of a mount's current source, authenticated with the administrator's or the mount's source credentials, as Icecast-compatible sources such as Liquidsoap send it, and answers with an XML iceresponse document.
  The title is cleared when the source disconnects.
  Titles may be sent in UTF-8 or windows-1252; text labeled ISO-8859-1 is read as windows-1252, as the WHATWG Encoding Standard specifies.
  See docs/admin.md and docs/metadata.md.
- Addresses that send 3 wrong source user names or passwords are refused for a while without checking passwords, with status 429 and a Retry-After header: 2 seconds, doubling with each further failure up to 5 minutes, and logged once per delay as SW-AUTH-BACKOFF.
  IPv6 addresses are grouped by /64.
  See docs/security.md.
- A successful source login is remembered for 15 minutes as an HMAC of the mount path, user name and password under a random key made at startup, so repeated metadata updates and reconnects with the same credentials skip the argon2id check.
  The password itself is never kept.
  See docs/security.md.
- When the last password check running ends, its argon2id memory is collected and returned to the operating system, so a check no longer leaves the process holding several times its live memory until much later.
  Every check's memory is also collected before its turn passes to the next login waiting, which reuses it, so a burst of logins, such as every source reconnecting after a restart, holds about as much memory as the checks running at once instead of growing with each login.
  See docs/security.md.
- contrib/systemd/skywave.service, a systemd unit that runs skywave serve as the system user skywave, which contrib/systemd/skywave.sysusers creates, in its own user namespace, reads /etc/skywave through the group skywave so the configuration and the files it names stay unreadable to other users, and gives the service no capabilities, a read-only file system, no view of other processes or system information in /proc, only IPv4 and IPv6 sockets, and restricted system calls.
  It needs systemd 247 or later.
  docs/installation.md describes installing it and allowing ports below 1024.
- When a source takes a mount over, with on_source_conflict set to "replace", listeners stay connected if the new stream can continue the old one: frames with the same version, layer, sample rate and channels for MPEG audio, and the same version, profile, sample rate and channel configuration for AAC; the same Content-Type for formats Skywave passes through; for Ogg, a new link of the chain whose logical streams have the same codecs and the parameters a player keeps between links, such as Opus's channel count and channel mapping; for native FLAC, the same sample rate, channels, bits per sample and blocking strategy, with block and frame sizes no larger.
  Otherwise they receive the end of the old stream and are disconnected, and SW-SOURCE-INCOMPATIBLE is logged with each parameter that differs.
  A source that has been replaced can no longer change the mount's title.
  Ogg logical streams that a source leaves open are ended with an end-of-stream page.
  See docs/mounts-and-fallback.md.
- A mount's reconnect_grace, 3 seconds by default, keeps its listeners connected after its source disconnects, so that a source that reconnects within that time continues the same stream when it can, as after a takeover.
  A mount created on the fly is removed only once the grace time has passed without a source.
  See docs/mounts-and-fallback.md.
- A [[mount]] table's fallback setting names a mount whose stream the mount plays while it has no source, from startup and after its reconnect_grace.
  Listeners move to the fallback and back between two frames without being disconnected when the streams can continue each other; fallbacks can be chained, and cycles between listed mounts are refused at load.
  An Ogg fallback link that would reuse a serial number of the link listeners just left gets a new one.
  Listeners receive the fallback's titles with the audio each belongs to.
  A fallback whose stream cannot continue the stream the mount's source played last, or that is Ogg Vorbis, Ogg Speex or an Ogg stream with more than one logical stream, is not played and is logged as SW-FALLBACK-REFUSED with the parameters that differ or the reason.
  See docs/mounts-and-fallback.md.
- A [[mount]] table's fallback_file setting names an audio file, in MP3, AAC, Ogg Opus, Ogg FLAC or native FLAC, that the mount plays in a loop while it has neither a source nor a fallback stream to play, from its beginning each time.
  fallback_file_title sets the title listeners receive meanwhile.
  The JSON API, skywave ctl and the web admin say when a mount plays its file, and the fallback_started and fallback_ended events name it in a fallback_file field.
  See docs/mounts-and-fallback.md and docs/configuration.md.
- A fallback_file cut out of a longer MP3 no longer starts with a click: its first frames, whose data is not all in the file, are played as silence.
- A source whose stream a mount's fallback_file cannot continue is logged as SW-FALLBACK-FILE-MISMATCH as soon as it connects, with the parameters that differ.
  See docs/troubleshooting.md.
- GET /{mount}/song-log lists the songs a mount played, with the position of each in the mount's audio, its measured length and the length its source declared.
  The new song_log setting says how far back it goes, 6 hours by default.
  Streams of such a mount have the response headers Skywave-Timeline and Skywave-Position, which say where a listener's audio starts, so that a player that keeps it can go back to the start of a song.
  Mount paths may no longer contain song-log after their first segment.
  See docs/metadata.md.
- Every public page ends with links to the web admin, so that its address need not be typed, and to Skywave's documentation and source code.
  See docs/public-pages.md.
- A mount's public page lists the songs of its song log under Recently played, newest first, with when each started and how long it lasted, and follows the changes of song.
  The new mount setting public_songs, true by default, takes the list off the page.
  The mount's page in the web admin lists them too.
  A page that updates itself changes what differs in place, so that the focus and a screen reader's position stay when songs, mounts or listeners come and go.
  See docs/public-pages.md and docs/web-admin.md.
- On a mount with hls_rewind set, the player on its public page can play the earlier songs of that list from their start, and go back to the live stream.
  A song whose start is no longer kept can be played from what is left of it, and one that is gone says Audio no longer available.
  Browsers that take MP3 and AAC from a page's script only in MP4, such as Firefox, get them that way.
  In browsers made with WebKit, such as Safari, the player goes to the song once the browser has joined the stream, since WebKit returns to the live end when it is sent back earlier.
  Play from here waits for the first segment of a song that has only just begun, rather than saying that the song is no longer kept.
  Songs that leave the newest 10 while the page is open stay listed, and their buttons are brought up to date at most once a minute, and at once after a replay that failed, so that they stop offering audio that the rewind no longer holds.
  A button that has the focus when its song leaves the rewind gives way to Audio no longer available, which takes the focus.
  See docs/public-pages.md.
- GET /{mount}/song-log has a new field for each song, rewind, which says whether the mount's HLS rewind holds the song from its start ("full"), only its end ("partial") or none of it ("none"), so that a player can show which songs it can play; it is null on a mount without a rewind.
  See docs/metadata.md.
- With the new mount setting hls_rewind, a mount has a second HLS playlist, /{mount}/hls-rewind.m3u8, that lets listeners go back up to 3 hours in the stream, with playlist delta updates (EXT-X-SKIP) for players that support them.
  Its older segments are kept on disk, below the new server.cache_dir, /var/cache/skywave by default, or in memory with hls_rewind_storage set to "memory".
  When a reload puts the rewind on disk, the segments cut before it move there too.
  The metric skywave_mount_hls_disk_bytes reports their size, and skywave_mount_hls_bytes counts only segments in memory.
  The systemd unit now lets the service write to /var/cache/skywave.
  Mount paths may no longer contain hls-rewind.m3u8 after their first segment.
  See docs/hls.md.
- Skywave measures each framed source's audio against real time: the line logged when a source's stream ends gives the length of the audio it sent, its peak burst ahead of real time, and once five minutes of audio have arrived, its clock drift in ppm and its jitter.
  A drift beyond the new mount setting drift_warning_ppm, 500 by default, is logged as SW-SOURCE-DRIFT.
  See docs/monitoring.md.
- A framed source that sends audio more than the new mount setting unpaced_allowance ahead of real time, 10 seconds by default, is read at real-time pace from then on, or with the new setting unpaced_source = "refuse" disconnected, and logged as SW-SOURCE-UNPACED.
  See docs/sources.md.
- The [admin] table sets the administrator's user name and the argon2id hash of their password.
  Without a password hash, no administrator exists.
  See docs/configuration.md and docs/security.md.
- A JSON API under /api/v1/: GET /api/v1/status describes the server, GET /api/v1/mounts and GET /api/v1/mount describe mounts and their sources, and GET /api/v1/listeners lists a mount's listeners with their address, user agent, connection time and bytes sent.
  The administrator's credentials are accepted everywhere, and a mount's source credentials for the endpoints about that mount.
  Refused credentials are logged as SW-ADMIN-AUTH-FAILED, and requests that need an administrator while none is configured as SW-ADMIN-DISABLED.
  See docs/admin.md.
- The JSON API reports each framed source's audio length, speed, burst, clock drift and jitter, updated once a second.
  See docs/admin.md and docs/monitoring.md.
- POST /api/v1/kick-listener disconnects one listener, POST /api/v1/kill-source disconnects a mount's source, and POST /api/v1/metadata sets the title of a mount's source.
  See docs/admin.md.
- POST /api/v1/move-listeners moves every listener of a mount to another mount playing a stream that can continue theirs, without disconnecting them, up to the destination's max_listeners.
  The source credentials of the mount the listeners leave are enough only when they are also the destination's; otherwise only the administrator may move them, since moved listeners skip the destination's access rules.
  Ogg listeners receive a page ending their link, made for their own position, before the destination's link.
  See docs/mounts-and-fallback.md and docs/admin.md.
- GET /admin/listmounts, GET /admin/listclients and GET /admin/stats (also at /admin/stats.xml) describe the mounts, a mount's listeners, and the server and its mounts in the XML forms Icecast-compatible administration tools read.
  Refusals are answered with an XML iceresponse.
  See docs/admin.md.
- GET /admin/killclient, GET /admin/killsource and GET /admin/moveclients disconnect a listener, disconnect a mount's source and move a mount's listeners to another mount, as the JSON API's actions do, answering with an XML iceresponse.
  See docs/admin.md.
- GET /status-json.xsl describes the server and its mounts' listeners, URLs, stream types, start times and titles in JSON without credentials, in the shape players written for Icecast read, with Access-Control-Allow-Origin: *.
  See docs/admin.md.
- SIGHUP and POST /api/v1/reload reload the configuration file without closing any connection; the API answers with the mounts and addresses that changed, or the problems that rejected the reload.
  A reload applies all of the file or, when it has a problem or adds an address that cannot be bound, none of it, logging SW-RELOAD-REJECTED.
  Every key applies: listen addresses are bound and closed, new header limits apply to new connections, the log format and level switch at once, a mount without a source switches to a changed fallback at once, a changed buffer_size applies to the mount's next stream, and a listed mount removed while its source streams stays until the source leaves.
  Such a kept mount keeps its own source password and listener access rules rather than taking mount_defaults, refuses new sources with SW-SOURCE-MOUNT-REMOVED, and is removed as soon as its source leaves, so removing a [[mount]] table never opens a mount to more listeners or sources.
  See docs/configuration.md and docs/admin.md.
- [[server.listener]] tables add addresses to listen on with options of their own.
  With proxy_protocol, every connection must start with a PROXY protocol header, version 1 or 2, from a proxy listed in server.proxy_protocol_from, and Skywave uses the client's address from the header in logs, listener lists, limits and the password backoff.
  Connections from other addresses, and connections without a valid header, are closed and logged as SW-PROXY-REFUSED and SW-PROXY-HEADER-INVALID.
  Both keys apply on reload.
  See docs/configuration.md and docs/security.md.
- TLS on addresses whose [[server.listener]] table sets tls, with certificates from PEM files named in [[tls.certificate]] tables, chosen by the host name a client asks for.
  Certificate files are checked every minute and loaded again when they change, without a reload; a broken new file keeps the old certificate and is logged as SW-TLS-RELOAD-FAILED.
  TLS connections use TLS 1.2 or later, with only AEAD cipher suites (AES-GCM and ChaCha20-Poly1305) over TLS 1.2, and HTTP/1.1, and must finish their handshake within server.read_header_timeout; a failed handshake is counted in skywave_tls_handshake_failures_total and logged at debug level as SW-TLS-HANDSHAKE-FAILED.
  Relative file names in the configuration are relative to its directory.
  See docs/configuration.md, docs/security.md and docs/installation.md.
- A mount's listener_allow_from and listener_deny_from settings restrict which addresses its listeners may connect from, by IP address or CIDR range; refused listeners get status 403 and are logged as SW-LISTENER-ADDRESS-REFUSED.
  They apply on reload to listeners that connect afterwards.
  See docs/configuration.md and docs/mounts-and-fallback.md.
- A mount's listener_users_file names a file of listener accounts, each a user name and an argon2id hash; when it is set, listeners must log in with Basic authentication to play the mount, and wrong credentials are refused with status 401 and logged as SW-LISTENER-AUTH-FAILED.
  Logins share the password checks, backoff and remembered logins of source passwords.
  The file is read at start and on every reload.
  See docs/configuration.md, docs/mounts-and-fallback.md and docs/security.md.
- A mount's listener_url_key_file names a file holding a secret key; a link with expires and sig parameters, an HMAC-SHA256 over the mount's path and expiry under that key, then lets a listener in until it expires.
  skywave generate-key makes the key, SKYWAVE-KEY-V1- followed by 32 random bytes in base64, and any other content of the file is refused, since a key that someone made up could be guessed from one link.
  skywave sign-url makes such links, and sig must be exactly as it prints it.
  Expired or wrong links are refused with status 403 and logged as SW-LISTENER-URL-REFUSED.
  With a users file too, either method is enough.
  See docs/configuration.md and docs/mounts-and-fallback.md.
- A mount's listener_webhook_url is asked about each listener with the form fields of Icecast's URL authentication, action listener_add, and admits it only when the answer carries icecast-auth-user: 1.
  Icecast-Auth-Message is logged and icecast-auth-timelimit limits how long the listener stays.
  Requests time out after 5 seconds, and a webhook that cannot be asked refuses the listener with status 503.
  Admitted listeners are reported with action listener_remove and their duration when they leave.
  Log IDs SW-LISTENER-WEBHOOK-REFUSED and SW-LISTENER-WEBHOOK-FAILED.
  See docs/configuration.md and docs/mounts-and-fallback.md.
- server.trusted_proxies lists the HTTP reverse proxies whose X-Forwarded-For header Skywave believes.
  For their requests, the client's address is the last address in the header that is not a listed proxy, and Skywave uses it in logs, listener lists, limits and the password backoff.
  It applies on reload.
  See docs/configuration.md and docs/security.md.
- GET /metrics serves Prometheus metrics in the text exposition format: server totals, counters of listeners, refusals by reason, bytes, sources and reloads, and per-mount listeners, source state and source timing, for the mounts that exist.
  Only addresses in server.metrics_from may read it, by default 127.0.0.1 and ::1; others get status 403, logged as SW-METRICS-REFUSED.
  See docs/monitoring.md.
- Event webhooks: each [[event_webhook]] table names a URL that receives an HTTP POST request when a source connects, ends, drifts or is throttled, when a mount's listeners start or stop receiving its fallback, and when a reload is applied or rejected.
  The body is the event as a JSON object of strings, with headers of the table's choosing, so a receiver such as ntfy can build its notification from the fields it wants.
  Each webhook has a queue of 256 events, sent in order and retried, which never holds up sources or listeners.
  See docs/configuration.md and docs/monitoring.md.
- Mount paths may no longer contain metadata, metadata-history, manage or hls.m3u8 as a segment after the first, as in /live/metadata.
  skywave check refuses such a [[mount]] path or fallback, and a source connecting to such a path is answered with status 404.
  See docs/configuration.md.
- The comment headers of chained Ogg streams also set the extended fields artist, title, album, year (from DATE), genre, isrc and label (from LABEL or ORGANIZATION).
  See docs/metadata.md.
- Mounts hold extended metadata: fields such as artist, title, album, year, isrc and artwork_url beside the song.
  GET /admin/metadata accepts RSAS's url and json parameters, POST /{mount}/metadata accepts RSAS's form-encoded or multipart updates, and POST /api/v1/metadata accepts the same fields.
  Field names are matched in any letter case and spelling style and kept in snake case; an update holds at most 32 fields of at most 1024 bytes each, 16384 bytes in all.
  A missing song is made from artist and title.
  See docs/metadata.md and docs/admin.md.
  The artwork_url field must be an absolute http or https URL however an update sends it.
- Each mount's metadata can be read at GET /{mount}/metadata, as RSAS's metadata API gives it, and its latest changes at GET /{mount}/metadata-history, newest first, with millisecond timestamps.
  Both need no credentials and allow any web page to read them.
  The new mount setting metadata_history sets how many changes are kept, 10 by default and at most 100.
  GET /api/v1/mount reports the same fields as metadata_ext.
  See docs/metadata.md.
- GET /{mount}/metadata with Accept: text/event-stream gives a Server-Sent Events stream of the mount's metadata, as RSAS does: the current metadata at once, then one event per change, each with the JSON answer as its data and a hash of it as its id, so a client reconnecting with Last-Event-ID gets only new changes; a keepalive comment every 15 seconds.
  server.max_listeners also limits the open streams.
  See docs/metadata.md.
- ICY metadata blocks carry StreamUrl, with the artwork URL, and json, with every field as compact JSON, after StreamTitle, as RSAS 1.0.8 sends them, when the metadata has fields besides the song.
  A block that would pass 4080 bytes leaves out json, then StreamUrl, and the update's log line says so in icy_left_out.
  See docs/metadata.md.
- Cover art: a multipart POST /{mount}/metadata may carry a JPEG, PNG or WebP image in a part named art.
  Skywave stores it in memory once per mount, named by its SHA-256 hash, serves it at GET /art/{mount}/{hash}.{ext} with headers that let it be cached for a year, sets artwork_url to its address, and drops it once no metadata, history entry or buffered audio refers to it.
  The new keys server.art_max_bytes and server.art_total_bytes limit each image, 1 MiB by default, and all images together, 64 MiB by default, and server.public_url gives the address artwork_url starts with.
  See docs/metadata.md and docs/configuration.md.
- A mount can hold back some of its source's audio and release it at an even pace, following the source's clock, with the new mount setting dejitter_buffer, off by default and at most 10s.
  A buffer that runs empty is logged as SW-SOURCE-UNDERRUN.
  A source that ends its stream has the buffer played out; one that is replaced or disconnected has it dropped.
  Titles set through /admin/metadata wait in the buffer with the audio.
  GET /api/v1/mount reports the buffer in the source's dejitter field, and /metrics as skywave_mount_source_dejitter_depth_seconds and skywave_mount_source_dejitter_underruns_total.
  See docs/configuration.md, docs/sources.md and docs/troubleshooting.md.
- Each mount counts the length of the audio it has played, from every source and fallback, across source changes, fallback switches and times without a stream.
  GET /api/v1/mount reports it as media_seconds, and /metrics as skywave_mount_media_seconds_total.
  See docs/admin.md and docs/monitoring.md.
- systemctl reload reloads Skywave under contrib/systemd/skywave.service, which reads the configuration and every file it names again, including files added to /etc/skywave since it started.
  contrib/systemd/certbot-deploy-hook copies a certificate and key that certbot obtained or renewed into /etc/skywave for the service, which loads them within a minute.
  See docs/installation.md.
- skywave ctl sends one request to a running server's JSON API: status, mounts, mount, listeners, kick, kill-source, move, metadata and reload.
  It prints sentences, or the JSON answer with -json, and takes the password from SKYWAVE_ADMIN_PASSWORD or -password-file, never from a flag.
  See docs/ctl.md.
- GET /health answers {"status": "ok"} without credentials while Skywave is running.
  See docs/admin.md.
- server.max_listeners and a mount's max_listeners setting limit how many listeners are connected at once; listeners over a limit are refused with status 503.
  At startup Skywave warns when the open-file limit is too low for server.max_listeners.
  See docs/mounts-and-fallback.md and docs/installation.md.
- HLS: each MP3 and AAC mount is also served over HTTP Live Streaming at /{mount}/hls.m3u8, as packed audio segments of whole frames, cut once per mount on media time, never longer than the new mount setting hls_segment (4s by default), with the newest hls_window segments (10 by default) listed and as many again kept, served at /hls/{mount}/{seq}.mp3 or .aac.
  The new mount setting hls, true by default, turns it off.
  Each player is a listener with a session from its first playlist request: the mount's access rules and listener limits apply once, a webhook is asked once, the session is counted and listed like other listeners, and it ends when the player stops asking.
  Mount paths may no longer start with hls.
  Ogg and FLAC mounts answer 404 for now.
  See docs/hls.md.
  On a mount whose access rules restrict listeners, a returning player keeps its session ID only if Skywave issued it for that mount within the last ten minutes; otherwise it is redirected to a new session.
- HLS now also serves Opus in Ogg, native FLAC and FLAC in Ogg, as fragmented MP4 segments with an initialization segment that EXT-X-MAP names, at /hls/{mount}/{seq}.m4s and /hls/{mount}/{seq}.mp4.
  A chained Ogg stream plays on through new links with the same decoder configuration; a link that changes it starts a new initialization segment after a discontinuity.
  Ogg Vorbis and Speex are still not served over HLS.
  See docs/hls.md.
- server.listener.http2 makes a TLS address offer HTTP/2 as well as HTTP/1.1.
  Sources, listeners, HLS, metadata and the API work over it; a listener's stream on an HTTP/2 connection is written through Go's HTTP/2 server, which uses about three times the memory per listener, so the key is off by default.
  See docs/configuration.md.
- HLS segments now mark EXT-X-DISCONTINUITY where another encoder continues a mount's stream: at a switch to the fallback and back, at a takeover, and when a source reconnects within reconnect_grace.
  The segment being cut ends at the switch, timestamps keep counting, and an fMP4 initialization segment is kept while the decoder configuration stays the same.
  See docs/hls.md.
- A mount with a fallback now moves its listeners to the fallback's stream as soon as its source disconnects, instead of after reconnect_grace, so they hear no gap; a source back within reconnect_grace takes over between two frames.
  fallback_started and fallback_ended, and the log line for the switch, are sent only once reconnect_grace has passed with the fallback playing.
  See docs/mounts-and-fallback.md.
- HLS media playlists give each segment an EXT-X-PROGRAM-DATE-TIME: the wall-clock date of its first sample, from when its audio arrived, slewed by at most 1000 ppm from one segment to the next so that dates follow the source's clock without jumps.
  A stream's first segment and the first after a discontinuity are dated by their arrival, never before the previous segment's end.
  See docs/hls.md.
- HLS segments carry their audio's metadata as ID3v2.4 frames, as RSAS 1.0.8 sends them: TIT2, TPE1, TALB and TDRC from the title or song, artist, album and year, and WXXX with the artwork URL.
  Packed audio has them in a second ID3 tag after the timestamp; fMP4 in an emsg box with the scheme https://aomedia.org/emsg/ID3.
  A metadata change ends the segment being cut, so a title starts with its audio, and each EXTINF line gives the segment's song.
  See docs/hls.md.
- Moving listeners leaves HLS listeners on their mount; POST /api/v1/move-listeners reports them in the new field stayed_hls, and /admin/moveclients in its message.
  See docs/admin.md.
- server.max_listeners_per_address limits how many listeners, and apart from them how many metadata event streams, one address may have at once, 32 by default; an IPv6 address counts with the rest of its /64.
  One client asking for HLS playlists, which hold a listener's place without a connection, could otherwise fill server.max_listeners.
  A listener over the limit is refused with status 503 and logged as SW-LISTENER-LIMIT.
  See docs/configuration.md.
- server.max_connections_per_address limits how many connections one address may have open at once, of every kind, 64 by default; on an address with proxy_protocol the client's address from the header is counted, and the addresses in server.trusted_proxies and server.proxy_protocol_from are not counted.
  Skywave also refuses connections beyond its open-file limit, less a reserve for its own files and sockets.
  A refused connection is closed as soon as it is accepted and logged as SW-CONNECTION-LIMIT at most once a minute for each address.
  See docs/configuration.md and docs/security.md.
- Listener webhooks are no longer asked without bound: Skywave sends at most 32 webhook requests at once, keeps connections to the webhook open for reuse, and refuses a new listener with status 503 when none is free within 2 seconds.
  Credentials a webhook refuses count toward the password backoff, so a backed-off address gets status 429 without the webhook being asked, and a listener over server.max_listeners_per_address is refused before it is asked.
  See docs/mounts-and-fallback.md.
- An error accepting connections no longer stops Skywave, and is no longer silent: every such error, including running out of file descriptors, is retried after a delay growing up to a second, logged as SW-ACCEPT-FAILED when a run of them starts and at most once a minute while it lasts, and followed by SW-ACCEPT-RECOVERED.
  Before, running out of file descriptors was retried without a word, and any other error shut the server down.
  See docs/troubleshooting.md.
- Each mount's cover art may now take at most its metadata_history plus 2 times server.art_max_bytes, so that one mount's source cannot fill server.art_total_bytes and have every other mount's art refused with status 507.
  A full store now drops unreferenced images at most once every 10 seconds, instead of running a garbage collection on every refused update.
  See docs/metadata.md.
- A listener login with an unknown user name is now checked against a hash with the costs most of the users file's hashes have, the highest among equally common ones, instead of whichever hash came first, so that its timing matches a wrong password for most accounts.
  See docs/security.md.
- skywave ctl no longer follows redirects, which could carry the password to another address or from https to http, and warns on standard error when -server is an http URL whose host is not a loopback address.
  See docs/ctl.md.
- Log lines that anyone can cause once per request or connection, such as refused listeners, refused PROXY connections and failed administration logins, are now written at most 5 times a minute for each ID and address, with a suppressed field on the next line giving how many were left out.
  The HLS session line now has the ID SW-HLS-SESSION-STARTED.
  See docs/troubleshooting.md.
- Titles and other metadata fields no longer keep the bidirectional embedding, override and isolate characters, which could make a title display reversed or spoofed in players and pages.
  See docs/metadata.md.
- The password backoff also counts failures per IPv6 /48 and backs off the whole /48 after 30, so that an attacker holding many /64 networks can no longer get 3 free checks from each without end.
  See docs/security.md.
- A framed source that sends 16 MiB of data that is dropped, such as ID3v2 tags or FLAC metadata blocks, without a single audio frame is disconnected and logged as SW-SOURCE-NO-FRAMES, instead of keeping its mount live with no audio.
  See docs/formats.md.
- /metrics reports the Go runtime's memory, goroutines and garbage collection, and the process's open file descriptors, open-file limit, CPU time and, on Linux, resident memory.
  See docs/monitoring.md.
- /metrics reports, for each mount, the bytes its buffer, its HLS segments and its cover art hold, and the cover art store's total, to show where memory goes.
  See docs/monitoring.md.
- /metrics reports open connections and their cap, connections refused by a cap, accept errors, the password backoff's table size, listeners refused because the webhook was busy, and log lines left out by the throttle.
  See docs/monitoring.md.
- Shoutcast sources: a [[server.listener]] table with shoutcast_mount makes its address take sources that use the Shoutcast protocol, logging in with a password line, optionally with a user name as user:password and a stream ID as password:#N, which streams to the [[mount]] whose shoutcast_id is N.
  Passwords are checked with the same limits and backoff as other sources, and once streaming, a Shoutcast source is handled like any other.
  Unreadable logins and headers, and unknown stream IDs, are logged as SW-SHOUTCAST-LOGIN-INVALID, SW-SHOUTCAST-HEADERS-INVALID and SW-SHOUTCAST-STREAM-UNKNOWN.
  See docs/sources.md and docs/configuration.md.
- GET /admin.cgi?mode=updinfo&pass=...&song=... sets the title of a Shoutcast source's mount, as Shoutcast encoders send it to the port below the one they stream to, with sid selecting the stream ID.
  admin.cgi is now a reserved first segment of mount paths.
  See docs/admin.md.
- Relays: a [[mount]] with relay_url plays the stream of another server, such as an Icecast, Shoutcast or Skywave mount, connecting with HTTP/1.0 and accepting ICY 200 OK answers, with a user name in the URL and a password from relay_password_file.
  The stream's ICY metadata sets the mount's title, artwork_url and extended fields, a connect burst of 2 seconds is not counted against unpaced_allowance, and the relay reconnects after waits growing from 1 second to 1 minute.
  Failed attempts are logged as SW-RELAY-CONNECT-FAILED, and 30 seconds without a stream as SW-RELAY-FAILED with the relay_failed event, followed by relay_recovered.
  Other sources for a relay mount are refused and logged as SW-SOURCE-RELAY-MOUNT.
  See docs/sources.md, docs/configuration.md and docs/monitoring.md.
- A relay stores the cover art that its stream's metadata names on the upstream's own host, as it stores art sent with POST /{mount}/metadata, and points artwork_url at the stored image; the title waits up to 10 seconds for its image.
  A StreamUrl that is a path is taken relative to the stream's URL, and art that cannot be stored is logged as SW-RELAY-ART-FAILED and keeps the upstream's URL.
  See docs/sources.md and docs/metadata.md.
- /metrics reports, for each relay mount, skywave_mount_relay_failed while the relay has had no stream for 30 seconds or more, and skywave_mount_relay_connect_failures_total.
  See docs/monitoring.md.
- Ultravox 2.1 sources: Shoutcast 2 encoders that use the binary protocol stream to the Shoutcast addresses, which tell them from text logins by their first bytes.
  Skywave sends a cipher key, deciphers the login with XTEA, checks the password like other Shoutcast sources with the stream ID choosing the mount, answers the configuration messages, and streams the audio of the data messages; metadata messages are skipped and titles come through /admin.cgi.
  See docs/sources.md.
- Stream responses describe the station with icy-name, icy-description, icy-genre, icy-url, icy-pub, icy-br, icy-samplerate, icy-channels and ice-audio-info, as Icecast, Shoutcast and RSAS servers do.
  The text and bitrate come from the ice- or icy- headers of HTTP and Shoutcast sources, the configuration messages of Ultravox sources and the response headers of relayed servers, the sample rate and channels from the stream's frames, and the fallback's when a mount plays it.
  The [[mount]] keys stream_name, stream_description, stream_genre, stream_url, stream_public and stream_bitrate replace what the source declares.
  Stream responses also carry Accept-Ranges: none, Pragma, Expires and Access-Control-Allow-Origin: * with Access-Control-Expose-Headers, so that web players on other sites can read them, and Cache-Control is now max-age=0, no-cache, no-store.
  See docs/mounts-and-fallback.md, docs/sources.md and docs/configuration.md.
- Every HTTP response, streams included, carries Server: Skywave, without a version.
  See docs/security.md.
- HLS playlists and segments carry Access-Control-Allow-Origin: *, so that web players such as hls.js on other sites can load them.
  See docs/hls.md.
- skywave version prints the binary's version, the commit it was built from and the Go version that built it.
  See docs/installation.md.
- Each version tag gets a GitHub release with reproducible, stripped binaries for Linux, FreeBSD, macOS and Windows on amd64 and arm64, Linux on armv7 and riscv64 on a best-effort basis, Debian, RPM and Arch Linux packages that install the binary and the systemd unit and create the system user skywave, a SHA256SUMS file and build provenance attestations.
  Packages built from an untagged commit carry its pseudo-version as a pre-release, written for Arch Linux as 0.0.0pre20261211083108.c56a01461806, since Arch versions may not hold hyphens.
  Every archive and package carries THIRD-PARTY-NOTICES, the licences of the Go standard library and of every Go module the binary is built with, which scripts/notices.sh writes from vendor/ and the toolchain.
  The macOS binaries are not signed by Apple.
  See docs/installation.md.
- Skywave builds and runs on 32-bit systems, such as Linux on ARMv7 with GOARCH=arm and GOARM=7.
  On them, server.art_total_bytes is at most 2147483647.
  See docs/installation.md.
- SRT sources: [[server.srt]] tables add UDP addresses, each with its receive latency, 120 milliseconds by default, where sources stream over SRT to [[mount]] tables that set srt_passphrase_file.
  The stream ID names the mount, as a path or as #!::r=/path,m=publish; the stream must be encrypted with the mount's passphrase, which counts toward the login backoff when wrong; and its format, Ogg, native FLAC, MP3 or AAC in ADTS framing, is recognized from its first bytes.
  Refusals are logged as SW-SRT-STREAMID-INVALID, SW-SRT-MOUNT-REFUSED, SW-SRT-UNENCRYPTED, SW-SOURCE-AUTH-FAILED and SW-SRT-FORMAT-UNKNOWN.
  A reload that removes an SRT address keeps its connected sources until they end.
  See docs/sources.md, docs/configuration.md and docs/security.md.
- The state of an SRT source's link, its round-trip time, latency, and the packets received, found missing, resent and dropped on arrival, is in the srt field of GET /api/v1/mounts, in the skywave_mount_source_srt_ metrics, in the end-of-stream log line and in skywave ctl mount.
  See docs/monitoring.md and docs/admin.md.
- A web admin at /admin/: HTML pages for computers and phones that work without JavaScript, with a keyboard and with screen readers, in light and dark appearance.
  The administrator signs in with a form to see the server and every mount; a mount's source user signs in with the mount's path to see that mount.
  Each mount's page shows what it plays, its status, its source with timing, de-jitter and SRT figures, and its listeners.
  Sessions are kept in memory and end on sign-out, after an hour unused, after twelve hours, or when a reload changes the credentials they signed in with.
  Failed sign-ins are logged as SW-ADMIN-AUTH-FAILED and count toward the login backoff.
  See docs/web-admin.md and docs/security.md.
- Actions in the web admin: disconnecting a listener or a mount's source, after a page that asks first; moving a mount's listeners to another mount; updating a mount's metadata with a form that also uploads cover art; and reloading the configuration, with a list of what changed or of every problem.
  A source user may act on its own mount, but not move listeners or reload.
  The page an action returns to says what was done, in its first lines and its title.
  With JavaScript, a checkbox turns on quiet updates of the figures every 10 seconds, which are not announced and never move the focus.
  See docs/web-admin.md.
- TOTP for the web admin: each user can add a code from an authenticator app as a second sign-in step, set up from a link, a QR code or a key, with ten single-use recovery codes.
  The new key server.state_dir names where the secrets are kept, in state.json, and admin.require_two_step makes a second step, TOTP or a security key, compulsory for the administrator.
  Wrong codes count toward the login backoff and lock the account's codes for a while after five in a row, logged as SW-WEB-TOTP-FAILED and SW-WEB-TOTP-LOCKED.
  The administrator can turn off a source user's TOTP, and skywave reset-two-step turns off anyone's.
  TOTP guards the web admin only; the JSON API, skywave ctl and the Icecast-compatible endpoints take the password alone.
  The systemd unit now gives the service the state directory /var/lib/skywave.
  See docs/web-admin.md, docs/configuration.md and docs/security.md.
- Security keys and passkeys for the web admin (WebAuthn), on a new Security keys page: a passkey signs in alone, from the sign-in page, and a security key is asked for after the password, as TOTP is.
  Keys work at the origin of server.public_url and at any origin of the same host listed in server.trusted_origins, such as another TLS port.
  Keys are registered for the host of server.public_url, which must be https, or http on localhost, and are kept in state.json; adding one asks for the password again.
  Keys that are not accepted are logged as SW-WEB-KEY-FAILED and count toward the login backoff and the account's lock, and a key whose signature counter goes backwards is refused as copied.
  The administrator's reset of a source user's second step and skywave reset-two-step now remove keys too.
  Keys are checked with github.com/go-webauthn/webauthn, now vendored with the modules it uses.
  See docs/web-admin.md and docs/security.md.
- A passkey sign-in that fails because the state file cannot be read is answered with status 500 and logged as SW-STATE-FAILED, rather than as a passkey that was not accepted, which counted toward the address's backoff.
  See docs/troubleshooting.md.
- The web admin says so when a user's only second step is a security key and keys cannot be used, such as after server.public_url was removed, instead of asking for a code the account does not have, and logs it as SW-WEB-KEYS-UNUSABLE.
  See docs/web-admin.md.
- Public pages for listeners, which need no sign-in: a station index at / that lists the mounts on air, and a page for each mount at /{mount}/listen with a player, what plays, its cover art and the station's details, which follow the mount's metadata live.
  The player is a Play/Stop button and a volume slider when JavaScript runs, and the browser's own audio controls otherwise.
  The new key mount_defaults.public_page, true by default, takes a mount off them; a mount whose listeners need a login, a signed link or the listener webhook never has one.
  While a mount plays its fallback, they show the mount's own stream_* details, never those of the fallback, which may have no page.
  Mount paths may no longer contain a later segment named listen, and / now answers with the station index instead of status 404.
  See docs/public-pages.md.
- skywave import-icecast converts an Icecast configuration file into a Skywave configuration, written to standard output or, with -output, to a new file of mode 0600.
  It translates the listen sockets, including TLS and Shoutcast ones, the limits, the administrator, the mounts with their source credentials, fallbacks, stream details and URL authentication, the default mount and the relays.
  Passwords held in plain text are hashed, and relay passwords go to files of their own beside the output; each is reported.
  Every setting without an equivalent is reported on standard error and noted in a comment of the result, which the command checks as skywave check would.
  It also reads RSAS's icecast.xml: a listen-socket with tls becomes a TLS listener, paths.ssl-private-key the certificate's key_file, and base-url server.public_url; real-ip-header, hls and emulation are reported, with the Skywave keys to use instead.
  A mount's queue-size becomes its buffer_size, and a burst-size larger than the mount's buffer is fixed, with a warning, so that the result stays valid.
  See docs/migrating.md.
- skywave import-icecast says that a listener webhook can replace max-listener-duration, with an Icecast-Auth-Timelimit header in its answers, rather than that nothing can, and no longer reports a timelimit_header that names that header.
  See docs/migrating.md.
- Low-latency HLS, as the second edition of the HLS specification describes, for MP3, AAC, Opus and FLAC mounts: segments are also cut into parts of whole frames, listed in the media playlist as soon as each is cut, so that players that support it can play about three seconds behind the source; others play whole segments as before.
  Over HTTP/1.1, AVPlayer reads the parts but plays three target durations behind, as without them.
  Playlist reloads with the delivery directives _HLS_msn and _HLS_part, and requests for the part the playlist hints at next, are held until it exists.
  The new key mount_defaults.hls_part, 1 second by default, sets the longest a part may be, and 0s turns low-latency HLS off.
  Parts take memory besides the segments, about a third more with the default settings.
  A segment is now dated as soon as its first audio is read, rather than when it is complete.
  See docs/hls.md.
- The key server.memory_limit sets a soft limit on the memory the Go runtime may use, which a reload applies at once, so that Skywave holds less than the twice its live memory the garbage collector otherwise lets it reach.
  0, the default, keeps the limit of the GOMEMLIMIT environment variable, or none.
  See docs/configuration.md.
- An Ogg source is disconnected, with SW-SOURCE-STREAM-REFUSED, when it sends more than 1048576 bytes before its first page where a listener could start playing, such as a stream whose audio pages all continue one packet.
  Until that page the mount holds everything the source sends, so such a stream used to grow in memory for as long as it stayed connected.
  See docs/formats.md.
- Codes sent to the web admin's second step at the same moment, for example with their bodies held back over many connections, now count together toward the account's lock, so that no more than five are checked before it locks; before, every code whose request had started before the lock was checked.
  A right code whose waiting session ended while it was being sent no longer signs in.
  See docs/web-admin.md.
- A FLAC frame whose source sends it a few bytes at a time is no longer searched again from its first byte on each read: the search for its end goes on from where it stopped, so a frame of 100 KB sent one byte at a time takes milliseconds instead of seconds of a mount's CPU.
  See docs/formats.md.
- An SRT source whose stream arrives a packet at a time no longer has the start of its stream examined again on every packet while Skywave recognizes its format: it is examined each time the data read has doubled, so 64 KiB that are never recognized cost milliseconds instead of seconds of CPU.
  See docs/troubleshooting.md.
- SW-SRT-STREAMID-INVALID, SW-SRT-MOUNT-REFUSED and SW-SRT-UNENCRYPTED, which anyone who can reach an SRT port can cause once per connection request before giving a passphrase, are now written at most 5 times a minute for each address, as other such lines are.
  See docs/troubleshooting.md.
- A listener no longer keeps, for as long as it stays connected, the room it needed for the hundreds of small pages or frames it is sent on connecting to an Ogg, FLAC or de-jittered mount: in the load test with 150-byte pages, each listener now takes about 6 KB of memory instead of 28 KB, and instead of 44 KB with ICY metadata.
  See docs/installation.md.
- Skywave sends listeners the stream every 200 milliseconds instead of every 25, several frames or pages at once: with 6000 listeners of a 128 kbit/s MP3 stream, it uses about 75 percent less processor time.
  Audio reaches a listener up to 200 milliseconds after it reached Skywave; HLS is not affected.
  See docs/mounts-and-fallback.md.
- On Linux, skywave serve turns transparent huge pages off for itself, so that Linux no longer fills memory that Skywave gave back again, and its memory falls once listeners leave.
  See docs/installation.md.
- Skywave reads Icecast and Shoutcast sources every 100 milliseconds, several of them at the same moment, instead of waking up for every frame each of them sends: with 17 sources and no listeners, it uses less than half the processor time.
  Their audio reaches listeners up to 100 milliseconds later.
  See docs/sources.md.
- The parts of low-latency HLS no longer hold a second copy of the audio in MP3 and AAC segments: at 192 kbit/s with the default settings, HLS takes about 2.2 MB of memory for each mount instead of 3 MB.
  See docs/installation.md.
- When thousands of listeners leave at the same moment, Skywave needs far less memory for a moment to log it, because only a few of them write their log line at once.
  A listener who left is no longer counted, and its HTTP/1 connection is closed, before the line about it is written, so a log that takes no lines no longer keeps them.
  See docs/monitoring.md.
- A relay no longer follows a redirect of its upstream's cover art to another host: like the image's own URL, each redirect must stay on the host of relay_url or of the URL that answered with the stream, so an upstream cannot make Skywave fetch from addresses on its own network through the art.
  Such an image is logged as SW-RELAY-ART-FAILED, and artwork_url keeps the upstream's URL.
  See docs/sources.md.
- A source whose password was being checked when a reload removed its mount's [[mount]] table is now refused with SW-SOURCE-MOUNT-REMOVED; before, it was attached to a mount no listener could reach, and counted and logged as connected.
  See docs/troubleshooting.md.
- At most 4 of the 32 listener webhook requests under way at once may be for listeners from one address or IPv6 /64, so that one client sending requests without end can no longer keep every request busy and make other listeners of webhook mounts wait and be refused.
  A listener beyond them is refused with status 503 at once, logged as SW-LISTENER-WEBHOOK-FAILED and counted in skywave_listener_webhook_busy_total.
  See docs/mounts-and-fallback.md.
- Passkey sign-ins started on the web admin, which need no session, are now kept apart from the security-key ceremonies of signed-in sessions and waiting second steps, and one address or IPv6 /64 may have at most 16 of them waiting, so that starting many no longer drops other people's key registrations, second steps or passkey sign-ins.
  See docs/web-admin.md.
- The wrong codes and keys counted toward a web admin account's lock, and the locks that make the next one longer, are now forgotten once 24 hours pass with no wrong code and no lock; before, only a right code or key forgot them, so occasional typos added up to a lock.
  See docs/web-admin.md.
- An MPEG audio or AAC frame is now passed to listeners only once the header of the next frame, or an ID3v2 tag, follows it, so a frame that lost bytes on the source's link, as an SRT link may when it drops a late packet, is dropped instead of being forwarded joined to the start of the next frame.
  Listeners receive such streams one frame later, about 26 milliseconds for MP3 at 44.1 kHz, and the last frame a source sends before it disconnects is not passed on.
  An Ogg page with a matching checksum is now enough for Skywave to find the pages of a stream, as one FLAC frame already was, instead of three pages in a row.
  See docs/formats.md.
- Skywave and skywave reset-two-step now take turns to change state.json, through a lock on a file named .state.lock in server.state_dir, so a reset run while the server signs a user in, or the other way round, can no longer be undone by the other's write.
  See docs/configuration.md.
- The configuration check now rejects a mount that sets its own hls_segment shorter than the hls_part it inherits from [mount_defaults], as it already rejected one that set its own hls_segment shorter than its own hls_part; such a mount advertised low-latency parts longer than its segments.
  See docs/configuration.md.
- skywave check now also reads the files the configuration names, as starting or reloading Skywave would: TLS certificates and keys, listener users, URL key and SRT passphrase files, relay password files, and state.json.
  A configuration that names a missing or unusable file, which start or reload would reject, now fails the check.
  The new -no-files flag keeps the previous behaviour, checking only the configuration file.
  See docs/configuration.md.
- A reload that renumbered the event webhooks while one of them was delivering could log the wrong webhook number in SW-EVENT-WEBHOOK-FAILED or SW-EVENT-DROPPED; the number is now read and changed safely.
- Three log lines that shared another line's message ID now have their own, so that each ID's entry in docs/troubleshooting.md describes every line logged with it: a security key ceremony that could not be started is now SW-WEB-KEY-START-FAILED instead of SW-WEB-SESSION-FAILED, a TOTP secret that could not be made is SW-WEB-TOTP-SECRET-FAILED instead of SW-WEB-SESSION-FAILED, and an Ultravox cipher key that could not be made is SW-ULTRAVOX-KEY-FAILED instead of SW-SOURCE-ATTACH-FAILED.
  Alerts on the old IDs for these failures need the new ones.
  The SW-SOURCE-ATTACH-FAILED entry now says how each protocol's source is refused, not only with status 500.
- Adding a security key or passkey now refuses an answer whose attestation is of any format other than none, which Skywave asks for, so that the parsers and checks of the other attestation formats in the WebAuthn library are never reached; browsers answer with none when asked to.
  See docs/web-admin.md.
- skywave ctl -password-file now refuses a first line longer than 1024 bytes instead of cutting it short and sending the start of it as the password.
- An HLS session that started while Skywave looked for idle sessions, which it does once a second, could be ended as idle at once, logging that its player stopped asking for the playlist; a new session now counts as used from the start.
- GStreamer no longer stops with "Could not determine type of stream" when an MP3 or AAC stream ends, switches to or from its fallback or changes its title one frame after a full HLS segment: that frame now ends the full segment, which is then one frame longer than hls_segment, instead of making a segment of its own.
  A full MP3 or AAC segment is listed once two more frames have arrived.
  See docs/hls.md.
- An MP3 or AAC segment no longer holds two frames that are together longer than hls_segment, which happened when each was longer than half of it, such as AAC frames of several raw data blocks at a low sample rate.
- The low-latency HLS playlist no longer lists a part longer than its PART-TARGET when the source sends a frame longer than hls_part, such as an AAC frame of several raw data blocks or a large FLAC block at a low sample rate: PART-TARGET and PART-HOLD-BACK now grow to cover that part while it is kept.
  See docs/hls.md.
- Low-latency HLS serves the fMP4 initialization segment that the segment being cut uses as soon as the playlist names it, rather than answer 404 until that segment is cut, as happened for a few seconds after an Opus or FLAC stream with other settings, such as the number of channels, or a stream of another format, took over.
- When a mount's stream changes to another format, such as from AAC to Opus, HLS playlists go on listing the segments cut before the change with their own extension, and Skywave serves them with their own Content-Type, rather than with those of the new stream.
  See docs/hls.md.
- Safari and other players built on AVPlayer no longer stop with an error now and then while they play the rewind playlist with low latency, mostly near a change of title: a playlist delta update now leaves out only segments that six target durations of whole segments follow.
  See docs/hls.md.
- HLS playlists and segments of a mount that only has address lists, listener_allow_from or listener_deny_from, are sent with Cache-Control: private, so that a shared cache in front of Skywave no longer hands them to addresses the mount refuses.
  See docs/hls.md.
- A reload that changes or removes the fallback a mount plays, or removes the mount, now sends fallback_ended, with the reason reload, so that a receiver of events no longer takes the mount to play a fallback it has left.
  See docs/monitoring.md.
- The burst of audio an upstream sends a relay in its first 2 seconds now adds at most one minute to the mount's unpaced_allowance, so an upstream can no longer send hours ahead at once and stay that far ahead of real time.
  See docs/sources.md.
- Skywave now makes server.state_dir when it first stores something in it, instead of when it starts or reloads: a rejected reload no longer leaves a new directory behind, and skywave reset-two-step run with sudo before the server stored anything no longer makes a directory owned by root that the server cannot use.
  See docs/configuration.md.
- SRT stream IDs are no longer logged as sent: in the Access Control form, the value of every key other than r, m, t and u, which Skywave reads, is logged as hidden, so a token a sender puts in its stream ID stays out of the log.
  See docs/monitoring.md.
- A mount playing its fallback now marks the change when another source takes the fallback mount over, or its source reconnects within reconnect_grace, so HLS players of the mount get EXT-X-DISCONTINUITY there and reset their decoder, as they already did for the mount's own sources.
  See docs/hls.md.
- Two reloads that overlapped, such as a SIGHUP and POST /api/v1/reload arriving together, could leave Skywave running an older version of the configuration file when the file changed between them, while both reported success; each reload now reads the file when its turn comes, so the last one applied is always the last one that read it.
  See docs/configuration.md.
- Skywave now tells systemd when it is ready, reloading and stopping, and the systemd unit's service type is now notify: systemctl start returns once Skywave listens on every configured address, systemctl status shows whether the last reload was applied or rejected and why, and a shutdown asks systemd to wait server.shutdown_timeout plus 15 seconds before killing it.
  With systemd 253 or later, a drop-in with Type=notify-reload makes systemctl reload wait until the reload is over.
  The unit now allows Unix sockets, which the notifications need; a copy of the unit made before this change needs AF_UNIX added to RestrictAddressFamilies and Type=notify added, or it keeps working as before without them.
  A notification that cannot be sent is logged as SW-SYSTEMD-NOTIFY-FAILED, and a NOTIFY_SOCKET Skywave cannot use as SW-SYSTEMD-SOCKET-INVALID.
  See docs/installation.md.
- The systemd unit now sets WatchdogSec=30s, and Skywave tells systemd regularly that it can still serve, only after checking that no accept loop is stuck handing a connection on and that the locks taken while serving can be taken; when part of it is stuck for good, it logs SW-WATCHDOG-STUCK, systemd ends it with SIGABRT, which writes every goroutine's stack to the journal, and starts it again.
  A stall that ends within three quarters of the interval never leads to a restart, and reloads, the state file, the log, SRT listeners and relays are left out of the checks, since a restart would not help them or they may legitimately wait.
  WatchdogSec=0 in a drop-in turns the watchdog off.
  See docs/installation.md.
- The systemd unit now starts a failed Skywave again after five seconds rather than at once, and sets no start limit; before, a configuration that could not start was retried five times within a second, after which systemd gave up for good, and the service stayed failed even once the file was fixed.
  It now comes up on its own within five seconds of the file being fixed.
  See docs/installation.md.
- A source that sends nothing but digital silence, every sample zero, for the new mount setting silence_warning, 30 seconds by default, is logged as SW-SOURCE-SILENCE and sends the new source_silent event; when it plays audio again an INFO line says how long the silence lasted and the new source_silence_ended event is sent.
  Skywave tells silence from fields of MP3 layer III, AAC in ADTS and FLAC frames, native or in Ogg, without decoding them, so quiet audio that is not exactly zero never counts; Opus, Vorbis and streams passed through are not checked.
  silence_warning = "0s" turns it off.
  See docs/monitoring.md.
- The length of a source's current run of digital silence is reported as silence_seconds in the source's timing in the JSON API, as the metric skywave_mount_source_silence_seconds, by skywave ctl mount and on the mount's page in the web admin.
  See docs/admin.md and docs/monitoring.md.
- A source that sends a short stream at once over HTTP and closes its connection without waiting for status 200, as ffmpeg does with a short file sent without -re, no longer loses the end of it: Skywave now holds the response until it has had to wait for more of the stream, about a second in all.
  Before, the response could reach the closed connection, whose system then dropped what it had yet to send, and the source was logged as SW-SOURCE-CONNECTION-LOST.
  A source that waits for status 200 before it sends anything still gets it at once.
  See docs/sources.md.
- skywave config makes a first configuration file: it asks, one line at a time, for the addresses, HTTPS, the administrator, the source login and the mounts, checks each answer as skywave check would, and can make random passwords.
  It never changes a file that exists.
  See docs/configuration.md.
- skywave set-admin-password sets the administrator's password in an existing configuration file, adding the administrator if there is none, and leaves the rest of the file, its comments included, as it is.
  See docs/web-admin.md.
- The administrator can change the configuration in the web admin: a new Configuration page shows the mounts, the settings of every mount, the server's settings, addresses, certificates and event webhooks, with advanced settings on pages of their own, and each can be changed, and added or removed where the file can have several.
  A change is listed and confirmed with the administrator's password, checked as skywave check does, written to the configuration file without touching its comments or other settings, and reloaded; the file is put back as it was if the reload is rejected.
  This is off unless the new setting admin.edit_config is true, and needs a configuration directory that Skywave can write to.
  See docs/web-admin.md, docs/installation.md and docs/security.md.
- A passkey added to the web admin after the account's last key was removed, or after adding its first one failed partway, now replaces the old one on the same device; before, the device kept both under the same name, and signing in with the old one was refused without saying why.
  A passkey that is not registered any more is now refused with a message that says so.
  A device that already holds such an old passkey keeps it until it is deleted there.
  See docs/web-admin.md.
- The Authenticator app page has a link that moves the QR code to the top of the window, since a phone cannot read it while something covers its lower part, such as VoiceOver's caption panel.
  The code is also half as large again, so that it can be read from further away, where it is easier to have all of it in view.
  See docs/web-admin.md.
- The QR code for setting up an authenticator app in the web admin is now visible; it was a black square, because the page's own Content-Security-Policy blocked the style that made its background white.
- A next address under an escaped path such as /admin%2Fx is no longer followed after a sign-in to the web admin, since it is no page of it; the sign-in leads to the overview instead.
- A form for bug reports on GitHub asks for the version, the system, the source, the player and the log, and reminds whoever fills it in to remove secrets.
- A page of known limitations, docs/limitations.md, says how settled Skywave is, what it leaves out, and on which systems it has been tested.
- A security policy, .github/SECURITY.md, says how to report a vulnerability in private, on GitHub or by email, and docs/security.md, which is about protecting a server, is now titled Securing a server and links to it.
- The documentation has a front page that lists its pages by what the reader wants to do, a guide from nothing to a first stream, and pages of their own for the web admin and skywave ctl; its pages link to each other.
  See docs/README.md.
- The documentation is also built as a website with Jekyll and published on GitHub Pages when a page changes on the main branch; scripts/site.sh prepares its sources.
- A [[mount]] table's preroll_file setting names an audio file that each listener hears on connecting, before the stream and in place of as much of it as the file lasts.
  preroll_title sets the title listeners receive meanwhile, and preroll_repeat_after how long a listener who heard the file must have been away to hear it again, 10 minutes by default.
  A source whose stream the file does not match is logged as SW-ROLL-MISMATCH, and listeners then receive the stream alone.
  See docs/rolls.md.
- The max_listener_duration setting, in [mount_defaults] and [[mount]], disconnects a listener who has stayed for that long, over HLS too; the time a listener webhook gives replaces it.
  skywave import-icecast converts Icecast's max-listener-duration to it.
- A [[mount]] table's postroll_file setting names an audio file that each listener hears after the stream, when it ends with nothing to follow it or when the listener's time is up, before it is disconnected; postroll_title sets its title.
  See docs/rolls.md.
- A [[mount]] table's midroll_files setting lists audio files that take the place of the source's stream for every listener, HLS listeners included, one at a time and in turn.
  POST /api/v1/midroll, skywave ctl midroll and a button of the web admin start the next, and midroll_interval starts one at intervals; midroll_title sets their title.
  The mount object of the JSON API names the files in its new midroll_files field.
  See docs/rolls.md.
- When Skywave ends an Opus stream that its source left open, the last page holds an empty frame, so that Apple's player goes on to the stream or fallback_file that follows instead of stopping.
- skywave import-icecast converts Icecast's intro, and RSAS's preroll and postroll, to preroll_file and postroll_file.
- A relay of an Ogg stream that had already run for more than about a minute is no longer taken for one that is hours ahead of real time, which made it stop reading, so that its listeners heard nothing, for up to an hour.
  Audio in Ogg is now measured by what its packets hold as well as by its granule positions, also in a fallback_file or another audio file that was recorded from a running stream.
- The HLS playlists of a mount are now encoded once each time they change and shared by all the listeners who load them, rather than encoded for each request; the playlist of a long hls_rewind, loaded by many players at once or by clients that read slowly, could take hundreds of megabytes.
- One HTTP/2 connection may now have at most 100 requests under way at once, instead of 250, the least that RFC 9113 recommends, so that one client holds less of the server's memory.
- HLS segments that hls_rewind keeps on disk now count toward the open-file limit while they are sent, and one address may load at most server.max_connections_per_address of them at once; a request beyond that gets status 503 and is logged as SW-HLS-FILE-LIMIT.
  Before, a client could take the file descriptors that connections and Skywave's own files need.
- Log lines about refused sources, refused metadata updates and administration requests on a server without an administrator, and those of Go's HTTP server, are now limited to 5 of each ID a minute for each address, as those about refused listeners already were; a client without a password could fill the log with them.
- When more than 4096 addresses had lines left out of the log, every further address shared one count of 5 lines a minute until Skywave restarted; addresses are now forgotten a minute after their first line.
- Answers with status 404 and every other refusal of a listener or an HLS request now carry Cache-Control: no-store.
  Without it, a cache in front of Skywave could keep the 404 of a segment that was asked for before it was cut, or of a mount whose source was away, and go on giving it to listeners.
- Turning on TOTP or adding a security key or passkey in the web admin now signs the account out everywhere else.
  Before, a session opened with the password alone stayed signed in for up to twelve hours, and could add a passkey of its own.
- A browser in which the administrator was asked to set up a second step can no longer add one, and sign in with it, once another browser has set one up; it must sign in again.
- Adding a security key or passkey in the web admin now asks for a code from the authenticator app, or a recovery code, besides the password, when the account has TOTP.
- Removing a security key or passkey in the web admin now asks for the password, so that someone at a browser left signed in cannot turn off an account's second step.
- skywave set-admin-password no longer undoes a change made to the configuration while it waited for the password, and refuses to write when the file is not the one it read.
  Run as root, it could before be led to replace another file by a user who can write to the configuration's directory.
- skywave config, run as root, now gives the new configuration file its group and mode before it closes the file, so that nobody who can write to its directory can have another file opened to that group instead.
- An Ogg source or relay that sends a stream of false page headers no longer keeps a CPU core busy: the checksums Skywave computes for them are limited in proportion to the data received.
- Recognizing the format of an SRT source that sends a long run of empty ID3v2 tags no longer takes time that grows with the square of their number.
- A sign-in to the web admin with a source password that a reload replaces while it is being checked no longer opens a session that the reload should have ended.
- One user of the web admin can have at most 100 sessions, so a mount's source user can no longer sign everyone else out by signing in many times.
- The web admin looks at the files that changed settings name only after the administrator's password, so a browser left signed in no longer tells what a file holds or whether it exists.
- Removing a mount or another listed table in the web admin keeps the comments after it that a blank line sets apart, such as a mount commented out for later.
- The configuration forms of the web admin say when the file gives a mount an empty value, such as an empty listener_allow_from, instead of saying that the setting for every mount applies.
- skywave import-icecast gives mounts whose paths differ only in punctuation or case, such as /live/one and /live-one, files of their own for listener accounts and relay passwords.
- skywave import-icecast turns a timeout longer than a year into a year, with a warning, where a very large number became a short time.
- skywave import-icecast no longer writes a configuration that is not valid TOML when the Icecast file holds a DEL character.
- skywave ctl shows control characters in a client's User-Agent or content type as U+FFFD, so a listener can no longer send escape sequences to the terminal that it runs in.
- Cover art of a mount that is not open to everyone is sent with Cache-Control: private, so that a shared cache does not give it to addresses the mount refuses.
- The title of a pre-roll or mid-roll no longer stays on ICY players after the file when the stream has no title of its own: the player is told that there is none.
- A native FLAC listener moved to another mount before it received any of the stream is sent the fLaC marker and STREAMINFO, without which its player could decode nothing.
- A listener being moved to another mount whose stream changes to another format before the listener has switched is disconnected instead of being sent data its player cannot decode.
- A blocking playlist reload that resumes an ended HLS session is kept by caches for six target durations only when the playlist holds the segment or part it asked for.
- Over HTTP/2, an HLS playlist or part request that waits for more than 30 seconds, as with segments of over 10 seconds, is answered instead of reset.
- A reload with a larger hls_window or a longer hls_rewind no longer makes a playlist list segments again that had left it: it grows with the segments cut from then on.
- A log that cannot be written no longer holds up requests and the service watchdog when a reload gives a mount an audio file that does not fit its stream, or when a mount's fallback starts.
- When another source takes over an Ogg mount near the end of a mid-roll, listeners no longer receive an end page of a link that never began, and the mid-roll's link is always ended.
- Pages of other sites can ask for a stream with ICY metadata and read icy-metaint: Skywave answers the OPTIONS request that browsers send first, where it answered 404.
- skywave config, set-admin-password and import-icecast -output write only in a directory that belongs to the user they run as, root included, and otherwise say which user to run them as.
  See docs/configuration.md, docs/web-admin.md and docs/migrating.md.
- skywave check warns of each file that the configuration names, the configuration included, that is in a directory that users other than root and the configuration directory's owner can change, where one of them could put a link to another file in its place.
  Run as another user than that owner, it says so, since it cannot then show that Skywave can read every file.
  See docs/configuration.md.
- The packages make /etc/skywave belong to the user skywave with mode 0700, and the documentation has its files made and changed as that user, with sudo -u skywave, instead of root with the group skywave.
  admin.edit_config under systemd needs ReadWritePaths=/etc/skywave, and no longer /etc/skywave made writable by the group skywave, where the service's user could put a link to a system file in place of a file that root then changed.
  If you set up /etc/skywave as the page said before, give it and its files to the user skywave, with modes 0700 and 0600, as docs/installation.md describes.
- The certbot deploy hook reads the certificate and key as root and writes them into /etc/skywave as the user skywave, with mode 0600, and follows no link to a directory there; copy it again if you installed it under /etc/letsencrypt.
- On Linux, skywave serve restricts itself with Landlock once it has read its configuration: it may read only the directories its configuration names, /etc and the system files Go needs, write only in server.state_dir, server.cache_dir and, with admin.edit_config, the configuration's directory, and never run a program.
  A reload that needs a directory that was not allowed at start is rejected and asks for a restart, and server.state_dir is now made when Skywave starts.
  skywave serve -no-landlock turns it off.
  See docs/security.md.
- On Linux, every other skywave command also restricts itself with Landlock to what it needs: check writes nothing, set-admin-password writes only in the configuration's directory, reset-two-step only in server.state_dir, config and import-icecast only where they make their files, and none may run a program.
  import-icecast reads only the icecast.xml it converts.
  See docs/security.md.
- The packages build again: the documentation's front page, docs/README.md, is installed as /usr/share/doc/skywave/README.md in place of the repository's README.md, whose links lead into a docs directory that the packages do not have.
- skywave set-admin-password, and the web admin with admin.edit_config, now write only in the directory that holds the name of the configuration file given with -config, under Landlock too, instead of in the directory of the file a link there leads to.
  set-admin-password refuses a configuration file that is a link to another directory, and checks the owner of the directory that holds the name; skywave serve logs SW-LANDLOCK-CONFIG-LINK at start when admin.edit_config is true and the file is such a link.
  Before, the rules let a link in the configuration's directory open the directory of the file it led to for writing.
- server.landlock is gone, and a configuration that sets it is refused: skywave serve -no-landlock turns Landlock off instead, so that the user Skywave runs as, who may change the configuration file, cannot turn it off for Skywave's next start.
  The other commands always restrict themselves where the kernel offers Landlock.
- The web admin's configuration forms ask the browser not to fill in their lists, such as server.proxy_protocol_from or listener_allow_from, where browsers offered saved postal addresses because the labels speak of addresses.
  Their fields now carry an autocomplete value that browsers do not know, which Chrome honors where it ignores "off" for fields that look like postal addresses, and the form carries autocomplete="off" for the other browsers.
- Under Landlock, host names resolve again where /etc/resolv.conf or another file that name resolution or the trusted certificates use is a link out of /etc, as with systemd-resolved: Skywave and its commands may now read the directory the link leads to.
  Before, relays, webhooks and skywave ctl failed to resolve any host name on such systems.
- A command given a pipe as a file, such as skywave ctl -password-file /dev/stdin, no longer refuses to run under Landlock with a message asking to report a bug: the kernel takes no Landlock rule for a pipe, and none is needed.
- Under Landlock, Skywave may no longer read its own environment in /proc, only the entries its metrics use, so that a configuration file setting cannot send that environment elsewhere, and it may write in server.cache_dir only while a mount keeps its rewind on disk.
  The root directory is never allowed, whatever a setting, a variable or the place of a file names, since a configuration that Skywave may rewrite with admin.edit_config would otherwise widen what Landlock allows from the next start on.
- The web admin refuses to name, for the first time, a file other than audio outside the configuration's directory, such as a relay's password file or a file of listener accounts: Skywave sends a relay's password to the relay's host, so a password alone could otherwise send any file the server can read to another host.
- skywave reset-two-step refuses a server.state_dir that is a link or does not exist, and Skywave opens its lock files without following a link: a link put in a state or cache directory could otherwise make root create a file wherever it led.
- When a system call filter refuses Landlock, as an older systemd or a container's seccomp profile may, Skywave logs SW-LANDLOCK-BLOCKED instead of saying that the kernel offers no Landlock, and the shipped unit allows the Landlock system calls explicitly.
- The certbot deploy hook copies only the certificates its arguments name, and copies nothing without any: certbot runs the hooks in /etc/letsencrypt/renewal-hooks/deploy for every certificate, so the hook installed there copied the private keys of every other service on the machine into /etc/skywave.
  Move it out of renewal-hooks/deploy and attach it to Skywave's certificate with certbot reconfigure, as docs/installation.md describes.
- The documentation no longer has root change files in directories that the user skywave owns: state.json is restored and the configuration checked as that user, and import-icecast writes its result as that user.
  docs/security.md states which Landlock versions restrict truncating files and connecting to Unix sockets, and docs/installation.md that upgrading the package does not restart the service.
- An Ogg source whose packet of audio grows past 262144 bytes is disconnected with SW-SOURCE-STREAM-REFUSED, and HLS never holds more than that of one packet: pages that continued one packet forever made the HLS packager of an Ogg mount keep all of them, so a source could use up the server's memory within seconds.
- An Ogg source whose pages give no granule position, or one that never rises, has its pace measured from the duration of its packets, so unpaced_source applies to it: such a source was read at full speed, and listeners that could not keep up were disconnected.
- The web admin refuses to name a file that another setting already names, and to send a relay's password to a scheme, host or port where the configuration file does not send it: someone with the administrator's password could otherwise reuse one mount's relay password file, or point an existing relay elsewhere, and have Skywave send that password to a host of their choosing.
- A successful login clears the password backoff of its address only when the failures were all against the same credentials: any valid login, such as a listener account or a mount's source password, used to clear the count, so someone who held one could guess the administrator's password without limit.
- Over plain HTTP, the Icecast actions that use GET (/admin/metadata, /admin.cgi, /admin/killclient, /admin/killsource and /admin/moveclients) are refused with SW-CROSS-SITE-REFUSED when a browser loads them as a page or an image, or with a Referer of another site: browsers send no Sec-Fetch-Site there, so a page of any site could make a browser that had signed in disconnect a source or move listeners.
  docs/security.md now says the protection is complete only over HTTPS.
- Turning TOTP on in the web admin asks for the password again, as adding a key does, and the administrator's password is asked again to turn off a source user's second step: someone who took over a signed-in browser could otherwise turn TOTP on with an app of their own and lock the owner out, or remove a source user's second step.
- A mount's listener webhook is asked about at most 8 listeners of one IPv6 /48 at once, and its refusal of a listener without credentials is believed for 10 seconds for that address group: requests without credentials, which no backoff counts, from a few addresses or one /48 could otherwise keep all 32 webhook requests busy, so that other listeners were refused with status 503.
- /metrics refuses a request that came through a proxy, as its X-Forwarded-For, Forwarded or X-Real-IP header shows, when the proxy is not in server.trusted_proxies or names no client in X-Forwarded-For: such a request had the proxy's address, often 127.0.0.1, which the default server.metrics_from allows, so a proxy on the same machine opened the metrics to everyone.
  Such a refusal is logged as SW-METRICS-PROXY-REFUSED.
- A listener is sent at most 1024 of the mount's chunks in one write: a source of a format not split into frames, or a relay with a small icy-metaint, that sent a few bytes at a time made each listener hold a list of up to 65536 of them, about 1.5 MB per listener.
- Skywave logs SW-STATE-MISSING when the state file, which held a TOTP setup or a security key, disappears while it runs: it then takes every second step as off, so the users it protected sign in with their password alone, which went unnoticed.
- Skywave refuses to start or reload with a server.state_dir that other users than its owner can write to: they could replace state.json, whose own mode does not stop that, and turn off or set every second step.
- A passkey answer whose signature or origin is wrong no longer counts toward the lock of the account it names, only toward the backoff per address: a passkey's IDs are not secret, so anyone could send such answers from many addresses and keep the account's owner out.
- When the web admin holds 1000 sessions, a new sign-in ends the least recently used session of the user who has the most, instead of the least recently used of all: the source users of ten or more mounts, at 100 sessions each, could otherwise end the administrator's sessions.
- /status-json.xsl leaves out the mounts that have no public page, those with public_page = false or whose listeners must sign in, and its server_id no longer gives Skywave's version: anyone could read there the paths of private mounts and which known bugs the build has.
- The web admin's session cookie is marked Secure when server.public_url is an https address, not only when the sign-in came over TLS: behind a proxy that ends TLS, the cookie was otherwise also sent over plain HTTP to the same host.
- With admin.require_two_step set, turning TOTP off and removing the administrator's last key at the same moment, from two sessions, can no longer leave the administrator without a second step: each change checks the other second step again as it writes the state file.
- The web admin's configuration form asks for a new source password twice, and refuses to go on when the two differ.
- skywave hash-password and skywave set-admin-password ask for the password a second time when it is typed at a terminal, and do nothing when the two differ.
- skywave config asks for each typed password a second time, and asks for both again when the two differ.
- A source that streams over HTTP/2 is no longer disconnected about 10 seconds after it is accepted: the deadline of the response that accepted it stayed set, and over HTTP/2 a deadline that passes resets the stream even while nothing is being written.
- A metadata event stream served over HTTP/2 is no longer reset 10 seconds after its last event: the deadline of each write stayed set while the stream waited for news, and over HTTP/2 a deadline that passes resets the stream even while nothing is being written.
- A listener served over HTTP/2 is no longer disconnected when its mount sends nothing for longer than server.listener_write_timeout, as while a source that left is awaited within reconnect_grace: listeners over HTTP/1 stayed, but over HTTP/2 the deadline of the last write reset the stream when it passed, even though nothing was being written.
- A client that stops reading an HTTP/2 connection is disconnected after server.listener_write_timeout, connection and all: the stream of a stalled listener was reset, but the connection stayed open for good, its frame writer blocked on the full socket.
- docs/configuration.md says that over HTTP/2, server.read_header_timeout bounds only the TLS handshake and the PROXY header, and that a connection on which no request head is complete is closed after 30 seconds idle.
- The web admin refuses to change the scheme, host or port of an event webhook that has headers: the headers, which it never shows because they can hold credentials, would otherwise go to the new address with the next event.
- A FLAC frame that would last longer than 30 seconds, the longest hls_segment, by the sample rate its STREAMINFO declares, is left out of HLS: a source declaring 1 Hz made each frame last an hour, and with it the playlist's target duration, the time an HLS session holds a listener slot and the time a blocking request waits, up to 3 hours.
- A source that connects just as the reconnect_grace of a mount created on the fly ends streams to a new mount at the path: it could revive the removed mount, whose HLS stayed silent with nothing logged.
  A source that connects as the source of a mount whose table a reload removed leaves is refused without leaving that mount behind, which made the path refuse every source until a reload or a restart.
- skywave serve sees SIGINT and SIGTERM while a reload is under way: a reload stuck opening a file, such as a named pipe given as a users file, made it ignore every shutdown signal until it was killed.
- An account whose only second steps are security keys or passkeys must confirm one of them before another key is added or TOTP is turned on.
  Both asked such an account only for the password again, where a TOTP account also gives a code, so someone who took over a signed-in browser and knew the password could add a second step of their own.
- The web admin keeps a users, URL key or SRT passphrase file of a mount inside the configuration's directory whatever the mount's path: a mount whose path held the name of an audio setting, such as /fallback_file, could name any file there, as audio files may.
- The web admin refuses a link to a file that another setting names, as it refuses that file's own name.
- /status-json.xsl leaves out a mount for a client whose address the mount's listener_allow_from or listener_deny_from refuses, as the mount's public page and metadata already did.
- A web admin session may have at most 4 key challenges waiting, and the sessions of one user at most 16, so that one source user starting challenges quickly can no longer drop the administrator's key registration or sign-in.
- Skywave remembers the IDs of ended HLS sessions only for mounts with access rules that restrict listeners, the only ones that look them up: sessions on an open mount, which anyone can start, could fill the table and make players on a restricted mount start a new session.
- The song log finds which songs the HLS rewind still holds once for each change of the segments, rather than for every request: with short segments, a long rewind and titles that change often, each anonymous request could cost tens of milliseconds of CPU.
- When too many HLS segments wait for a slow disk, Skywave logs it without holding the stream's locks, so that a log sink as slow as the disk cannot hold up the source.
- A relay reads a StreamTitle that is not valid UTF-8 as windows-1252, as /admin/metadata and /admin.cgi do, rather than replacing each accented letter with U+FFFD.
- A source let in while a reload gave its path a [[mount]] table streams to that listed mount, or is refused when the table asks for another password, rather than to a second mount at the path that no listener could reach and that held a max_mounts slot until it left.
- docs/web-admin.md says that a source user's keys, like their TOTP, belong to the mount's path and outlive a change of its source user or password, and that a passkey then still signs in, so a mount passed to someone else needs its second step turned off.
- Skywave removes, makes and opens the directory of HLS segments in server.cache_dir through a handle on that directory that follows no link out of it, so that a server run as root cannot be made to write elsewhere by a link swapped in meanwhile.
- When a source leaves while a mid-roll with a midroll_title plays, the mount shows the source's title again while it waits for the source to come back, rather than the mid-roll's for the whole reconnect_grace.
- An Ogg Opus link cut between its OpusHead and OpusTags pages ends with an empty end page, rather than one holding an audio packet where OpusTags belongs.
- skywave serve, skywave check and skywave reset-two-step, run as root, also refuse a configuration file that another user can change, and one whose directory lies in a directory another user can change, not only a configuration directory another user can change.
- In Safari, VoiceOver reads the notice at the top of a web admin page once, since the focus goes to its first paragraph rather than to the notice as a whole, which Safari announced as a group.
- In Safari, a link from the list of errors of a web admin form to a field moves the focus to that field, rather than only scrolling to it.
- The sections of the web admin and the public pages are no longer named regions, which screen readers listed as landmarks and announced on the way in and out, one for each heading; only the two scrolling tables of a mount's page keep a region, so that their listeners and songs are no longer announced twice.
- The cover art on a mount's public page is described to screen readers as cover art of the song's album, or of the song when it has no album, rather than left out as decoration.
- A mount's public page announces each new song to screen readers while its player plays the station live, as the listener chooses in the menu Announce new songs: the title and artist, the title only, or nothing.
- The player of a mount's public page connects again once, 3 seconds later, when the stream is cut, as when the server restarts, and stops and says so when it is cut again within 10 seconds, rather than show Stop while nothing plays.
- The player of a mount's public page has a Mute button, which silences it without stopping it and is not remembered between visits.
- The web admin and the public pages give browsers an icon, the Skywave logo, and describe the logo at their top to screen readers, which it was hidden from.
  The logo now shows two arcs, like radio waves, across planet Earth.
  GET /admin/logo.svg serves it.
- The station index and the overview of the web admin show an icon, a clock whose rim ends in an arrow pointing back, before the name of each mount with an HLS rewind, which screen readers read as Rewind icon: earlier songs can be replayed, so that nobody has to open each one to find out.
  See docs/public-pages.md and docs/web-admin.md.
- A client with many addresses, such as many IPv6 /64 networks, can no longer hide the log lines of other addresses: once 4096 addresses are counted for an ID, new ones are counted with their /48 or /24 network, then their /32 or /16, before all of them share one count.
- Every skywave command, skywave serve included, refuses to run as root, whatever the configuration and whoever owns it, and logs SW-ROOT-REFUSED with how to run it as the user skywave; a port below 1024 needs only CAP_NET_BIND_SERVICE or a reverse proxy.
  See docs/security.md.
- skywave import-icecast reads icecast.xml from standard input when the file is named -, so that root only reads a file that only root can read, with cat, and the command runs as the user skywave.
  See docs/migrating.md.
- Relays, the cover art of relayed streams and event webhooks refuse to connect to loopback, private, link-local, unique local, multicast and unspecified addresses, IPv4 addresses written in IPv6 included, and log SW-DESTINATION-REFUSED.
  The address is checked as each connection opens, so redirects and host names that resolve to such an address are refused too.
  server.allow_private_destinations, which the web admin cannot change, allows them.
  Event webhooks no longer go through a proxy named in HTTPS_PROXY or HTTP_PROXY.
  See docs/security.md and docs/configuration.md.
- server.listener.http3 makes a TLS address also accept HTTP/3 over QUIC, on the UDP port with the same address and number, and announce it with an Alt-Svc header on its answers over TCP, listeners' streams included.
  Sources, listeners, HLS, metadata and the API work over it, with TLS 1.3 and without 0-RTT.
  It cannot be combined with proxy_protocol, and no [[server.srt]] table may name the same address.
  HTTP/3 connections count against server.max_connections_per_address, and a reload that turns it off keeps the open ones.
  A listener over HTTP/3 uses about 50 to 60 KB of Go heap, more than over HTTP/2, so the key is off by default.
  New log messages: SW-HTTP3-LISTEN-FAILED, SW-HTTP3-UDP-BUFFER-SMALL, SW-HTTP3-ACCEPT-FAILED, SW-HTTP3-CONNECTION-ENDED, SW-HTTP3-STOP-FAILED, SW-HTTP3-CLOSE-FAILED and SW-HTTP3-SHUTDOWN-FAILED.
  See docs/configuration.md.
- A source that stays connected while a reload changes its mount's source user name or password can keep updating the mount's metadata with the credentials it connected with, from its own address, until it disconnects.
  Before, each update was refused and counted as a failed login, so that the address was backed off and its other sources were refused too.
  See docs/security.md.
- The song log no longer keeps the cover art of its songs stored, as docs/metadata.md says: a source that sends a new image with each song filled its mount's share of the stored art, after 12 songs with images of 1 MiB, and every update with a new image, its title included, was then refused with status 507.
  The images of the current song and of the metadata history stay, as before.
- An Ogg fallback_file or roll whose every page of audio continues a packet of the page before is refused at start, by skywave check and on a reload.
  No player can start in such a file, so Skywave played it to nobody and held its audio in memory, more of it for as long as the mount had no source.
  See docs/configuration.md.
- A listener who connects to a native FLAC mount while a fallback or a second source with smaller blocks plays keeps hearing it when the first source comes back: it is told the largest block and frame sizes of the whole stream, not those of the smaller blocks only, for which players made with ffmpeg refused every frame of the first source.
  See docs/mounts-and-fallback.md.
- A source that goes on with other parameters without reconnecting, as one that sends MP3 files as they are does when it goes from a stereo file to a mono one, can reconnect within reconnect_grace with the parameters it had when it left.
  Before, its listeners were disconnected, and SW-SOURCE-INCOMPATIBLE named a difference with the parameters it had begun with.
  A fallback whose source does so is compared with the mount's own stream again, and refused if it no longer matches.
  See docs/mounts-and-fallback.md.
- When a source takes a mount over and leaves without having sent anything, the mount's fallback is compared with the stream listeners still receive, and SW-FALLBACK-REFUSED says so when it does not match, rather than ending that stream without an explanation.
- A listener who is moved to another mount while it still receives an earlier stream of its old mount, in another format, is disconnected, so that its player connects again, rather than sent audio its decoder was not set up for.
  See docs/mounts-and-fallback.md.
- A source that declares application/x-ogg, audio/x-ogg, audio/speex, audio/x-mpeg, audio/x-mp3 or audio/mpeg3 has its stream split into pages or frames like the other names of the same formats.
  Before, Skywave accepted these names but passed the stream through as it arrived, so listeners who connected after the start of an Ogg stream never received its header pages, and the mount had no HLS and no fallback.
  See docs/formats.md.
- A relay whose upstream answers with a stream but never sends any audio is reported: each attempt counts as failed and is logged as SW-RELAY-CONNECT-FAILED, and relay_failed follows after 30 seconds, as for an upstream that refuses the relay.
  Before, each such answer counted as a stream, so relay_failed was never sent, and relay_recovered could come before any audio.
  See docs/sources.md.
- A programming error (a panic) while a connection's PROXY header is read or its TLS handshake is completed, or in a relay, is logged as SW-HTTP-PANIC and ends only that connection, as it does in every other connection, rather than the whole server.
- Removing a security key or passkey in the web admin ends the account's other sessions, and turning off a source user's second step on the mount's page ends all of that user's, so that a session the key opened does not outlive it.
  docs/security.md now says to look for unknown passkeys after a password has leaked.
  See docs/web-admin.md.
- listener_deny_from, listener_allow_from, server.metrics_from, server.trusted_proxies and server.proxy_protocol_from match clients that connect from a link-local IPv6 address, such as one in fe80::/10.
  Before, no range matched one, so a mount that denied "::/0" still let a listener on the same network in, and an allowed link-local range let no one in.
- With a relative -config, such as the default skywave.toml, the web admin accepts the relative name of a file in the configuration's directory; before, it said that the file was outside the directory.
- The web admin no longer lets a setting name a file that another setting names already when its name is spelled in another way that leads to the same file: its absolute path while -config is relative, another letter case where the file system takes both, or a hard link.
- skywave import-icecast warns about a relay from an address of this machine or of a private network, which gets no stream until server.allow_private_destinations is true, and about the limit of 32 listeners for each address when icecast.xml allows more clients.
  See docs/migrating.md.
- Turning hls on by a reload starts cutting segments of an Ogg Opus or Ogg FLAC stream at once, as docs/configuration.md says, rather than when its source starts a new link of the chain, which it may never do.
- After a pause, the HLS segments of a source whose first audio makes more than a segment at once, such as a relay that receives a burst, are dated from when that audio arrived.
  Before, EXT-X-PROGRAM-DATE-TIME was behind by the whole pause, and caught up by a millisecond for each second.
- When an Ogg FLAC stream goes on with larger blocks than before, Skywave logs SW-FLAC-LARGER-BLOCKS: players built on ffmpeg, such as mpv, cannot decode such a stream and stay silent until they connect again, although the stream is correct.
  See docs/troubleshooting.md, which says how to avoid it.
- The player of a station's page follows what its listener pressed last: pressing Stop, or playing an earlier song, while the live stream still connects no longer ends with the message that the stream could not be played, or with a button that says Play while a song plays.
  An earlier song played in the seconds after the live stream was cut is no longer replaced by the live stream.
- Mute keeps the player silent when an earlier song starts or ends, as docs/public-pages.md says, instead of only looking pressed.
- The page of a station goes on following the songs after the server, or a proxy before it, answered once with an error, as while Skywave restarts.
  Before, the song shown stayed the same until the page was loaded again.
- The button that signs in with a passkey, or adds or uses a security key, keeps the focus while the key is asked for and after a refusal, so that a screen reader does not lose its place.
- The button Cancel and start again of the second sign-in step can be read in the light colour scheme, where its text was white on a nearly white page.
- Over HTTP/3, a page, status answer or other short response that its client does not read ends after 30 seconds, as it does over HTTP/1.1 and HTTP/2, instead of being held for as long as the client keeps its connection open.
- Listeners over HTTP/3 stay connected while their mount sends nothing for more than 30 seconds, as with a reconnect_grace longer than that.
  Before, their connection was closed as idle, although listeners over HTTP/1.1 and HTTP/2 stayed.
- The HTTP/3 handshakes under way on one address are limited, so that a flood of packets with forged addresses can no longer fill the memory: from 64 on, a new client first shows that it receives packets at its address, and beyond 1024, connections are refused, logged as SW-HTTP3-HANDSHAKE-LIMIT and counted by the new http3_handshakes reason of skywave_connection_refusals_total.
  A client that has shown its address counts against server.max_connections_per_address from then on, rather than once its handshake is done.
- skywave import-icecast no longer says that a mount with `<hidden>` still appears in /status-json.xsl: it is left out of it.
- The web admin's hint for the clock drift warning gives the values the setting accepts, 1 to 1000000, instead of a 0 that is refused.
- An HLS session no longer ends while its player waits for audio with a blocking playlist reload, as when a source pauses for longer than the session may go without a request.
  See docs/hls.md.
- A configuration reload is logged, counted and reported as an event also when the client that asked for it disconnects before it is done.
- A state file that disappeared is logged as SW-STATE-MISSING also when a configuration reload comes before the next sign-in.
  Before, the reload opened the state directory anew, so nothing said that the second steps were gone.
- /health answers HEAD, which some monitoring systems send, instead of refusing it with status 405.
  See docs/admin.md.
- When a form of the web admin is sent after its session has ended, the sign-in page says that nothing was carried out, and leads back to the form's page.
  Before, it looked like any sign-in page, and what was sent was lost without a word.
  See docs/web-admin.md.
- A mount that plays its fallback announces the name, genre and other stream details of the fallback's new source when another one takes over there, instead of keeping those of the first.
- Skywave warns when a TLS certificate is about to expire, with SW-TLS-CERTIFICATE-EXPIRING from 14 days before, or a sixth of its lifetime when that is shorter, and with SW-TLS-CERTIFICATE-EXPIRED once it has.
  The new metric skywave_tls_certificate_expiry_time_seconds gives each certificate's expiry.
  See docs/security.md.
- A listener that connects to a mount whose burst_size is as large as its buffer_size is no longer disconnected now and then before it receives anything: it starts at the oldest audio still held.
- Two headers of an [[event_webhook]] table whose names differ only in the case of their letters are refused; before, one of the two was sent, not always the same.
- A configuration file that begins with a byte order mark, which some editors on Windows add, is refused with a message that names it and says what to do, rather than as an invalid character that no editor shows.
- Skywave refuses a change of the second steps that would make state.json larger than it can read, 4 MiB, instead of writing a file that stops the next start.
- The new metric skywave_event_webhook_events_total counts the events sent to event webhooks, given up and dropped, so that monitoring notices when the webhooks themselves fail.
  See docs/monitoring.md.
- A long title in UTF-8 that its sender cut in the middle of its last character, from a relay, /admin/metadata or a Shoutcast source, loses that character only; before, all its accented letters were garbled, since it was read as windows-1252.
- The name, description and genre that a source or a relay's upstream declares in Latin-1 or windows-1252 are read as such, like titles, instead of having their accented letters replaced.
- White space between the fields of an ICY metadata block, or after the last one, no longer ends up in the title of a relayed stream together with the next field.
- skywave check, a start and a reload refuse listen addresses that can never work, with a message that says why: a mistyped IPv4 address, a host with a space or another character no host name has, the same IPv6 address written in two ways, and ":8000" together with "0.0.0.0:8000" or "[::]:8000".
  Before, the file was called valid and the start failed.
- server.read_header_timeout must be at least 1s.
  A shorter one, such as "10ms" written for "10s", closed the connections of distant clients, the web admin's included, with nothing in the log.
- skywave import-icecast warns about a setting that should be 1 or 0 and is something else, such as `<ssl>true</ssl>`, instead of taking it as 0 in silence.
  See docs/migrating.md.
- skywave check says in a note when SRT is set up only in part: a mount with srt_passphrase_file but no [[server.srt]] table, or the reverse.
  See docs/configuration.md.
- docs/sources.md shows how to stream with Liquidsoap.
- When the web admin refuses a wrong password or code on the Authenticator app page or on a page that asks to confirm, the title begins with Not done, the message gets the focus, and it is tied to the field at fault, as in the other forms, so that a screen reader does not read what seems to be the same page again.
- The player's Mute button is an outline while it is not pressed and filled while it is, so that it can be seen that the player is muted.
- Show all songs keeps its link when the server cannot give the songs, and says so next to it, instead of removing it as if all songs were shown, or leaving the page and stopping the player.
- A song of Recently played whose replay fails because it is no longer kept says Audio no longer available from then on, also when the song log has dropped it too, as after Skywave restarts.
  See docs/public-pages.md.
- Cover art that cannot be loaded stays hidden on the station index when the page updates itself, and is hidden on a mount's page in the web admin too, instead of showing as an empty box.
- skywave ctl says that flags go before the command when one is given after it, and words the number of arguments a command takes properly.
- skywave check says in a note which addresses take Shoutcast sources from the network, since those send their password and stream unprotected, Ultravox included, and which mounts have an SRT passphrase shorter than 20 characters, since it can be guessed from a recorded connection.
  docs/security.md now lists what SRT's encryption does not protect against.
  See docs/configuration.md and docs/security.md.
- skywave check says in a note when a source_user is also admin.user, since the title updates of a source that logs in with it are refused.
  See docs/admin.md.
- At the end of the setup wizard, the address of the web admin is an https one when HTTPS was set up and the address is one of a network.
- Temporary files that a crash left in server.state_dir while state.json was written, which hold the same secrets, are removed at the next write.
- A configuration file saved in the web admin is flushed to disk together with its directory, so that a power cut right afterwards does not bring the old one back.
- The page for a station that does not exist leads to the list of stations rather than to the administrator's sign-in page.
- The page that reviews a new table of the configuration has a proper title, such as "Add a mount?" instead of "Save add a mount?".
- skywave import-icecast keeps the query of a relay's mount, such as /live?token=x, as the query of relay_url instead of escaping its question mark.
- The message about a configuration key in the wrong table names the tables it belongs in.
- docs/formats.md and docs/troubleshooting.md say that a WebM or Matroska stream plays only for listeners connected from its start.
- The memory figures per listener in docs/installation.md count the goroutine stacks for every protocol, and those over HTTP/3 are the ones the load test measures.
- docs/installation.md explains how to upgrade a binary installed by hand, and the pages agree about which systems run the automated tests.
- Several documentation pages were corrected: where to reset a lost password, how long a killed relay takes to connect again, what a reload does with server.allow_private_destinations and the Shoutcast keys, finding who holds a port on macOS, TLS for the administration endpoints, the path in the Landlock drop-in, the reasons a listener is disconnected, and comments inside a list changed in the web admin.
- An SRT source that gives the right passphrase but announces packets too small for SRT is refused and logged as SW-SRT-ACCEPT-FAILED; before, each such connection made Skywave allocate up to 4 GiB of memory, which could end the whole server.
  See docs/troubleshooting.md.
- An SRT source whose packets pile up in its receive buffer, because it sends them faster than their timestamps say they are to be played, is disconnected once more than 25600 are waiting, and logged as SW-SRT-BUFFER-FULL; before, they took ever more memory.
  See docs/sources.md and docs/troubleshooting.md.
- Removing a security key or passkey in the web admin asks for the same proof as adding one: a code when TOTP is on, or else one of the account's keys, besides the password.
  Before, someone who took over a signed-in browser and knew the password could remove the owner's keys and then add their own.
  See docs/web-admin.md.
- A listener without credentials that a mount's webhook refused no longer keeps others behind the same address out for 10 seconds: the refusal is believed for the same link and application only.
  An address that has 32 different requests refused within 10 seconds is refused without the webhook being asked.
  See docs/mounts-and-fallback.md.
- Event webhooks try an event again for 10 minutes, with waits that grow to a minute, instead of three times within 3 seconds, so events are no longer lost while the service restarts or the network is down.
  The new log message SW-EVENT-WEBHOOK-RETRYING says that a webhook keeps failing.
  An event refused with a status from 300 to 499, other than 408 and 429, is given up at once.
  See docs/monitoring.md and docs/troubleshooting.md.
- A source whose clock runs a little fast is no longer slowed down, or disconnected where unpaced_source is "refuse", once it has gained unpaced_allowance after hours or days: a lead that grows by up to one part in a thousand of the time that passes does not count against the allowance.
  See docs/sources.md.
- An SRT source that sends faster than real time no longer loses audio without a word while it is read at real-time pace, nor is it disconnected later for sending no whole frames: up to 2 MiB of its audio wait in memory, and past that it is disconnected and logged as SW-SRT-UNPACED.
  See docs/sources.md and docs/troubleshooting.md.
- Listeners go on hearing a mount's fallback until the source that connects has sent its first audio, instead of losing it as soon as the source connects.
  A relay whose server answers but sends nothing no longer silences the mount for source_timeout at every retry, and a dejitter_buffer no longer leaves a gap as long as the buffer when the mount leaves its fallback.
  fallback_ended is sent at that moment too.
  See docs/mounts-and-fallback.md.
- Under the systemd unit, as many connections may wait to be accepted as net.core.somaxconn allows, 4096 on current kernels, instead of 128, so that listeners who all reconnect at once are no longer made to try again.
  The unit no longer sets ProcSubset=pid, which hid that setting; an installed copy of the unit needs the same change.
- Skywave's own pages load the cover art it stores from the address the page was opened at, such as another port, instead of the one in server.public_url, so that it comes over the same connection as the page.
  The artwork_url field that players and the API read keeps the full address.
- A mount whose stream changes from Opus or FLAC to AAC or MP3, or the other way, plays on in Safari and other AVPlayer players instead of going silent for good, and ffmpeg and mpv can open it at once.
  Its HLS playlists no longer list both kinds of segments: they begin at the first segment of the new stream.
  See docs/hls.md.
- A mount that has gone off the air no longer serves its last HLS segments without limit: once they are older than the playlist is long, 40 seconds by default, hls.m3u8 answers 404 as the classic stream does, until a stream starts.
  Listeners who came hours later heard the last seconds as if they were live, and Apple's player could play them again and again.
  The rewind playlist stays.
  See docs/hls.md.
- Play on a mount's public page plays the mount's HLS, about 12 seconds behind the source with the default settings, and goes to the classic stream by itself when there is no HLS or it does not start.
  On a mount with a preroll_file or a postroll_file, which HLS listeners do not hear, it plays the classic stream as before.
  The page then shows, and announces, the song that is heard rather than the one the source plays at that moment.
  See docs/public-pages.md.
- The player of the public pages says that the connection may be too slow for the stream when the sound does not come for 15 seconds or stops three times within a minute, instead of only going between Waiting for the stream and Playing.
- The Volume slider of the public pages works on iPhones and iPads, for MP3 and AAC streams and their earlier songs, on a page opened over HTTPS.
  Browsers there ignore the volume that a page sets for what they play themselves, so the page's script decodes the audio.
  See docs/public-pages.md.
- A metadata update whose cover art or artwork_url cannot be used sets the song and the other fields without the image, instead of being refused as a whole, which left the previous title in place.
  The answer says why the image was left out, in art_left_out for POST /{mount}/metadata, and the log says so as SW-METADATA-ART-LEFT-OUT.
  An artwork_url longer than 1024 bytes is left out in the same way, instead of being cut to an address that leads nowhere.
  See docs/metadata.md.
- A reload that changes the password of the administrator or of a mount's source user logs SW-WEB-KEYS-KEPT when that account has security keys or passkeys, which still work: a passkey signs in without the password.
  skywave set-admin-password says so too when server.state_dir is set.
  See docs/web-admin.md.
- An MP3 mount no longer clicks loudly when it switches to its fallback mount, when a listener is moved to another mount, or when a relay or a source whose stream begins partway follows another stream.
  The first frames there could refer to data of frames that the listeners never received, which players took from the stream before; Skywave now empties those frames, as it already did after a mid-roll or a pre-roll.
  See docs/formats.md.
- A native FLAC source that goes on with another FLAC stream on the same connection, as when files are sent one after another, is followed.
  Skywave took the second stream's frames for those of the first even when their sample rate or number of channels was another, so that new listeners received a STREAMINFO that did not match, and disconnected the source when a file held a picture of more than 64 KiB.
  Listeners stay connected when their players can go on, and are otherwise disconnected with SW-SOURCE-NEW-STREAM so that they start the new stream anew.
  See docs/formats.md.
- The web admin no longer says that a saved configuration is in use when part of it waits for the next start of Skywave, as a new server.cache_dir or the latency of an SRT address does, and names what waits.
  POST /api/v1/reload names it in restart_pending, and skywave ctl reload prints it.
  See docs/admin.md.
- The metadata form on a mount's page comes back with what was typed when an update is refused or its cover art is left out, with a link to the field at fault, instead of empty.
  See docs/web-admin.md.
- The sound of an SRT source no longer stops for about 4 seconds when the 32-bit timestamps of its packets start again from zero, about every 71 minutes: an error in the clock correction of the SRT library held packets back.
  Packets of an SRT source that cannot be decrypted are dropped instead of being passed on as audio, and two sources whose encoders choose the same SRT socket ID can stream at once.
- An SRT address whose socket fails is bound again by itself, instead of taking no source until Skywave restarts, which on Windows anyone could cause with one UDP packet larger than SRT allows.
  SW-SRT-LISTEN-FAILED is written when it happens, at most 5 times a minute, and SW-SRT-REBIND-FAILED when the address cannot be bound.
  See docs/troubleshooting.md and docs/limitations.md.
- A mount with both a fallback and a fallback_file plays its file as soon as the fallback has lost its source too.
  Before, its listeners received nothing until the fallback's reconnect_grace had passed, 3 seconds by default, unless the fallback had a file of its own.
  See docs/mounts-and-fallback.md.
- On a mount's public page, the link that shows all the songs moves the focus to the first song added only when the focus is still on the link once the songs have loaded, rather than taking it from where a visitor on a slow connection has gone meanwhile.
  See docs/public-pages.md.
- The buttons that replay a song on a mount's public page name its artist as well as its title to screen readers, and when it started if the song log has the same song more than once, so that songs with the same title can be told apart.
  See docs/public-pages.md.
- skywave import-icecast converts the relays of an RSAS server that name their stream with a `<url>`, https included, or inside a `<master>`, instead of leaving them out with a warning that they have no `<server>`.
  See docs/migrating.md.
- skywave import-icecast gives a relay without a `<mount>` block the settings of the default mount, such as its max-listeners and burst-size, instead of the global ones.
  See docs/migrating.md.
- skywave import-icecast warns when a mount's fallback may be an audio file that Icecast or RSAS loops, and gives the fallback_file line that makes Skywave play it.
  See docs/migrating.md.
- An HLS playlist always lasts at least three target durations before segments leave it, as RFC 8216 asks: it lists more than hls_window segments while those are too short for that, as with an hls_window of 3, an hls_segment that is not a whole number of seconds, or a source that changes titles every second.
  A segment that has left the playlist can be fetched for its own length and that of the longest playlist that listed it, also when the segments after it are shorter.
  See docs/hls.md.
- A relay of another Skywave or RSAS server takes over all 32 extended fields that an update may hold; it dropped every field when there were that many, since the song came as one more.
  When a relay cannot use the fields its upstream sends, it now says why in the log, as SW-RELAY-FIELDS-LEFT-OUT.
  See docs/metadata.md.
