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

# Return to the branch that was checked out, or to the commit if none
# was, so that the script does not leave the repository detached.
original=$(git symbolic-ref -q --short HEAD || git rev-parse HEAD)
trap 'git checkout -q "$original"' EXIT

for commit in $(git rev-list --reverse "$1..$2"); do
	git checkout -q "$commit"
	echo "Checking commit $(git log -1 --format='%h %s' "$commit")."
	go build ./...
	go vet ./...
	go test -race -count=1 ./...
done
