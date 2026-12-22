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

	"github.com/xogium/skywave/internal/art"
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
// artist and title fields as Fields.Song does. A non-nil img is the
// cover art f's artwork_url names, which the block holds so that it
// stays stored while the block is in use. It returns ErrNoSong or
// ErrNoSource when it cannot set anything.
func UpdateMetadata(m *mount.Mount, f *meta.Fields, img *art.Image) (*meta.Block, error) {
	song, ok := f.Get(meta.FieldSong)
	if !ok {
		if song, ok = f.Song(); !ok {
			return nil, ErrNoSong
		}
	}
	b := meta.NewEntry(song, f)
	if img != nil {
		b.Hold(img)
	}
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
	return addFields(f, values, false, skip...)
}

// addFields is formFields, which leaves out empty values as well when
// skipEmpty is set, as a web form sends every field whether filled in or
// not.
func addFields(f *meta.Fields, values url.Values, skipEmpty bool, skip ...string) error {
	total := 0
	for _, name := range slices.Sorted(maps.Keys(values)) {
		if len(values[name]) == 0 {
			continue
		}
		value := values[name][0]
		if total += len(name) + len(value); total > meta.MaxFieldBytes {
			return errTooLarge
		}
		if skipEmpty && value == "" {
			continue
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

// Names of the POST fields that carry cover art: the image, and its
// media type, which is ignored since the image's own bytes tell.
const (
	fieldArt            = "art"
	fieldArtContentType = "art_content_type"
)

// maxMetadataBody is the largest body POST /{mount}/metadata accepts,
// cover art included.
const maxMetadataBody = 16 << 20

// bodyError is a POST body Skywave refuses, with the status to answer.
type bodyError struct {
	status int
	err    error
}

func (e *bodyError) Error() string { return e.err.Error() }

// readBody reads the fields of a POST body of type contentType, either
// application/x-www-form-urlencoded or multipart/form-data, into f, and
// returns the bytes of the cover art it carries, or nil. Cover art is
// the first multipart part named art, which may take at most maxArt
// bytes; any other part holding a file is read and discarded, and
// art_content_type is ignored. A form-encoded body cannot carry cover
// art. Cover art that cannot be used is left out of f, which says why,
// and the fields are read all the same. The caller limits body to maxMetadataBody bytes with
// http.MaxBytesReader; the fields may take at most meta.MaxFieldBytes.
// It returns a *bodyError on failure.
func readBody(f *meta.Fields, body io.Reader, contentType string, maxArt int) (image []byte, err error) {
	return readFormBody(f, body, contentType, maxArt, nil)
}

// webForm is what a web form sent, to show it again when it was refused.
type webForm struct {
	// typed holds the fields as they were typed, and file is set when a
	// file was chosen.
	typed map[string]string
	file  bool
}

// readFormBody is readBody, which for a web form, when form is not nil,
// leaves out empty fields and an empty art part, as such a form sends
// every field, and an empty file field when no file was chosen, and
// records in form what it sent.
func readFormBody(f *meta.Fields, body io.Reader, contentType string, maxArt int, form *webForm) (image []byte, err error) {
	mediaType, params, err := mime.ParseMediaType(contentType)
	if err != nil {
		mediaType = ""
	}
	switch mediaType {
	case "application/x-www-form-urlencoded":
		data, err := io.ReadAll(io.LimitReader(body, 3*meta.MaxFieldBytes+1))
		if err != nil {
			return nil, readFailure(err)
		}
		if len(data) > 3*meta.MaxFieldBytes {
			// Percent-encoding at most triples the fields' size.
			return nil, &bodyError{http.StatusRequestEntityTooLarge, errTooLarge}
		}
		values, err := url.ParseQuery(string(data))
		if err != nil {
			return nil, &bodyError{http.StatusBadRequest, fmt.Errorf("the body is not form-encoded: %w", err)}
		}
		if values.Has(fieldArt) {
			f.LeaveOutArtwork(errors.New("cover art must be sent in a multipart/form-data body, as a part named art"))
		}
		form.record(values)
		if err := addFields(f, values, form != nil, fieldArt, fieldArtContentType); err != nil {
			return nil, fieldsError(err)
		}
		return nil, nil
	case "multipart/form-data":
		boundary := params["boundary"]
		if boundary == "" {
			return nil, &bodyError{http.StatusBadRequest, errors.New("the multipart body has no boundary")}
		}
		return readMultipart(f, multipart.NewReader(body, boundary), maxArt, form)
	}
	return nil, &bodyError{http.StatusUnsupportedMediaType, errors.New("the body must be application/x-www-form-urlencoded or multipart/form-data")}
}

// record keeps the first value of each of values as typed, unless they
// take more than an update may. It does nothing when form is nil.
func (form *webForm) record(values url.Values) {
	if form == nil {
		return
	}
	total := 0
	for name, v := range values {
		total += len(name) + len(v[0])
	}
	if total > meta.MaxFieldBytes {
		return
	}
	form.typed = make(map[string]string, len(values))
	for name, v := range values {
		form.typed[name] = v[0]
	}
}

// readMultipart reads the parts of mr into f as readFormBody describes.
func readMultipart(f *meta.Fields, mr *multipart.Reader, maxArt int, form *webForm) (image []byte, err error) {
	values := url.Values{}
	total := 0
	seen := false
	for {
		p, err := mr.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, readFailure(err)
		}
		name := p.FormName()
		n, _ := meta.NormalizeName(name)
		switch {
		case n == fieldArt && !seen:
			if image, err = io.ReadAll(io.LimitReader(p, int64(maxArt)+1)); err != nil {
				return nil, readFailure(err)
			}
			seen = len(image) > 0 || form == nil
			if form != nil {
				form.file = seen
			}
			switch {
			case len(image) > maxArt:
				image = nil
				f.LeaveOutArtwork(fmt.Errorf("the cover art takes more than the %d bytes server.art_max_bytes allows", maxArt))
				if _, err := io.Copy(io.Discard, p); err != nil {
					return nil, readFailure(err)
				}
			case len(image) == 0:
				image = nil
				if seen {
					f.LeaveOutArtwork(errors.New("the cover art is empty"))
				}
			}
			continue
		case n == fieldArt || n == fieldArtContentType || p.FileName() != "":
			if _, err := io.Copy(io.Discard, p); err != nil {
				return nil, readFailure(err)
			}
			continue
		}
		value, err := io.ReadAll(io.LimitReader(p, int64(meta.MaxFieldBytes-total)+1))
		if err != nil {
			return nil, readFailure(err)
		}
		if total += len(name) + len(value); total > meta.MaxFieldBytes {
			return nil, &bodyError{http.StatusRequestEntityTooLarge, errTooLarge}
		}
		if name != "" && !values.Has(name) {
			values.Set(name, string(value))
		}
	}
	form.record(values)
	if err := addFields(f, values, form != nil); err != nil {
		return nil, fieldsError(err)
	}
	return image, nil
}

// readFailure returns the *bodyError for err, from reading a body: 413
// when the body was longer than the http.MaxBytesReader around it
// allows, 400 otherwise.
func readFailure(err error) *bodyError {
	if errors.Is(err, errBodyTimeout) {
		return &bodyError{http.StatusRequestTimeout, err}
	}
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
