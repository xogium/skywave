// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

//go:build !linux

package main

// disableHugePages does nothing: only Linux merges memory that was given
// back into huge pages.
func disableHugePages() error { return nil }
