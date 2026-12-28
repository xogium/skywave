// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// usage is what a process has used up to one moment. A count that the
// system does not tell is -1.
type usage struct {
	cpu     time.Duration
	memory  int64 // Resident memory in bytes; on macOS, the footprint.
	threads int
	files   int
}

// clockTicks is the unit of the CPU times in /proc: 100 per second on
// every architecture Go supports.
const clockTicks = 100

// readUsage reads the usage of process pid, from /proc on Linux and from
// ps elsewhere. Windows has neither.
func readUsage(ctx context.Context, pid int) (usage, error) {
	if runtime.GOOS == "linux" {
		dir := "/proc/" + strconv.Itoa(pid)
		stat, err := os.ReadFile(dir + "/stat") //nolint:gosec // The only variable is a number.
		if err != nil {
			return usage{}, fmt.Errorf("could not read the usage of process %d: %w", pid, err)
		}
		u, err := parseStat(string(stat), int64(os.Getpagesize()))
		if err != nil {
			return usage{}, fmt.Errorf("could not read the usage of process %d: %w", pid, err)
		}
		// Only the process's own user and root may list its files.
		if files, err := os.ReadDir(dir + "/fd"); err == nil {
			u.files = len(files)
		}
		return u, nil
	}
	if runtime.GOOS == "windows" {
		return usage{}, errors.New("what a process uses cannot be read on Windows; leave out -pid")
	}
	// One -o for each, since a heading, here an empty one, may reach to the
	// end of its argument.
	out, err := exec.CommandContext(ctx, "ps", "-o", "rss=", "-o", "time=", "-p", strconv.Itoa(pid)).Output() //nolint:gosec // The only variable is a number.
	if err != nil {
		return usage{}, fmt.Errorf("ps could not read the usage of process %d: %w", pid, err)
	}
	u, err := parsePS(string(out))
	if err != nil {
		return usage{}, fmt.Errorf("could not read the usage of process %d: %w", pid, err)
	}
	if runtime.GOOS == "darwin" {
		// One line per thread, after a heading.
		if out, err := exec.CommandContext(ctx, "ps", "-M", "-p", strconv.Itoa(pid)).Output(); err == nil { //nolint:gosec // The only variable is a number.
			u.threads = strings.Count(string(out), "\n") - 1
		}
		// macOS counts pages that a process has given back as resident
		// until it needs them, which the footprint leaves out.
		if out, err := exec.CommandContext(ctx, "footprint", "-f", "bytes", "-p", strconv.Itoa(pid)).Output(); err == nil { //nolint:gosec // The only variable is a number.
			if n, ok := parseFootprint(string(out)); ok {
				u.memory = n
			}
		}
	}
	return u, nil
}

// parseFootprint finds the size in what footprint -f bytes prints, on a
// line such as "server [42]: 64-bit    Footprint: 1737064 B".
func parseFootprint(out string) (int64, bool) {
	_, rest, _ := strings.Cut(out, "Footprint: ")
	number, _, _ := strings.Cut(rest, " B")
	n, err := strconv.ParseInt(number, 10, 64)
	return n, err == nil
}

// parseStat reads the content of /proc/PID/stat. The second field, the
// program's name in parentheses, may itself hold spaces and parentheses,
// so the fields are counted from the last closing one.
func parseStat(stat string, pageSize int64) (usage, error) {
	end := strings.LastIndexByte(stat, ')')
	if end < 0 {
		return usage{}, errors.New("the stat file has no program name")
	}
	fields := strings.Fields(stat[end+1:])
	// The first of these is field 3 of proc_pid_stat(5).
	const userTime, systemTime, threads, resident = 14 - 3, 15 - 3, 20 - 3, 24 - 3
	if len(fields) <= resident {
		return usage{}, fmt.Errorf("the stat file has %d fields after the program name, fewer than expected", len(fields))
	}
	var values [resident + 1]int64
	for _, i := range []int{userTime, systemTime, threads, resident} {
		v, err := strconv.ParseInt(fields[i], 10, 64)
		if err != nil {
			return usage{}, fmt.Errorf("field %d of the stat file is not a number: %w", i+3, err)
		}
		values[i] = v
	}
	return usage{
		cpu:     time.Duration(values[userTime]+values[systemTime]) * time.Second / clockTicks,
		memory:  values[resident] * pageSize,
		threads: int(values[threads]),
		files:   -1,
	}, nil
}

// parsePS reads what ps -o rss= -o time= prints: resident memory in KiB, and
// CPU time as [[days-]hours:]minutes:seconds.
func parsePS(out string) (usage, error) {
	fields := strings.Fields(out)
	if len(fields) != 2 {
		return usage{}, fmt.Errorf("ps printed %q, not a size and a time", out)
	}
	kib, err := strconv.ParseInt(fields[0], 10, 64)
	if err != nil {
		return usage{}, fmt.Errorf("ps printed a size that is not a number: %w", err)
	}
	clock := fields[1]
	var hours float64 // Of whole days.
	if days, rest, ok := strings.Cut(clock, "-"); ok {
		d, err := strconv.Atoi(days)
		if err != nil {
			return usage{}, fmt.Errorf("ps printed a time whose days are not a number: %w", err)
		}
		hours, clock = float64(d)*24, rest
	}
	var seconds float64
	for part := range strings.SplitSeq(clock, ":") {
		v, err := strconv.ParseFloat(part, 64)
		if err != nil {
			return usage{}, fmt.Errorf("ps printed a time that is not a number: %w", err)
		}
		seconds = seconds*60 + v
	}
	seconds += hours * 3600
	return usage{cpu: time.Duration(seconds * float64(time.Second)), memory: kib << 10, threads: -1, files: -1}, nil
}
