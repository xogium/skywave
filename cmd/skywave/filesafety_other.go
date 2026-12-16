// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

//go:build !unix

package main

import "errors"

// configOwner knows no owner where files have none.
func configOwner(string) (uint32, string, bool) { return 0, "", false }

// userIDs is false where processes have no user ID, so that the 0 of
// effectiveUID does not mean root.
const userIDs = false

// effectiveUID is 0 where there are no user IDs.
func effectiveUID() uint32 { return 0 }

// lstatEntry knows no owners where files have none.
func lstatEntry(string) (entryInfo, error) {
	return entryInfo{}, errors.New("files have no owner here")
}
