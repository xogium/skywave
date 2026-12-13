// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

//go:build !unix

package main

// shareWithDirectoryGroup does nothing where files have no group.
func shareWithDirectoryGroup(string) error { return nil }
