<!--
SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
SPDX-License-Identifier: MIT
-->

# Installing Skywave

## Building from source

Skywave is built with the Go toolchain. The go.mod file pins Go 1.27.4; with the default GOTOOLCHAIN setting, an older installed Go downloads that version automatically.

Skywave never uses cgo, so the result is a static binary. From the repository root:

```sh
CGO_ENABLED=0 go build -o bin/skywave ./cmd/skywave
```

To build for another platform, set GOOS and GOARCH. For example, for 64-bit ARM Linux:

```sh
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -o bin/skywave-linux-arm64 ./cmd/skywave
```

Check the build by listing the subcommands:

```sh
bin/skywave help
```
