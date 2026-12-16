#!/bin/sh
# SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
# SPDX-License-Identifier: MIT

# Runs the load and memory tests: Go heap per listener and per HLS
# session against the listener budget (listeners on HTTP/2 against a
# budget of their own), and allocations per chunk
# delivered to a listener. They need the
# loadtest build tag and must run without -race, which distorts memory
# figures. SKYWAVE_LOADTEST_LISTENERS sets the number of listeners
# (default 1000); the open-file limit must allow that many connections.
set -eu

go test -tags loadtest -count=1 -v -run '^(Test(Small)?(ICY|TLS|HTTP2|HTTP3)?Listener(MemoryBudget|Allocations)|TestHLSSessionMemoryBudget)$' ./internal/server
