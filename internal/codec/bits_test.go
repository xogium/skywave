// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package codec

import "testing"

func TestBits(t *testing.T) {
	r := NewBits([]byte{0b1011_0010, 0xFF, 0x01, 0x80})
	if v := r.Read(3); v != 0b101 {
		t.Errorf("Read(3) = %b, want 101", v)
	}
	r.Skip(2)
	if v := r.Read(3); v != 0b010 {
		t.Errorf("Read(3) after Skip(2) = %b, want 010", v)
	}
	if v := r.Read(12); v != 0xFF0 {
		t.Errorf("Read(12) across bytes = %x, want ff0", v)
	}
	r.Align()
	if v := r.Read(1); v != 1 || r.Over {
		t.Errorf("Read(1) after Align = %d, over %v; want 1 from the first bit of the last byte", v, r.Over)
	}
	if v := r.Read(8); v != 0 || !r.Over {
		t.Errorf("Read past the end = %d, over %v; want 0 and over", v, r.Over)
	}
}

func TestBitsSkipPastEnd(t *testing.T) {
	r := NewBits([]byte{0xFF})
	r.Skip(9)
	if !r.Over {
		t.Error("Skip past the end did not set Over")
	}
	if v := r.Read(1); v != 0 {
		t.Errorf("Read after skipping past the end = %d, want 0", v)
	}
}

func TestBitsAlignAtBoundary(t *testing.T) {
	r := NewBits([]byte{0x80, 0x80})
	r.Read(8)
	r.Align()
	if v := r.Read(1); v != 1 {
		t.Errorf("Align at a byte boundary moved: Read(1) = %d, want 1", v)
	}
}

func TestBitsReadInt(t *testing.T) {
	r := NewBits([]byte{0xA5, 0x0F})
	if v := r.ReadInt(4); v != 0xA {
		t.Errorf("ReadInt(4) = %x, want a", v)
	}
	if v := r.ReadInt(8); v != 0x50 {
		t.Errorf("ReadInt(8) across bytes = %x, want 50", v)
	}
	if v := r.ReadInt(8); v != 0xF0 || !r.Over {
		t.Errorf("ReadInt past the end = %x, over %v; want f0 and over", v, r.Over)
	}
}
