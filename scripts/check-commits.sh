#!/bin/sh
# SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
# SPDX-License-Identifier: MIT

# Builds, vets and tests every commit after the first argument up to and
# including the second, oldest first, so that each commit can be bisected.
# A commit whose tests fail is tested up to twice more, since a timing
# failure of an older commit can no longer be fixed there: what is broken
# fails every time. Packages that passed, or that a commit leaves as they
# were, come from Go's test cache.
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
	attempt=1
	until go test -race ./...; do
		[ "$attempt" -lt 3 ] || exit 1
		attempt=$((attempt + 1))
		echo "The tests of this commit failed; attempt $attempt of 3 follows."
	done
done
