#!/bin/sh
# SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
# SPDX-License-Identifier: MIT
#
# Runs before Skywave's package is installed or upgraded, so that the
# system user and group skywave exist before the package unpacks
# /etc/skywave with group skywave. It creates them from the same entry as
# contrib/systemd/skywave.sysusers, which the package installs as
# /usr/lib/sysusers.d/skywave.conf; without systemd-sysusers, as in a
# container without systemd, it uses useradd. An existing user is left as
# it is.
entry='u skywave - "Skywave audio streaming server"'
if command -v systemd-sysusers >/dev/null 2>&1; then
	printf '%s\n' "$entry" | systemd-sysusers --replace=/usr/lib/sysusers.d/skywave.conf - && exit 0
	echo "skywave: systemd-sysusers could not create the user skywave; trying useradd." >&2
fi
if getent passwd skywave >/dev/null 2>&1; then
	exit 0
fi
nologin=/usr/sbin/nologin
[ -x "$nologin" ] || nologin=/sbin/nologin
useradd --system --user-group --no-create-home --home-dir / --shell "$nologin" \
	--comment "Skywave audio streaming server" skywave
