#!/bin/sh
# SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
# SPDX-License-Identifier: MIT
#
# Installs contrib/systemd/skywave.service on this machine, starts Skywave
# under it and checks that it serves, verifies source passwords, reloads
# its configuration on systemctl reload and tells systemd when it is ready,
# reloading and stopping, then prints systemd-analyze's exposure score for
# the unit. It needs root
# (through sudo) and a systemd system manager, and is meant for a
# disposable machine such as a CI runner: it writes to /usr/local/bin,
# /etc/skywave and /etc/systemd/system.
set -eu

cd "$(dirname "$0")/.."
systemctl --version | head -n 1
systemd_version=$(systemctl --version | sed -n '1s/^systemd \([0-9]*\).*/\1/p')

CGO_ENABLED=0 go build -o /tmp/skywave ./cmd/skywave
sudo install -m 0755 /tmp/skywave /usr/local/bin/skywave

# The system user skywave, created from the sysusers.d entry as
# docs/installation.md describes.
sudo install -D -m 0644 contrib/systemd/skywave.sysusers /etc/sysusers.d/skywave.conf
sudo systemd-sysusers /etc/sysusers.d/skywave.conf
getent passwd skywave >/dev/null || { echo "systemd-sysusers did not create the user skywave." >&2; exit 1; }

# A configuration listening only on the loopback address. The hash is of
# the password "change-me", as in README.md. The directory and its files
# belong to the user skywave, and are changed only as that user.
sudo install -d -m 0700 -o skywave -g skywave /etc/skywave
# The user skywave writes what the shell reads from standard input: it
# could not open the shell's here-document, which belongs to this user,
# by the name /dev/stdin.
as_skywave_write() { sudo -u skywave sh -c 'umask 077; cat >"$1"' sh "$1"; }
as_skywave_write /etc/skywave/skywave.toml <<'TOML'
[server]
listen = ["127.0.0.1:8000"]

[mount_defaults]
source_password_hash = "$argon2id$v=19$m=65536,t=3,p=4$1ki0py4X1xGkBpOkpwEJNw$d0uflE7Mn7m0dNjbpYtk3So8iYdMHdTqGvgvnuS4DRE"
TOML
sudo -u skywave /usr/local/bin/skywave check -config /etc/skywave/skywave.toml

sudo install -m 0644 contrib/systemd/skywave.service /etc/systemd/system/skywave.service
sudo systemd-analyze verify /etc/systemd/system/skywave.service
sudo systemctl daemon-reload
sudo systemctl start skywave

# check_filter fails when the journal shows a system call the unit's
# filter refused. SystemCallErrorNumber=EPERM makes such a call fail with
# "operation not permitted" instead of killing the process with SIGSYS,
# so both are looked for. It also fails when Skywave could not send
# systemd a notification.
check_filter() {
	if sudo journalctl -u skywave --no-pager | grep -qi 'operation not permitted\|SIGSYS\|bad system call'; then
		fail "A system call was refused by the unit's filter."
	fi
	if sudo journalctl -u skywave --no-pager | grep -q 'SW-SYSTEMD-'; then
		fail "Skywave could not send systemd a notification."
	fi
}

# expect_status fails unless the status Skywave last sent systemd starts
# with $1.
expect_status() {
	got=$(systemctl show -p StatusText --value skywave)
	case $got in
	"$1"*) ;;
	*) fail "The service status is \"$got\", not one starting \"$1\"." ;;
	esac
}

fail() {
	echo "$1" >&2
	sudo systemctl status skywave --no-pager || true
	sudo journalctl -u skywave --no-pager || true
	exit 1
}

# Under Type=notify, systemctl start returns only once Skywave said it is
# ready, after it bound every listening address, so it answers at once.
curl -s -o /dev/null http://127.0.0.1:8000/ || fail "Skywave did not answer as soon as systemctl start returned."
systemctl is-active --quiet skywave || fail "Skywave is not running under the unit."
# Skywave restricts itself with Landlock where the kernel offers it, and
# says which; the reload below then reads a new file in /etc/skywave,
# which the restriction allows.
landlock=$(sudo journalctl -u skywave --no-pager | grep -o 'Landlock restricts Skywave[^"]*\|The kernel offers no Landlock\|refuses the Landlock system calls' | head -n 1)
[ -n "$landlock" ] || fail "Skywave did not log whether Landlock restricts it."
echo "$landlock"
# A kernel that lists Landlock among its security modules must restrict
# Skywave under the unit: a filter that refuses it is a bug in the unit.
if sudo cat /sys/kernel/security/lsm 2>/dev/null | grep -qw landlock; then
	case $landlock in
	"Landlock restricts Skywave"*) ;;
	*) fail "The kernel offers Landlock, but Skywave runs without it under the unit: $landlock" ;;
	esac
fi
expect_status "Serving."

# Every command refuses to run as root, whatever the configuration. The
# configuration listens on a port of its own, so a serve that did not
# refuse would run until timeout stops it, with status 124, instead of
# failing on a port in use.
printf '[server]\nlisten = ["127.0.0.1:8009"]\n' | as_skywave_write /etc/skywave/as-root.toml
for cmd in "serve -config /etc/skywave/as-root.toml" "check -config /etc/skywave/as-root.toml" "reset-two-step -admin -config /etc/skywave/as-root.toml" "hash-password" "version"; do
	set +e
	# shellcheck disable=SC2086 # The command's words are split on purpose.
	out=$(echo pw | sudo timeout 10 /usr/local/bin/skywave $cmd 2>&1)
	code=$?
	set -e
	[ "$code" = 1 ] || fail "skywave $cmd as root exited with status $code instead of refusing with 1: $out"
	echo "$out" | grep -q 'SW-ROOT-REFUSED' || fail "skywave $cmd as root did not log SW-ROOT-REFUSED: $out"
done
sudo -u skywave rm /etc/skywave/as-root.toml

# A command restricted by Landlock resolves host names with the system's
# resolver, whose files are often links out of /etc, such as
# /etc/resolv.conf to /run/systemd/resolve under systemd-resolved. ctl
# looks up example.com and reaches its server, which refuses the request;
# a resolver that Landlock keeps from its files fails the lookup instead.
echo "/etc/resolv.conf: $(readlink /etc/resolv.conf || echo 'not a link')"
out=$(sudo -u skywave env SKYWAVE_ADMIN_PASSWORD=x /usr/local/bin/skywave ctl -server https://example.com status 2>&1 || true)
case $out in
*"lookup "* | *"no such host"*) fail "skywave ctl, restricted by Landlock, could not resolve example.com: $out" ;;
esac
pid=$(systemctl show -p MainPID --value skywave)
user=$(ps -o user= -p "$pid")
[ "$user" = skywave ] || fail "Skywave runs as $user instead of the user skywave."

status=$(curl -s -o /dev/null -w '%{http_code}' http://127.0.0.1:8000/nothing-here)
[ "$status" = 404 ] || fail "A request for an unknown path got status $status, not 404."

# As many connections may wait to be accepted as the system allows, which
# needs the unit to leave /proc/sys readable. ss shows that number as the
# send queue of a listening socket.
allowed=$(cat /proc/sys/net/core/somaxconn)
backlog=$(ss -Hltn 'sport = :8000' | awk '{print $3; exit}')
[ "$backlog" = "$allowed" ] || fail "The listening socket has room for ${backlog:-no} waiting connections, not the $allowed of net.core.somaxconn."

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
sudo -u skywave sed -i 's|^listen = .*|listen = ["127.0.0.1:8000", "127.0.0.1:8001"]|' /etc/skywave/skywave.toml
hash=$(printf 'listener-pw\n' | sudo -u skywave /usr/local/bin/skywave hash-password)
printf 'alice:%s\n' "$hash" | as_skywave_write /etc/skywave/users
printf '\n[[mount]]\npath = "/private"\nlistener_users_file = "users"\n' | sudo -u skywave tee -a /etc/skywave/skywave.toml >/dev/null
sudo -u skywave /usr/local/bin/skywave check -config /etc/skywave/skywave.toml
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
expect_status "Serving; the configuration was reloaded at "
check_filter

# A reload of a file with a problem is rejected, Skywave keeps serving,
# and the status says so.
sudo -u skywave cp -p /etc/skywave/skywave.toml /etc/skywave/skywave.toml.good
sudo -u skywave sed -i 's|^listen = .*|listen = []|' /etc/skywave/skywave.toml
sudo systemctl reload skywave || fail "systemctl reload of a file with a problem failed."
i=0
until [ "$(sudo journalctl -u skywave --no-pager | grep -c 'SW-RELOAD-REJECTED')" -gt 0 ]; do
	i=$((i + 1))
	[ "$i" -lt 50 ] || fail "Skywave did not reject a file with a problem within 10 seconds of systemctl reload."
	sleep 0.2
done
expect_status "Serving with the previous configuration; the reload at "
curl -s -o /dev/null http://127.0.0.1:8001/ || fail "After a rejected reload, Skywave stopped listening on an address it had."
sudo -u skywave mv /etc/skywave/skywave.toml.good /etc/skywave/skywave.toml

# With systemd 253 or later, the drop-in docs/installation.md describes
# makes systemctl reload wait until the reload is over: the address it
# adds answers as soon as systemctl reload returns, and Skywave reloads
# once, not once for systemd's signal and once for ExecReload.
if [ "${systemd_version:-0}" -ge 253 ]; then
	sudo install -d /etc/systemd/system/skywave.service.d
	printf '[Service]\nType=notify-reload\nExecReload=\n' | sudo tee /etc/systemd/system/skywave.service.d/reload.conf >/dev/null
	sudo systemctl daemon-reload
	sudo systemctl restart skywave
	pid=$(systemctl show -p MainPID --value skywave)
	sudo -u skywave sed -i 's|^listen = .*|listen = ["127.0.0.1:8000", "127.0.0.1:8002"]|' /etc/skywave/skywave.toml
	sudo systemctl reload skywave || fail "systemctl reload under Type=notify-reload failed."
	curl -s -o /dev/null http://127.0.0.1:8002/ || fail "Under Type=notify-reload, systemctl reload returned before the reload was applied."
	[ "$(systemctl show -p MainPID --value skywave)" = "$pid" ] || fail "systemctl reload under Type=notify-reload restarted Skywave."
	reloads=$(sudo journalctl -u skywave --no-pager _PID="$pid" | grep -c 'The configuration was reloaded.' || true)
	[ "$reloads" = 1 ] || fail "One systemctl reload under Type=notify-reload made Skywave reload $reloads times."
	expect_status "Serving; the configuration was reloaded at "
	sudo rm /etc/systemd/system/skywave.service.d/reload.conf
	sudo systemctl daemon-reload
	check_filter
fi

# A shutdown that waits longer for a connection than the unit's stop
# timeout is not cut short: Skywave asks systemd to wait for its own
# shutdown timeout. A client that has sent half of a request's header
# holds the shutdown for about five seconds, past the stop timeout of two
# seconds set here; sources and listeners would not, since a shutdown
# ends them at once. Without the notification, systemd kills Skywave
# after two seconds and the result is timeout.
# It is built under /var/tmp, since /tmp may be mounted noexec.
hold=$(mktemp -d /var/tmp/skywave-hold.XXXXXX)
cat >"$hold/main.go" <<'GO'
// Command hold connects to the address in its argument, sends the start
// of a request's header and waits until the server closes the connection.
package main

import (
	"io"
	"net"
	"os"
)

func main() {
	c, err := net.Dial("tcp", os.Args[1])
	if err != nil {
		panic(err)
	}
	if _, err := io.WriteString(c, "GET / HTTP/1.1\r\nHost: example.com\r\n"); err != nil {
		panic(err)
	}
	_, _ = io.Copy(io.Discard, c)
}
GO
(cd "$hold" && CGO_ENABLED=0 go build -o hold main.go) || fail "The client that holds the shutdown could not be built."
sudo -u skywave sed -i 's|^\[server\]$|[server]\nshutdown_timeout = "6s"|' /etc/skywave/skywave.toml
sudo install -d /etc/systemd/system/skywave.service.d
printf '[Service]\nTimeoutStopSec=2s\n' | sudo tee /etc/systemd/system/skywave.service.d/stop.conf >/dev/null
sudo systemctl daemon-reload
sudo systemctl restart skywave
"$hold/hold" 127.0.0.1:8000 &
held=$!
# Time for the client to connect; the duration check below fails if it
# did not.
sleep 1
start=$(date +%s)
sudo systemctl stop skywave
took=$(($(date +%s) - start))
kill "$held" 2>/dev/null || true
result=$(systemctl show -p Result --value skywave)
[ "$result" = success ] || fail "A shutdown longer than TimeoutStopSec ended with result $result instead of success."
[ "$took" -ge 3 ] || fail "The shutdown took $took seconds, so no connection held it beyond TimeoutStopSec and the check proved nothing."
sudo rm /etc/systemd/system/skywave.service.d/stop.conf
rm -rf "$hold"
sudo systemctl daemon-reload
check_filter

# Under load, with a watchdog interval of two seconds, Skywave keeps
# pinging: for 20 seconds of requests, failed source sign-ins and
# reloads, systemd never restarts it.
sudo install -d /etc/systemd/system/skywave.service.d
printf '[Service]\nWatchdogSec=2s\n' | sudo tee /etc/systemd/system/skywave.service.d/watchdog.conf >/dev/null
sudo systemctl daemon-reload
sudo systemctl restart skywave
pid=$(systemctl show -p MainPID --value skywave)
end=$(($(date +%s) + 20))
for i in 1 2 3 4 5 6 7 8; do
	while [ "$(date +%s)" -lt "$end" ]; do
		curl -s -o /dev/null http://127.0.0.1:8000/nothing-here || true
		curl -s -o /dev/null -X PUT -u source:wrong -H 'Content-Type: audio/mpeg' --data-binary x http://127.0.0.1:8000/live || true
	done &
done
while [ "$(date +%s)" -lt "$end" ]; do
	sudo systemctl reload skywave || fail "systemctl reload failed under load."
	sleep 1
done
wait
[ "$(systemctl show -p MainPID --value skywave)" = "$pid" ] || fail "Skywave was restarted under load with a watchdog interval of two seconds."
[ "$(systemctl show -p NRestarts --value skywave)" = 0 ] || fail "Skywave was restarted under load with a watchdog interval of two seconds."
if sudo journalctl -u skywave --no-pager _PID="$pid" | grep -q 'SW-WATCHDOG-STUCK'; then
	fail "Under load, the watchdog found part of Skywave stuck."
fi
sudo rm /etc/systemd/system/skywave.service.d/watchdog.conf
sudo systemctl daemon-reload
check_filter
sudo systemctl stop skywave

# A server whose accept loop is stuck for good is ended by systemd once
# its pings stop. The test TestStuckUnderSystemd runs a server under
# the watchdog, stays healthy for two intervals, then makes its accept
# loop wait for a lock that is never released.
stuck=$(mktemp -d /var/tmp/skywave-stuck.XXXXXX)
CGO_ENABLED=0 go test -c -o "$stuck/server.test" ./internal/server || fail "The server package's tests could not be built."
sudo systemd-run --unit=skywave-stuck -p Type=notify -p WatchdogSec=2s -p TimeoutStartSec=30s \
	--setenv=SKYWAVE_STUCK_UNDER_SYSTEMD=1 "$stuck/server.test" -test.run '^TestStuckUnderSystemd$' -test.v ||
	fail "The stuck server did not start under systemd."
i=0
until [ "$(systemctl show -p Result --value skywave-stuck)" = watchdog ]; do
	i=$((i + 1))
	[ "$i" -lt 150 ] || fail "systemd did not end a server whose accept loop was stuck within 30 seconds; its result is $(systemctl show -p Result --value skywave-stuck)."
	sleep 0.2
done
journal=$(sudo journalctl -u skywave-stuck --no-pager)
echo "$journal" | grep -q 'The test holds the lock' || fail "systemd ended the server before it was made stuck: $journal"
echo "$journal" | grep -q 'SW-WATCHDOG-STUCK' || fail "The stuck server did not log SW-WATCHDOG-STUCK: $journal"
# systemd ends it with SIGABRT, on which Go writes every goroutine's
# stack: the stuck accept loop is among them, waiting for the lock.
echo "$journal" | grep -q 'refusals).allow' || fail "The journal does not show where the stuck server's accept loop waited: $journal"
sudo systemctl reset-failed skywave-stuck
rm -rf "$stuck"
echo "systemd ended the server whose accept loop was stuck."

# A configuration that cannot start makes systemctl start fail, and
# systemd keeps starting Skywave again every five seconds instead of
# giving up, so it comes up on its own once the file is fixed.
sudo -u skywave cp -p /etc/skywave/skywave.toml /etc/skywave/skywave.toml.good
sudo -u skywave sed -i 's|^listen = .*|listen = []|' /etc/skywave/skywave.toml
if sudo systemctl start skywave; then
	fail "systemctl start succeeded with a configuration that cannot start."
fi
i=0
until [ "$(systemctl show -p NRestarts --value skywave)" -ge 2 ]; do
	i=$((i + 1))
	[ "$i" -lt 100 ] || fail "systemd did not start Skywave again twice within 20 seconds of a failed start."
	sleep 0.2
done
state=$(systemctl show -p ActiveState --value skywave)
[ "$state" = activating ] || fail "After failed starts, the service is $state instead of waiting to start again."
sudo -u skywave mv /etc/skywave/skywave.toml.good /etc/skywave/skywave.toml
i=0
until systemctl is-active --quiet skywave; do
	i=$((i + 1))
	[ "$i" -lt 75 ] || fail "Skywave did not start on its own within 15 seconds of its configuration being fixed."
	sleep 0.2
done
curl -s -o /dev/null http://127.0.0.1:8000/ || fail "Skywave started on its own after its configuration was fixed, but does not answer."
check_filter
systemd-analyze security --no-pager skywave.service
echo "Skywave runs under contrib/systemd/skywave.service."
