// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package netx

import (
	"net"
	"testing"
)

func TestCountedConn(t *testing.T) {
	a, b := net.Pipe()
	defer b.Close() //nolint:errcheck // Test cleanup.
	released := 0
	c := NewCountedConn(a, func() { released++ })
	if !c.Count(func() bool { return true }, func() { released += 10 }) {
		t.Fatal("Count refused on an open connection")
	}
	if c.Count(func() bool { return false }, func() { released += 100 }) {
		t.Error("Count kept a count that acquire refused")
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	_ = c.Close() // A second close only checks that nothing is released twice.
	if released != 11 {
		t.Errorf("released = %d after two closes, want 11: each count released once", released)
	}
	called := false
	if c.Count(func() bool { called = true; return true }, func() {}) || called {
		t.Error("Count acquired for a closed connection")
	}
}

func TestWriteConnLooksThrough(t *testing.T) {
	a, b := net.Pipe()
	defer a.Close() //nolint:errcheck // Test cleanup.
	defer b.Close() //nolint:errcheck // Test cleanup.
	wrapped := &ProxyConn{Conn: NewCountedConn(a, func() {})}
	if got := WriteConn(wrapped); got != a {
		t.Errorf("WriteConn returned %T, want the pipe under both wrappers", got)
	}
	if got := WriteConn(NewCountedConn(a, func() {})); got != a {
		t.Errorf("WriteConn of a CountedConn returned %T, want the pipe", got)
	}
}
