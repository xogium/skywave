#!/bin/sh
# SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
# SPDX-License-Identifier: MIT
#
# Writes the third-party notices that every Skywave binary must carry:
# the licence of the Go standard library and runtime, from the toolchain
# that builds the binary, and the licence and notice files of every
# module in vendor/modules.txt, which the binary links. A module with no
# such file contributes the copyright comment at the top of its first Go
# file that has one; a module with neither makes the script fail, so that
# a new dependency cannot ship without its notice. A Go file whose comment
# holds a whole BSD licence of its own, as code copied from another author
# does, contributes that comment as well.
#
# Usage: scripts/notices.sh output-file
#
# scripts/release.sh runs it and puts the file, THIRD-PARTY-NOTICES, in
# every archive and package.
set -eu

if [ "$#" -ne 1 ]; then
	echo "Usage: scripts/notices.sh output-file" >&2
	exit 2
fi
out=$1

cd "$(dirname "$0")/.."

goroot=$(go env GOROOT)
goversion=$(go env GOVERSION)
if [ ! -f "$goroot/LICENSE" ]; then
	echo "The Go toolchain at $goroot has no LICENSE file." >&2
	exit 1
fi

rule='--------------------------------------------------------------------------------'

# section writes a heading naming what follows, then the file's text.
section() {
	printf '%s\n%s\n%s\n\n' "$rule" "$1" "$rule"
	cat "$2"
	printf '\n'
}

# header writes the comment lines at the top of the Go file $1, without
# their comment markers, and fails when they hold no copyright line.
header() {
	text=$(awk '/^\/\// { sub(/^\/\/ ?/, ""); print; next } { exit }' "$1")
	case $text in
	*Copyright*) printf '%s\n' "$text" ;;
	*) return 1 ;;
	esac
}

tmp=$(mktemp)
trap 'rm -f "$tmp"' EXIT

{
	printf 'Third-party software in Skywave\n\n'
	printf 'The skywave binary is built with the Go toolchain and links the Go modules\n'
	printf 'below. Each is listed with the licence and notice files it is distributed\n'
	printf 'with. Skywave itself is under the MIT licence in the file LICENSE.\n\n'
	section "The Go standard library and runtime, $goversion: LICENSE" "$goroot/LICENSE"

	awk '$1 == "#" && NF >= 3 { print $2, $3 }' vendor/modules.txt | while read -r module version; do
		dir=vendor/$module
		if [ ! -d "$dir" ]; then
			echo "vendor/modules.txt lists $module, but $dir does not exist; run go mod vendor." >&2
			exit 1
		fi
		files=$(find "$dir" -type f \( -iname 'LICENSE*' -o -iname 'LICENCE*' -o -iname 'COPYING*' -o -iname 'NOTICE*' \) | LC_ALL=C sort)
		if [ -n "$files" ]; then
			for f in $files; do
				section "$module $version: ${f#"$dir"/}" "$f"
			done
			for f in $(find "$dir" -type f -name '*.go' -exec grep -l '^// Redistribution and use in source and binary forms' {} + | LC_ALL=C sort); do
				if ! header "$f" >"$tmp"; then
					echo "$f holds a licence of its own but no copyright comment at its top, so its notice cannot be shipped." >&2
					exit 1
				fi
				section "$module $version: the copyright comment of ${f#"$dir"/}" "$tmp"
			done
			continue
		fi
		found=
		for f in $(find "$dir" -type f -name '*.go' | LC_ALL=C sort); do
			if header "$f" >"$tmp"; then
				section "$module $version: the copyright comment of ${f#"$dir"/}" "$tmp"
				found=yes
				break
			fi
		done
		if [ -z "$found" ]; then
			echo "The vendored module $module has no licence file and no copyright comment, so its notice cannot be shipped." >&2
			exit 1
		fi
	done
} >"$out"
