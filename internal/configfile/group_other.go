// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

//go:build !unix

package configfile

import "os"

// keepGroup does nothing where files have no Unix group.
func keepGroup(*os.File, os.FileInfo) error { return nil }
