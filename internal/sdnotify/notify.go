// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

// Package sdnotify tells the service manager how the service is doing,
// with the notification protocol systemd documents in sd_notify(3): each
// notification is one datagram of newline-separated VARIABLE=value
// lines, sent to the Unix socket named in the environment variable
// NOTIFY_SOCKET. Without that variable, as when Skywave is not started
// by systemd, a Notifier is nil and sends nothing.
package sdnotify

import (
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"time"
)

// Fixed notifications.
const (
	// Ready says that the service has started, or has finished
	// reloading its configuration.
	Ready = "READY=1"
	// Stopping says that the service is shutting down.
	Stopping = "STOPPING=1"
	// WatchdogPing tells the watchdog that the service is healthy.
	WatchdogPing = "WATCHDOG=1"
)

// writeTimeout bounds a notification's write, so that a service manager
// that stops reading its socket can never hold up the caller.
const writeTimeout = time.Second

// Notifier sends notifications to one socket. A nil Notifier sends
// nothing.
type Notifier struct {
	addr *net.UnixAddr
}

// FromEnv returns a Notifier for the socket that NOTIFY_SOCKET names,
// or nil when the variable is unset or empty. A name that is neither a
// path nor, on Linux, an abstract socket starting with "@" is an error.
func FromEnv() (*Notifier, error) {
	name := os.Getenv("NOTIFY_SOCKET")
	if name == "" {
		return nil, nil //nolint:nilnil // No socket means no notifications, which is not an error.
	}
	return New(name)
}

// New returns a Notifier for the socket at name: a path, or an abstract
// socket name starting with "@".
func New(name string) (*Notifier, error) {
	if !strings.HasPrefix(name, "/") && !strings.HasPrefix(name, "@") {
		return nil, fmt.Errorf("NOTIFY_SOCKET is %q, which is neither the path of a Unix socket nor an abstract socket name starting with @", name)
	}
	return &Notifier{addr: &net.UnixAddr{Name: name, Net: "unixgram"}}, nil
}

// Notify sends fields, each a VARIABLE=value line, as one notification.
// A field holding a newline is an error, since it would split into
// lines the service manager reads as other variables.
func (n *Notifier) Notify(fields ...string) error {
	if n == nil {
		return nil
	}
	for _, f := range fields {
		if strings.ContainsAny(f, "\n\x00") || !strings.Contains(f, "=") {
			return fmt.Errorf("the notification line %q is not a single VARIABLE=value line", f)
		}
	}
	c, err := net.DialUnix("unixgram", nil, n.addr)
	if err != nil {
		return fmt.Errorf("the notification socket %s could not be reached: %w", n.addr.Name, err)
	}
	if err := c.SetWriteDeadline(time.Now().Add(writeTimeout)); err != nil {
		return errors.Join(fmt.Errorf("the notification socket %s could not be given a write deadline: %w", n.addr.Name, err), c.Close())
	}
	if _, err := c.Write([]byte(strings.Join(fields, "\n"))); err != nil {
		return errors.Join(fmt.Errorf("a notification could not be sent to %s: %w", n.addr.Name, err), c.Close())
	}
	return c.Close()
}

// Status returns a STATUS line holding text, which the service manager
// shows as the service's status, with any line breaks turned to spaces.
func Status(text string) string {
	return "STATUS=" + strings.NewReplacer("\r\n", " ", "\n", " ", "\r", " ", "\x00", "").Replace(text)
}

// ExtendTimeout returns the line that asks the service manager to wait
// d longer for the start, reload or stop in progress.
func ExtendTimeout(d time.Duration) string {
	return "EXTEND_TIMEOUT_USEC=" + strconv.FormatInt(d.Microseconds(), 10)
}

// Reloading returns the lines that say a reload has begun: RELOADING=1
// and, where the monotonic clock can be read, MONOTONIC_USEC with its
// reading, which systemd needs to match the notification to the reload
// it asked for with Type=notify-reload.
func Reloading() []string {
	if usec, ok := monotonicUsec(); ok {
		return []string{"RELOADING=1", "MONOTONIC_USEC=" + strconv.FormatUint(usec, 10)}
	}
	return []string{"RELOADING=1"}
}

// Watchdog returns the interval within which the service manager
// expects WatchdogPing, from WATCHDOG_USEC, or 0 when it expects none:
// the variable is unset, or WATCHDOG_PID names another process.
func Watchdog() (time.Duration, error) {
	v := os.Getenv("WATCHDOG_USEC")
	if v == "" {
		return 0, nil
	}
	if pid := os.Getenv("WATCHDOG_PID"); pid != "" && pid != strconv.Itoa(os.Getpid()) {
		return 0, nil
	}
	usec, err := strconv.ParseUint(v, 10, 63)
	if err != nil || usec == 0 {
		return 0, fmt.Errorf("WATCHDOG_USEC is %q, which is not a positive number of microseconds", v)
	}
	return time.Duration(usec) * time.Microsecond, nil
}
