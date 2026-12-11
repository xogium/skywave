#!/bin/sh
# SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
# SPDX-License-Identifier: MIT
#
# Checks that go.mod and go.sum are tidy, and that vendor/ is exactly
# what go mod vendor makes from them, so that the code built is the code
# the module files name. It vendors into a temporary directory and
# changes nothing in the repository.
#
# Usage: scripts/mod-check.sh, from the repository's root.
set -eu

if ! go mod tidy -diff; then
	echo "go.mod or go.sum is not tidy; run go mod tidy and commit the result." >&2
	exit 1
fi

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
go mod vendor -o "$tmp/vendor"
if ! diff -r vendor "$tmp/vendor"; then
	echo "vendor/ does not match go.mod and go.sum; run go mod vendor and commit the result." >&2
	exit 1
fi
echo "go.mod, go.sum and vendor/ are in step."
