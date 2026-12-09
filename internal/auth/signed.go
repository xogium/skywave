// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package auth

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"io"
	"net/url"
	"os"
	"strconv"
	"time"
)

// Limits of a URL signing key, in bytes.
const (
	MinURLKey = 32
	MaxURLKey = 4096
)

// Query parameters of a signed URL.
const (
	ExpiresParam   = "expires"
	SignatureParam = "sig"
)

// LoadURLKey reads the URL signing key at path: the file's content with
// white space at both ends removed, at least MinURLKey bytes.
func LoadURLKey(path string) ([]byte, error) {
	f, err := os.Open(path) //nolint:gosec // The path comes from the administrator's configuration.
	if err != nil {
		return nil, fmt.Errorf("the key file %s could not be opened: %w", path, err)
	}
	defer func() { _ = f.Close() }() // Read only; a close error changes nothing.
	data, err := io.ReadAll(io.LimitReader(f, MaxURLKey+1))
	if err != nil {
		return nil, fmt.Errorf("the key file %s could not be read: %w", path, err)
	}
	if len(data) > MaxURLKey {
		return nil, fmt.Errorf("the key file %s is larger than %d bytes", path, MaxURLKey)
	}
	key := bytes.TrimSpace(data)
	if len(key) < MinURLKey {
		return nil, fmt.Errorf("the key file %s holds %d bytes once white space is removed, but a key needs at least %d", path, len(key), MinURLKey)
	}
	return key, nil
}

// urlMAC returns the HMAC-SHA256 under key of the mount path and the
// expiry, a Unix time in seconds.
func urlMAC(key []byte, mountPath string, expires int64) []byte {
	m := hmac.New(sha256.New, key)
	// Mount paths cannot contain a line break, so the message is
	// unambiguous.
	m.Write([]byte(mountPath + "\n" + strconv.FormatInt(expires, 10)))
	return m.Sum(nil)
}

// SignURL returns the query parameters that let a listener play the
// mount at mountPath until expires.
func SignURL(key []byte, mountPath string, expires time.Time) url.Values {
	e := expires.Unix()
	return url.Values{
		ExpiresParam:   {strconv.FormatInt(e, 10)},
		SignatureParam: {base64.RawURLEncoding.EncodeToString(urlMAC(key, mountPath, e))},
	}
}

// URLCheck is the result of CheckURL.
type URLCheck int

// Results of CheckURL.
const (
	// URLUnsigned means the query carries no signature.
	URLUnsigned URLCheck = iota
	// URLValid means the signature is right and has not expired.
	URLValid
	// URLExpired means the signature is right but its time has passed.
	URLExpired
	// URLInvalid means the signature or expiry is malformed or wrong.
	URLInvalid
)

// CheckURL checks the signature in query for the mount at mountPath at
// time now. An expiry is checked only once the signature over it is
// right, so a wrong signature is never reported as expired.
func CheckURL(key []byte, mountPath string, query url.Values, now time.Time) URLCheck {
	sig, signed := query[SignatureParam]
	if !signed {
		return URLUnsigned
	}
	exp := query[ExpiresParam]
	if len(sig) != 1 || len(exp) != 1 {
		return URLInvalid
	}
	expires, err := strconv.ParseInt(exp[0], 10, 64)
	if err != nil {
		return URLInvalid
	}
	// The signature is compared as text: a decoder would also accept
	// other spellings of the same bytes, with line breaks or with the
	// unused low bits of the last character set.
	want := base64.RawURLEncoding.EncodeToString(urlMAC(key, mountPath, expires))
	if !hmac.Equal([]byte(sig[0]), []byte(want)) {
		return URLInvalid
	}
	if now.Unix() > expires {
		return URLExpired
	}
	return URLValid
}
