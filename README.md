<!--
SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
SPDX-License-Identifier: MIT
-->

# Skywave

Skywave is an audio streaming server written in Go, aiming to be compatible with the protocols that Icecast sources and listeners use. It is a single static binary with no C dependencies.

## Current state

Skywave is in early development. This version can validate a configuration file and run a server that listens on the configured addresses, accepts sources streaming to its mounts with HTTP PUT or the SOURCE method, streams each mount to any number of HTTP listeners, answers every other request with status 404, logs in a readable text format, and shuts down gracefully on SIGINT or SIGTERM.

## Building

Building needs Go 1.27.4 or later. From the repository root:

```sh
CGO_ENABLED=0 go build -o bin/skywave ./cmd/skywave
```

See docs/installation.md for details, including running Skywave as a systemd or launchd service.

## Commands

Run skywave followed by a subcommand. The help subcommand lists every available subcommand:

```sh
bin/skywave help
```

The serve subcommand runs the server:

```sh
bin/skywave serve -config skywave.toml
```

The check subcommand validates a configuration file and reports every problem in it, with its line and column:

```sh
bin/skywave check -config skywave.toml
```

The hash-password subcommand reads a password from standard input and prints its argon2id hash; see docs/security.md.

Exit status 0 means success, 1 means the command ran and failed, and 2 means the command line was invalid.

## Configuration

Skywave is configured with a TOML file. Most keys are optional, so this minimal file is complete:

```toml
[server]
listen = ["0.0.0.0:8000", "[::]:8000"]
```

docs/examples/mount.toml adds a mount that sources can stream to; docs/sources.md explains how they connect, and docs/mounts-and-fallback.md how listeners play a mount. See docs/configuration.md for every key, docs/monitoring.md for the log format and docs/troubleshooting.md for what each warning and error means.

## License

Skywave is released under the MIT license. See LICENSE.
