#!/bin/sh
# SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
# SPDX-License-Identifier: MIT

# Runs every fuzz target in the module, one after another, for the
# duration given as the first argument (default 30s) each.
# A crashing input is written under the package's testdata/fuzz directory;
# commit it so it becomes a permanent regression test.
set -eu

fuzztime=${1:-30s}

for pkg in $(go list ./...); do
	for target in $(go test -list '^Fuzz' "$pkg" | grep '^Fuzz' || true); do
		echo "Fuzzing $target in $pkg for $fuzztime."
		go test -run '^$' -fuzz "^${target}\$" -fuzztime "$fuzztime" "$pkg"
	done
done
