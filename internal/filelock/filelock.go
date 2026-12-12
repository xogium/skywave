// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

// Package filelock takes locks on files, so that two processes do not
// use the same directory at once. The operating system releases a lock
// when the process that holds it ends, however it ends.
package filelock
