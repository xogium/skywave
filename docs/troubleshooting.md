<!--
SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
SPDX-License-Identifier: MIT
-->

# Troubleshooting

Every warning and error that Skywave logs carries a message ID in its id field. This page explains each ID and what to do about it.

## SW-CONFIG-INVALID

Level: error.

The configuration file has a problem, so skywave serve did not start. One line is logged per problem; its problem field gives the file, line, column and a description.

Fix each problem listed, then confirm with skywave check before starting again. docs/configuration.md describes every key.

## SW-CONFIG-UNREADABLE

Level: error.

The configuration file could not be opened or read, for example because the path is wrong, the file does not exist, the service user cannot read it, or it is larger than 1 MiB. The error field gives the reason from the operating system.

Check the path given with -config, which defaults to skywave.toml in the current directory, and the file's permissions.

## SW-LISTEN-FAILED

Level: error.

Skywave could not bind one of the addresses in server.listen, so it did not start. The address field names the address and the error field gives the reason.

The usual causes are another process already using the port, an IP address that does not belong to this machine, IPv6 being disabled when server.listen contains an IPv6 address such as the default "[::]:8000", or a port below 1024 without the privilege to bind it. Listing ":8000" together with "0.0.0.0:8000" or "[::]:8000" also fails, because ":8000" already covers both address families. On Linux, ss -ltnp lists which process holds a port; on macOS and FreeBSD, use sockstat or lsof -i.

## SW-SERVE-FAILED

Level: error.

A listener stopped accepting connections because of an error that is not temporary, so Skywave shut down and exited with status 1. The error field gives the reason. Temporary errors, such as running out of file descriptors, are retried and logged as SW-HTTP-SERVER instead.

Check the error and restart Skywave. If it repeats, look for network interfaces being removed or reconfigured underneath the server.

## SW-SHUTDOWN-TIMEOUT

Level: warning.

During shutdown, some connections were still open when server.shutdown_timeout ran out, and Skywave closed them. This is expected when clients keep connections open, and does no harm beyond cutting those clients off.

If clean shutdowns matter more than shutdown speed, raise server.shutdown_timeout.

## SW-RELOAD-UNSUPPORTED

Level: warning.

Skywave received SIGHUP. This version cannot reload its configuration, so the signal was ignored and the server kept running with its current configuration.

To apply a changed configuration, check it with skywave check and then restart Skywave.

## SW-HTTP-PANIC

Level: error.

A request handler hit a programming error (a panic). Skywave closed that client's connection and kept serving everyone else. The fields give the client address, request method and path, the panic value, and a stack trace.

This is a bug in Skywave. Please report it with the log line.

## SW-HTTP-SERVER

Level: warning.

Go's HTTP server reported a connection-level problem, for example a temporary error accepting connections, such as running out of file descriptors, after which it retries. The message text comes from Go's HTTP server.

If it mentions too many open files, raise the open-file limit as described in docs/installation.md.
