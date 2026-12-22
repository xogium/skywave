#!/bin/sh
# SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
# SPDX-License-Identifier: MIT

# Runs a suite of the macOS workflow (.github/workflows/macos.yml) on
# GitHub and waits for its result. When GitHub has no macOS machine free, it
# gives a job up after 15 minutes in the queue and calls it cancelled; this
# script then starts the suite again, up to ATTEMPTS times. Any other end
# but success makes it fail at once, so a failed test is never tried again.
#
# Usage: scripts/ci-macos.sh SUITE REF COMMIT
#
# SUITE is test or interop, REF the branch whose macos.yml runs and COMMIT
# what it checks out. It needs gh, with a token that may write actions and
# read checks, and GH_REPO.
set -eu

suite=$1 ref=$2 commit=$3
attempts=${ATTEMPTS:-6} poll=${POLL:-30}
run=
# A cancelled CI run must not leave its macOS run behind.
trap '[ -z "$run" ] || gh run cancel "$run" || true; exit 1' INT TERM

# find_run prints the ID of the run whose name ends with the key $1.
find_run() {
	gh run list --workflow macos.yml --event workflow_dispatch --limit 50 \
		--json databaseId,displayTitle \
		--jq ".[] | select(.displayTitle | endswith(\" $1\")) | .databaseId"
}

# no_machine reports whether GitHub cancelled a job of run $1 because no
# machine took it, which only the job's annotation tells apart from a
# cancellation by hand.
no_machine() {
	for job in $(gh api "repos/{owner}/{repo}/actions/runs/$1/jobs" \
		--jq '.jobs[] | select(.conclusion == "cancelled") | .id'); do
		if gh api "repos/{owner}/{repo}/check-runs/$job/annotations" --jq '.[].message' |
			grep -q 'not acquired by Runner'; then
			return 0
		fi
	done
	return 1
}

attempt=1
while [ "$attempt" -le "$attempts" ]; do
	key="${GITHUB_RUN_ID:-local}-${GITHUB_RUN_ATTEMPT:-$$}-$suite-$attempt"
	gh workflow run macos.yml --ref "$ref" -f "suite=$suite" -f "commit=$commit" -f "key=$key"
	run=
	tries=0
	while [ -z "$run" ]; do
		tries=$((tries + 1))
		if [ "$tries" -gt 20 ]; then
			echo "The macOS run $key was started but does not appear in the list of runs." >&2
			exit 1
		fi
		sleep "$((poll / 3))"
		run=$(find_run "$key") || run=
	done
	url="${GITHUB_SERVER_URL:-https://github.com}/$GH_REPO/actions/runs/$run"
	echo "Attempt $attempt of $attempts: $url"

	# One request that fails is asked again at the next turn.
	conclusion=
	while [ -z "$conclusion" ]; do
		sleep "$poll"
		conclusion=$(gh run view "$run" --json status,conclusion \
			--jq 'select(.status == "completed") | .conclusion') || conclusion=
	done
	if [ "$conclusion" = success ]; then
		echo "The $suite suite passed on macOS."
		exit 0
	fi
	if ! no_machine "$run"; then
		echo "::error::The $suite suite ended with $conclusion on macOS: $url"
		exit 1
	fi
	echo "GitHub had no macOS machine free."
	attempt=$((attempt + 1))
done
echo "::error::GitHub had no macOS machine free in $attempts attempts, so the $suite suite did not run."
exit 1
