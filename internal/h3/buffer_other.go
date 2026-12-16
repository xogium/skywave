// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

//go:build !unix

package h3

import "net"

// receiveBuffer reports that the size of c's receive buffer is not
// known on this system.
func receiveBuffer(*net.UDPConn) (int, bool) { return 0, false }
