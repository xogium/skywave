#!/bin/sh
# SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
# SPDX-License-Identifier: MIT

# Measures a server under many listeners that come and go, to compare
# Skywave with Icecast. The first argument names the server, skywave or
# icecast, and the second the directory for the results, which must not
# exist yet. The rest goes to test/listenload, whose comment and -help
# tell more, for example:
#
#   scripts/listenload.sh skywave results/skywave -listeners 1000 -duration 1h
#   scripts/listenload.sh icecast results/icecast -listeners 1000 -duration 1h
#
# Both servers run on the loopback interface with their defaults, but for
# what must be equal or must not get in the way: the same burst for new
# listeners, room for 20000 listeners from one address, and no HLS, so
# that Skywave does no other work than Icecast. They get the same source,
# ffmpeg with a 128 kbit/s MP3 of noise, whose title changes every 30
# seconds. Run one test at a time: two would share the machine.
#
# It needs ffmpeg and curl, and for icecast an installed Icecast, whose
# program ICECAST names when it is neither icecast nor icecast2. SKYWAVE
# names a built skywave to test instead of the one of this repository, and
# LISTENLOAD a built test/listenload; with both, Go is not needed.
# MAXLISTENERS is how many listeners the server lets in, 20000 by default;
# Icecast 2.5.0 does not start with more than 32768. SERVERCPUS and
# LOADCPUS, such as 0,1 and 2-5, keep the server and the listeners on CPUs
# of their own, on Linux. PORT is the port to use, 18000 by default. The
# directory also receives the logs of the server and of the source.
#
# To find how many listeners a server can take, let their number rise until
# something gives out. On Linux, whose whole network 127.0.0.0/8 is this
# machine, with room for enough open files (ulimit -n), and a local address
# for every 20000 listeners:
#
#   MAXLISTENERS=61000 scripts/listenload.sh skywave results/levels \
#     -listeners 60000 -first 10000 -step 2500 -from 127.0.0.1,127.0.0.2,127.0.0.3
#
# On macOS, sessions fail after a mass disconnect (-drops) with any
# server: by default the system lets only 128 connections wait to be
# accepted, and resets the rest. Linux lets 4096 wait.
set -eu

fail() {
	echo "$*" >&2
	exit 1
}

[ $# -ge 2 ] || fail "Usage: scripts/listenload.sh skywave|icecast DIRECTORY [LISTENLOAD FLAGS]"
server=$1
out=$2
shift 2
port=${PORT:-18000}
listeners=${MAXLISTENERS:-20000}
burst=65536

case $server in
skywave | icecast) ;;
*) fail "The server must be skywave or icecast, not $server." ;;
esac
[ ! -e "$out" ] || fail "$out exists already; name a new directory for the results."
for tool in ffmpeg curl; do
	command -v $tool >/dev/null || fail "$tool is not installed."
done
if curl -s -o /dev/null "http://127.0.0.1:$port/"; then
	fail "Something answers on port $port already; set PORT to a free one."
fi

work=$(mktemp -d)
serverpid=
sourcepid=
titlepid=
cleanup() {
	for pid in $titlepid $sourcepid $serverpid; do
		kill "$pid" 2>/dev/null || true
	done
	wait
	rm -rf "$work"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

# The password protects nothing but this test, and lives as long as it.
password=$(od -An -N16 -tx1 /dev/urandom | tr -d ' \n')

listenload=${LISTENLOAD:-$work/listenload}
[ -n "${LISTENLOAD:-}" ] || CGO_ENABLED=0 go build -o "$listenload" ./test/listenload

# on runs a command in place of this shell, on the CPUs given first if any.
on() {
	cpus=$1
	shift
	[ -z "$cpus" ] || exec taskset -c "$cpus" "$@"
	exec "$@"
}

case $server in
skywave)
	program=${SKYWAVE:-$work/skywave}
	[ -n "${SKYWAVE:-}" ] || CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o "$program" ./cmd/skywave
	hash=$(printf '%s\n' "$password" | "$program" hash-password)
	cat >"$work/skywave.toml" <<-END
		[server]
		listen = ["127.0.0.1:$port"]
		max_listeners = $listeners
		max_listeners_per_address = 0
		max_connections_per_address = 0

		[mount_defaults]
		source_password_hash = "$hash"
		burst_size = $burst
		hls = false

		[[mount]]
		path = "/live"
	END
	chmod 600 "$work/skywave.toml"
	version=$("$program" version | head -n 1)
	mkdir -p "$out"
	on "${SERVERCPUS:-}" "$program" serve -config "$work/skywave.toml" 2>"$out/server.log" &
	serverpid=$!
	;;
icecast)
	program=${ICECAST:-$(command -v icecast || command -v icecast2)} || fail "Icecast is not installed."
	cat >"$work/icecast.xml" <<-END
		<icecast>
			<limits>
				<clients>$listeners</clients>
				<sources>2</sources>
				<burst-size>$burst</burst-size>
			</limits>
			<authentication>
				<source-password>$password</source-password>
				<relay-password>$password</relay-password>
				<admin-user>admin</admin-user>
				<admin-password>$password</admin-password>
			</authentication>
			<hostname>localhost</hostname>
			<listen-socket>
				<port>$port</port>
				<bind-address>127.0.0.1</bind-address>
			</listen-socket>
			<paths>
				<logdir>$work</logdir>
				<webroot>$work</webroot>
				<adminroot>$work</adminroot>
			</paths>
			<logging>
				<accesslog>access.log</accesslog>
				<errorlog>error.log</errorlog>
				<loglevel>3</loglevel>
			</logging>
		</icecast>
	END
	chmod 600 "$work/icecast.xml"
	version=$("$program" -v 2>&1 | head -n 1)
	mkdir -p "$out"
	on "${SERVERCPUS:-}" "$program" -c "$work/icecast.xml" >"$out/server.log" 2>&1 &
	serverpid=$!
	;;
esac

# wait_for runs a command until it succeeds, for 15 seconds at most.
wait_for() {
	what=$1
	shift
	tries=0
	until "$@"; do
		tries=$((tries + 1))
		[ $tries -lt 75 ] || fail "$what did not start within 15 seconds; see the logs in $out."
		sleep 0.2
	done
}
answers() { curl -s -o /dev/null "http://127.0.0.1:$port/"; }
plays() {
	# The stream never ends, so curl stops at its time limit, status 28.
	bytes=$(curl -s -m 1 -o /dev/null -w '%{http_code} %{size_download}' "http://127.0.0.1:$port/live" || true)
	case $bytes in
	"200 0" | [!2]*) return 1 ;;
	esac
}

wait_for "The server" answers

ffmpeg -nostdin -hide_banner -loglevel warning -re \
	-f lavfi -i "anoisesrc=color=pink:amplitude=0.3:sample_rate=44100" -ac 2 \
	-c:a libmp3lame -b:a 128k -write_xing 0 -content_type audio/mpeg -f mp3 \
	"icecast://source:$password@127.0.0.1:$port/live" 2>"$out/source.log" &
sourcepid=$!
wait_for "The stream" plays

# The title of the stream changes every 30 seconds. curl reads the
# password from its standard input.
(
	pause=
	trap 'kill $pause 2>/dev/null; exit' TERM
	n=0
	while :; do
		n=$((n + 1))
		printf 'user = "source:%s"\n' "$password" |
			curl -s -K - -o /dev/null "http://127.0.0.1:$port/admin/metadata?mount=/live&mode=updinfo&song=Test%20Artist%20-%20Title%20$n" || true
		sleep 30 &
		pause=$!
		wait $pause
	done
) &
titlepid=$!

# Listeners that connect before the burst is full would get less of it.
sleep 8

(on "${LOADCPUS:-}" "$listenload" -url "http://127.0.0.1:$port/live" -label "$version" -pid "$serverpid" -out "$out" "$@") | tee "$out/summary.txt"

kill -0 "$sourcepid" 2>/dev/null || fail "The source stopped before the end of the test; see $out/source.log."
if [ "$server" = icecast ]; then
	cp "$work/error.log" "$out/icecast-error.log"
fi
