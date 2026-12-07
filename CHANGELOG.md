<!--
SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
SPDX-License-Identifier: MIT
-->

# Changelog

All notable changes to Skywave are recorded here. Releases follow semantic versioning.

## Unreleased

### Added

- The skywave command, with a help subcommand that lists the available subcommands. Exit status 2 reports an invalid command line.
- skywave check validates a TOML configuration file and reports every problem in it with its file, line and column. Unknown keys are errors.
- The [server] table with listen, shutdown_timeout, read_header_timeout and max_header_bytes. By default Skywave listens on port 8000 of every IPv4 and every IPv6 address. See docs/configuration.md.
- skywave serve listens on every address in server.listen, answers requests it does not serve with status 404, and shuts down gracefully on SIGINT or SIGTERM within server.shutdown_timeout. A second signal stops it immediately; SIGHUP is logged and ignored. See docs/installation.md.
- Readable text logs on standard error, with message IDs on every warning and error. See docs/monitoring.md and docs/troubleshooting.md.
- The [log] table: log.level selects the least severe level written, and log.format selects the text format or JSON lines. See docs/configuration.md and docs/monitoring.md.
- skywave hash-password reads a password from standard input and prints an argon2id hash in PHC string format. The -memory, -time and -threads flags set the hash's costs, which default to 64 MiB, 3 passes and 4 lanes. See docs/security.md.
- The [mount_defaults] table holds the settings every mount uses, including the source user name and the argon2id hash of the source password, which every configuration must now set. [[mount]] tables define mounts by path and may override any of those settings. See docs/configuration.md.
- Sources can stream to a mount with HTTP PUT, in chunked encoding, with a Content-Length or until the connection closes, or with the SOURCE method. One source per mount; others are refused with status 403. A source that sends nothing for mount.source_timeout is disconnected. See docs/sources.md.
- Listeners can play a mount with GET, receiving the mount's burst_size in bytes of recent data at once and then the live stream. A listener that falls behind the mount's buffer, or does not accept a write within server.listener_write_timeout, is disconnected with a logged reason. server.listener_send_buffer sets the socket send buffer for listeners. See docs/mounts-and-fallback.md.
- A mount's on_source_conflict setting chooses whether a source that connects to a mount that already has one is refused, the default, or takes the mount over. See docs/mounts-and-fallback.md.
- A source can stream to any valid path without a [[mount]] table: Skywave creates a mount there with the settings in [mount_defaults] and removes it when the source disconnects. server.max_mounts limits how many such mounts exist at once, 100 by default, and 0 turns them off. See docs/mounts-and-fallback.md.
- Sources that declare MPEG audio (audio/mpeg) or AAC in ADTS (audio/aac, audio/aacp) are split into whole frames: listeners start at a frame boundary, ID3v2 tags and data that is not part of a frame are dropped, a truncated last frame is never sent, and a source that sends no frames of its declared format is disconnected. Other formats are passed through as before, with a warning. See docs/formats.md.
- Ogg streams, declared as application/ogg, audio/ogg, audio/opus or audio/vorbis, are split into whole pages with their checksums checked. The header pages of Opus, Vorbis, FLAC and Speex streams, up to 262144 bytes, are kept and sent to every new listener first, and listeners join on a page that begins a new packet, so they can decode from the first byte. Chained streams keep working for connected listeners, and a joining listener gets the headers of the link it starts in. A stream Skywave cannot follow is disconnected and logged as SW-SOURCE-STREAM-REFUSED. See docs/formats.md.
- Native FLAC streams, declared as audio/flac or audio/x-flac, are split into whole frames, found by their header and frame checksums. New listeners receive the fLaC marker and STREAMINFO first, then start at a frame; other metadata blocks, such as embedded pictures, are dropped. Frames may be up to 131072 bytes. See docs/formats.md.
- The ARTIST and TITLE fields of the comment header of each link of a chained Ogg stream set the mount's title, as "Artist - Title", so listeners asking for ICY metadata receive it. See docs/metadata.md.
- ICY metadata for listeners that send Icy-MetaData: 1: an icy-metaint header and a metadata block every icy_metaint bytes, set by the new mount setting icy_metaint, 16000 by default. See docs/metadata.md.
- GET /admin/metadata?mount=...&mode=updinfo&song=... sets the title of a mount's current source, authenticated with the mount's source credentials, as Icecast-compatible sources such as Liquidsoap send it. The title is cleared when the source disconnects. Titles may be sent in UTF-8 or windows-1252; text labeled ISO-8859-1 is read as windows-1252, as the WHATWG Encoding Standard specifies. See docs/admin.md and docs/metadata.md.
- Addresses that send 3 wrong source user names or passwords are refused for a while without checking passwords, with status 429 and a Retry-After header: 2 seconds, doubling with each further failure up to 5 minutes, and logged once per delay as SW-AUTH-BACKOFF. IPv6 addresses are grouped by /64. See docs/security.md.
- A successful source login is remembered for 15 minutes as an HMAC of the mount path, user name and password under a random key made at startup, so repeated metadata updates and reconnects with the same credentials skip the argon2id check. The password itself is never kept. See docs/security.md.
- contrib/systemd/skywave.service, a systemd unit that runs skywave serve as a dynamic user in its own user namespace, reads the configuration through LoadCredential so the file can stay readable by root only, and gives the service no capabilities, a read-only file system, no view of other processes or system information in /proc, only IPv4 and IPv6 sockets, and restricted system calls. It needs systemd 247 or later. docs/installation.md describes installing it and allowing ports below 1024.
- server.max_listeners and a mount's max_listeners setting limit how many listeners are connected at once; listeners over a limit are refused with status 503. At startup Skywave warns when the open-file limit is too low for server.max_listeners. See docs/mounts-and-fallback.md and docs/installation.md.
