// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

// Package art keeps the cover art sources send with their metadata:
// images stored once per mount by the SHA-256 hash of their bytes, kept
// only while something refers to them.
package art

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"runtime"
	"sync"
	"weak"
)

// Kind is an image type the store accepts.
type Kind int

// The image types the store accepts.
const (
	JPEG Kind = iota + 1
	PNG
	WebP
)

// Ext returns the file name extension of the kind, without a dot.
func (k Kind) Ext() string {
	switch k {
	case JPEG:
		return "jpg"
	case PNG:
		return "png"
	case WebP:
		return "webp"
	}
	return ""
}

// ContentType returns the media type of the kind.
func (k Kind) ContentType() string {
	switch k {
	case JPEG:
		return "image/jpeg"
	case PNG:
		return "image/png"
	case WebP:
		return "image/webp"
	}
	return ""
}

// Sniff returns the kind of image data holds, from the signature it
// starts with, and false when it is not a JPEG, PNG or WebP image.
func Sniff(data []byte) (Kind, bool) {
	switch {
	case bytes.HasPrefix(data, []byte{0xFF, 0xD8, 0xFF}):
		return JPEG, true
	case bytes.HasPrefix(data, []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1A, '\n'}):
		return PNG, true
	case len(data) >= 15 && string(data[:4]) == "RIFF" && string(data[8:15]) == "WEBPVP8":
		return WebP, true
	}
	return 0, false
}

// Image is one stored image. It is never modified once stored.
type Image struct {
	mount string
	hash  string
	kind  Kind
	data  []byte
}

// Hash returns the image's SHA-256 hash in lowercase hexadecimal.
func (img *Image) Hash() string { return img.hash }

// Kind returns the image's type.
func (img *Image) Kind() Kind { return img.kind }

// Data returns the image's bytes. The caller must not modify them.
func (img *Image) Data() []byte { return img.data }

// Path returns the path the image is served at,
// /art/{mount}/{hash}.{ext}.
func (img *Image) Path() string {
	return "/art" + img.mount + "/" + img.hash + "." + img.kind.Ext()
}

// Errors Put returns.
var (
	// ErrTooLarge reports an image larger than the store's limit for
	// one image.
	ErrTooLarge = errors.New("the image is larger than server.art_max_bytes allows")
	// ErrKind reports data that is not a JPEG, PNG or WebP image.
	ErrKind = errors.New("the image is not a JPEG, PNG or WebP image")
	// ErrFull reports an image that would take the stored images past
	// the store's total limit.
	ErrFull = errors.New("the stored cover art would take more than server.art_total_bytes")
)

// key names an image in a store.
type key struct {
	mount, hash string
}

// Settings are a store's limits and the address its images are
// served at.
type Settings struct {
	// MaxBytes is the most bytes one image may take, and MaxTotal the
	// most all stored images may take together.
	MaxBytes, MaxTotal int
	// PublicURL is the absolute URL, without a trailing slash, that
	// URL puts before an image's path; empty gives the path alone.
	PublicURL string
}

// Store holds images by mount and hash. It holds each image only
// weakly: an image stays while the caller keeps a reference to it, as
// metadata that names it does, and is dropped once the garbage
// collector finds none. It is safe for concurrent use.
type Store struct {
	mu       sync.Mutex
	images   map[key]weak.Pointer[Image]
	settings Settings
}

// NewStore returns a store with settings set.
func NewStore(set Settings) *Store {
	return &Store{images: make(map[key]weak.Pointer[Image]), settings: set}
}

// Set changes the store's settings for the images stored from then on.
// Images already stored stay.
func (s *Store) Set(set Settings) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.settings = set
}

// Settings returns the store's settings.
func (s *Store) Settings() Settings {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.settings
}

// URL returns the address img is served at: the store's public URL, if
// set, followed by img's path.
func (s *Store) URL(img *Image) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.settings.PublicURL + img.Path()
}

// Put stores data, an image the source of the mount at mountPath sent,
// and returns it. The store keeps data, which the caller must not
// modify afterwards. An image already stored for the mount is returned
// as it is. Put returns ErrTooLarge, ErrKind or ErrFull when it refuses
// the image.
func (s *Store) Put(mountPath string, data []byte) (*Image, error) {
	kind, ok := Sniff(data)
	if !ok {
		return nil, ErrKind
	}
	sum := sha256.Sum256(data)
	k := key{mountPath, hex.EncodeToString(sum[:])}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(data) > s.settings.MaxBytes {
		return nil, ErrTooLarge
	}
	if img := s.images[k].Value(); img != nil {
		return img, nil
	}
	if s.total()+len(data) > s.settings.MaxTotal {
		// Images nothing refers to any more may not have been
		// collected yet. A collection is rare here: it happens only
		// when the store is full.
		s.mu.Unlock()
		runtime.GC()
		s.mu.Lock()
		if img := s.images[k].Value(); img != nil {
			return img, nil
		}
		if s.total()+len(data) > s.settings.MaxTotal {
			return nil, ErrFull
		}
	}
	img := &Image{mount: mountPath, hash: k.hash, kind: kind, data: data}
	s.images[k] = weak.Make(img)
	return img, nil
}

// total returns the bytes the stored images take, dropping the images
// already collected. s.mu is held.
func (s *Store) total() int {
	n := 0
	for k, p := range s.images {
		img := p.Value()
		if img == nil {
			delete(s.images, k)
			continue
		}
		n += len(img.data)
	}
	return n
}

// Total returns the bytes the stored images take now.
func (s *Store) Total() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.total()
}

// Get returns the image of the mount at mountPath with the given hash,
// or nil when there is none or it has been dropped.
func (s *Store) Get(mountPath, hash string) *Image {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.images[key{mountPath, hash}].Value()
}
