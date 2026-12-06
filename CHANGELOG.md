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
- skywave hash-password reads a password from standard input and prints an argon2id hash in PHC string format. See docs/security.md.
- [[mount]] tables define mounts, each with a path and a source user name and argon2id password hash. See docs/configuration.md.
- Sources can stream to a mount with HTTP PUT, in chunked encoding, with a Content-Length or until the connection closes, or with the SOURCE method. One source per mount; others are refused with status 403. A source that sends nothing for mount.source_timeout is disconnected. See docs/sources.md.
- Listeners can play a mount with GET, receiving mount.burst_size bytes of recent data at once and then the live stream. A listener that falls behind the mount's buffer, or does not accept a write within server.listener_write_timeout, is disconnected with a logged reason. server.listener_send_buffer sets the socket send buffer for listeners. See docs/mounts-and-fallback.md.
- mount.on_source_conflict chooses whether a source that connects to a mount that already has one is refused, the default, or takes the mount over. See docs/mounts-and-fallback.md.
- server.max_listeners and mount.max_listeners limit how many listeners are connected at once; listeners over a limit are refused with status 503. At startup Skywave warns when the open-file limit is too low for server.max_listeners. See docs/mounts-and-fallback.md and docs/installation.md.
