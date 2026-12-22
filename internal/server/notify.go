// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package server

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/xogium/skywave/internal/observe"
)

// stopMargin is the time a shutdown is given, beyond the shutdown
// timeout and the time to send the last events, for closing listeners
// and waiting for background work.
const stopMargin = 10 * time.Second

// notify sends fields to the service manager, logging a failure: the
// server goes on, but the service manager may misjudge its state.
func (s *Server) notify(fields ...string) {
	if err := s.notifier.Notify(fields...); err != nil {
		s.log.Warn("Skywave could not tell the service manager how it is doing, so the manager may misjudge its state.",
			observe.ID("SW-SYSTEMD-NOTIFY-FAILED"), "notification", fields[0], "error", err)
	}
}

// reloadStatus returns the service status after a reload at now that
// ended with err.
func reloadStatus(err error, now time.Time) string {
	at := now.UTC().Format("2006-01-02 15:04:05 UTC")
	var rej *RejectedError
	switch {
	case err == nil:
		return "Serving; the configuration was reloaded at " + at + "."
	case errors.As(err, &rej) && len(rej.Problems) > 0:
		more := ""
		if n := len(rej.Problems) - 1; n > 0 {
			more = fmt.Sprintf(" It has %d more problems; the log lists them all.", n)
		}
		return fmt.Sprintf("Serving with the previous configuration; the reload at %s was rejected: %s.%s", at, strings.TrimSuffix(rej.Problems[0], "."), more)
	default:
		return "Serving with the previous configuration; the reload at " + at + " failed: " + err.Error() + "."
	}
}
