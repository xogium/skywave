// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

//go:build !(darwin || linux || freebsd)

package server

// openFileLimit reports that this platform has no open-file limit to
// check.
func openFileLimit() (limit uint64, ok bool, err error) {
	return 0, false, nil
}
