#!/bin/sh
# SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
# SPDX-License-Identifier: MIT
#
# Builds Skywave's release files from the commit that is checked out:
# stripped binaries for every release platform, packed with the
# documentation into one archive per platform, Debian, RPM and Arch Linux
# packages for each Linux architecture, and SHA256SUMS listing them all.
# .github/workflows/release.yml runs it for each version tag; it can be
# run on a development machine the same way, to check a release before
# tagging it.
#
# Usage: scripts/release.sh [output-directory]
#
# The output directory, dist by default, must be empty or not exist yet.
# The version is the one the Go toolchain records from git: a commit with
# a version tag such as v1.2.3 and no uncommitted changes gets that
# version, anything else a pseudo-version. When SKYWAVE_EXPECT_VERSION is
# set, the script fails unless the binaries report that version.
#
# The builds are reproducible: cgo is off, -trimpath removes local paths,
# every archive and package entry gets the commit's time, and the same
# commit built with the Go version that go.mod pins gives the same bytes.
#
# It needs Go and a POSIX shell. nfpm, which builds the packages, is
# installed at the pinned version below into a temporary directory.
set -eu

cd "$(dirname "$0")/.."

nfpm_version=v2.49.0

# Platforms as GOOS/GOARCH, or GOOS/arm/GOARM for 32-bit ARM, which the
# loop below supports although Skywave does not build for 32-bit
# platforms yet. linux/riscv64 is built but not tested.
targets="linux/amd64 linux/arm64 linux/riscv64 freebsd/amd64 freebsd/arm64 windows/amd64 windows/arm64 darwin/amd64 darwin/arm64"

out=${1:-dist}
if [ -e "$out" ] && [ -n "$(ls -A "$out")" ]; then
	echo "The output directory $out is not empty; remove it or name another." >&2
	exit 1
fi
mkdir -p "$out"
out=$(cd "$out" && pwd)

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT INT TERM

SOURCE_DATE_EPOCH=$(git log -1 --format=%ct)
export SOURCE_DATE_EPOCH

echo "Installing nfpm $nfpm_version."
GOBIN="$work/bin" GOFLAGS='' go install "github.com/goreleaser/nfpm/v2/cmd/nfpm@$nfpm_version"
go build -o "$work/bin/archive" ./scripts/archive

# The packaged unit runs the binary from /usr/bin, where the packages
# install it, instead of /usr/local/bin.
unit=contrib/systemd/skywave.service
if [ "$(grep -c '^ExecStart=/usr/local/bin/skywave ' "$unit")" != 1 ] || [ "$(grep -c /usr/local/bin "$unit")" != 1 ]; then
	echo "$unit must name /usr/local/bin exactly once, in its ExecStart line, for the packages to rewrite it." >&2
	exit 1
fi
sed 's|^ExecStart=/usr/local/bin/skywave |ExecStart=/usr/bin/skywave |' "$unit" >"$work/skywave.service"

version=
for target in $targets; do
	goos=${target%%/*}
	rest=${target#*/}
	goarch=${rest%%/*}
	goarm=
	label=$goarch
	if [ "$goarch" = arm ]; then
		goarm=${rest#*/}
		label=armv$goarm
	fi
	exe=skywave
	if [ "$goos" = windows ]; then
		exe=skywave.exe
	fi

	bin="$work/bin-$goos-$label"
	mkdir -p "$bin"
	echo "Building $goos/$label."
	CGO_ENABLED=0 GOOS=$goos GOARCH=$goarch GOARM=$goarm \
		go build -trimpath -ldflags "-s -w" -o "$bin/$exe" ./cmd/skywave

	built=$(go version -m "$bin/$exe" | awk '$1 == "mod" && $2 == "github.com/xogium/skywave" { print $3 }')
	if [ -z "$version" ]; then
		version=$built
		if [ -z "$version" ]; then
			echo "The binary for $goos/$label records no version." >&2
			exit 1
		fi
		if [ -n "${SKYWAVE_EXPECT_VERSION:-}" ] && [ "$version" != "$SKYWAVE_EXPECT_VERSION" ]; then
			echo "The binaries report version $version, not $SKYWAVE_EXPECT_VERSION: is the tag checked out, with no uncommitted changes?" >&2
			exit 1
		fi
		echo "Version $version."
	elif [ "$built" != "$version" ]; then
		echo "The binary for $goos/$label reports version $built, but the first one reported $version." >&2
		exit 1
	fi

	name=skywave-$version-$goos-$label
	stage="$work/$name"
	mkdir -p "$stage/docs"
	cp "$bin/$exe" LICENSE README.md CHANGELOG.md "$stage/"
	cp -R docs/. "$stage/docs/"
	if [ "$goos" = linux ]; then
		mkdir -p "$stage/contrib"
		cp -R contrib/systemd "$stage/contrib/"
	fi
	if [ "$goos" = windows ]; then
		"$work/bin/archive" -mtime "$SOURCE_DATE_EPOCH" -o "$out/$name.zip" "$stage"
	else
		"$work/bin/archive" -mtime "$SOURCE_DATE_EPOCH" -o "$out/$name.tar.gz" "$stage"
	fi

	if [ "$goos" = linux ]; then
		cp "$work/skywave.service" "$bin/skywave.service"
		nfpm_arch=$goarch
		if [ "$goarch" = arm ]; then
			nfpm_arch=arm$goarm
		fi
		for packager in deb rpm archlinux; do
			SKYWAVE_VERSION=$version SKYWAVE_ARCH=$nfpm_arch SKYWAVE_STAGE=$bin \
				"$work/bin/nfpm" package --config contrib/packaging/nfpm.yaml --packager "$packager" --target "$out/" >/dev/null
		done
	fi
done

cd "$out"
if command -v sha256sum >/dev/null 2>&1; then
	sha256sum -- * >"$work/SHA256SUMS"
else
	shasum -a 256 -- * >"$work/SHA256SUMS"
fi
mv "$work/SHA256SUMS" SHA256SUMS
echo "Release files for $version are in $out:"
ls -1
