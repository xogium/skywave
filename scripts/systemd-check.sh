#!/bin/sh
# SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
# SPDX-License-Identifier: MIT
#
# Installs contrib/systemd/skywave.service on this machine, starts Skywave
# under it and checks that it serves, verifies source passwords and reloads
# its configuration on systemctl reload, then prints systemd-analyze's
# exposure score for the unit. It needs root
# (through sudo) and a systemd system manager, and is meant for a
# disposable machine such as a CI runner: it writes to /usr/local/bin,
# /etc/skywave and /etc/systemd/system.
set -eu

cd "$(dirname "$0")/.."
systemctl --version | head -n 1

CGO_ENABLED=0 go build -o /tmp/skywave ./cmd/skywave
sudo install -m 0755 /tmp/skywave /usr/local/bin/skywave

# The system user skywave, created from the sysusers.d entry as
# docs/installation.md describes.
sudo install -D -m 0644 contrib/systemd/skywave.sysusers /etc/sysusers.d/skywave.conf
sudo systemd-sysusers /etc/sysusers.d/skywave.conf
getent passwd skywave >/dev/null || { echo "systemd-sysusers did not create the user skywave." >&2; exit 1; }

# A configuration listening only on the loopback address. The hash is of
# the password "change-me", as in README.md. Only root and the group
# skywave can read the file.
sudo install -d -m 0750 -o root -g skywave /etc/skywave
sudo install -m 0640 -o root -g skywave /dev/null /etc/skywave/skywave.toml
sudo tee /etc/skywave/skywave.toml >/dev/null <<'TOML'
[server]
listen = ["127.0.0.1:8000"]

[mount_defaults]
source_password_hash = "$argon2id$v=19$m=65536,t=3,p=4$1ki0py4X1xGkBpOkpwEJNw$d0uflE7Mn7m0dNjbpYtk3So8iYdMHdTqGvgvnuS4DRE"
TOML
sudo /usr/local/bin/skywave check -config /etc/skywave/skywave.toml

sudo install -m 0644 contrib/systemd/skywave.service /etc/systemd/system/skywave.service
sudo systemd-analyze verify /etc/systemd/system/skywave.service
sudo systemctl daemon-reload
sudo systemctl start skywave

# check_filter fails when the journal shows a system call the unit's
# filter refused. SystemCallErrorNumber=EPERM makes such a call fail with
# "operation not permitted" instead of killing the process with SIGSYS,
# so both are looked for.
check_filter() {
	if sudo journalctl -u skywave --no-pager | grep -qi 'operation not permitted\|SIGSYS\|bad system call'; then
		fail "A system call was refused by the unit's filter."
	fi
}

fail() {
	echo "$1" >&2
	sudo systemctl status skywave --no-pager || true
	sudo journalctl -u skywave --no-pager || true
	exit 1
}

# Wait for the server to answer.
i=0
until curl -s -o /dev/null http://127.0.0.1:8000/; do
	i=$((i + 1))
	[ "$i" -lt 50 ] || fail "Skywave did not answer within 10 seconds of starting under the unit."
	sleep 0.2
done
systemctl is-active --quiet skywave || fail "Skywave is not running under the unit."
pid=$(systemctl show -p MainPID --value skywave)
user=$(ps -o user= -p "$pid")
[ "$user" = skywave ] || fail "Skywave runs as $user instead of the user skywave."

status=$(curl -s -o /dev/null -w '%{http_code}' http://127.0.0.1:8000/nothing-here)
[ "$status" = 404 ] || fail "A request for an unknown path got status $status, not 404."

# A wrong source password exercises the argon2id check under the unit's
# memory and system call restrictions.
status=$(curl -s -o /dev/null -w '%{http_code}' -X PUT -u source:wrong \
	-H 'Content-Type: application/octet-stream' --data-binary 'x' http://127.0.0.1:8000/live)
[ "$status" = 401 ] || fail "A source with a wrong password got status $status, not 401."

# The right password is accepted; the stream ends after its one byte.
status=$(curl -s -o /dev/null -w '%{http_code}' -X PUT -u source:change-me \
	-H 'Content-Type: application/octet-stream' --data-binary 'x' http://127.0.0.1:8000/live)
[ "$status" = 200 ] || fail "A source with the right password got status $status, not 200."

systemctl is-active --quiet skywave || fail "Skywave stopped while handling requests under the unit."
check_filter

# systemctl reload sends SIGHUP, and Skywave reads the configuration and
# the files it names again. A second listen address shows that it read the
# changed file, and a new mount with a users file that did not exist when
# the service started shows that it reads new files in /etc/skywave.
sudo sed -i 's|^listen = .*|listen = ["127.0.0.1:8000", "127.0.0.1:8001"]|' /etc/skywave/skywave.toml
hash=$(printf 'listener-pw\n' | /usr/local/bin/skywave hash-password)
printf 'alice:%s\n' "$hash" | sudo install -m 0640 -o root -g skywave /dev/stdin /etc/skywave/users
printf '\n[[mount]]\npath = "/private"\nlistener_users_file = "users"\n' | sudo tee -a /etc/skywave/skywave.toml >/dev/null
sudo /usr/local/bin/skywave check -config /etc/skywave/skywave.toml
sudo systemctl reload skywave || fail "systemctl reload failed."
i=0
until curl -s -o /dev/null http://127.0.0.1:8001/; do
	i=$((i + 1))
	[ "$i" -lt 50 ] || fail "Skywave did not listen on the address added to the configuration within 10 seconds of systemctl reload."
	sleep 0.2
done
status=$(curl -s -o /dev/null -w '%{http_code}' -u alice:wrong http://127.0.0.1:8000/private)
[ "$status" = 401 ] || fail "After systemctl reload, a listener with a wrong password for the new mount got status $status, not 401."
status=$(curl -s -o /dev/null -w '%{http_code}' -u alice:listener-pw http://127.0.0.1:8000/private)
[ "$status" = 404 ] || fail "After systemctl reload, a listener of the new mount, which has no source, got status $status, not 404."
[ "$(systemctl show -p MainPID --value skywave)" = "$pid" ] || fail "systemctl reload restarted Skywave instead of reloading it."
status=$(curl -s -o /dev/null -w '%{http_code}' http://127.0.0.1:8000/nothing-here)
[ "$status" = 404 ] || fail "After systemctl reload, a request for an unknown path got status $status, not 404."
check_filter

sudo systemctl stop skywave
systemd-analyze security --no-pager skywave.service
echo "Skywave runs under contrib/systemd/skywave.service."
