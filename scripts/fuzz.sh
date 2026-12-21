#!/bin/sh
# SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
# SPDX-License-Identifier: MIT

# Runs the module's fuzz targets, one after another, for the duration
# given as the first argument (default 30s) each. The second argument, such
# as 3/8, runs only the third of 8 shares of the targets, so that 8
# machines can run them all in an eighth of the time.
# A target that fails does not stop the others: the script names the
# targets that failed at its end, and then exits with status 1.
# A crashing input is written under the package's testdata/fuzz directory;
# commit it so it becomes a permanent regression test.
set -eu

fuzztime=${1:-30s}
share=${2:-1/1}
part=${share%%/*}
parts=${share#*/}
case "$share" in
*[!0-9/]* | */*/* | /* | */ | 0* | */0*) part=0 parts=0 ;;
*/*) ;;
*) part=0 parts=0 ;;
esac
if [ "$part" -lt 1 ] || [ "$part" -gt "$parts" ]; then
	echo "The share $share is not of the form PART/PARTS, such as 3/8." >&2
	exit 2
fi

list=$(mktemp)
trap 'rm -f "$list"' EXIT
for pkg in $(go list ./...); do
	# In an assignment of its own, so that a package whose tests do not
	# build ends the script.
	names=$(go test -list '^Fuzz' "$pkg")
	for target in $(printf '%s\n' "$names" | grep '^Fuzz' || true); do
		echo "$target $pkg" >>"$list"
	done
done

n=0
ran=0
failed=
while read -r target pkg <&3; do
	n=$((n + 1))
	if [ $(((n - 1) % parts + 1)) -ne "$part" ]; then
		continue
	fi
	ran=$((ran + 1))
	echo "Fuzzing $target in $pkg for $fuzztime."
	if ! go test -run '^$' -fuzz "^${target}\$" -fuzztime "$fuzztime" "$pkg"; then
		failed="$failed$target in $pkg
"
	fi
done 3<"$list"

echo "Fuzzed $ran of $n targets."
if [ -n "$failed" ]; then
	printf 'These targets failed:\n%s' "$failed" >&2
	exit 1
fi
