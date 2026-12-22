#!/bin/sh
# SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
# SPDX-License-Identifier: MIT
#
# Runs the Linux jobs of .github/workflows/ci.yml in containers on a
# development machine, with the same commands, tool versions and Ubuntu
# release as CI, so that a change can be checked before it is pushed.
#
# Usage: scripts/ci-linux.sh [job ...] [-- argument ...]
#
# The jobs are build, test, lint, load, soak, interop, fuzz and systemd; with
# none named, all of them run, one after another, and the script reports
# which passed. Arguments after -- go to the job's own
# command, for each job named: go test for test and interop (for example
# interop -- -run TestICYTitles), and the duration for fuzz (for example
# fuzz -- 10s). The CI job that checks
# every commit of a pull request is not run here; scripts/check-commits.sh
# does that directly. Nor is the 386 job, whose tests need a machine
# that runs 32-bit x86 programs. Nor is the Arch Linux systemd job: Arch Linux
# publishes no arm64 image, and under amd64 emulation on an arm64 machine
# the unit's system call filter cannot be checked as on a real amd64 one.
#
# It needs the docker command and a running engine. The containers run
# for the machine's own architecture. With Colima, start the engine with
# enough memory for the race detector:
#
#   colima start --cpu 4 --memory 8
#
# Every job runs in a new container that is removed when the job ends,
# fails or is interrupted. The container copies the working tree, including
# uncommitted changes, from a read-only mount, so nothing a job does reaches
# the working tree; a crashing input found by the fuzz job is printed but
# not kept. The installed tools are kept in a local image, built on first
# use and again each week, with the older ones removed.
# scripts/ci-linux.sh clean removes it.

# The jobs' commands are in single quotes because they expand inside the
# container, not here.
# shellcheck disable=SC2016
set -eu

cd "$(dirname "$0")/.."

if ! command -v docker >/dev/null 2>&1; then
	echo "scripts/ci-linux.sh needs the docker command and a running Docker engine, such as Colima's." >&2
	exit 1
fi

ci=.github/workflows/ci.yml
# civersion prints the value of a version variable of the CI workflow.
civersion() {
	v=$(sed -n "s/^  $1: \"\(.*\)\"\$/\1/p" "$ci")
	if [ -z "$v" ]; then
		echo "Could not find $1 in $ci." >&2
		exit 1
	fi
	echo "$v"
}
go_version=$(sed -n 's/^toolchain go//p' go.mod)
staticcheck_version=$(civersion STATICCHECK_VERSION)
golangci_lint_version=$(civersion GOLANGCI_LINT_VERSION)
govulncheck_version=$(civersion GOVULNCHECK_VERSION)
reuse_version=$(civersion REUSE_VERSION)

ubuntu_repo=skywave-ci-ubuntu
ubuntu_tag=go$go_version-week$(date -u +%G%V)

# Containers started by this run, removed on exit whatever happens.
containers=""
cleanup() {
	for c in $containers; do
		docker rm -f "$c" >/dev/null 2>&1 || true
	done
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

# image makes sure an image of repo exists for the Dockerfile on standard
# input, the tool versions and the given tag, building it if
# needed, and removes the repository's other images. The image's tag ends
# with a checksum of the Dockerfile and the versions, so a change to
# either builds a new image.
image() {
	repo=$1
	dockerfile=$(cat)
	sum=$(printf '%s\n' "$dockerfile" "$go_version" "$staticcheck_version" "$golangci_lint_version" \
		"$govulncheck_version" "$reuse_version" | cksum | cut -d ' ' -f 1)
	tag=$2-$sum
	image_ref=$repo:$tag
	if docker image inspect "$image_ref" >/dev/null 2>&1; then
		return
	fi
	echo "Building the $image_ref image."
	printf '%s\n' "$dockerfile" | docker build --pull --force-rm -t "$image_ref" \
		--build-arg GO_VERSION="$go_version" \
		--build-arg STATICCHECK_VERSION="$staticcheck_version" \
		--build-arg GOLANGCI_LINT_VERSION="$golangci_lint_version" \
		--build-arg GOVULNCHECK_VERSION="$govulncheck_version" \
		--build-arg REUSE_VERSION="$reuse_version" \
		-
	for old in $(docker image ls "$repo" --format '{{.Tag}}'); do
		[ "$old" = "$tag" ] || docker image rm "$repo:$old" >/dev/null 2>&1 || true
	done
}

ubuntu_image() {
	image "$ubuntu_repo" "$ubuntu_tag" <<'DOCKERFILE'
ARG GO_VERSION
FROM golang:${GO_VERSION} AS go
FROM ubuntu:26.04
ARG STATICCHECK_VERSION GOLANGCI_LINT_VERSION GOVULNCHECK_VERSION REUSE_VERSION
ENV DEBIAN_FRONTEND=noninteractive
RUN apt-get update \
	&& apt-get install -y --no-install-recommends ca-certificates curl file gcc libc6-dev git sudo procps \
		systemd systemd-sysv dbus ffmpeg liquidsoap mpv nodejs python3-venv \
		python3-gi gir1.2-gstreamer-1.0 gstreamer1.0-plugins-base gstreamer1.0-plugins-good \
		gstreamer1.0-plugins-bad gstreamer1.0-libav gstreamer1.0-tools \
	&& rm -rf /var/lib/apt/lists/*
COPY --from=go /usr/local/go /usr/local/go
ENV PATH=/usr/local/go/bin:/opt/reuse/bin:$PATH GOTOOLCHAIN=local GOFLAGS=-buildvcs=false
RUN GOBIN=/usr/local/bin go install honnef.co/go/tools/cmd/staticcheck@${STATICCHECK_VERSION} \
	&& GOBIN=/usr/local/bin go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@${GOLANGCI_LINT_VERSION} \
	&& GOBIN=/usr/local/bin go install golang.org/x/vuln/cmd/govulncheck@${GOVULNCHECK_VERSION} \
	&& rm -rf /root/go /root/.cache
RUN python3 -m venv /opt/reuse && /opt/reuse/bin/pip install --no-cache-dir "reuse==${REUSE_VERSION}"
RUN install -d -o ubuntu -g ubuntu /src
DOCKERFILE
}

# copy is the start of every job's shell command: it copies the working
# tree into the container and changes to it.
copy='mkdir -p /src && cp -R -p /mnt/src/. /src && rm -rf /src/bin && cd /src'

# run runs a shell command in a new Ubuntu container as the unprivileged
# user ubuntu, as CI runs its jobs as a normal user and Liquidsoap refuses
# to run as root; the arguments after the command become its positional
# parameters.
run() {
	name=skywave-ci-$$-$1 cmd=$2
	shift 2
	containers="$containers $name"
	docker run --rm --init --name "$name" --user ubuntu --ulimit nofile=65536:65536 \
		-v "$PWD:/mnt/src:ro" "$image_ref" \
		sh -ec "$copy && $cmd" sh "$@"
}

# boot runs scripts/systemd-check.sh as root in a new privileged Ubuntu
# container with systemd as its init, as CI does for Arch Linux.
boot() {
	name=skywave-ci-$$-$1
	containers="$containers $name"
	docker run -d --rm --name "$name" --privileged --cgroupns=private \
		-e container=docker --tmpfs /run --tmpfs /tmp -v "$PWD:/mnt/src:ro" "$image_ref" /sbin/init >/dev/null
	docker exec "$name" timeout 60 sh -c 'until [ -S /run/systemd/private ]; do sleep 0.2; done'
	docker exec "$name" timeout 120 systemctl is-system-running --wait >/dev/null || true
	docker exec -e GOCACHE=/tmp/gocache "$name" sh -ec "$copy && scripts/systemd-check.sh"
}

# job runs one job; the arguments after its name go to its command.
job() {
	j=$1
	shift
	case $j in
	build)
		ubuntu_image
		run build 'for os in linux darwin windows freebsd; do for arch in amd64 arm64; do
			echo "Building for $os/$arch."
			CGO_ENABLED=0 GOOS=$os GOARCH=$arch go build -o /dev/null ./cmd/skywave
		done; done
		echo "Building for linux/arm/v7."
		CGO_ENABLED=0 GOOS=linux GOARCH=arm GOARM=7 go build -o /dev/null ./cmd/skywave'
		;;
	test)
		ubuntu_image
		run test 'go vet ./... && CGO_ENABLED=1 go test -race -count=1 "$@" ./...' "$@"
		;;
	lint)
		ubuntu_image
		run lint 'test -z "$(gofmt -l . | grep -v "^vendor/")" && scripts/mod-check.sh && staticcheck ./... &&
			golangci-lint run && govulncheck ./... && reuse lint'
		;;
	load)
		ubuntu_image
		run load 'go vet -tags loadtest ./... && scripts/load.sh'
		;;
	soak)
		ubuntu_image
		run soak 'go vet -tags soak ./... && scripts/soak.sh'
		;;
	interop)
		ubuntu_image
		run interop 'liquidsoap --version && go vet -tags interop ./... &&
			SKYWAVE_INTEROP_REQUIRE=ffmpeg,ffmpeg-srt,ffprobe,liquidsoap,mpv,gstreamer,gstreamer-srt,node scripts/interop.sh "$@"' "$@"
		;;
	fuzz)
		ubuntu_image
		run fuzz 'scripts/fuzz.sh "$@"' "$@"
		;;
	systemd)
		ubuntu_image
		boot systemd
		;;
	*)
		echo "Unknown job $j; the jobs are: build test lint load soak interop fuzz systemd." >&2
		return 2
		;;
	esac
}

# Each job runs in its own invocation of this script, which removes its
# containers when it exits.
if [ -n "${SKYWAVE_CI_JOB:-}" ]; then
	[ "${1:-}" != -- ] || shift
	job "$SKYWAVE_CI_JOB" "$@"
	exit
fi

jobs=""
while [ $# -gt 0 ]; do
	case $1 in
	--)
		shift
		break
		;;
	clean)
		for tag in $(docker image ls "$ubuntu_repo" --format '{{.Tag}}'); do
			docker image rm "$ubuntu_repo:$tag"
		done
		exit 0
		;;
	*)
		jobs="$jobs $1"
		shift
		;;
	esac
done
[ -n "$jobs" ] || jobs="build test lint load soak interop fuzz systemd"

failed=""
for j in $jobs; do
	echo "=== Job $j"
	if SKYWAVE_CI_JOB=$j "$0" -- "$@"; then
		echo "=== Job $j passed."
	else
		echo "=== Job $j failed."
		failed="$failed $j"
	fi
done
if [ -n "$failed" ]; then
	echo "These jobs failed:$failed." >&2
	exit 1
fi
echo "Every job passed:$jobs."
