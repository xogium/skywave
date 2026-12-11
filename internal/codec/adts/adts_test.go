// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package adts

import (
	"bytes"
	"testing"

	"github.com/xogium/skywave/internal/codec"
	"github.com/xogium/skywave/internal/codec/codectest"
)

// header builds an MPEG-4 ADTS header without CRC from its fields.
func header(profile, rateIndex, channels byte, length int, blocks byte) []byte {
	return []byte{
		0xFF,
		0xF1, // MPEG-4, layer 0, no CRC.
		profile<<6 | rateIndex<<2 | channels>>2,
		channels<<6 | byte(length>>11&3),
		byte(length >> 3 & 0xFF),
		byte(length&7)<<5 | 0x1F,
		0xFC | (blocks - 1),
	}
}

// frameOf returns a whole frame of n bytes, filled with zeros after the
// header.
func frameOf(rateIndex byte, n int) []byte {
	f := make([]byte, n)
	copy(f, header(1, rateIndex, 2, n, 1))
	return f
}

func TestParse(t *testing.T) {
	tests := []struct {
		name                         string
		in                           []byte
		length, samples, rate, chans int
	}{
		{"AAC-LC 44.1k stereo", header(1, 4, 2, 371, 1), 371, 1024, 44100, 2},
		{"48k mono", header(1, 3, 1, 200, 1), 200, 1024, 48000, 1},
		{"largest frame", header(1, 4, 2, 8191, 1), 8191, 1024, 44100, 2},
		{"four blocks", header(1, 4, 2, 1000, 4), 1000, 4096, 44100, 2},
		{"7.1", header(1, 3, 7, 900, 1), 900, 1024, 48000, 8},
		{"program config element", header(1, 3, 0, 900, 1), 900, 1024, 48000, 0},
		{"7350 Hz", header(1, 12, 1, 64, 1), 64, 1024, 7350, 1},
	}
	for _, tt := range tests {
		h, st := Parse(tt.in)
		if st != codec.Valid || h.Length != tt.length || h.Samples != tt.samples || h.SampleRate != tt.rate || h.Channels != tt.chans {
			t.Errorf("%s: Parse = %+v, %v; want length %d, %d samples, %d Hz, %d channels",
				tt.name, h, st, tt.length, tt.samples, tt.rate, tt.chans)
		}
	}
}

func TestParseRejects(t *testing.T) {
	crc := header(1, 4, 2, 8, 1)
	crc[1] = 0xF0 // Protection present: the header takes 9 bytes.
	tests := []struct {
		name string
		in   []byte
		want codec.Status
	}{
		{"reserved sample rate", header(1, 13, 2, 300, 1), codec.Invalid},
		{"shorter than its header", header(1, 4, 2, 6, 1), codec.Invalid},
		{"shorter than its header with CRC", crc, codec.Invalid},
		{"layer not zero", []byte{0xFF, 0xF3, 0x50, 0x80, 0x2E, 0x7F, 0xFC}, codec.Invalid},
		{"MP3 header", []byte{0xFF, 0xFB, 0x90, 0x00, 0, 0, 0}, codec.Invalid},
		{"empty", nil, codec.Short},
		{"one byte", []byte{0xFF}, codec.Short},
		{"partial header", header(1, 4, 2, 371, 1)[:5], codec.Short},
		{"other byte", []byte{0x12}, codec.Invalid},
	}
	for _, tt := range tests {
		if _, st := Parse(tt.in); st != tt.want {
			t.Errorf("%s: Parse(%x) = %v, want %v", tt.name, tt.in, st, tt.want)
		}
	}
}

func TestKey(t *testing.T) {
	a, _ := Parse(header(1, 4, 2, 371, 1))
	b, _ := Parse(header(1, 4, 2, 372, 2))
	c, _ := Parse(header(1, 3, 2, 371, 1))
	d, _ := Parse(header(1, 4, 1, 371, 1))
	if a.Key != b.Key {
		t.Error("the key changes with the frame length or block count")
	}
	if a.Key == c.Key || a.Key == d.Key {
		t.Error("the key does not change with the sample rate or channel configuration")
	}
}

func FuzzParse(f *testing.F) {
	var stream []byte
	for i := range 4 {
		stream = append(stream, frameOf(4, 300+i)...)
	}
	f.Add(stream, uint8(100))
	f.Add(append([]byte("ID3\x03\x00\x00\x00\x00\x00\x01x"), stream...), uint8(6))
	f.Add(append(bytes.Repeat([]byte{0xFF, 0xF1}, 30), stream...), uint8(0))
	f.Add(header(1, 4, 2, 8191, 1), uint8(255))
	f.Fuzz(func(t *testing.T, stream []byte, step uint8) {
		codectest.CheckSplit(t, Parse, stream, int(step)+1)
	})
}

func TestDescribeKey(t *testing.T) {
	tests := []struct {
		header []byte
		want   string
	}{
		// MPEG-4 AAC LC, 44.1 kHz, 2 channels, a frame of 0x100 bytes.
		{[]byte{0xFF, 0xF1, 0x50, 0x80, 0x20, 0x1F, 0xFC}, "codec=aac mpeg_version=4 profile=LC sample_rate=44100 channel_configuration=2"},
		// MPEG-2 AAC Main, 48 kHz, 1 channel.
		{[]byte{0xFF, 0xF9, 0x0C, 0x40, 0x20, 0x1F, 0xFC}, "codec=aac mpeg_version=2 profile=Main sample_rate=48000 channel_configuration=1"},
	}
	for _, tt := range tests {
		h, st := Parse(tt.header)
		if st != codec.Valid {
			t.Fatalf("Parse(% x) = %v", tt.header, st)
		}
		if got := DescribeKey(h.Key); got != tt.want {
			t.Errorf("DescribeKey for % x = %q, want %q", tt.header, got, tt.want)
		}
	}
}

// section is one section of a channel's section data: a codebook and
// how many scale factor bands it covers.
type section struct{ cb, bands int }

// aacWriter builds raw data blocks from the syntax of ISO/IEC 14496-3
// section 4.4.2.
type aacWriter struct{ codectest.BitWriter }

// longInfo writes ics_info for one long window with maxSFB bands, and
// predictor data present when predict is set.
func (w *aacWriter) longInfo(maxSFB int, predict bool) {
	w.Write(0, 1) // ics_reserved_bit.
	w.Write(0, 2) // ONLY_LONG_SEQUENCE.
	w.Write(0, 1) // window_shape.
	w.WriteInt(maxSFB, 6)
	if predict {
		w.Write(1, 1)
	} else {
		w.Write(0, 1)
	}
}

// shortInfo writes ics_info for eight short windows with maxSFB bands
// and the given scale_factor_grouping.
func (w *aacWriter) shortInfo(maxSFB int, grouping uint64) {
	w.Write(0, 1)
	w.Write(eightShort, 2)
	w.Write(0, 1)
	w.WriteInt(maxSFB, 4)
	w.Write(grouping, 7)
}

// sections writes section data for groups window groups, the same in
// each, with section lengths in lenBits bits.
func (w *aacWriter) sections(groups, lenBits int, secs ...section) {
	esc := 1<<lenBits - 1
	for range groups {
		for _, s := range secs {
			w.WriteInt(s.cb, 4)
			n := s.bands
			for n >= esc {
				w.WriteInt(esc, lenBits)
				n -= esc
			}
			w.WriteInt(n, lenBits)
		}
	}
}

// zeroLong writes a whole long-window channel with its own ics_info
// whose maxSFB bands all use the zero codebook.
func (w *aacWriter) zeroLong(maxSFB int) {
	w.Write(100, 8) // global_gain.
	w.longInfo(maxSFB, false)
	if maxSFB > 0 {
		w.sections(1, 5, section{0, maxSFB})
	}
	w.Write(0, 3) // No pulse, TNS or gain control data.
}

// element writes an element ID and instance tag.
func (w *aacWriter) element(id int) {
	w.WriteInt(id, 3)
	w.Write(0, 4)
}

// end writes the END element and pads the block to a byte.
func (w *aacWriter) end() {
	w.Write(idEND, 3)
	if pad := -w.Len() & 7; pad > 0 {
		w.Write(0, pad)
	}
}

// adtsFrame wraps payload, blocks raw data blocks, in an ADTS header for
// AAC LC at 44.1 kHz with the channel configuration chans, with a CRC
// when crc is set.
func adtsFrame(chans byte, blocks byte, crc bool, payload []byte) []byte {
	n := headerLen + len(payload)
	if crc {
		n += 2
	}
	f := header(1, 4, chans, n, blocks)
	if crc {
		f[1] &^= 1
		f = append(f, 0, 0)
	}
	return append(f, payload...)
}

func TestSilent(t *testing.T) {
	block := func(build func(w *aacWriter)) []byte {
		var w aacWriter
		build(&w)
		w.end()
		return w.Bytes()
	}
	silentPair := block(func(w *aacWriter) {
		w.element(idCPE)
		w.Write(1, 1) // common_window.
		w.longInfo(49, false)
		w.Write(1, 2) // ms_mask_present: per band.
		w.Write(0, 49)
		for range 2 {
			w.Write(100, 8)
			w.sections(1, 5, section{0, 49})
			w.Write(0, 3)
		}
	})
	tests := []struct {
		name  string
		frame []byte
		want  bool
	}{
		{"mono, every band zero", adtsFrame(1, 1, false, block(func(w *aacWriter) {
			w.element(idSCE)
			w.zeroLong(49)
		})), true},
		{"pair with a common window and per-band M/S, every band zero", adtsFrame(2, 1, false, silentPair), true},
		{"pair with a CRC", adtsFrame(2, 1, true, silentPair), true},
		{"pair with a window each", adtsFrame(2, 1, false, block(func(w *aacWriter) {
			w.element(idCPE)
			w.Write(0, 1)
			w.zeroLong(40)
			w.zeroLong(49)
		})), true},
		{"pair of short windows in four groups, sections split", adtsFrame(2, 1, false, block(func(w *aacWriter) {
			w.element(idCPE)
			w.Write(1, 1)
			w.shortInfo(14, 0b1010110) // Three zeros: four groups.
			w.Write(2, 2)              // ms_mask_present: all bands.
			for range 2 {
				w.Write(100, 8)
				w.sections(4, 3, section{0, 9}, section{0, 5})
				w.Write(0, 3)
			}
		})), true},
		{"no bands at all", adtsFrame(1, 1, false, block(func(w *aacWriter) {
			w.element(idSCE)
			w.zeroLong(0)
		})), true},
		{"data stream and fill elements around the channels", adtsFrame(1, 1, false, block(func(w *aacWriter) {
			w.element(idDSE)
			w.Write(1, 1)   // data_byte_align_flag.
			w.Write(255, 8) // count, escaped.
			w.Write(2, 8)
			if pad := -w.Len() & 7; pad > 0 {
				w.Write(0, pad)
			}
			for range 257 {
				w.Write(0xAB, 8)
			}
			w.element(idSCE)
			w.zeroLong(49)
			w.Write(idFIL, 3)
			w.Write(15, 4) // count, escaped.
			w.Write(3, 8)  // 15 + 3 - 1 bytes.
			for range 17 {
				w.Write(0xA5, 8)
			}
		})), true},
		{"low frequency effects channel and a mono channel", adtsFrame(3, 1, false, block(func(w *aacWriter) {
			w.element(idSCE)
			w.zeroLong(49)
			w.element(idLFE)
			w.zeroLong(3)
		})), true},
		{"two blocks without a CRC", adtsFrame(2, 2, false, append(silentPair[:len(silentPair):len(silentPair)], silentPair...)), true},
		{"one band with a spectral codebook", adtsFrame(1, 1, false, block(func(w *aacWriter) {
			w.element(idSCE)
			w.Write(100, 8)
			w.longInfo(49, false)
			w.sections(1, 5, section{0, 48}, section{1, 1})
			w.Write(0, 3)
		})), false},
		{"second channel of a pair coded", adtsFrame(2, 1, false, block(func(w *aacWriter) {
			w.element(idCPE)
			w.Write(0, 1)
			w.zeroLong(49)
			w.Write(100, 8)
			w.longInfo(49, false)
			w.sections(1, 5, section{11, 49})
		})), false},
		{"perceptual noise substitution", adtsFrame(1, 1, false, block(func(w *aacWriter) {
			w.element(idSCE)
			w.Write(100, 8)
			w.longInfo(10, false)
			w.sections(1, 5, section{13, 10})
		})), false},
		{"TNS data present", adtsFrame(1, 1, false, block(func(w *aacWriter) {
			w.element(idSCE)
			w.Write(100, 8)
			w.longInfo(49, false)
			w.sections(1, 5, section{0, 49})
			w.Write(0b010, 3)
		})), false},
		{"prediction data present", adtsFrame(1, 1, false, block(func(w *aacWriter) {
			w.element(idSCE)
			w.Write(100, 8)
			w.longInfo(49, true)
		})), false},
		{"sections past max_sfb", adtsFrame(1, 1, false, block(func(w *aacWriter) {
			w.element(idSCE)
			w.Write(100, 8)
			w.longInfo(10, false)
			w.sections(1, 5, section{0, 11})
			w.Write(0, 3)
		})), false},
		{"reserved M/S mask", adtsFrame(2, 1, false, block(func(w *aacWriter) {
			w.element(idCPE)
			w.Write(1, 1)
			w.longInfo(49, false)
			w.Write(3, 2)
		})), false},
		{"program config element", adtsFrame(0, 1, false, block(func(w *aacWriter) {
			w.element(idPCE)
		})), false},
		{"coupling channel element", adtsFrame(1, 1, false, block(func(w *aacWriter) {
			w.element(idSCE)
			w.zeroLong(49)
			w.element(idCCE)
		})), false},
		{"fill only, no channels", adtsFrame(1, 1, false, block(func(w *aacWriter) {
			w.Write(idFIL, 3)
			w.Write(0, 4)
		})), false},
		{"two blocks, the second coded", adtsFrame(2, 2, false, append(silentPair[:len(silentPair):len(silentPair)], block(func(w *aacWriter) {
			w.element(idCPE)
			w.Write(0, 1)
			w.Write(100, 8)
			w.longInfo(49, false)
			w.sections(1, 5, section{1, 49})
		})...)), false},
		{"two blocks with a CRC", adtsFrame(2, 2, true, append(silentPair[:len(silentPair):len(silentPair)], silentPair...)), false},
		{"no END element", adtsFrame(1, 1, false, func() []byte {
			var w aacWriter
			w.element(idSCE)
			w.zeroLong(49)
			return w.Bytes()
		}()), false},
		{"frame cut short", adtsFrame(2, 1, false, silentPair)[:9], false},
		{"not a frame", make([]byte, 20), false},
		{"empty", nil, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := Silent(tt.frame); got != tt.want {
				t.Errorf("Silent = %v, want %v", got, tt.want)
			}
		})
	}
}

func FuzzSilent(f *testing.F) {
	var w aacWriter
	w.element(idSCE)
	w.zeroLong(49)
	w.end()
	f.Add(adtsFrame(1, 1, false, w.Bytes()))
	f.Add(adtsFrame(1, 1, true, w.Bytes()))
	f.Add(adtsFrame(1, 2, false, append(w.Bytes(), w.Bytes()...)))
	f.Fuzz(func(t *testing.T, frame []byte) {
		if Silent(frame) {
			if h, st := Parse(frame); st != codec.Valid || h.Length > len(frame) {
				t.Errorf("Silent reported silence for %x, which is not a whole frame", frame)
			}
		}
	})
}
