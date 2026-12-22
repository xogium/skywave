// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

// Package audiofile reads an audio file into memory as whole frames or
// Ogg pages, each with its duration and its role for a listener, so that
// a mount can play the file as a stream without reading the disk or
// parsing anything while it plays.
package audiofile

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/xogium/skywave/internal/codec"
	"github.com/xogium/skywave/internal/codec/formats"
	"github.com/xogium/skywave/internal/codec/mp3"
	"github.com/xogium/skywave/internal/codec/ogg"
	"github.com/xogium/skywave/internal/meta"
	"github.com/xogium/skywave/internal/stream"
)

// MaxBytes is the size of the largest file accepted: the whole file is
// kept in memory.
const MaxBytes = 32 << 20

// MinDuration is the least audio a file must hold, so that looping it
// does not become a stream of seams.
const MinDuration = time.Second

// sniffLimit is how far into a file, after any ID3v2 tag, the first
// frame may start.
const sniffLimit = 64 << 10

// Errors Parse returns, besides those that give details.
var (
	errTooLarge = fmt.Errorf("it is larger than %d bytes, the most Skywave keeps in memory for a file", MaxBytes)
	errUnknown  = errors.New("it is not MP3, AAC in ADTS, Ogg or native FLAC, the formats Skywave plays from a file; a WAV or M4A file has to be converted first")
	errDamaged  = errors.New("it is damaged, or changes its format partway: after its first frames comes data that is not a frame, and then more frames")
	errChained  = errors.New("it holds several Ogg streams one after another; Skywave plays Ogg files that hold one")
	errSeveral  = errors.New("it holds several FLAC streams one after another; Skywave plays FLAC files that hold one")
	errNoInfo   = errors.New("it does not say what its audio is, as a FLAC file without its STREAMINFO block does not, so players could not decode it")
	errNoJoin   = errors.New("it is malformed: every page of its audio continues a packet of the page before, so there is none at which a player could start")
	errTooShort = fmt.Errorf("it holds less than %s of audio", MinDuration)
)

// Unit is one whole frame or Ogg page of a File.
type Unit struct {
	// Data is the unit's bytes, which nobody may change.
	Data []byte
	// Role says what the unit is to a listener. It is never
	// codec.SetupOnce, whose units are only in File.Setup.
	Role codec.Role
	// Media is the audio the unit holds.
	Media stream.Media
	// Start is when the unit's audio starts, from the file's start.
	Start time.Duration
}

// File is an audio file, ready to be played. Nothing in it changes.
type File struct {
	// Name is the file's name without its directory.
	Name string
	// ContentType is the content type of its stream, and Key the codec
	// key that says which streams it can continue.
	ContentType, Key string
	// Setup holds what a new listener's decoder needs before any audio,
	// such as Ogg's header pages, or is empty. Units holds the file in
	// order, those header pages included when a stream repeats them.
	Setup [][]byte
	Units []Unit
	// Duration is the length of the audio.
	Duration time.Duration
	// Tags are what an Ogg file's comment header says, and Tagged is
	// set when it names a song.
	Tags   codec.Tags
	Tagged bool

	sum [sha256.Size]byte
}

// Same reports whether f and g, either of which may be nil, hold the same
// bytes under the same name.
func (f *File) Same(g *File) bool {
	if f == nil || g == nil {
		return f == g
	}
	return f.Name == g.Name && f.sum == g.sum
}

// Metadata returns the metadata listeners receive while f plays: title,
// or what the file's own comment header says, or nil for neither.
func (f *File) Metadata(title string) *meta.Block {
	if title != "" {
		return meta.NewEntry(title, &meta.Fields{})
	}
	if !f.Tagged {
		return nil
	}
	b, err := meta.FromTags(f.Tags)
	if err != nil {
		return nil // Only if the limits on fields became too low for tags.
	}
	return b
}

// Load reads and parses the file at path, and makes it safe to play
// after another stream.
func Load(path string) (*File, error) {
	// Opening a named pipe waits for someone to write to it, so the
	// file's kind is checked first.
	info, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("the audio file %s could not be opened: %w", path, err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("the audio file %s is not a regular file", path)
	}
	f, err := os.Open(path) //nolint:gosec // The path comes from the administrator's configuration.
	if err != nil {
		return nil, fmt.Errorf("the audio file %s could not be opened: %w", path, err)
	}
	defer func() { _ = f.Close() }() // Read only; a close error changes nothing.
	// A buffer of the file's size, with the room ReadFrom keeps free:
	// the frames stay in it for as long as the file is in use.
	var data bytes.Buffer
	data.Grow(int(min(info.Size(), MaxBytes+1)) + bytes.MinRead)
	if _, err := data.ReadFrom(io.LimitReader(f, MaxBytes+1)); err != nil {
		return nil, fmt.Errorf("the audio file %s could not be read: %w", path, err)
	}
	file, err := Parse(filepath.Base(path), data.Bytes())
	if err != nil {
		return nil, fmt.Errorf("the audio file %s cannot be used: %w", path, err)
	}
	file.detach()
	return file, nil
}

// detach makes f safe to play after any other stream of its format. The
// first frames of an MP3 file cut out of a longer one refer to data that
// is not in it, which mp3.Seam describes, and an Ogg link must not have
// the serial number of another link of the same chain, so it gets a
// random one: encoders asked for reproducible files all write the same.
func (f *File) detach() {
	format, _ := formats.ByContentType(f.ContentType)
	switch format.Name {
	case "mpeg":
		var seam mp3.Seam
		for i := 0; i < len(f.Units) && !seam.Done(); i++ {
			f.Units[i].Data = seam.Apply(f.Units[i].Data)
		}
	case "ogg":
		serial := rand.Uint32() //nolint:gosec // A serial number needs no secure randomness.
		// The header pages are in both, shared.
		for _, page := range f.Setup {
			ogg.SetSerial(page, serial)
		}
		for _, u := range f.Units {
			ogg.SetSerial(u.Data, serial)
		}
	}
}

// Parse splits data, the content of an audio file called name, into
// units. Tags before the first frame and whatever follows the last one
// are left out; a file with frames after data that is not a frame is
// refused as damaged. The File keeps parts of data, which must not
// change afterwards.
func Parse(name string, data []byte) (*File, error) {
	if len(data) > MaxBytes {
		return nil, errTooLarge
	}
	f := &File{Name: name, sum: sha256.Sum256(data)}
	for {
		h, st := codec.ID3v2(data)
		if st != codec.Valid || h.Length > len(data) {
			break
		}
		data = data[h.Length:]
	}
	contentType, st := formats.Sniff(data[:min(len(data), sniffLimit)])
	if st != codec.Valid {
		return nil, errUnknown
	}
	f.ContentType = contentType
	format, _ := formats.ByContentType(contentType)
	p := parser{file: f, parse: format.Parse}
	if format.New != nil {
		p.parse, p.track = format.New()
	}
	if err := p.run(data); err != nil {
		return nil, err
	}
	if p.track == nil {
		f.Key = format.Describe(p.key)
	}
	if format.Name == "mpeg" {
		p.dropInfoFrame()
	}
	p.time()
	if f.Duration < MinDuration {
		return nil, errTooShort
	}
	return f, nil
}

// parser splits a file into units.
type parser struct {
	file  *File
	parse codec.ParseFunc
	track codec.Tracker
	// key is the Key every frame's header shares.
	key uint32
}

// run finds the units of data, which starts with the stream, or near it
// for a format that is found by its frames.
func (p *parser) run(data []byte) error {
	pos := p.start(data)
	whole, end := data, len(data)
	// A FLAC frame ends where the next one's header is, so a FLAC file
	// is parsed with its own first frame after it, once that is known.
	extend := p.file.ContentType == formats.SniffedFLAC
	for pos < end {
		h, st := p.parse(whole[pos:])
		if st != codec.Valid || h.Length <= 0 || pos+h.Length > end {
			break
		}
		if h.Skip {
			pos += h.Length
			continue
		}
		if len(p.file.Units) > 0 && h.Key != p.key {
			break
		}
		p.key = h.Key
		unit := whole[pos : pos+h.Length : pos+h.Length]
		if err := p.add(unit, h); err != nil {
			return err
		}
		if extend && len(p.file.Units) > 0 {
			extend = false
			whole = append(slices.Clip(data), unit...)
		}
		pos += h.Length
	}
	// What is left is a tag, padding or a frame cut short, unless more
	// frames follow it.
	if p.framesIn(data[pos:]) {
		return errDamaged
	}
	return p.finish()
}

// start returns where the first frame of data starts: at its start for
// a format that starts with a marker, and otherwise at the first of
// codec.ConfirmFrames frames in a row, which may come after padding.
func (p *parser) start(data []byte) int {
	if p.track != nil {
		return 0
	}
	// Sniff found the frames, so it finds them at each earlier position
	// it is given too; the splitter drops what comes before them.
	skip, _ := codec.NewSplitter(p.parse).Split(data)
	return skip
}

// framesIn reports whether the splitter finds whole frames in rest.
func (p *parser) framesIn(rest []byte) bool {
	s := codec.NewSplitter(p.parse)
	for len(rest) > 0 {
		skip, n := s.Split(rest)
		if n > 0 {
			return true
		}
		if skip == 0 {
			return false
		}
		rest = rest[skip:]
	}
	return false
}

// add adds unit, whose header is h, to the file.
func (p *parser) add(unit []byte, h codec.Header) error {
	f := p.file
	if p.track == nil {
		f.Units = append(f.Units, Unit{Data: unit, Media: stream.Media{Samples: int64(h.Samples), Rate: h.SampleRate}})
		return nil
	}
	if page, st := ogg.Parse(unit); st == codec.Valid && page.BOS() && p.audio() {
		return errChained
	}
	// A Tracker may change the unit it is given.
	unit = bytes.Clone(unit)
	role, err := p.track.Next(unit)
	if err != nil {
		return err
	}
	if role == codec.SetupOnce && p.audio() {
		return errSeveral
	}
	if role == codec.Setup || role == codec.SetupOnce {
		f.Setup = append(f.Setup, unit)
		if role == codec.SetupOnce {
			return nil
		}
	}
	u := Unit{Data: unit, Role: role}
	if timer, ok := p.track.(codec.Timer); ok {
		u.Media.Samples, u.Media.Rate = timer.TakeMedia()
	}
	f.Units = append(f.Units, u)
	return nil
}

// audio reports whether the file has a unit of audio so far.
func (p *parser) audio() bool {
	n := len(p.file.Units)
	return n > 0 && p.file.Units[n-1].Role != codec.Setup
}

// finish takes what the Tracker, if any, knows once it has seen the
// whole file, and ends an Ogg stream that was cut off before its last
// page, so that the next stream can follow it.
func (p *parser) finish() error {
	f := p.file
	if !p.audio() {
		return errTooShort
	}
	if p.track == nil {
		return nil
	}
	if ender, ok := p.track.(codec.Ender); ok {
		if end := ender.End(); len(end) > 0 {
			if last := f.Units[len(f.Units)-1]; last.Role != codec.Setup && len(ogg.Serials(end)) == 1 {
				ogg.SetEOS(last.Data)
			} else {
				f.Units = append(f.Units, Unit{Data: end, Role: codec.Continue})
			}
		}
	}
	if keyer, ok := p.track.(codec.Keyer); ok {
		f.Key = keyer.Key()
	}
	if f.Key == "" {
		return errNoInfo
	}
	// A stream is published from its first Join unit on, so without one
	// it would be held back for as long as the file plays.
	if !slices.ContainsFunc(f.Units, func(u Unit) bool { return u.Role == codec.Join }) {
		return errNoJoin
	}
	if tagger, ok := p.track.(codec.Tagger); ok {
		f.Tags, f.Tagged = tagger.TakeTags()
	}
	return nil
}

// dropInfoFrame drops the first frame of an MP3 file when it decodes to
// nothing but silence and the next frame does not need it. Encoders
// write such a frame to describe the file, and it would otherwise add
// its silence to every pass.
func (p *parser) dropInfoFrame() {
	u := p.file.Units
	if len(u) > 1 && mp3.Silent(u[0].Data) && mp3.Standalone(u[1].Data) {
		p.file.Units = u[1:]
	}
}

// time sets when each unit starts and how long the file is, counting in
// samples, so that rounding does not add up from one unit to the next.
func (p *parser) time() {
	var whole time.Duration
	var samples int64
	rate := 0
	for i := range p.file.Units {
		u := &p.file.Units[i]
		u.Start = whole + length(samples, rate)
		if u.Media.Rate <= 0 || u.Media.Samples <= 0 {
			continue
		}
		if u.Media.Rate != rate {
			whole += length(samples, rate)
			samples, rate = 0, u.Media.Rate
		}
		samples += u.Media.Samples
	}
	p.file.Duration = whole + length(samples, rate)
}

// length returns how long samples at rate last, or 0 without a rate.
func length(samples int64, rate int) time.Duration {
	if rate <= 0 {
		return 0
	}
	r := int64(rate)
	return time.Duration(samples/r)*time.Second + time.Duration(samples%r*int64(time.Second)/r)
}
