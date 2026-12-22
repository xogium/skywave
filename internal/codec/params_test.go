// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package codec

import (
	"slices"
	"testing"
)

func TestMismatches(t *testing.T) {
	tests := []struct {
		name          string
		running, next string
		want          []Mismatch
	}{
		{"same key", "codec=opus channels=2", "codec=opus channels=2", nil},
		{"same fields in another order", "codec=opus channels=2", "channels=2 codec=opus", nil},
		{"a different value", "codec=flac sample_rate=44100", "codec=flac sample_rate=48000",
			[]Mismatch{{"sample_rate", "44100", "48000"}}},
		{"two different values", "codec=flac sample_rate=44100 channels=2", "codec=flac sample_rate=48000 channels=1",
			[]Mismatch{{"sample_rate", "44100", "48000"}, {"channels", "2", "1"}}},
		{"a field only one key has", "codec=opus channels=2", "codec=opus channels=2 streams=1",
			[]Mismatch{{"streams", "none", "1"}}},
		{"a field the next key lacks", "codec=opus channels=2 streams=1", "codec=opus channels=2",
			[]Mismatch{{"streams", "1", "none"}}},
		{"a smaller maximum", "max_block_size=4096", "max_block_size=1152", nil},
		{"an equal maximum", "max_block_size=4096", "max_block_size=4096", nil},
		{"a larger maximum", "max_block_size=1152", "max_block_size=4096",
			[]Mismatch{{"max_block_size", "1152", "4096"}}},
		{"an unknown running maximum", "max_frame_size=0", "max_frame_size=9000", nil},
		{"an unknown next maximum", "max_frame_size=9000", "max_frame_size=0", nil},
		{"content types", "audio/mpeg", "audio/aac", []Mismatch{{"type", "audio/mpeg", "audio/aac"}}},
	}
	for _, tt := range tests {
		got := Mismatches(tt.running, tt.next)
		if !slices.Equal(got, tt.want) {
			t.Errorf("%s: Mismatches(%q, %q) = %v, want %v", tt.name, tt.running, tt.next, got, tt.want)
		}
	}
}

func TestDescribe(t *testing.T) {
	got := Describe(Mismatches("codec=flac sample_rate=44100 max_block_size=1152", "codec=flac sample_rate=48000 max_block_size=4096"))
	want := "sample rate 48000 instead of 44100; max block size 4096, larger than the 1152 the listeners' decoders were set up for"
	if got != want {
		t.Errorf("Describe = %q, want %q", got, want)
	}
}

func TestAudio(t *testing.T) {
	for _, tt := range []struct {
		key            string
		rate, channels int
	}{
		{"codec=mpeg mpeg_version=1 layer=3 sample_rate=44100 channels=2", 44100, 2},
		{"codec=aac mpeg_version=4 profile=LC sample_rate=48000 channel_configuration=2", 48000, 2},
		{"codec=aac mpeg_version=4 profile=LC sample_rate=48000 channel_configuration=7", 48000, 8},
		{"codec=aac mpeg_version=4 profile=LC sample_rate=48000 channel_configuration=0", 48000, 0},
		{"codec=opus channels=2 mapping_family=0", 48000, 2},
		{"codec=flac sample_rate=96000 channels=6 bits_per_sample=24", 96000, 6},
		{"audio/x-unknown", 0, 0},
		{"", 0, 0},
	} {
		rate, channels := Audio(tt.key)
		if rate != tt.rate || channels != tt.channels {
			t.Errorf("Audio(%q) = %d Hz, %d channels; want %d Hz, %d channels", tt.key, rate, channels, tt.rate, tt.channels)
		}
	}
}

func TestMerge(t *testing.T) {
	for _, tt := range []struct{ running, next, want string }{
		{"codec=mpeg channels=2", "codec=mpeg channels=1", "codec=mpeg channels=1"},
		{"audio/mpeg", "audio/mpeg", "audio/mpeg"},
		{"audio/mpeg", "audio/aac", "audio/aac"},
		{"max_block_size=4096", "max_block_size=1152", "max_block_size=4096"},
		{"max_block_size=1152", "max_block_size=4096", "max_block_size=4096"},
		{"max_frame_size=0", "max_frame_size=9000", "max_frame_size=0"},
		{"max_frame_size=9000", "max_frame_size=0", "max_frame_size=0"},
		{"codec=opus", "codec=flac max_block_size=4096", "codec=flac max_block_size=4096"},
	} {
		if got := Merge(tt.running, tt.next); got != tt.want {
			t.Errorf("Merge(%q, %q) = %q, want %q", tt.running, tt.next, got, tt.want)
		}
	}
}
