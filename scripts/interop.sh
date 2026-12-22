#!/bin/sh
# SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
# SPDX-License-Identifier: MIT

# Runs the interoperability tests: the skywave binary against real sources
# (ffmpeg over PUT, SOURCE and SRT, GStreamer over SRT, Liquidsoap), with
# ffprobe checking what a listener receives, and Chrome and Firefox
# playing the public pages. A test whose tool is not installed is
# skipped, unless SKYWAVE_INTEROP_REQUIRE lists the tool
# (comma-separated), in which case it fails. An SRT test whose tool was
# built without SRT is skipped the same way, unless the list names the
# tool followed by -srt, such as ffmpeg-srt. SKYWAVE_INTEROP_KEEP names a
# directory, as an absolute path, that receives the files a failed test
# worked with: recordings, decoded audio, configurations and the server's
# log. Arguments go to go test, for example -run TestLiquidsoapOgg. The
# tests play in real time, so together they can take longer than the 10
# minutes go test allows by default.
set -eu

go test -tags interop -count=1 -timeout 30m -v "$@" ./test/interop
