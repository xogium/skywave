// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package art

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"runtime"
	"testing"
)

// Smallest data each signature accepts, followed by a payload.
var (
	jpegData = []byte{0xFF, 0xD8, 0xFF, 0xE0, 1, 2, 3}
	pngData  = []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1A, '\n', 1, 2, 3}
	webpData = []byte("RIFF\x10\x00\x00\x00WEBPVP8 \x01\x02")
)

func TestSniff(t *testing.T) {
	for _, c := range []struct {
		name string
		data []byte
		kind Kind
		ext  string
		ct   string
	}{
		{"jpeg", jpegData, JPEG, "jpg", "image/jpeg"},
		{"png", pngData, PNG, "png", "image/png"},
		{"webp", webpData, WebP, "webp", "image/webp"},
		{"webp lossless", []byte("RIFF\x00\x00\x00\x00WEBPVP8L"), WebP, "webp", "image/webp"},
	} {
		k, ok := Sniff(c.data)
		if !ok || k != c.kind || k.Ext() != c.ext || k.ContentType() != c.ct {
			t.Errorf("%s: Sniff gave %v, %v (%q, %q), want %v (%q, %q)", c.name, k, ok, k.Ext(), k.ContentType(), c.kind, c.ext, c.ct)
		}
	}
	for _, data := range [][]byte{
		nil,
		{0xFF, 0xD8},
		[]byte("GIF89a"),
		[]byte("RIFF\x00\x00\x00\x00WAVEfmt "),
		[]byte("RIFF\x00\x00\x00\x00WEBPVP"),
		[]byte("<svg xmlns='http://www.w3.org/2000/svg'/>"),
	} {
		if k, ok := Sniff(data); ok {
			t.Errorf("Sniff(%q) accepted it as %v", data, k)
		}
	}
}

func FuzzSniff(f *testing.F) {
	for _, seed := range [][]byte{jpegData, pngData, webpData, []byte("GIF89a"), nil} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		k, ok := Sniff(data)
		if ok != (k.Ext() != "") || ok != (k.ContentType() != "") {
			t.Fatalf("Sniff gave %v, %v, with extension %q and type %q", k, ok, k.Ext(), k.ContentType())
		}
	})
}

func TestPut(t *testing.T) {
	s := NewStore(Settings{MaxBytes: 1 << 10, MaxTotal: 1 << 20})
	img, err := s.Put("/radio", clone(pngData))
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(pngData)
	hash := hex.EncodeToString(sum[:])
	if img.Hash() != hash || img.Kind() != PNG || string(img.Data()) != string(pngData) {
		t.Errorf("Put gave %s, %v, %q", img.Hash(), img.Kind(), img.Data())
	}
	if got, want := img.Path(), "/art/radio/"+hash+".png"; got != want {
		t.Errorf("Path() = %q, want %q", got, want)
	}
	if got, want := s.URL(img), "/art/radio/"+hash+".png"; got != want {
		t.Errorf("URL() without a public URL = %q, want %q", got, want)
	}
	s.Set(Settings{MaxBytes: 1 << 10, MaxTotal: 1 << 20, PublicURL: "https://radio.example.com"})
	if got, want := s.URL(img), "https://radio.example.com/art/radio/"+hash+".png"; got != want {
		t.Errorf("URL() = %q, want %q", got, want)
	}
	again, err := s.Put("/radio", clone(pngData))
	if err != nil || again != img {
		t.Errorf("Put of the same image again gave %p, %v, want the stored %p", again, err, img)
	}
	other, err := s.Put("/other", clone(pngData))
	if err != nil || other == img || other.Path() != "/art/other/"+hash+".png" {
		t.Errorf("Put of the same image for another mount gave %v, %v", other, err)
	}
	if got := s.Get("/radio", hash); got != img {
		t.Errorf("Get gave %p, want %p", got, img)
	}
	if got := s.Get("/radio", "0"+hash[1:]); got != nil {
		t.Errorf("Get of an unknown hash gave %p", got)
	}
	if got, want := s.Total(), 2*len(pngData); got != want {
		t.Errorf("Total() = %d, want %d", got, want)
	}
	runtime.KeepAlive(img)
	runtime.KeepAlive(other)
}

func TestPutRefused(t *testing.T) {
	s := NewStore(Settings{MaxBytes: 16, MaxTotal: 24})
	if _, err := s.Put("/radio", []byte("GIF89a")); !errors.Is(err, ErrKind) {
		t.Errorf("Put of a GIF gave %v, want ErrKind", err)
	}
	big := append(clone(jpegData), make([]byte, 10)...)
	if _, err := s.Put("/radio", big); !errors.Is(err, ErrTooLarge) {
		t.Errorf("Put of %d bytes gave %v, want ErrTooLarge", len(big), err)
	}
	first, err := s.Put("/radio", clone(pngData))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Put("/radio", append(clone(jpegData), make([]byte, 7)...)); !errors.Is(err, ErrFull) {
		t.Errorf("Put past the total gave %v, want ErrFull", err)
	}
	s.Set(Settings{MaxBytes: 16, MaxTotal: 32})
	if _, err := s.Put("/radio", append(clone(jpegData), make([]byte, 7)...)); err != nil {
		t.Errorf("Put after raising the total gave %v", err)
	}
	runtime.KeepAlive(first)
}

func TestUnreferencedDropped(t *testing.T) {
	s := NewStore(Settings{MaxBytes: 16, MaxTotal: 16})
	img, err := s.Put("/radio", clone(pngData))
	if err != nil {
		t.Fatal(err)
	}
	hash := img.Hash()
	img = nil
	runtime.GC()
	if got := s.Get("/radio", hash); got != nil {
		t.Errorf("Get gave %p for an image nothing refers to", got)
	}
	if got := s.Total(); got != 0 {
		t.Errorf("Total() = %d after the image was dropped", got)
	}
	// A full store collects before refusing.
	if _, err := s.Put("/radio", clone(pngData)); err != nil {
		t.Fatal(err)
	}
	kept, err := s.Put("/radio", append(clone(jpegData), make([]byte, 9)...))
	if err != nil {
		t.Errorf("Put into a store full of unreferenced art gave %v", err)
	}
	runtime.KeepAlive(img)
	runtime.KeepAlive(kept)
}

func clone(b []byte) []byte { return append([]byte(nil), b...) }
