#!/bin/sh
# SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
# SPDX-License-Identifier: MIT

# Runs the interoperability tests: the skywave binary against real
# sources (ffmpeg over PUT and SOURCE, Liquidsoap), with ffprobe checking
# what a listener receives. A test whose tool is not installed is skipped,
# unless SKYWAVE_INTEROP_REQUIRE lists the tool (comma-separated), in
# which case it fails. Arguments go to go test, for example
# -run TestLiquidsoapOgg.
set -eu

go test -tags interop -count=1 -v "$@" ./test/interop
