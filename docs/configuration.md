<!--
SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
SPDX-License-Identifier: MIT
-->

# Configuration reference

Skywave reads its configuration from one TOML file. Commands that use it take the path with the -config flag; the default is skywave.toml in the current directory.

In this version the configuration is used only by skywave check, which validates it.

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

### server.listen

Type: a list of strings.

Default: `["0.0.0.0:8000"]`

The TCP addresses to accept connections on, each in host:port form. The host may be an IP address, a host name, or empty to mean every address, as in ":8000". Write IPv6 addresses in brackets, for example "[2001:db8::1]:8000". The list must not be empty, every port must be between 1 and 65535, and no address may appear twice.

### server.shutdown_timeout

Type: a duration string.

Default: `"10s"`

How long shutdown waits for open connections to finish before closing them. Must be greater than zero.

### server.read_header_timeout

Type: a duration string.

Default: `"10s"`

How long a client may take to send a complete request head. Must be greater than zero.

### server.max_header_bytes

Type: an integer.

Default: `16384`

The largest request head accepted, in bytes. Must be between 1024 and 1048576.

## Examples

docs/examples/minimal.toml is a minimal working configuration.
