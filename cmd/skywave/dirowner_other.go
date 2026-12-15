// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

//go:build !unix

package main

// checkDirOwner has nothing to check where files have no Unix owner.
func checkDirOwner(string) error { return nil }
