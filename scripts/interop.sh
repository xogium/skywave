#!/bin/sh
# SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
# SPDX-License-Identifier: MIT

# Runs the interoperability tests: the skywave binary against real
# sources (ffmpeg over PUT, SOURCE and SRT, Liquidsoap), with ffprobe
# checking what a listener receives. A test whose tool is not installed is
# skipped, unless SKYWAVE_INTEROP_REQUIRE lists the tool (comma-separated),
# in which case it fails. An SRT test whose tool was built without SRT is
# skipped the same way, unless the list names the tool followed by -srt,
# such as ffmpeg-srt. Arguments go to go test, for example
# -run TestLiquidsoapOgg.
set -eu

go test -tags interop -count=1 -v "$@" ./test/interop
