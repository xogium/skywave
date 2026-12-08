// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package api

import (
	"errors"
	"fmt"
	"io"
	"maps"
	"mime"
	"mime/multipart"
	"net/http"
	"net/url"
	"slices"

	"github.com/xogium/skywave/internal/meta"
	"github.com/xogium/skywave/internal/mount"
)

// Errors UpdateMetadata returns.
var (
	// ErrNoSong reports an update without a song, artist or title.
	ErrNoSong = errors.New("the update has no song, and no artist or title to make one from")
	// ErrNoSource reports a mount without a source to update.
	ErrNoSource = errors.New("the mount has no source")
)

// UpdateMetadata sets the metadata of m's current source to the fields
// f holds and returns the block set. The song is f's song field when
// present, even empty, which clears it; otherwise it is made from the
// artist and title fields as Fields.Song does. It returns ErrNoSong or
// ErrNoSource when it cannot set anything.
func UpdateMetadata(m *mount.Mount, f *meta.Fields) (*meta.Block, error) {
	song, ok := f.Get(meta.FieldSong)
	if !ok {
		if song, ok = f.Song(); !ok {
			return nil, ErrNoSong
		}
	}
	b := meta.NewEntry(song, f)
	if !m.SetMetadata(b) {
		return nil, ErrNoSource
	}
	return b, nil
}

// errTooLarge reports a request whose fields exceed meta.MaxFieldBytes,
// or whose body exceeds maxMetadataBody.
var errTooLarge = fmt.Errorf("the fields take more than %d bytes", meta.MaxFieldBytes)

// formFields adds to f the fields values holds, the first value of each
// name, leaving out the names skip lists, given normalised. The names
// and values together may take at most meta.MaxFieldBytes.
func formFields(f *meta.Fields, values url.Values, skip ...string) error {
	total := 0
	for _, name := range slices.Sorted(maps.Keys(values)) {
		if len(values[name]) == 0 {
			continue
		}
		value := values[name][0]
		if total += len(name) + len(value); total > meta.MaxFieldBytes {
			return errTooLarge
		}
		if n, ok := meta.NormalizeName(name); ok && slices.Contains(skip, n) {
			continue
		}
		if err := f.Set(name, value); err != nil {
			return err
		}
	}
	return nil
}

// Names of the POST fields that carry cover art, which this version
// does not store.
const (
	fieldArt            = "art"
	fieldArtContentType = "art_content_type"
)

// maxMetadataBody is the largest body POST /{mount}/metadata accepts,
// cover art that is read and discarded included.
const maxMetadataBody = 16 << 20

// bodyError is a POST body Skywave refuses, with the status to answer.
type bodyError struct {
	status int
	err    error
}

func (e *bodyError) Error() string { return e.err.Error() }

// readBody reads the fields of a POST body of type contentType, either
// application/x-www-form-urlencoded or multipart/form-data, into f. A
// multipart part named art, or holding a file, is read and discarded,
// as is art_content_type; art reports whether either was present. The
// caller limits body to maxMetadataBody bytes with http.MaxBytesReader;
// the fields may take at most meta.MaxFieldBytes. It returns a
// *bodyError on failure.
func readBody(f *meta.Fields, body io.Reader, contentType string) (art bool, err error) {
	mediaType, params, err := mime.ParseMediaType(contentType)
	if err != nil {
		mediaType = ""
	}
	switch mediaType {
	case "application/x-www-form-urlencoded":
		data, err := io.ReadAll(io.LimitReader(body, 3*meta.MaxFieldBytes+1))
		if err != nil {
			return false, readFailure(err)
		}
		if len(data) > 3*meta.MaxFieldBytes {
			// Percent-encoding at most triples the fields' size.
			return false, &bodyError{http.StatusRequestEntityTooLarge, errTooLarge}
		}
		values, err := url.ParseQuery(string(data))
		if err != nil {
			return false, &bodyError{http.StatusBadRequest, fmt.Errorf("the body is not form-encoded: %w", err)}
		}
		art = values.Has(fieldArt) || values.Has(fieldArtContentType)
		if err := formFields(f, values, fieldArt, fieldArtContentType); err != nil {
			return false, fieldsError(err)
		}
		return art, nil
	case "multipart/form-data":
		boundary := params["boundary"]
		if boundary == "" {
			return false, &bodyError{http.StatusBadRequest, errors.New("the multipart body has no boundary")}
		}
		return readMultipart(f, multipart.NewReader(body, boundary))
	}
	return false, &bodyError{http.StatusUnsupportedMediaType, errors.New("the body must be application/x-www-form-urlencoded or multipart/form-data")}
}

// readMultipart reads the parts of mr into f as readBody describes.
func readMultipart(f *meta.Fields, mr *multipart.Reader) (art bool, err error) {
	values := url.Values{}
	total := 0
	for {
		p, err := mr.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return false, readFailure(err)
		}
		name := p.FormName()
		n, _ := meta.NormalizeName(name)
		if n == fieldArt || n == fieldArtContentType || p.FileName() != "" {
			art = true
			if _, err := io.Copy(io.Discard, p); err != nil {
				return false, readFailure(err)
			}
			continue
		}
		value, err := io.ReadAll(io.LimitReader(p, int64(meta.MaxFieldBytes-total)+1))
		if err != nil {
			return false, readFailure(err)
		}
		if total += len(name) + len(value); total > meta.MaxFieldBytes {
			return false, &bodyError{http.StatusRequestEntityTooLarge, errTooLarge}
		}
		if name != "" && !values.Has(name) {
			values.Set(name, string(value))
		}
	}
	if err := formFields(f, values); err != nil {
		return false, fieldsError(err)
	}
	return art, nil
}

// readFailure returns the *bodyError for err, from reading a body: 413
// when the body was longer than the http.MaxBytesReader around it
// allows, 400 otherwise.
func readFailure(err error) *bodyError {
	if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
		return &bodyError{http.StatusRequestEntityTooLarge, fmt.Errorf("the body takes more than %d bytes", maxMetadataBody)}
	}
	return &bodyError{http.StatusBadRequest, fmt.Errorf("the body could not be read: %w", err)}
}

// fieldsError returns the *bodyError for err from formFields.
func fieldsError(err error) *bodyError {
	if errors.Is(err, errTooLarge) {
		return &bodyError{http.StatusRequestEntityTooLarge, err}
	}
	return &bodyError{http.StatusBadRequest, err}
}
