// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

//go:build !linux

package server

// residentMemory reports that only Linux gives the resident memory
// cheaply.
func residentMemory() (uint64, bool) { return 0, false }
