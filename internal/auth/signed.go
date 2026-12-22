// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package auth

import (
	"bytes"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"io"
	"net/url"
	"os"
	"strconv"
	"time"
)

// A URL signing key is one line of text: urlKeyPrefix and then
// urlKeyBytes random bytes in URL-safe base64 without padding. Whoever
// has one signed URL can try keys against it without asking the server,
// as fast as their hardware goes, so a key must be random. No check can
// tell whether it is; the form, which only NewURLKey makes, keeps out
// passwords and phrases that someone made up. The bytes are as many as
// SHA-256 returns, the least RFC 2104 recommends for a key. V1 names this
// form, so that another one can be told from it.
const (
	urlKeyPrefix = "SKYWAVE-KEY-V1-"
	urlKeyBytes  = sha256.Size
)

// maxURLKeyFile bounds how much of a key file is read, in bytes.
const maxURLKeyFile = 4096

// Query parameters of a signed URL.
const (
	ExpiresParam   = "expires"
	SignatureParam = "sig"
)

// NewURLKey returns a new random URL signing key, as a key file holds it.
func NewURLKey() string {
	var b [urlKeyBytes]byte
	_, _ = rand.Read(b[:]) // It never returns an error; without randomness the program stops.
	return urlKeyPrefix + base64.RawURLEncoding.EncodeToString(b[:])
}

// validURLKey reports whether key has the form that NewURLKey makes.
func validURLKey(key []byte) bool {
	text, ok := bytes.CutPrefix(key, []byte(urlKeyPrefix))
	if !ok || len(text) != base64.RawURLEncoding.EncodedLen(urlKeyBytes) {
		return false
	}
	var b [urlKeyBytes]byte
	n, err := base64.RawURLEncoding.Strict().Decode(b[:], text)
	return err == nil && n == urlKeyBytes
}

// LoadURLKey reads the URL signing key at path: the file's content with
// white space at both ends removed, which must have the form that
// NewURLKey makes. The whole text is the key, prefix included.
func LoadURLKey(path string) ([]byte, error) {
	f, err := os.Open(path) //nolint:gosec // The path comes from the administrator's configuration.
	if err != nil {
		return nil, fmt.Errorf("the key file %s could not be opened: %w", path, err)
	}
	defer func() { _ = f.Close() }() // Read only; a close error changes nothing.
	data, err := io.ReadAll(io.LimitReader(f, maxURLKeyFile+1))
	if err != nil {
		return nil, fmt.Errorf("the key file %s could not be read: %w", path, err)
	}
	if len(data) > maxURLKeyFile {
		return nil, fmt.Errorf("the key file %s is larger than %d bytes, so it does not hold a key made by skywave generate-key", path, maxURLKeyFile)
	}
	key := bytes.TrimSpace(data)
	if !validURLKey(key) {
		return nil, fmt.Errorf("the key file %s does not hold a key made by skywave generate-key, which is %s followed by %d characters; make a new file with skywave generate-key -key-file", path, urlKeyPrefix, base64.RawURLEncoding.EncodedLen(urlKeyBytes))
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
