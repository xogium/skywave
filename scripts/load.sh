#!/bin/sh
# SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
# SPDX-License-Identifier: MIT

# Runs the load and memory tests: Go heap per listener against its budget
# and allocations per chunk delivered to a listener. They need the
# loadtest build tag and must run without -race, which distorts memory
# figures. SKYWAVE_LOADTEST_LISTENERS sets the number of listeners
# (default 1000); the open-file limit must allow that many connections.
set -eu

go test -tags loadtest -count=1 -v -run '^Test(ICY|TLS)?Listener(MemoryBudget|Allocations)$' ./internal/server
