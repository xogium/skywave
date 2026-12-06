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
- The [server] table with listen, shutdown_timeout, read_header_timeout and max_header_bytes. See docs/configuration.md.
