<!--
SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
SPDX-License-Identifier: MIT
-->

# Configuration reference

Skywave reads its configuration from one TOML file. skywave serve and skywave check take its path with the -config flag; the default is skywave.toml in the current directory. skywave serve reads the file once at startup.

## How the file is read

A key left out takes the default listed below, so an empty file is a valid configuration. The only required keys are mount.path and mount.source_password_hash, and only within a [[mount]] table that the file gives.

Unknown keys and unknown tables are errors, so a misspelled key is reported instead of silently ignored. The file may be at most 1 MiB.

Unknown keys, values of the wrong type and invalid values are all reported together, each on its own line in the form file:line:column: message, where the position is that of the key. A TOML syntax error stops reading at that point and is reported on its own. For example:

```text
skywave.toml:2:1: server.listne is not a known configuration key.
```

Durations are strings made of a number and a unit, such as "10s", "1m30s" or "500ms". The units are ns, us, ms, s, m and h.

## Checking a configuration

To validate a file without starting anything:

```sh
skywave check -config /etc/skywave/skywave.toml
```

It prints a confirmation and exits with status 0 when the file is valid. Otherwise it prints every problem to standard error and exits with status 1.

## The server table

The [server] table holds network and connection settings.

Besides these keys, skywave serve closes a connection that takes longer than 30 seconds to write a response, or that stays idle for 30 seconds between requests.

### server.listen

Type: a list of strings.

Default: `["0.0.0.0:8000", "[::]:8000"]`

The TCP addresses skywave serve accepts connections on. The list must contain at least one address, and no address may appear twice.

Each address is written as host:port, with a port between 1 and 65535. The host part can be an IP address, a host name, or left out:

- "192.0.2.10:8000" listens on one IPv4 address, and "0.0.0.0:8000" on every IPv4 address of the machine.
- "[2001:db8::1]:8000" listens on one IPv6 address, and "[::]:8000" on every IPv6 address. IPv6 addresses are written in brackets.
- "stream.example.com:8000" listens on one of the addresses the name resolves to.
- ":8000", with the host left out, listens on every IPv4 and IPv6 address through a single socket.

An IPv4 address only ever accepts IPv4 connections and an IPv6 address only IPv6 ones, so "0.0.0.0:8000" and "[::]:8000" can be listed together, as the default does. ":8000" already covers both families, so do not list it together with "0.0.0.0" or "[::]" on the same port: the second address would fail to bind.

On a machine with IPv6 disabled, the default fails to bind "[::]:8000"; set server.listen to ["0.0.0.0:8000"] there.

### server.shutdown_timeout

Type: a duration string.

Default: `"10s"`

When skywave serve receives SIGINT or SIGTERM, it stops accepting connections and waits this long for open ones to finish before closing them. Must be greater than zero.

### server.read_header_timeout

Type: a duration string.

Default: `"10s"`

How long a client may take to send a complete request head before skywave serve closes the connection. Must be greater than zero.

### server.max_header_bytes

Type: an integer.

Default: `16384`

The largest request head skywave serve accepts, in bytes; a larger one is answered with status 431. Must be between 1024 and 1048576.

### server.listener_write_timeout

Type: a duration string.

Default: `"10s"`

How long a listener may take to accept one write of stream data. A listener that takes longer has stopped reading and is disconnected, so it cannot hold anything up. Must be greater than zero.

### server.listener_send_buffer

Type: an integer.

Default: `65536`

The size of the operating system's send buffer for each listener connection, in bytes. A modest buffer keeps memory use per listener low; the operating system may round the value or cap it at its own limit. 0 keeps the operating system's default. Otherwise it must be between 4096 and 16777216.

### server.max_listeners

Type: an integer.

Default: `10000`

The most listeners connected at once, across every mount. A listener that would go over the limit is refused with status 503. At startup, Skywave warns if the open-file limit is too low for this many listeners; see docs/installation.md. Must be between 1 and 1048576.

## The log table

The [log] table controls what skywave serve logs and how. Problems found while reading the configuration are always logged in the text format, because the file has not been read yet. docs/monitoring.md describes both formats.

### log.level

Type: a string.

Default: `"info"`

The least severe level written: one of "debug", "info", "warn" or "error". Lines below this level are left out.

### log.format

Type: a string.

Default: `"text"`

The log format: "text" for readable lines, or "json" for one JSON object per line.

## The mount table

Each mount is a path that one source streams to and listeners play from. Write one [[mount]] table per mount; the file may have none. A problem in a mount is reported with the mount's position in the file, counting from 1, so the second mount's path is called mount[2].path. For example:

```text
skywave.toml:5:3: mount[2].source_password_hash is required, but mount[2] does not set it.
```

docs/sources.md describes how sources connect to a mount, and docs/mounts-and-fallback.md how listeners play it.

### mount.path

Type: a string.

Default: none; this key is required.

The path that sources stream to, for example "/live". It must start with a slash followed by a name, and may contain only letters, digits, slashes, dots, underscores, tildes and hyphens, at most 256 bytes in all. Empty segments and segments that are "." or ".." are not allowed, and the first segment must not be admin, api, art, health, metrics or status-json.xsl, which are kept for Skywave's own pages. Two mounts may not have the same path.

### mount.source_user

Type: a string.

Default: `"source"`

The user name a source must give. It may not contain a colon or a line break and is at most 128 bytes.

### mount.source_password_hash

Type: a string.

Default: none; this key is required.

The argon2id hash of the password a source must give, in the PHC string format that skywave hash-password prints. The password itself is never stored in the file. See docs/security.md.

### mount.source_timeout

Type: a duration string.

Default: `"10s"`

How long a connected source may send nothing before skywave serve disconnects it. Must be greater than zero.

### mount.buffer_size

Type: an integer.

Default: `1048576`

How many bytes of the most recent stream data the mount keeps in memory. A listener that falls further behind than this is disconnected. Must be between 65536 and 67108864.

### mount.burst_size

Type: an integer.

Default: `65536`

How many bytes of recent stream data a new listener receives at once when it connects, so that its player can start quickly. Must be between 0 and mount.buffer_size. See docs/mounts-and-fallback.md.

### mount.max_listeners

Type: an integer.

Default: `0`

The most listeners connected to this mount at once. A listener that would go over the limit is refused with status 503. 0 sets no limit for the mount, so only server.max_listeners applies. Must be between 0 and 1048576.

### mount.on_source_conflict

Type: a string.

Default: `"reject"`

What happens when a source connects while the mount already has one. "reject" refuses the new source with status 403 and keeps the current one. "replace" disconnects the current source and lets the new one take over. See docs/mounts-and-fallback.md.

## Examples

docs/examples/minimal.toml is a minimal working configuration. docs/examples/mount.toml adds one mount.
