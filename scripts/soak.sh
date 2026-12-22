#!/bin/sh
# SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
# SPDX-License-Identifier: MIT

# Runs the soak test: a whole server, with its sources, listeners, HLS
# players and administrators, on a clock that skips the time in which
# nothing happens, so that two weeks pass in a few minutes. It checks that
# no audio is lost or repeated, that HLS timestamps go on where they start
# over, that dates and drifting encoders stay together, and that memory and
# goroutines do not grow. It needs the soak build tag.
# SKYWAVE_SOAK_DAYS sets the number of days (default 14, at least 2: the
# timestamps start over after 26.5 hours).
#
# Its connections stay in memory, without TLS, so the operating system's
# sockets, HTTP/2, HTTP/3, SRT and relays take no part in it.
set -eu

go test -tags soak -count=1 -v -timeout 30m -run '^TestSoak$' ./internal/server
