<!--
SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
SPDX-License-Identifier: MIT
-->

# Configuration reference

Skywave reads its configuration from one TOML file. skywave serve and skywave check take its path with the -config flag; the default is skywave.toml in the current directory. skywave serve reads the file once at startup.

## How the file is read

Every key is optional. A key left out takes the default listed below, so an empty file is a valid configuration.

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

## Examples

docs/examples/minimal.toml is a minimal working configuration.
