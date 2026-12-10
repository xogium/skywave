#!/bin/sh
# SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
# SPDX-License-Identifier: MIT
#
# Runs after Skywave's package is installed, upgraded or removed, so that
# systemd notices the new, changed or removed skywave.service. It neither
# enables nor starts the service: that waits until the administrator has
# written /etc/skywave/skywave.toml.
if [ -d /run/systemd/system ]; then
	systemctl daemon-reload || echo "skywave: systemctl daemon-reload failed; run it before using skywave.service." >&2
fi
exit 0
