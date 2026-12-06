<!--
SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
SPDX-License-Identifier: MIT
-->

# Skywave

Skywave is an audio streaming server written in Go, aiming to be compatible with the protocols that Icecast sources and listeners use. It is a single static binary with no C dependencies.

## Current state

Skywave is in early development and does not stream audio yet. This version provides the skywave command, which can validate a configuration file. It does not serve connections yet.

## Building

Building needs Go 1.27.4 or later. From the repository root:

```sh
CGO_ENABLED=0 go build -o bin/skywave ./cmd/skywave
```

See docs/installation.md for details.

## Commands

Run skywave followed by a subcommand. The help subcommand lists every available subcommand:

```sh
bin/skywave help
```

The check subcommand validates a configuration file and reports every problem in it, with its line and column:

```sh
bin/skywave check -config skywave.toml
```

Exit status 0 means success, 1 means the command ran and failed, and 2 means the command line was invalid.

## Configuration

Skywave is configured with a TOML file. Every key is optional, so this minimal file is complete:

```toml
[server]
listen = ["0.0.0.0:8000"]
```

See docs/configuration.md for every key.

## License

Skywave is released under the MIT license. See LICENSE.
