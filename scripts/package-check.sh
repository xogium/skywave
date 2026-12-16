#!/bin/sh
# SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
# SPDX-License-Identifier: MIT
#
# Installs the packages that scripts/release.sh built on Debian, Ubuntu,
# Fedora and Arch Linux, each in a new container, and checks that the
# binary runs, that the unit and configuration directory are in place,
# and that the package removes cleanly. .github/workflows/release.yml runs
# it before attaching the packages to a release.
#
# Usage: scripts/package-check.sh [release-directory]
#
# The release directory is dist by default. Packages for the Docker
# engine's own architecture are checked; Arch Linux publishes images for
# amd64 only, so on another architecture its amd64 package is checked
# under emulation, which the engine must support. It needs the docker
# command and a running engine.
set -eu

cd "$(dirname "$0")/.."

dir=${1:-dist}
dir=$(cd "$dir" && pwd)

case $(docker version --format '{{.Server.Arch}}') in
amd64 | x86_64) deb=amd64 rpm=x86_64 ;;
arm64 | aarch64) deb=arm64 rpm=aarch64 ;;
*)
	echo "scripts/package-check.sh does not know the package architecture names for this Docker engine's architecture." >&2
	exit 1
	;;
esac

# one finds the single file in the release directory that matches a
# pattern and prints its name.
one() {
	# The pattern must glob here.
	# shellcheck disable=SC2086
	set -- "$dir"/$1
	if [ $# -ne 1 ] || [ ! -f "$1" ]; then
		echo "Expected exactly one release file matching $(basename "$1") in $dir." >&2
		exit 1
	fi
	basename "$1"
}

# The checks every distribution runs after installing the package. They
# expand inside the container, not here.
# shellcheck disable=SC2016
checks='
set -eu
runuser -u skywave -- skywave version
if skywave version 2>/dev/null; then echo "skywave version ran as root instead of refusing." >&2; exit 1; fi
getent passwd skywave >/dev/null
test "$(stat -c %a:%U:%G /etc/skywave)" = 700:skywave:skywave
test -f /usr/lib/sysusers.d/skywave.conf
grep -qxF "ExecStart=/usr/bin/skywave serve -config /etc/skywave/skywave.toml" /usr/lib/systemd/system/skywave.service
grep -qxF "User=skywave" /usr/lib/systemd/system/skywave.service
test -x /usr/share/doc/skywave/examples/certbot-deploy-hook
test -f /usr/share/doc/skywave/examples/minimal.toml
runuser -u skywave -- skywave check -config /usr/share/doc/skywave/examples/minimal.toml
notices=/usr/share/licenses/skywave/THIRD-PARTY-NOTICES
if [ -f /usr/share/doc/skywave/THIRD-PARTY-NOTICES ]; then notices=/usr/share/doc/skywave/THIRD-PARTY-NOTICES; fi
grep -q "^The Go standard library and runtime" "$notices"
grep -q "^golang.org/x/crypto " "$notices"
# The certbot hook copies the certificate and key, which only root can
# read, as certbot leaves them, to their own names, and not into a
# directory that a link under one of those names leads to.
mkdir -p -m 0700 /tmp/lineage/example.com
mkdir -p /tmp/elsewhere
(umask 077 && echo certificate >/tmp/lineage/example.com/fullchain.pem && echo key >/tmp/lineage/example.com/privkey.pem)
runuser -u skywave -- ln -s /tmp/elsewhere /etc/skywave/example.com.crt
runuser -u skywave -- ln -s /tmp/elsewhere /etc/skywave/.example.com.key.new
# A certificate the hook is not given is left alone, and the hook
# refuses to run with no certificate named.
RENEWED_LINEAGE=/tmp/lineage/example.com /usr/share/doc/skywave/examples/certbot-deploy-hook mail.example.net
test ! -e /etc/skywave/example.com.key
if RENEWED_LINEAGE=/tmp/lineage/example.com /usr/share/doc/skywave/examples/certbot-deploy-hook 2>/dev/null; then exit 1; fi
test ! -e /etc/skywave/example.com.key
RENEWED_LINEAGE=/tmp/lineage/example.com /usr/share/doc/skywave/examples/certbot-deploy-hook mail.example.net example.com
test "$(stat -c %a:%U:%G:%F /etc/skywave/example.com.crt)" = "600:skywave:skywave:regular file"
test "$(stat -c %a:%U:%G:%F /etc/skywave/example.com.key)" = "600:skywave:skywave:regular file"
test -z "$(ls -A /tmp/elsewhere)"
test "$(cat /etc/skywave/example.com.key)" = key
rm -r /tmp/lineage /tmp/elsewhere /etc/skywave/example.com.crt /etc/skywave/example.com.key
'

# check runs install, the checks and remove in a new container of image.
check() {
	platform=$1 image=$2 install=$3 remove=$4
	echo "Checking the package on $image."
	docker run --rm --platform "$platform" -v "$dir:/dist:ro" "$image" sh -c "
		set -eu
		$install
		$checks
		$remove
		# The shell remembers where it found skywave; forget it, so that
		# the check looks again.
		hash -r
		if command -v skywave >/dev/null; then echo 'skywave is still installed after removing its package.' >&2; exit 1; fi
		test ! -e /usr/lib/systemd/system/skywave.service
	"
}

debfile=$(one "skywave_*_$deb.deb")
rpmfile=$(one "skywave-*.$rpm.rpm")
archfile=$(one "skywave-*-x86_64.pkg.tar.zst")

# The images leave out /usr/share/doc to stay small, so each install lets
# the package's own documentation in, which the checks look for.
for image in debian:stable-slim ubuntu:latest; do
	check "linux/$deb" "$image" \
		"echo 'path-include=/usr/share/doc/skywave/*' >/etc/dpkg/dpkg.cfg.d/zz-skywave-docs
		apt-get install -y -qq /dist/$debfile >/dev/null" \
		"apt-get remove -y -qq skywave >/dev/null"
done
check "linux/$deb" fedora:latest \
	"dnf install -y -q --setopt=tsflags= /dist/$rpmfile" \
	"dnf remove -y -q skywave"
check linux/amd64 archlinux:latest \
	"sed -i 's|^\(NoExtract *=.*\) usr/share/doc/\*|\1|' /etc/pacman.conf
		pacman -U --noconfirm /dist/$archfile >/dev/null
		# pacman -Qkk compares the installed files with the package's
		# file list, owners included; it must find nothing altered.
		qkk=\$(pacman -Qkk skywave 2>&1)
		case \$qkk in *warning*) echo \"\$qkk\" >&2; exit 1 ;; esac" \
	"pacman -R --noconfirm skywave >/dev/null"
echo "The packages install, run and remove cleanly."
