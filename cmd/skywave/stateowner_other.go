// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

//go:build !unix

package main

// checkStateOwner has nothing to check where files have no Unix owner.
func checkStateOwner(string) error { return nil }
