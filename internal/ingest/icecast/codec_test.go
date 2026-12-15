// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package icecast

import (
	"bytes"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/xogium/skywave/internal/codec/flac/flactest"
	"github.com/xogium/skywave/internal/codec/mp3/mp3test"
	"github.com/xogium/skywave/internal/codec/ogg/oggtest"
	"github.com/xogium/skywave/internal/eventually"
	"github.com/xogium/skywave/internal/ingest/pump"
	"github.com/xogium/skywave/internal/meta"
)

func TestFramedSourceWritesWholeFrames(t *testing.T) {
	h := newHarness(t, 5*time.Second)
	c := sourceConn(t, h, "audio/mpeg")
	tag := []byte("ID3\x04\x00\x00\x00\x00\x00\x05tag!!")
	var frames []byte
	for i := range 6 {
		frames = append(frames, mp3test.Frame(byte(i+1))...)
	}
	stream := bytes.Join([][]byte{tag, frames, mp3test.Frame(9)[:100]}, nil)
	// Send in pieces that cut frames at odd places.
	for len(stream) > 0 {
		n := min(301, len(stream))
		if _, err := c.Write(stream[:n]); err != nil {
			t.Fatal(err)
		}
		stream = stream[n:]
		time.Sleep(2 * time.Millisecond)
	}
	eventually.True(t, 5*time.Second, "every whole frame to reach the ring", func() bool { return len(bytes.Join(chunks(h), nil)) == len(frames) })
	for i, ch := range chunks(h) {
		if len(ch)%417 != 0 || ch[0] != 0xFF {
			t.Errorf("chunk %d has %d bytes starting with %#x; want whole frames", i, len(ch), ch[0])
		}
	}
	if got := bytes.Join(chunks(h), nil); !bytes.Equal(got, frames) {
		t.Error("the ring does not hold exactly the whole frames, without the tag")
	}
	// Six frames of 1152 samples at 44100 Hz.
	if got, want := h.mount.Output().MediaTime(), 6*1152*time.Second/44100; got != want {
		t.Errorf("the mount's media time is %s after six frames, want %s", got, want)
	}
	_ = c.Close()
	eventually.True(t, 5*time.Second, "the session to end", func() bool { return h.mount.Feed() == nil })
	logs := h.logs.String()
	if !strings.Contains(logs, "format=mpeg") || strings.Contains(logs, "dropped_bytes") || strings.Contains(logs, "SW-SOURCE-RESYNC") {
		t.Errorf("a clean stream with a tag and a partial last frame was logged as corrupt, or without its format:\n%s", logs)
	}
}

// frameStart is the header of one more test frame, sent after frames
// whose last must be forwarded: a frame is only known to be whole once
// the next one's header follows it. It is never forwarded itself.
var frameStart = mp3test.Frame(9)[:4]

func TestFramedSourceResyncs(t *testing.T) {
	h := newHarness(t, 5*time.Second)
	c := sourceConn(t, h, "audio/mpeg")
	three := bytes.Repeat(mp3test.Frame(1), 3)
	send(t, c, "%s", three)
	send(t, c, "%s", "garbage, not a frame")
	send(t, c, "%s", append(three, frameStart...))
	// The frame before the garbage has no header after it to show that
	// it is whole, so it is dropped with the garbage.
	eventually.True(t, 5*time.Second, "both runs of frames to reach the ring", func() bool { return len(bytes.Join(chunks(h), nil)) == 2*len(three)-417 })
	_ = c.Close()
	eventually.True(t, 5*time.Second, "the end to be logged", func() bool { return strings.Contains(h.logs.String(), "The source ended its stream.") })
	logs := h.logs.String()
	if !strings.Contains(logs, "id=SW-SOURCE-RESYNC") || !strings.Contains(logs, "dropped_bytes=437 lost_sync=1") {
		t.Errorf("logs lack the resync warning or the dropped byte count:\n%s", logs)
	}
}

func TestFramedSourceWithoutFrames(t *testing.T) {
	h := newHarness(t, 5*time.Second)
	c := sourceConn(t, h, "audio/aac")
	junk := bytes.Repeat([]byte{0x42}, 4096)
	for range pump.NoFramesLimit/len(junk) + 1 {
		if _, err := c.Write(junk); err != nil {
			break // Disconnected, as expected.
		}
	}
	eventually.True(t, 5*time.Second, "the source to be disconnected", func() bool {
		return strings.Contains(h.logs.String(), "id=SW-SOURCE-NO-FRAMES")
	})
	if !strings.Contains(h.logs.String(), "content_type=audio/aac limit=65536") {
		t.Errorf("the warning lacks the content type or limit:\n%s", h.logs.String())
	}
}

// TestFramedSourceOnlyTags checks that a source sending only ID3v2
// tags, which are dropped, is disconnected once pump.NoAudioLimit bytes of
// them came without a frame, and that frames between tags start the
// count again.
func TestFramedSourceOnlyTags(t *testing.T) {
	h := newHarness(t, 5*time.Second)
	c := sourceConn(t, h, "audio/mpeg")
	// A tag of 1 MiB: the ID3v2 header gives the size after the header
	// in four bytes of seven bits each.
	const body = 1 << 20
	tag := append([]byte("ID3\x04\x00\x00"), byte(body>>21&0x7F), byte(body>>14&0x7F), byte(body>>7&0x7F), byte(body&0x7F))
	tag = append(tag, make([]byte, body)...)
	three := bytes.Repeat(mp3test.Frame(1), 3)
	for range pump.NoAudioLimit/len(tag) - 1 {
		send(t, c, "%s", tag)
	}
	send(t, c, "%s", three)
	for range pump.NoAudioLimit/len(tag) - 1 {
		send(t, c, "%s", tag)
	}
	send(t, c, "%s", three)
	// The last frame waits for the tag after it to show that it is
	// whole.
	eventually.True(t, 5*time.Second, "both runs of frames to reach the ring", func() bool { return len(bytes.Join(chunks(h), nil)) == 2*len(three)-417 })
	if strings.Contains(h.logs.String(), "id=SW-SOURCE-NO-FRAMES") {
		t.Fatalf("a source with frames between its tags was disconnected:\n%s", h.logs.String())
	}
	for range pump.NoAudioLimit/len(tag) + 1 {
		if _, err := c.Write(tag); err != nil {
			break // Disconnected, as expected.
		}
	}
	eventually.True(t, 5*time.Second, "the source to be disconnected", func() bool {
		return strings.Contains(h.logs.String(), "id=SW-SOURCE-NO-FRAMES")
	})
	if !strings.Contains(h.logs.String(), "skipped_limit=16777216") {
		t.Errorf("the warning lacks the limit on dropped data:\n%s", h.logs.String())
	}
}

func TestPassthroughWarns(t *testing.T) {
	h := newHarness(t, 5*time.Second)
	c := sourceConn(t, h, "application/octet-stream")
	send(t, c, "%s", "any bytes")
	eventually.True(t, 5*time.Second, "the data to reach the ring", func() bool { return received(h) == "any bytes" })
	if logs := h.logs.String(); !strings.Contains(logs, "id=SW-SOURCE-PASSTHROUGH") || !strings.Contains(logs, "format=passthrough") {
		t.Errorf("logs lack the passthrough warning:\n%s", logs)
	}
}

// joined returns what a listener joining now with burst receives first:
// everything the mount's running stream has from its start point, up to
// the first boundary.
func joined(h *harness, burst int) []byte {
	rd, _, ok := h.mount.Output().Join(burst)
	if !ok {
		return nil
	}
	bufs, _ := rd.Read(nil, 1<<30)
	return bytes.Join(bufs, nil)
}

func TestOggSourceJoins(t *testing.T) {
	h := newHarness(t, 5*time.Second)
	c := sourceConn(t, h, "audio/ogg")
	head := oggtest.Page(1, 0, oggtest.BOS, 0, false, []byte("OpusHead\x01\x02\x38\x01\x80\xbb\x00\x00\x00\x00\x00"))
	tags := oggtest.Page(1, 1, 0, 0, false, []byte("OpusTags\x00\x00\x00\x00\x00\x00\x00\x00"))
	a := oggtest.Page(1, 2, 0, 960, false, []byte{0xFC, 'a'})
	b1 := oggtest.Page(1, 3, 0, -1, true, bytes.Repeat([]byte{'b'}, 255))
	b2 := oggtest.Page(1, 4, oggtest.Continued, 1920, false, []byte{'b'})
	cc := oggtest.Page(1, 5, 0, 2880, false, []byte{0xFC, 'c'})
	send(t, c, "%s", bytes.Join([][]byte{[]byte("junk"), head, tags, a, b1, b2, cc}, nil))
	setup := bytes.Join([][]byte{head, tags}, nil)
	eventually.True(t, 5*time.Second, "every page to reach the ring", func() bool { return bytes.HasSuffix(joined(h, 1<<30), cc) })
	for _, tt := range []struct {
		burst int
		want  [][]byte
	}{
		{1 << 30, [][]byte{setup, a, b1, b2, cc}},
		{len(cc), [][]byte{setup, cc}},
		// The page before the last continues a packet, so a listener
		// wanting more starts one page earlier.
		{len(cc) + 1, [][]byte{setup, b1, b2, cc}},
	} {
		if got := joined(h, tt.burst); !bytes.Equal(got, bytes.Join(tt.want, nil)) {
			t.Errorf("a listener joining with a burst of %d gets %d bytes, want %d", tt.burst, len(got), len(bytes.Join(tt.want, nil)))
		}
	}

	// A new link of the chain: a listener joining in it receives its
	// header pages, not the first link's.
	head2 := oggtest.Page(2, 0, oggtest.BOS, 0, false, []byte("OpusHead\x01\x01\x38\x01\x80\xbb\x00\x00\x00\x00\x00"))
	tags2 := oggtest.Page(2, 1, 0, 0, false, []byte("OpusTags\x00\x00\x00\x00\x01\x00\x00\x00"))
	d := oggtest.Page(2, 2, 0, 960, false, []byte{0xFC, 'd'})
	send(t, c, "%s", bytes.Join([][]byte{head2, tags2, d}, nil))
	eventually.True(t, 5*time.Second, "the second link to reach the ring", func() bool { return bytes.HasSuffix(joined(h, 1<<30), d) })
	if got, want := joined(h, len(d)), bytes.Join([][]byte{head2, tags2, d}, nil); !bytes.Equal(got, want) {
		t.Errorf("a listener joining in the second link gets %q, want its header pages and its audio", got)
	}
	if got, want := joined(h, len(d)+1), bytes.Join([][]byte{setup, cc, head2, tags2, d}, nil); !bytes.Equal(got, want) {
		t.Errorf("a listener joining in the first link gets %d bytes, want %d: that link's headers, then the rest", len(got), len(want))
	}
	_ = c.Close()
	eventually.True(t, 5*time.Second, "the session to end", func() bool { return h.mount.Feed() == nil })
	if logs := h.logs.String(); !strings.Contains(logs, "format=ogg") {
		t.Errorf("the source's format is not logged as ogg:\n%s", logs)
	}
}

func TestOggSourceRefused(t *testing.T) {
	h := newHarness(t, 5*time.Second)
	c := sourceConn(t, h, "application/ogg")
	page := oggtest.Page(1, 0, oggtest.BOS, 0, false, []byte("Unknown codec header"))
	send(t, c, "%s", bytes.Repeat(page, 3))
	eventually.True(t, 5*time.Second, "the source to be disconnected", func() bool {
		return strings.Contains(h.logs.String(), "id=SW-SOURCE-STREAM-REFUSED")
	})
	if logs := h.logs.String(); !strings.Contains(logs, `reason="a logical stream uses a codec Skywave does not know"`) {
		t.Errorf("the refusal does not give its reason:\n%s", logs)
	}
	eventually.True(t, 5*time.Second, "the session to end", func() bool { return h.mount.Feed() == nil })
}

func TestOggSourceTitles(t *testing.T) {
	h := newHarness(t, 5*time.Second)
	c := sourceConn(t, h, "audio/ogg")
	link := func(serial uint32, title string) []byte {
		tags := []byte("OpusTags\x03\x00\x00\x00enc\x01\x00\x00\x00")
		field := "TITLE=" + title
		tags = append(tags, byte(len(field)), 0, 0, 0) //nolint:gosec // Test titles are short.
		tags = append(tags, field...)
		return bytes.Join([][]byte{
			oggtest.Page(serial, 0, oggtest.BOS, 0, false, []byte("OpusHead\x01\x02\x38\x01\x80\xbb\x00\x00\x00\x00\x00")),
			oggtest.Page(serial, 1, 0, 0, false, tags),
			oggtest.Page(serial, 2, oggtest.EOS, 960, false, []byte{0xFC}),
		}, nil)
	}
	title := func() string {
		if b := h.mount.Output().Metadata(); b != nil {
			return b.Title()
		}
		return ""
	}
	send(t, c, "%s", link(1, "First"))
	eventually.True(t, 5*time.Second, "the first link's title", func() bool { return title() == "First" })
	send(t, c, "%s", link(2, "Second\ttrack"))
	eventually.True(t, 5*time.Second, "the second link's title", func() bool { return title() == "Second track" })
	if logs := h.logs.String(); !strings.Contains(logs, `The source's stream set the mount's title. mount=/live`) || !strings.Contains(logs, `title="Second track"`) {
		t.Errorf("the title changes are not logged:\n%s", logs)
	}
}

func TestFLACSourceJoins(t *testing.T) {
	h := newHarness(t, 5*time.Second)
	c := sourceConn(t, h, "audio/flac")
	var frames [][]byte
	for i := range 5 {
		frames = append(frames, flactest.Frame(byte(i), 300, byte(i)))
	}
	stream := bytes.Join([][]byte{
		[]byte("fLaC"), flactest.StreamInfo(false),
		flactest.Block(4, false, []byte("a comment")),
		flactest.Block(6, true, make([]byte, 5000)), // A picture, dropped.
		bytes.Join(frames, nil),
	}, nil)
	send(t, c, "%s", stream)
	setup := append([]byte("fLaC"), flactest.StreamInfo(true)...)
	// The last frame waits for the next frame's header, which confirms
	// where it ends.
	eventually.True(t, 5*time.Second, "four frames to reach the ring", func() bool { return bytes.HasSuffix(joined(h, 1<<30), frames[3]) })
	if got, want := joined(h, 1<<30), bytes.Join([][]byte{setup, frames[0], frames[1], frames[2], frames[3]}, nil); !bytes.Equal(got, want) {
		t.Errorf("a listener joining at the start gets %d bytes, want %d: fLaC, STREAMINFO marked last, then the frames", len(got), len(want))
	}
	if got, want := joined(h, 1), bytes.Join([][]byte{setup, frames[3]}, nil); !bytes.Equal(got, want) {
		t.Errorf("a listener joining at the end gets %d bytes, want %d: the setup, then the newest frame", len(got), len(want))
	}
	_ = c.Close()
	eventually.True(t, 5*time.Second, "the session to end", func() bool { return h.mount.Feed() == nil })
	if logs := h.logs.String(); !strings.Contains(logs, "format=flac") || strings.Contains(logs, "SW-SOURCE-RESYNC") {
		t.Errorf("the FLAC source was not framed, or its header was taken for corrupt data:\n%s", logs)
	}
}

// TestOggSourceTags checks that the tags of a chained Ogg stream's
// comment header become the mount's extended metadata.
func TestOggSourceTags(t *testing.T) {
	h := newHarness(t, 5*time.Second)
	c := sourceConn(t, h, "audio/ogg")
	tags := []byte("OpusTags\x03\x00\x00\x00enc")
	fields := []string{"ARTIST=Example Artist", "TITLE=Example Song", "ALBUM=Example Album", "DATE=1997-05-20",
		"GENRE=Rock", "ISRC=USRW29600007", "ORGANIZATION=Example Label", "COMMENT=not kept"}
	tags = append(tags, byte(len(fields)), 0, 0, 0) //nolint:gosec // Eight fields.
	for _, f := range fields {
		tags = append(tags, byte(len(f)), 0, 0, 0) //nolint:gosec // Test fields are short.
		tags = append(tags, f...)
	}
	send(t, c, "%s", bytes.Join([][]byte{
		oggtest.Page(1, 0, oggtest.BOS, 0, false, []byte("OpusHead\x01\x02\x38\x01\x80\xbb\x00\x00\x00\x00\x00")),
		oggtest.Page(1, 1, 0, 0, false, tags),
		oggtest.Page(1, 2, oggtest.EOS, 960, false, []byte{0xFC}),
	}, nil))
	eventually.True(t, 5*time.Second, "the link's metadata", func() bool { return h.mount.Output().Metadata() != nil })
	b := h.mount.Output().Metadata()
	want := []meta.Field{{Name: "album", Value: "Example Album"}, {Name: "artist", Value: "Example Artist"}, {Name: "genre", Value: "Rock"},
		{Name: "isrc", Value: "USRW29600007"}, {Name: "label", Value: "Example Label"}, {Name: "title", Value: "Example Song"}, {Name: "year", Value: "1997"}}
	if b.Title() != "Example Artist - Example Song" || !slices.Equal(b.Fields(), want) {
		t.Errorf("metadata = %q %v, want %v", b.Title(), b.Fields(), want)
	}
	if !strings.Contains(h.logs.String(), "fields=7") {
		t.Errorf("the field count was not logged:\n%s", h.logs.String())
	}
}

// TestSourceTypeRefused checks that a source declaring a Content-Type
// that listeners must not receive, such as a web page, is refused with
// status 415 before anything is attached, and logged.
func TestSourceTypeRefused(t *testing.T) {
	for _, ct := range []string{"text/html", "image/svg+xml", "application/javascript", "text/plain; charset=utf-8", "audio", "audio/"} {
		t.Run(ct, func(t *testing.T) {
			h := newHarness(t, 5*time.Second)
			c, br := h.dial(t)
			send(t, c, "SOURCE /live HTTP/1.0\r\nAuthorization: %s\r\nContent-Type: %s\r\n\r\n<script>", basic("source", password), ct)
			if got := readStatus(t, br); got != "HTTP/1.0 415 Unsupported Media Type" {
				t.Fatalf("a source declaring %q got %q, want 415", ct, got)
			}
			if ev := h.events.Get(); len(ev) != 0 || received(h) != "" {
				t.Errorf("the refused source was attached to the mount: events %v, data %q", ev, received(h))
			}
			if !strings.Contains(h.logs.String(), "SW-SOURCE-TYPE-REFUSED") {
				t.Errorf("the refusal was not logged: %s", h.logs.String())
			}
		})
	}
}

// TestSourceNoJoinLimit checks that an Ogg source whose audio pages all
// continue a packet from the page before, so that no listener could
// ever start playing it,
// is disconnected once it has sent pump.NoJoinLimit bytes, instead of
// being held by the mount until it ends.
func TestSourceNoJoinLimit(t *testing.T) {
	h := newHarness(t, 5*time.Second)
	c := sourceConn(t, h, "application/ogg")
	defer func() { _ = c.Close() }() // The server may have closed it first.
	head := oggtest.Page(1, 0, oggtest.BOS, 0, false, []byte("OpusHead\x01\x02\x38\x01\x80\xbb\x00\x00\x00\x00\x00"))
	tags := oggtest.Page(1, 1, 0, 0, false, []byte("OpusTags\x00\x00\x00\x00\x00\x00\x00\x00"))
	if _, err := c.Write(append(head, tags...)); err != nil {
		t.Fatal(err)
	}
	// Each page ends the packet the page before left open, holds whole
	// packets, and leaves its last one open, so no packet is large.
	packets := make([][]byte, 50)
	for i := range packets {
		packets[i] = make([]byte, 1020)
	}
	size := 50 * 1020
	for i := range pump.NoJoinLimit/size + 2 {
		if _, err := c.Write(oggtest.Page(1, uint32(2+i), oggtest.Continued, -1, true, packets...)); err != nil {
			t.Logf("the server stopped reading the pages: %v", err)
			break
		}
	}
	eventually.True(t, 5*time.Second, "the source to be disconnected", func() bool { return strings.Contains(h.logs.String(), "SW-SOURCE-STREAM-REFUSED") })
	if logs := h.logs.String(); !strings.Contains(logs, "more than 1048576 bytes without a point where a listener could start playing it") {
		t.Errorf("the refusal does not give the reason:\n%s", logs)
	}
	eventually.True(t, 5*time.Second, "the session to end", func() bool { return h.mount.Feed() == nil })
}

// TestSourceSetupLimit checks that a source whose setup data, here fLaC
// markers without end, grows past pump.MaxSetup before any audio is
// disconnected instead of being collected for every listener to come.
func TestSourceSetupLimit(t *testing.T) {
	h := newHarness(t, 5*time.Second)
	c := sourceConn(t, h, "audio/flac")
	defer func() { _ = c.Close() }() // The server may have closed it first.
	if _, err := c.Write(bytes.Repeat([]byte("fLaC"), pump.MaxSetup/4+1)); err != nil {
		t.Logf("the server stopped reading the setup flood: %v", err)
	}
	eventually.True(t, 5*time.Second, "the source to be disconnected", func() bool { return strings.Contains(h.logs.String(), "SW-SOURCE-STREAM-REFUSED") })
	if logs := h.logs.String(); !strings.Contains(logs, "setup data before its first audio takes more than 262144 bytes") {
		t.Errorf("the refusal does not give the reason:\n%s", logs)
	}
}
