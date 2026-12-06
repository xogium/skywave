#!/bin/sh
# SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
# SPDX-License-Identifier: MIT

# Builds, vets and tests every commit after the first argument up to and
# including the second, oldest first, so that each commit can be bisected.
# Usage: scripts/check-commits.sh <base> <head>
set -eu

if [ $# -ne 2 ]; then
	echo "Usage: scripts/check-commits.sh <base> <head>" >&2
	exit 2
fi

original=$(git rev-parse HEAD)
trap 'git checkout -q "$original"' EXIT

for commit in $(git rev-list --reverse "$1..$2"); do
	git checkout -q "$commit"
	echo "Checking commit $(git log -1 --format='%h %s' "$commit")."
	go build ./...
	go vet ./...
	go test -race -count=1 ./...
done
