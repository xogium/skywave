<!--
SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
SPDX-License-Identifier: MIT
-->

# Skywave

Skywave is an audio streaming server written in Go, aiming to be compatible with the protocols that Icecast sources and listeners use. It is a single static binary with no C dependencies.

## Current state

Skywave is in early development and does not stream audio yet. This version provides the skywave command and its help output only.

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

Exit status 0 means success, 1 means the command ran and failed, and 2 means the command line was invalid.

## License

Skywave is released under the MIT license. See LICENSE.
